// Package httpexec runs HTTP requests for process steps.
//
// A Step is made of a check request, whose response says whether the change
// is already done, and an apply request, which makes it. Headers can come
// from secret references, resolved when the request is sent; so can an
// OAuth2 token (ClientCredentials), and secrets for the URL, the query or the
// body (Request.SecretRefs). Neither header values nor resolved secrets ever
// appear in errors. Neither does a URL's user information, query values or
// fragment: errors show a request's URL as Doc does, with the query's keys
// only, whatever the error is, and a server's echo of them is removed too.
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
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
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
	// URL is shown in errors without its user information, query values or
	// fragment (as Doc shows it), and without every secret the request
	// sends. A URL that holds a secret, such as a webhook
	// URL, comes from SecretRefs through Prepare.
	URL    string
	Header map[string]string
	// SecretHeaders set headers from secret references, resolved when the
	// request is sent.
	SecretHeaders []SecretHeader
	// SecretRefs names secret references, such as {"webhook":
	// "keychain:slack/deploys"}, resolved when the request is sent, for
	// Prepare to put in the URL, the query or the body with Secret. Every
	// resolved value is replaced by [redacted] wherever the request's
	// secrets are: in errors, the audit log, JSON events and output.
	SecretRefs map[string]string
	Body       []byte
	// Prepare, if set, fills the request in when the step sends it, from
	// what is known only then: earlier steps' outputs (env.Output) and the
	// run's parameters. It gets a copy of the request and changes it, for
	// example setting the URL to one with the ID an earlier step saved;
	// escape such values for where they go (url.PathEscape, a JSON
	// encoder). An output that isn't set yet, as in a dry run before the
	// step that sets it has applied, is an error wrapping
	// engine.ErrNoOutput: return it, and a dry run shows the step as
	// unknown.
	Prepare func(env *engine.Env, r *Request) error

	// secrets are SecretRefs resolved, while Prepare runs.
	secrets map[string]string
	// unknown is a name Secret was asked for that SecretRefs doesn't have.
	unknown string
}

