package httpexec

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
	"github.com/TheLoomLabs/zoidberg/secret"
)

const token = "t0ken-s3cret"

// api is a test server for one resource. GET /items/x is 200 once x exists
// and 404 before; PUT /items/x creates it if the request has the token.
func api(t *testing.T) (*httptest.Server, map[string]bool) {
	t.Helper()
	items := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/items/")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+token:
			http.Error(w, "bad token "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		case r.Method == http.MethodGet && items[name]:
			w.Write([]byte(`{"name":"` + name + `","state":"ready"}`))
		case r.Method == http.MethodGet:
			http.NotFound(w, r)
		case r.Method == http.MethodPut:
			items[name] = true
			w.Write([]byte("created " + name + "\n"))
		default:
			http.Error(w, "no", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, items
}

func step(srv *httptest.Server, name string) *Step {
	auth := []SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:API_TOKEN"}}
	return &Step{
		StepName:     "create-" + name,
		CheckRequest: Request{URL: srv.URL + "/items/" + name, SecretHeaders: auth},
		ApplyRequest: Request{Method: http.MethodPut, URL: srv.URL + "/items/" + name, SecretHeaders: auth},
		Secrets:      secret.Fake{"env:API_TOKEN": token},
	}
}

func TestCheckAndApply(t *testing.T) {
	srv, items := api(t)
	s := step(srv, "a")
	ctx := t.Context()

	if done, err := s.Check(ctx, nil); done || err != nil {
		t.Fatalf("before: Check = %v, %v; want not done", done, err)
	}
	var out bytes.Buffer
	if err := s.Apply(ctx, &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if !items["a"] || out.String() != "created a\n" {
		t.Errorf("items = %v, output = %q", items, out.String())
	}
	if done, err := s.Check(ctx, nil); !done || err != nil {
		t.Errorf("after: Check = %v, %v; want done", done, err)
	}
}

func TestDone(t *testing.T) {
	srv, items := api(t)
	items["a"] = true
	s := step(srv, "a")
	s.Done = func(status int, body []byte) (bool, error) {
		var v struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return false, err
		}
		return status == http.StatusOK && v.State == "ready", nil
	}
	if done, err := s.Check(t.Context(), nil); !done || err != nil {
		t.Errorf("Check = %v, %v", done, err)
	}
	// Done sees every status, 404 included.
	if done, err := step(srv, "b").Check(t.Context(), nil); done || err != nil {
		t.Errorf("missing item: Check = %v, %v", done, err)
	}
}

func TestCheckFailures(t *testing.T) {
	srv, _ := api(t)
	s := step(srv, "a")
	s.Secrets = secret.Fake{"env:API_TOKEN": "wrong"}
	_, err := s.Check(t.Context(), nil)
	if se, ok := errors.AsType[*StatusError](err); !ok || se.StatusCode != http.StatusUnauthorized {
		t.Errorf("bad token: err = %v, want a 401 StatusError", err)
	}
	// The server echoed the header back: the error must not show it.
	if strings.Contains(err.Error(), "wrong") || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("err = %v", err)
	}

	if done, err := (&Step{}).Check(t.Context(), nil); done || err != nil {
		t.Errorf("no check request: %v, %v; want never done", done, err)
	}
}

func TestCheckMethods(t *testing.T) {
	fake := &Fake{}
	s := &Step{CheckRequest: Request{Method: http.MethodPost, URL: "http://api.example/search"}, Exec: fake}
	if _, err := s.Check(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "check uses POST; checks must not change anything") {
		t.Errorf("err = %v", err)
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("sent %d requests", n)
	}
	s.UnsafeCheck = true
	if done, err := s.Check(t.Context(), nil); !done || err != nil {
		t.Errorf("UnsafeCheck: Check = %v, %v", done, err)
	}
	for _, m := range []string{http.MethodGet, http.MethodHead, ""} {
		s := &Step{CheckRequest: Request{Method: m, URL: "http://api.example/x"}, Exec: &Fake{}}
		if _, err := s.Check(t.Context(), nil); err != nil {
			t.Errorf("%q: %v", m, err)
		}
	}
}

func TestApplyFailure(t *testing.T) {
	long := strings.Repeat("x", 2000)
	fake := &Fake{Func: func(*http.Request) (*http.Response, error) {
		return Response(http.StatusInternalServerError, "token "+token+" rejected "+long), nil
	}}
	s := &Step{
		ApplyRequest: Request{Method: http.MethodPost, URL: "https://admin:pw123@api.example/items",
			SecretHeaders: []SecretHeader{{Name: "X-Api-Key", Ref: "env:K"}}},
		Exec: fake, Secrets: secret.Fake{"env:K": token},
	}
	err := s.Apply(t.Context(), nil)
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se.StatusCode != 500 || se.Method != "POST" {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	for _, leak := range []string{token, "pw123", "admin", "xxxxx@"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error shows %q: %s", leak, msg)
		}
	}
	if !strings.HasPrefix(msg, "POST https://api.example/items: 500 Internal Server Error: token [redacted] rejected x") ||
		!strings.HasSuffix(msg, "...") || len(msg) > 700 {
		t.Errorf("err = %s", msg)
	}
	if got := fake.Requests()[0].Header.Get("X-Api-Key"); got != token {
		t.Errorf("X-Api-Key = %q", got)
	}
}

// TestEchoedSecrets: a server that echoes a header back must not get the
// secret into the error (also across the 512-byte cut) or the output.
func TestEchoedSecrets(t *testing.T) {
	const key = "TOPSECRET-0123456789abcdef"
	// "Bearer " plus the key starts at pad; the error keeps 512 bytes, so
	// pads 480 to 497 cut it after 8 to 25 of the key's 26 characters.
	for _, pad := range []int{0, 480, 490, 497, 505, 600} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			status := http.StatusOK
			if r.Method == http.MethodPost {
				status = http.StatusInternalServerError
			}
			w.WriteHeader(status)
			w.Write([]byte(strings.Repeat("x", pad) + r.Header.Get("Authorization") + "\n"))
		}))
		auth := []SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:K"}}
		var out bytes.Buffer
		s := &Step{ApplyRequest: Request{Method: http.MethodPut, URL: srv.URL, SecretHeaders: auth}, Secrets: secret.Fake{"env:K": key}}
		if err := s.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), key[:6]) || !strings.Contains(out.String(), "Bearer [redacted]") {
			t.Errorf("pad %d: output %q", pad, out.String()[max(0, out.Len()-60):])
		}
		s.ApplyRequest.Method = http.MethodPost
		err := s.Apply(t.Context(), nil)
		if err == nil || strings.Contains(err.Error(), key[:6]) {
			t.Errorf("pad %d: err ends %q", pad, err.Error()[max(0, len(err.Error())-60):])
		}
		srv.Close()
	}
}

