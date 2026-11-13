// Package httpexec runs HTTP requests for process steps.
//
// A Step is made of a check request, whose response says whether the change
// is already done, and an apply request, which makes it. Headers can come
// from secret references, resolved when the request is sent, and neither
// header values nor resolved secrets ever appear in errors.
//
// Redirects are followed only within the same scheme and host, at most 9
// times as in Go's default client; a redirect anywhere else is an error.
// Go's client already drops Authorization on a cross-host redirect, but not
// other headers such as an API key, so httpexec doesn't follow those at all.
// The rule lives in NewClient's client: a Step with its own Exec follows
// whatever that executor does.
//
// Response text in errors and output has every secret the request sent
// replaced by [redacted], as is and in its common escaped forms (JSON,
// Go-quoted, URL-escaped), and terminal control characters other than newline and tab
// removed.
package httpexec

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// Executor sends a request. *http.Client is one.
type Executor interface {
	Do(*http.Request) (*http.Response, error)
}

// DefaultTimeout bounds each request sent by NewClient's client, including
// reading the response body.
const DefaultTimeout = 30 * time.Second

// maxBody is how much of a response body a Step reads.
const maxBody = 1 << 20

// NewClient returns the client a Step uses by default: DefaultTimeout per
// request, and redirects followed only within the same scheme and host.
func NewClient() *http.Client {
	return &http.Client{Timeout: DefaultTimeout, CheckRedirect: sameOrigin}
}

func sameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 9 redirects")
	}
	first := via[0].URL
	if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return fmt.Errorf("not following a redirect from %s://%s to %s://%s", first.Scheme, first.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}

var defaultClient = sync.OnceValue(NewClient)

// Request describes one HTTP request.
type Request struct {
	// Method defaults to GET.
	Method string
	// URL is shown in errors with any password removed. Don't put secrets
	// in it; use SecretHeaders.
	URL    string
	Header map[string]string
	// SecretHeaders set headers from secret references, resolved when the
	// request is sent.
	SecretHeaders []SecretHeader
	Body          []byte
}

// SecretHeader sets the header Name to Prefix followed by the secret Ref
// names, for example {Name: "Authorization", Prefix: "Bearer ", Ref:
// "keychain:api/token"}.
type SecretHeader struct {
	Name, Prefix, Ref string
}

func (r Request) method() string {
	if r.Method == "" {
		return http.MethodGet
	}
	return r.Method
}

// StatusError reports a response with an unexpected status.
type StatusError struct {
	Method, URL string
	StatusCode  int
	Status      string
	// Body is the start of the response body, with any secret the request
	// sent replaced by [redacted].
	Body string
}