// Secret returns the value of the secret SecretRefs names name, for
// Prepare: a webhook URL that is the secret itself is r.URL =
// r.Secret("webhook"); a token in the query goes through url.Values, and
// one in a body through a JSON encoder, so it can't change the request's
// structure. Outside Prepare it returns "". A name SecretRefs doesn't have
// fails the step before it sends anything, at its check in a dry run too,
// so a misspelled name never sends an empty secret.
func (r *Request) Secret(name string) string {
	value, ok := r.secrets[name]
	if !ok && r.secrets != nil && r.unknown == "" { // only while Prepare runs
		r.unknown = name
	}
	return value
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
	Method string
	// URL is the request's URL as every error shows it: without user
	// information, query values or fragment, and with the query's keys, as in
	// https://api.example.com/items?page=...&limit=... A StatusError made
	// elsewhere holds what its maker put.
	URL        string
	StatusCode int
	Status     string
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
// done. A step that waits for a job to finish (engine.Limits' Poll) has
// only a check: its ApplyRequest is empty, and an Apply fails.
//
// Apply sends ApplyRequest, fails unless the status is 2xx, and writes the
// response body to env.Out with any secret the request sent replaced by
// [redacted].
//
// A 429 Too Many Requests, or a 503 Service Unavailable with Retry-After,
// fails the check or the apply even with a Done. With Limits' Attempts, the
// next attempt comes as long after as Retry-After says (engine.RetryAfter),
// up to an hour.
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
	// Secrets resolves SecretHeaders, SecretRefs and OAuth2's credentials.
	// Nil means &secret.Local{}.
	Secrets secret.Resolver
	// OAuth2, if set, gets an access token with the client credentials
	// grant and sends it on both requests as "Authorization: Bearer
	// <token>", in place of any Authorization header the requests set. A
	// 401 answer still fails the step, and the next request gets a new
	// token: with Limits' Attempts, the next attempt.
	OAuth2 *ClientCredentials

	// Outputs saves parts of the apply response as the step's outputs, for
	// later steps. A part that is missing fails the step, naming it, and
	// the step isn't tried again even with Limits' Attempts: the request
	// succeeded, so another attempt would repeat the change. Give such a
	// step a check that finds what it made, with CheckOutputs, so a rerun
	// or a resume finds it done and saves the outputs from the check.
	Outputs []Output
	// CheckOutputs saves parts of the check response as the step's outputs
	// when the check finds the step done, so a run that skips the step still
	// has them for later steps.
	CheckOutputs []Output
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the method and URL of the check and apply requests, without
// the URL's user name, password, query values or fragment, the secret
// references their headers use, and the outputs the step saves, for docs.
func (s *Step) Doc() string {
	check := "none, so apply always runs"
	if s.CheckRequest.URL != "" || s.CheckRequest.Prepare != nil {
		check = s.CheckRequest.doc()
	}
	apply := "none"
	if s.ApplyRequest.URL != "" || s.ApplyRequest.Prepare != nil {
		apply = s.ApplyRequest.doc()
	}
	lines := []string{"check: " + check, "apply: " + apply}
	add := func(line string) {
		if !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	for _, h := range slices.Concat(s.CheckRequest.SecretHeaders, s.ApplyRequest.SecretHeaders) {
		add("secret: the " + h.Name + " header from " + h.Ref)
	}
	if c := s.OAuth2; c != nil {
		add("secret: an OAuth2 token from " + Request{Method: http.MethodPost, URL: c.TokenURL}.doc() +
			", with the client ID from " + c.ClientIDRef + " and the secret from " + c.ClientSecretRef)
	}
	for _, r := range []Request{s.CheckRequest, s.ApplyRequest} {
		for _, name := range slices.Sorted(maps.Keys(r.SecretRefs)) {
			add("secret: " + name + " from " + r.SecretRefs[name])
		}
	}
	for _, o := range s.Outputs {
		lines = append(lines, "output: "+o.Key+", from the apply response's "+o.where())
	}
	for _, o := range s.CheckOutputs {
		lines = append(lines, "output: "+o.Key+", from the check response's "+o.where()+" when it finds the step done")
	}
	return strings.Join(lines, "\n")
}

// doc is the request's method and URL without what may be a credential:
// the URL's user information and fragment are left out, and its query keeps
// only its keys, as in ?api_key=...&channel=...; a part of the query that
// isn't key=value, which may be a token, shows as ... alone.
func (r Request) doc() string {
	if r.URL == "" && r.Prepare != nil {
		return r.method() + ", its URL filled in when the step runs"
	}
	shown, ok := plainURL(r.URL)
	if !ok {
		// An opaque URL, such as http:user:pw@host, has no parts to leave
		// out.
		return r.method() + " (a URL that doesn't parse, not shown)"
	}
	doc := r.method() + " " + shown
	if r.Prepare != nil {
		doc += ", filled in when the step runs"
	}
	return doc
}

// plainURL is the URL in raw without what may be a credential: its user
// information and fragment are left out, and its query keeps only its keys,
// as in ?api_key=...&channel=...; a part of the query that isn't key=value,
// which may be a token, shows as ... alone. A raw URL may be relative, as a
// next link can be. It reports false for one that doesn't parse or is
// opaque, which has no parts to leave out.
func plainURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return "", false
	}
	u.User, u.Fragment, u.RawFragment = nil, "", ""
	var keys []string
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		switch key, _, ok := strings.Cut(pair, "="); {
		case ok && key != "":
			keys = append(keys, key+"=...")
		case pair != "":
			keys = append(keys, "...") // not key=value, so it may be a token
		}
	}
	u.RawQuery, u.ForceQuery = strings.Join(keys, "&"), false
	return u.String(), true
}

// minURLSecret is the shortest part of a URL, such as a query value, that
// urlSecrets treats as one: shorter ones, like page=2, would mangle text.
const minURLSecret = 4