// TestRedaction covers echoes that the plain replacement misses.
func TestRedaction(t *testing.T) {
	const tricky = `p"ass\word/with+chars é`
	jsonForm := `p\"ass\\word/with+chars é`
	tests := []struct {
		name    string
		secrets []string // resolved values of headers A, B, ...
		body    string   // the server's response
		leaks   []string // must not appear
		want    string   // must appear
	}{
		{"go quoted", []string{tricky}, "got " + strconv.Quote(tricky), []string{`ass\\word`, "word/with"}, "got \"[redacted]\""},
		{"json", []string{tricky}, `{"got":"` + jsonForm + `"}`, []string{`ass\\word`, "word/with"}, `{"got":"[redacted]"}`},
		{"json with \\/", []string{tricky}, `{"got":"` + strings.ReplaceAll(jsonForm, "/", `\/`) + `"}`, []string{"with+chars"}, `{"got":"[redacted]"}`},
		{"query escaped", []string{tricky}, "token=" + url.QueryEscape(tricky), []string{"with%2Bchars"}, "token=[redacted]"},
		{"path escaped", []string{tricky}, "/x/" + url.PathEscape(tricky), []string{"with+chars"}, "/x/[redacted]"},
		{"overlapping", []string{"abc123", "abc123-LONGER-PART-9x"}, "token=abc123-LONGER-PART-9x and abc123", []string{"LONGER", "abc1"}, "token=[redacted] and [redacted]"},
		{"control characters", []string{"k"}, "red \x1b[31mtext\x00 bell\a tab\tnew\nline \u0085x", []string{"\x1b", "\x00", "\a", "\u0085"}, "red [31mtext bell tab\tnew\nline x"},
		{"no false end", []string{"t0ken"}, "created item t", nil, "created item t"},
		{"control characters inside a secret", []string{"TOPSECRET-0123456789abcdef"}, "a TOP\x01SECRET-0123\x1b456789abcdef b", []string{"TOPSECRET", "0123456789"}, "a [redacted] b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolved := secret.Fake{}
			var headers []SecretHeader
			for i, v := range tt.secrets {
				ref := fmt.Sprint("env:S", i)
				resolved[ref] = v
				headers = append(headers, SecretHeader{Name: fmt.Sprint("X-S", i), Ref: ref})
			}
			for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
				fake := &Fake{Func: func(*http.Request) (*http.Response, error) { return Response(status, tt.body), nil }}
				var out bytes.Buffer
				err := (&Step{ApplyRequest: Request{URL: "http://api.example/x", SecretHeaders: headers}, Exec: fake, Secrets: resolved}).
					Apply(t.Context(), &engine.Env{Out: &out})
				shown := out.String()
				if status != http.StatusOK {
					shown = fmt.Sprint(err)
				}
				for _, leak := range tt.leaks {
					if strings.Contains(shown, leak) {
						t.Errorf("%d: shows %q: %q", status, leak, shown)
					}
				}
				if !strings.Contains(shown, tt.want) {
					t.Errorf("%d: got %q, want it to contain %q", status, shown, tt.want)
				}
			}
		})
	}
}