func (e *StatusError) Error() string {
	msg := fmt.Sprintf("%s %s: %s", e.Method, e.URL, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// Step is an engine.Step made of two requests.
//
// Check sends CheckRequest and passes the response to Done; without a Done,
// a 2xx status means done, 404 means not done, and anything else fails the
// step. A check must not change anything, so CheckRequest may only use GET
// or HEAD unless UnsafeCheck is set. An empty CheckRequest.URL means never
// done.
//
// Apply sends ApplyRequest, fails unless the status is 2xx, and writes the
// response body to env.Out with any secret the request sent replaced by
// [redacted].
type Step struct {
	StepName     string
	CheckRequest Request
	ApplyRequest Request
	// Done decides from the check's response whether the change is done.
	// body holds at most the first 1 MiB.
	Done func(status int, body []byte) (bool, error)
	// UnsafeCheck allows a check method other than GET or HEAD, for an API
	// that answers a read only to POST. The check must still change
	// nothing.
	UnsafeCheck bool
	// Exec sends the requests. Nil means NewClient's client. Another
	// executor also replaces its redirect rule.
	Exec Executor
	// Secrets resolves SecretHeaders. Nil means &secret.Local{}.
	Secrets secret.Resolver
}

func (s *Step) Name() string { return s.StepName }

func (s *Step) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	req := s.CheckRequest
	if req.URL == "" {
		return false, nil
	}
	if m := req.method(); !s.UnsafeCheck && m != http.MethodGet && m != http.MethodHead {
		return false, fmt.Errorf("check uses %s; checks must not change anything: use GET or HEAD, or set UnsafeCheck", m)
	}
	status, body, _, err := s.send(ctx, req, func(status int) bool { return s.Done != nil || status == http.StatusNotFound })
	if err != nil {
		return false, err
	}
	if s.Done != nil {
		return s.Done(status, body[:min(len(body), maxBody)])
	}
	return status != http.StatusNotFound, nil
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	if s.ApplyRequest.URL == "" {
		return errors.New("no apply request")
	}
	_, body, secrets, err := s.send(ctx, s.ApplyRequest, nil)
	if err == nil && env != nil && env.Out != nil && len(body) > 0 {
		// The server may echo a header back, as debug endpoints do.
		out := strings.TrimRight(visible(body, secrets, maxBody), "\n")
		_, err = io.WriteString(env.Out, out+"\n")
	}
	return err
}

// send sends r and returns its status, its body and the forms of the
// secrets it sent, for visible. The body is read up to maxBody plus the
// longest form, so that a secret starting before maxBody is read whole and
// can be redacted. A status outside 2xx is a *StatusError unless ok accepts
// it.
func (s *Step) send(ctx context.Context, r Request, ok func(status int) bool) (int, []byte, []string, error) {
	var bodyReader io.Reader
	if r.Body != nil {
		bodyReader = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method(), r.URL, bodyReader)
	if err != nil {
		// Its message can quote the URL; keep it short and plain.
		return 0, nil, nil, fmt.Errorf("%s request: invalid URL or method", r.method())
	}
	for name, value := range r.Header {
		req.Header.Set(name, value)
	}
	var secrets []string
	for _, h := range r.SecretHeaders {
		value, err := s.resolver().Resolve(ctx, h.Ref)
		if err != nil {
			return 0, nil, nil, fmt.Errorf("header %s: %w", h.Name, err)
		}
		req.Header.Set(h.Name, h.Prefix+value)
		secrets = append(secrets, value)
	}

	exec := s.Exec
	if exec == nil {
		exec = defaultClient()
	}
	resp, err := exec.Do(req)
	if err != nil {
		return 0, nil, nil, err // *url.Error, with any password removed from the URL
	}
	defer resp.Body.Close()
	forms := secretForms(secrets)
	longest := 0
	if len(forms) > 0 {
		longest = len(forms[0])
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBody+longest)))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s %s: read response: %w", req.Method, req.URL.Redacted(), err)
	}
	if resp.StatusCode/100 != 2 && (ok == nil || !ok(resp.StatusCode)) {
		return 0, nil, nil, &StatusError{
			Method: req.Method, URL: req.URL.Redacted(),
			StatusCode: resp.StatusCode, Status: resp.Status,
			Body: visible(body, forms, 512),
		}
	}
	return resp.StatusCode, body, forms, nil
}

func (s *Step) resolver() secret.Resolver {
	if s.Secrets == nil {
		return &secret.Local{}
	}
	return s.Secrets
}

// secretForms returns each secret as a server may echo it back: as is, and
// escaped for JSON (also with \/ for /), Go strings and URLs. Each form has
// control characters removed, as visible removes them from the body before
// matching. The longest come first, so a secret that contains another is
// replaced whole.
func secretForms(secrets []string) []string {
	var forms []string
	add := func(f string) {
		if f = stripControl(f); f != "" {
			forms = append(forms, f)
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add(s)
		add(strings.Trim(strconv.Quote(s), `"`))
		add(url.QueryEscape(s))
		add(url.PathEscape(s))
		if j, err := json.Marshal(s); err == nil { // fails on invalid UTF-8
			js := string(j[1 : len(j)-1])
			add(js)
			add(strings.ReplaceAll(js, "/", `\/`))
		}
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	slices.SortStableFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return forms
}

// visible makes response text safe to show. It removes terminal control
// characters other than newline and tab first, so that removing them can't
// put a secret back together; then it replaces every secret form by
// [redacted], and also a secret form cut off at the end when the read
// stopped at its limit; then it keeps at most max bytes.
func visible(body []byte, forms []string, max int) string {
	s := stripControl(string(body))
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, "[redacted]")
	}
	if len(forms) > 0 && len(body) >= maxBody+len(forms[0]) {
		// The read stopped at its limit, maybe inside a secret.
	cut:
		for _, f := range forms {
			for n := len(f) - 1; n > 0; n-- {
				if strings.HasSuffix(s, f[:n]) {
					s = s[:len(s)-n] + "[redacted]"
					break cut
				}
			}
		}
	}
	s = strings.TrimSpace(s)
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

// stripControl removes terminal control characters other than newline and
// tab.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

// Fake records requests and answers them with Func, for tests. A nil Func
// answers every request with 200 and an empty body.
type Fake struct {
	Func func(*http.Request) (*http.Response, error)

	mu       sync.Mutex
	requests []*http.Request
}

func (f *Fake) Do(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	if f.Func == nil {
		return Response(http.StatusOK, ""), nil
	}
	return f.Func(req)
}

// Requests returns every request sent so far, in order.
func (f *Fake) Requests() []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Response builds a response with status and body, for a Fake's Func.
func Response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{},
	}
}