// urlSecrets are the parts of the URLs in raws that errors don't show: the
// password, the fragment, and the query's values, raw and percent-decoded,
// when they are at least minURLSecret long. A server may echo them in an error
// body, or the HTTP client quote them in a message about a header.
func urlSecrets(raws ...string) []string {
	var out []string
	add := func(v string) {
		if len(v) >= minURLSecret {
			out = append(out, v)
		}
	}
	for _, raw := range raws {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if pw, ok := u.User.Password(); ok {
			add(pw)
		}
		add(u.Fragment)
		add(u.RawFragment)
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			_, v, ok := strings.Cut(pair, "=")
			if !ok {
				v = pair // not key=value, so the whole part may be a token
			}
			add(v)
			if d, err := url.QueryUnescape(v); err == nil {
				add(d)
			}
		}
	}
	return out
}

const unshownURL = "(a URL that doesn't parse, not shown)"

// shownURL is raw as an error shows it: plainURL, or a note when it can't.
func shownURL(raw string) string {
	if s, ok := plainURL(raw); ok {
		return s
	}
	return unshownURL
}

// hideURLs returns err with every URL in its message, urls and the ones in
// a *url.Error it holds, shown by shownURL, so no query value, password or
// fragment reaches an error's text, whatever its form: the HTTP client's
// *url.Error, an error that wraps one, or a custom Executor's own message.
// It still wraps err, for errors.Is and errors.As; a *url.Error err is, or
// wraps through its Err, one with the same fields and the URL shown.
func hideURLs(err error, urls ...string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	var wrapped error = err
	if errors.As(err, &ue) {
		urls = append(urls, ue.URL)
		if ue == err {
			wrapped = &url.Error{Op: ue.Op, URL: shownURL(ue.URL), Err: ue.Err}
		}
	}
	msg := err.Error()
	// Longest first, so a URL that holds another is replaced whole.
	slices.SortFunc(urls, func(a, b string) int { return len(b) - len(a) })
	for _, u := range urls {
		if u == "" {
			continue
		}
		shown := shownURL(u)
		msg = strings.ReplaceAll(msg, u, shown)
		// A *url.Error quotes its URL, which escapes some characters.
		if q := strconv.Quote(u); q != `"`+u+`"` {
			msg = strings.ReplaceAll(msg, q[1:len(q)-1], strings.Trim(strconv.Quote(shown), `"`))
		}
	}
	if msg == err.Error() && wrapped == err {
		return err
	}
	return urlHiddenError{msg, wrapped}
}

type urlHiddenError struct {
	msg string
	err error
}

func (e urlHiddenError) Error() string { return e.msg }
func (e urlHiddenError) Unwrap() error { return e.err }

func init() {
	engine.RegisterLinter(func(s engine.Step) ([]engine.Finding, bool) {
		if st, ok := s.(*Step); ok { // this exact type, not one that embeds it
			return st.lint(), true
		}
		return nil, false
	})
}

// lint says what is wrong with how the step is written: no check request,
// so apply runs every time; a check that is the apply request; or a check
// method that isn't GET or HEAD, which the run refuses. A check request with a
// Prepare is left alone: its URL and method are only known when it is sent,
// as in a step that waits on an ID an earlier step saved.
func (s *Step) lint() []engine.Finding {
	c, a := s.CheckRequest, s.ApplyRequest
	if c.Prepare != nil {
		return nil
	}
	if c.URL == "" {
		return []engine.Finding{{Rule: engine.RuleNoCheck, Message: "CheckRequest has no URL, so the apply runs on every run and a dry run can't tell whether it would change anything"}}
	}
	var found []engine.Finding
	if m := c.method(); !s.UnsafeCheck && m != http.MethodGet && m != http.MethodHead {
		found = append(found, engine.Finding{Rule: engine.RuleCheckMethod, Message: "the check uses " + m + ", but checks must not change anything: use GET or HEAD, or set UnsafeCheck for an API that only answers a read to that method"})
	}
	if a.Prepare == nil && c.method() == a.method() && c.URL == a.URL && bytes.Equal(c.Body, a.Body) && maps.Equal(c.Header, a.Header) {
		found = append(found, engine.Finding{Rule: engine.RuleCheckIsApply, Message: "CheckRequest is the same request as ApplyRequest, so the check makes the change"})
	}
	return found
}