// TestRedactionWithControlCharacters covers both orders: control characters
// a server puts inside an echoed secret, and a secret that contains one.
// Header values can't carry control characters, but a secret can reach a
// body some other way, so visible is tested directly.
func TestRedactionWithControlCharacters(t *testing.T) {
	const key = "TOPSECRET-0123456789abcdef"
	if got := visible([]byte("a TOP\x01SECRET-0123\x1b456789abcdef b"), redact.Forms([]string{key}), 512); got != "a [redacted] b" {
		t.Errorf("control characters in the echo: %q", got)
	}
	withControl := "TOP\x07SECRET-0123456789"
	for _, body := range []string{"a " + withControl + " b", "a TOPSECRET-0123456789 b", `a "TOP\aSECRET-0123456789" b`} {
		got := visible([]byte(body), redact.Forms([]string{withControl}), 512)
		if strings.Contains(got, "SECRET-01") {
			t.Errorf("secret with a control character, body %q: %q", body, got)
		}
	}
}

// TestRedactionAtReadLimit: a secret that starts just before the 1 MiB read
// limit of an apply body is read whole and redacted, or redacted where the
// read stopped inside it.
func TestRedactionAtReadLimit(t *testing.T) {
	const key = "Zq9#Kw-0123456789-abcdefghij"
	for _, before := range []int{3, 6, 13, 27, 40} {
		body := strings.Repeat("p", maxBody-before) + key + strings.Repeat("q", 100)
		fake := &Fake{Func: func(*http.Request) (*http.Response, error) { return Response(http.StatusOK, body), nil }}
		var out bytes.Buffer
		s := &Step{ApplyRequest: Request{URL: "http://api.example/x", SecretHeaders: []SecretHeader{{Name: "X-K", Ref: "env:K"}}},
			Exec: fake, Secrets: secret.Fake{"env:K": key}}
		if err := s.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		// The cut at maxBody may also split the [redacted] marker.
		if strings.Contains(out.String(), key[:3]) || !strings.Contains(out.String(), "[re") {
			t.Errorf("%d bytes before the limit: output ends %q", before, out.String()[max(0, out.Len()-60):])
		}
	}
	// A body cut by the limit, with a secret elsewhere, ends where it was
	// cut, without a false [redacted].
	body := strings.Repeat("p", 2*maxBody)
	fake := &Fake{Func: func(*http.Request) (*http.Response, error) { return Response(http.StatusOK, body), nil }}
	var out bytes.Buffer
	s := &Step{ApplyRequest: Request{URL: "http://api.example/x", SecretHeaders: []SecretHeader{{Name: "X-K", Ref: "env:K"}}},
		Exec: fake, Secrets: secret.Fake{"env:K": key}}
	if err := s.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "[redacted]") {
		t.Errorf("false redaction at the cut: ends %q", out.String()[out.Len()-30:])
	}
}