func (s *Step) Check(ctx context.Context, env *engine.Env) (bool, error) {
	if err := s.validate(); err != nil {
		return false, engine.NoRetry(err)
	}
	req, err := s.prepared(ctx, env, s.CheckRequest, "check")
	if err != nil || req.URL == "" {
		return false, err
	}
	if m := req.method(); !s.UnsafeCheck && m != http.MethodGet && m != http.MethodHead {
		return false, fmt.Errorf("check uses %s; checks must not change anything: use GET or HEAD, or set UnsafeCheck", m)
	}
	resp, err := s.send(ctx, req, func(status int) bool { return s.Done != nil || status == http.StatusNotFound })
	if err != nil {
		return false, err
	}
	done := resp.status != http.StatusNotFound
	if s.Done != nil {
		if done, err = s.Done(resp.status, resp.body[:min(len(resp.body), maxBody)]); err != nil {
			return false, err
		}
	}
	if done && len(s.CheckOutputs) > 0 {
		if err := save(env, s.CheckOutputs, "the check response", resp.header, resp.body, resp.forms); err != nil {
			return false, err
		}
	}
	return done, nil
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	if err := s.validate(); err != nil {
		return engine.NoRetry(err)
	}
	req, err := s.prepared(ctx, env, s.ApplyRequest, "apply")
	if err != nil {
		return err
	}
	if req.URL == "" {
		return errors.New("no apply request")
	}
	resp, err := s.send(ctx, req, nil)
	if err != nil {
		return err
	}
	if env != nil && env.Out != nil && len(resp.body) > 0 {
		// The server may echo a header back, as debug endpoints do.
		out := strings.TrimRight(visible(resp.body, resp.forms, maxBody), "\n")
		if _, err := io.WriteString(env.Out, out+"\n"); err != nil {
			return err
		}
	}
	if err := save(env, s.Outputs, "the apply response", resp.header, resp.body, resp.forms); err != nil {
		// The change was made: another attempt would make it again, and
		// would get the same response.
		req.Prepare = nil
		return engine.NoRetry(fmt.Errorf("%s succeeded, so it isn't sent again, but %w", redact.Text(req.doc(), resp.forms), err))
	}
	return nil
}

// prepared returns r after its Prepare, if it has one, on a copy; which
// names the request in an error.
func (s *Step) prepared(ctx context.Context, env *engine.Env, r Request, which string) (Request, error) {
	if r.Prepare == nil {
		return r, nil
	}
	r.Header = maps.Clone(r.Header)
	r.SecretHeaders = slices.Clone(r.SecretHeaders)
	r.Body = slices.Clone(r.Body)
	r.secrets = make(map[string]string, len(r.SecretRefs))
	r.unknown = ""
	for name, ref := range r.SecretRefs {
		value, err := s.resolver().Resolve(ctx, ref)
		if err != nil {
			return Request{}, fmt.Errorf("secret %s of the %s request: %w", name, which, err)
		}
		r.secrets[name] = value
	}
	if err := r.Prepare(env, &r); err != nil {
		err = fmt.Errorf("prepare the %s request: %w", which, err)
		return Request{}, redacted(err, redact.Forms(slices.Collect(maps.Values(r.secrets))))
	}
	if r.unknown != "" {
		return Request{}, engine.NoRetry(fmt.Errorf("prepare the %s request: Secret(%q): SecretRefs has no such name", which, r.unknown))
	}
	return r, nil
}

// response is what send keeps of a response.
type response struct {
	status int
	header http.Header
	body   []byte
	// forms are the secrets the request sent, in the forms visible
	// redacts.
	forms []string
}