func TestSecretResolvedWhenSent(t *testing.T) {
	calls := 0
	resolver := resolverFunc(func(_ context.Context, ref string) (string, error) {
		calls++
		return "", errors.New(ref + ": the variable is not set")
	})
	s := &Step{
		CheckRequest: Request{URL: "http://api.example/x", SecretHeaders: []SecretHeader{{Name: "Authorization", Ref: "env:T"}}},
		Exec:         &Fake{}, Secrets: resolver,
	}
	if calls != 0 {
		t.Fatal("resolved before sending")
	}
	_, err := s.Check(t.Context(), nil)
	if err == nil || err.Error() != "header Authorization: env:T: the variable is not set" || calls != 1 {
		t.Errorf("err = %v, calls = %d", err, calls)
	}
}

func TestRedirects(t *testing.T) {
	var elsewhereGot []string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhereGot = append(elsewhereGot, r.Header.Get("X-Api-Key"))
	}))
	t.Cleanup(elsewhere.Close)

	var sameGot []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
		case "/new":
			sameGot = append(sameGot, r.Header.Get("X-Api-Key"))
		case "/away":
			http.Redirect(w, r, elsewhere.URL+"/x", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)

	get := func(path string) error {
		s := &Step{
			CheckRequest: Request{URL: srv.URL + path, SecretHeaders: []SecretHeader{{Name: "X-Api-Key", Ref: "env:K"}}},
			Secrets:      secret.Fake{"env:K": token},
		}
		_, err := s.Check(t.Context(), nil)
		return err
	}
	if err := get("/old"); err != nil || len(sameGot) != 1 || sameGot[0] != token {
		t.Errorf("same host: err = %v, header seen = %q", err, sameGot)
	}
	err := get("/away")
	if err == nil || !strings.Contains(err.Error(), "not following a redirect from http://127.0.0.1") {
		t.Errorf("other host: err = %v", err)
	}
	if len(elsewhereGot) != 0 {
		t.Errorf("the other host got %d requests (key %q)", len(elsewhereGot), elsewhereGot)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error shows the key: %v", err)
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	aborted := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			aborted <- struct{}{}
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	s := &Step{CheckRequest: Request{URL: srv.URL}}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.Check(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: err = %v", err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := (&Step{ApplyRequest: Request{URL: srv.URL}}).Apply(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	for range 2 {
		select {
		case <-aborted:
		case <-time.After(5 * time.Second):
			t.Fatal("the server never saw the request aborted")
		}
	}
}

func TestDefaults(t *testing.T) {
	if c := NewClient(); c.Timeout != DefaultTimeout || c.CheckRedirect == nil {
		t.Errorf("NewClient = %+v", c)
	}
	if err := (&Step{}).Apply(t.Context(), nil); err == nil {
		t.Error("Apply without a request succeeded")
	}
	_, err := (&Step{CheckRequest: Request{URL: "http://a b/\x7f"}, Exec: &Fake{}}).Check(t.Context(), nil)
	if err == nil || strings.Contains(err.Error(), "a b") {
		t.Errorf("bad URL: err = %v", err)
	}
}

func TestFake(t *testing.T) {
	f := &Fake{}
	s := &Step{ApplyRequest: Request{Method: http.MethodPost, URL: "http://api.example/x", Header: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"a":1}`)}, Exec: f}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].Header.Get("Content-Type") != "application/json" {
		t.Fatalf("requests = %v", reqs)
	}
	if body, _ := io.ReadAll(reqs[0].Body); string(body) != `{"a":1}` {
		t.Errorf("body = %q", body)
	}
}

type resolverFunc func(context.Context, string) (string, error)

func (f resolverFunc) Resolve(ctx context.Context, ref string) (string, error) { return f(ctx, ref) }