// send sends r and returns the response. The body is read up to maxBody
// plus the longest form of a secret the request sent, so that a secret
// starting before maxBody is read whole and can be redacted. A status
// outside 2xx is a *StatusError unless ok accepts it. Every error has the
// request's secrets redacted, in the URL too.
func (s *Step) send(ctx context.Context, r Request, ok func(status int) bool) (response, error) {
	secrets := slices.Collect(maps.Values(r.secrets))
	var bodyReader io.Reader
	if r.Body != nil {
		bodyReader = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method(), r.URL, bodyReader)
	if err != nil {
		// Its message can quote the URL; keep it short and plain.
		return response{}, fmt.Errorf("%s request: invalid URL or method", r.method())
	}
	for name, value := range r.Header {
		req.Header.Set(name, value)
	}
	for _, h := range r.SecretHeaders {
		value, err := s.resolver().Resolve(ctx, h.Ref)
		if err != nil {
			return response{}, fmt.Errorf("header %s: %w", h.Name, err)
		}
		req.Header.Set(h.Name, h.Prefix+value)
		secrets = append(secrets, value)
	}
	var token string
	if s.OAuth2 != nil {
		var credentials []string
		token, credentials, err = s.OAuth2.get(ctx, s)
		if err != nil {
			return response{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		secrets = append(append(secrets, token), credentials...)
	}
	forms := redact.Forms(secrets)
	// Errors also lose what the URL holds that they don't show, in case a
	// server echoes it, as in "Cannot GET /items?access_token=...".
	errForms := redact.Forms(append(slices.Clone(secrets), urlSecrets(r.URL, req.URL.String())...))
	// Errors show the URL as shownURL does, whatever builds their text.
	shown := redact.Text(shownURL(req.URL.String()), forms)
	urls := []string{r.URL, req.URL.String(), req.URL.Redacted()}

	exec := s.Exec
	if exec == nil {
		exec = defaultClient()
	}
	resp, err := exec.Do(req)
	if err != nil {
		// A *url.Error quotes the URL, with only a password removed.
		return response{}, redacted(hideURLs(err, urls...), errForms)
	}
	defer resp.Body.Close()
	if token != "" && resp.StatusCode == http.StatusUnauthorized {
		// The API refused the token, revoked or expired early: the next
		// attempt, or the next step sharing it, gets a new one.
		s.OAuth2.drop(token)
	}
	longest := 0
	if len(forms) > 0 {
		longest = len(forms[0])
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBody+longest)))
	if err != nil {
		return response{}, redacted(fmt.Errorf("%s %s: read response: %w", req.Method, shown, err), errForms)
	}
	// A server that is busy says so whatever Done would make of it.
	busy := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != ""
	if busy || resp.StatusCode/100 != 2 && (ok == nil || !ok(resp.StatusCode)) {
		err := &StatusError{
			Method: req.Method, URL: shown,
			StatusCode: resp.StatusCode, Status: resp.Status,
			Body: visible(body, errForms, 512),
		}
		if d, ok := retryAfter(resp.Header.Get("Retry-After"), time.Now()); busy && ok {
			return response{}, engine.RetryAfter(err, d)
		}
		return response{}, err
	}
	return response{status: resp.StatusCode, header: resp.Header, body: body, forms: forms}, nil
}

// retryAfter parses a Retry-After header: a number of seconds, or an HTTP
// date, which is how long from now.
func retryAfter(header string, now time.Time) (time.Duration, bool) {
	if header == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(header, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange), err == nil && n > uint64(math.MaxInt64/time.Second):
		return math.MaxInt64, true // longer than any cap
	case err == nil:
		return time.Duration(n) * time.Second, true
	}
	t, err := http.ParseTime(header)
	if err != nil {
		return 0, false
	}
	return max(t.Sub(now), 0), true
}

// redacted returns err with every secret form in its message replaced by
// [redacted], still wrapping err for errors.Is and errors.As.
func redacted(err error, forms []string) error {
	msg := redact.Text(err.Error(), forms)
	if msg == err.Error() {
		return err
	}
	return redactedError{msg, err}
}

type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

func (s *Step) resolver() secret.Resolver {
	if s.Secrets == nil {
		return &secret.Local{}
	}
	return s.Secrets
}

// visible makes response text safe to show. It removes terminal control
// characters other than newline and tab first, so that removing them can't
// put a secret back together; then it replaces every secret form by
// [redacted], and also a secret form cut off at the end when the read
// stopped at its limit; then it keeps at most max bytes.
func visible(body []byte, forms []string, max int) string {
	// The read stops at maxBody plus the longest form, so a secret inside
	// the first maxBody bytes is whole; past that, it may be cut.
	s := redact.TextCut(string(body), forms, len(forms) > 0 && len(body) >= maxBody+len(forms[0]))
	s = strings.TrimSpace(s)
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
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
