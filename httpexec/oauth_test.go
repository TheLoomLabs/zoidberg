package httpexec

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
)

const (
	tokenURL     = "https://auth.example.com/oauth/token"
	clientID     = "deploy-bot:1"
	clientSecret = "cs-Zx9+/q=w&e"
)

// tokenServer is a fake authorization server at tokenURL, in front of an
// API that wants its latest token: each token request gets tok-1, tok-2,
// and so on, answered with answer if set.
type tokenServer struct {
	issued int
	answer func(n int) (int, string)
	forms  []url.Values
	api    []*http.Request
}

func (ts *tokenServer) fake() *Fake {
	return &Fake{Func: func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == tokenURL {
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			ts.forms = append(ts.forms, form)
			ts.issued++
			status, answer := http.StatusOK, `{"access_token":"tok-`+itoa(ts.issued)+`","token_type":"Bearer","expires_in":60}`
			if ts.answer != nil {
				status, answer = ts.answer(ts.issued)
			}
			return Response(status, answer), nil
		}
		ts.api = append(ts.api, r)
		if r.Header.Get("Authorization") != "Bearer tok-"+itoa(ts.issued) {
			return Response(http.StatusUnauthorized, "token expired"), nil
		}
		return Response(http.StatusOK, `{"ok":true}`), nil
	}}
}

func itoa(n int) string { return string(rune('0' + n)) }

func creds() secret.Fake {
	return secret.Fake{"env:CLIENT_ID": clientID, "env:CLIENT_SECRET": clientSecret}
}

func oauthStep(name string, c *ClientCredentials, exec Executor) *Step {
	return &Step{
		StepName:     name,
		ApplyRequest: Request{Method: "POST", URL: "https://api.example.com/" + name},
		OAuth2:       c,
		Exec:         exec,
		Secrets:      creds(),
	}
}

// clock is a time a test moves on.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// The steps of a run share one token, and get a new one once it is within
// 10 seconds of expiring.
func TestOAuth2TokenSharedAndRefreshed(t *testing.T) {
	ts := &tokenServer{}
	clk := &clock{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET", Scopes: []string{"deploy", "read"}, now: clk.now}
	fake := ts.fake()
	steps := []engine.Step{oauthStep("a", c, fake), oauthStep("b", c, fake)}
	if err := (&engine.Runner{Steps: steps}).Run(t.Context(), &engine.Env{Out: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if ts.issued != 1 || len(ts.api) != 2 {
		t.Fatalf("%d tokens issued for %d API requests, want 1 for 2", ts.issued, len(ts.api))
	}
	f := ts.forms[0]
	if f.Get("grant_type") != "client_credentials" || f.Get("scope") != "deploy read" || f.Has("client_secret") {
		t.Errorf("token request form: %v", f)
	}

	// expires_in 60: still used at 49s, not at 50s.
	clk.t = clk.t.Add(49 * time.Second)
	if err := steps[0].Apply(t.Context(), &engine.Env{Out: io.Discard}); err != nil || ts.issued != 1 {
		t.Fatalf("at 49s: err %v, %d tokens issued", err, ts.issued)
	}
	clk.t = clk.t.Add(time.Second)
	if err := steps[1].Apply(t.Context(), &engine.Env{Out: io.Discard}); err != nil || ts.issued != 2 {
		t.Fatalf("at 50s: err %v, %d tokens issued", err, ts.issued)
	}
	if got := ts.api[len(ts.api)-1].Header.Get("Authorization"); got != "Bearer tok-2" {
		t.Errorf("after refresh, sent %q", got)
	}
}

// The client ID and secret go as HTTP Basic authentication, each
// form-encoded first (RFC 6749, section 2.3.1), or in the form body.
func TestOAuth2Credentials(t *testing.T) {
	for _, inBody := range []bool{false, true} {
		var tokenReq *http.Request
		var form url.Values
		fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == tokenURL {
				tokenReq = r
				body, _ := io.ReadAll(r.Body)
				form, _ = url.ParseQuery(string(body))
				return Response(200, `{"access_token":"t","token_type":"bearer"}`), nil
			}
			return Response(200, ""), nil
		}}
		c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET", CredentialsInBody: inBody}
		if err := oauthStep("a", c, fake).Apply(t.Context(), &engine.Env{}); err != nil {
			t.Fatal(err)
		}
		if tokenReq.Method != "POST" || tokenReq.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("token request: %s, Content-Type %q", tokenReq.Method, tokenReq.Header.Get("Content-Type"))
		}
		id, pw, basic := tokenReq.BasicAuth()
		switch {
		case !inBody && (!basic || id != url.QueryEscape(clientID) || pw != url.QueryEscape(clientSecret) || form.Has("client_id")):
			t.Errorf("Basic: %v %q %q, form %v", basic, id, pw, form)
		case inBody && (basic || form.Get("client_id") != clientID || form.Get("client_secret") != clientSecret):
			t.Errorf("in body: Basic %v, form %v", basic, form)
		}
	}
}

// Every answer from the token endpoint that isn't a bearer token fails the
// step with a message saying what was wrong, without sending the API
// request and without the credentials.
func TestOAuth2Failures(t *testing.T) {
	where := "get an OAuth2 token from " + tokenURL + ": "
	for _, c := range []struct {
		status int
		answer string
		want   string
	}{
		{401, `{"error":"invalid_client","error_description":"client deploy-bot:1 has no secret cs-Zx9+/q=w&e"}`,
			where + "401 Unauthorized: invalid_client: client [redacted] has no secret [redacted]"},
		{401, `{"error":"invalid_client","error_description":"got Basic ZGVwbG95LWJvdCUzQTE6Y3MtWng5JTJCJTJGcSUzRHclMjZl"}`,
			where + "401 Unauthorized: invalid_client: got Basic [redacted]"},
		{400, `{"error":"invalid_scope","error_description":"bad\u001b[31m scope"}`, where + "400 Bad Request: invalid_scope: bad[31m scope"},
		{500, `<html>down</html>`, where + "500 Internal Server Error"},
		{200, `<html>login</html>`, where + "the answer is not a JSON token response"},
		{200, `{"token_type":"bearer"}`, where + "the answer has no access_token"},
		{200, `{"access_token":"t","token_type":"mac"}`, where + `the token type is "mac", not bearer`},
		{200, `{"access_token":"t","expires_in":"soon"}`, where + "expires_in is not a number of seconds"},
		{200, `{"access_token":"t","expires_in":-5}`, where + "expires_in is not a number of seconds"},
	} {
		ts := &tokenServer{answer: func(int) (int, string) { return c.status, c.answer }}
		cc := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
		err := oauthStep("a", cc, ts.fake()).Apply(t.Context(), &engine.Env{})
		if err == nil || err.Error() != c.want {
			t.Errorf("%d %s: err = %v\nwant %s", c.status, c.answer, err, c.want)
		}
		if len(ts.api) != 0 {
			t.Errorf("%d %s: the API request was sent", c.status, c.answer)
		}
	}
}

// A token with no expires_in, or one given as a string, is kept as long as
// it says; a failed request for one leaves none kept.
func TestOAuth2Expiry(t *testing.T) {
	for answer, keptFor := range map[string]time.Duration{
		`{"access_token":"tok-1"}`:                         100 * 365 * 24 * time.Hour,
		`{"access_token":"tok-1","expires_in":"3600"}`:     3590*time.Second - 1,
		`{"access_token":"tok-1","expires_in":null}`:       100 * 365 * 24 * time.Hour,
		`{"access_token":"tok-1","expires_in":1e400}`:      0, // not an integer
		`{"access_token":"tok-1","expires_in":9999999999}`: 100 * 365 * 24 * time.Hour,
	} {
		ts := &tokenServer{answer: func(int) (int, string) { return 200, answer }}
		clk := &clock{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET", now: clk.now}
		s := oauthStep("a", c, ts.fake())
		err := s.Apply(t.Context(), &engine.Env{})
		if keptFor == 0 {
			if err == nil {
				t.Errorf("%s: no error", answer)
			}
			continue
		}
		clk.t = clk.t.Add(keptFor)
		if err2 := s.Apply(t.Context(), &engine.Env{}); err != nil || err2 != nil || ts.issued != 1 {
			t.Errorf("%s: errors %v, %v; %d tokens issued", answer, err, err2, ts.issued)
		}
	}

	bad := true
	ts := &tokenServer{}
	ts.answer = func(n int) (int, string) {
		if bad {
			return 503, ""
		}
		return 200, `{"access_token":"tok-` + itoa(n) + `"}`
	}
	c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
	s := oauthStep("a", c, ts.fake())
	if err := s.Apply(t.Context(), &engine.Env{}); err == nil {
		t.Fatal("503: no error")
	}
	bad = false
	if err := s.Apply(t.Context(), &engine.Env{}); err != nil || ts.issued != 2 || len(ts.api) != 1 {
		t.Errorf("after the 503: err %v, %d tokens issued, %d API requests", err, ts.issued, len(ts.api))
	}
}

// The token replaces an Authorization header the request sets, and an API
// that echoes it or the credentials back has them redacted.
func TestOAuth2TokenRedacted(t *testing.T) {
	const token = "eyJ-secret-token-0042"
	for _, status := range []int{200, 400} {
		fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == tokenURL {
				return Response(200, `{"access_token":"`+token+`"}`), nil
			}
			return Response(status, "you sent "+r.Header.Get("Authorization")+" for "+clientID), nil
		}}
		s := oauthStep("a", &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}, fake)
		s.ApplyRequest.Header = map[string]string{"Authorization": "Basic old"}
		var out strings.Builder
		err := s.Apply(t.Context(), &engine.Env{Out: &out})
		shown := out.String() + fmt.Sprint(err)
		if strings.Contains(shown, token) || strings.Contains(shown, clientID) || !strings.Contains(shown, "you sent Bearer [redacted] for [redacted]") {
			t.Errorf("%d: shown %q", status, shown)
		}
		if got := fake.Requests()[1].Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("sent Authorization %q", got)
		}
	}
}

// A credential that can't be resolved fails the step, naming which.
func TestOAuth2Unresolved(t *testing.T) {
	c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:NOPE"}
	fake := &Fake{}
	err := oauthStep("a", c, fake).Apply(t.Context(), &engine.Env{})
	if err == nil || !strings.HasPrefix(err.Error(), "OAuth2 client secret: ") || len(fake.Requests()) != 0 {
		t.Errorf("err = %v, %d requests", err, len(fake.Requests()))
	}
}

const (
	hookURL  = "https://hooks.example.com/services/T0001/B0002/xYz-SeCrEt-0123"
	apiToken = `tk+/"9 é`
)

// webhookStep posts to a URL that is a secret, with another secret in the
// query and in the body.
func webhookStep(exec Executor) *Step {
	return &Step{
		StepName: "notify",
		ApplyRequest: Request{
			Method:     "POST",
			SecretRefs: map[string]string{"hook": "env:HOOK", "token": "env:API_TOKEN"},
			Prepare: func(_ *engine.Env, r *Request) error {
				r.URL = r.Secret("hook") + "?" + url.Values{"token": {r.Secret("token")}}.Encode()
				body, err := json.Marshal(map[string]string{"text": "deployed", "auth": r.Secret("token")})
				r.Body = body
				return err
			},
		},
		Outputs: []Output{{Key: "ts", JSON: "/ts"}},
		Exec:    exec,
		Secrets: secret.Fake{"env:HOOK": hookURL, "env:API_TOKEN": apiToken},
	}
}

// SecretRefs put secrets in the URL, the query and the body.
func TestSecretRefsSent(t *testing.T) {
	fake := &Fake{Func: func(*http.Request) (*http.Response, error) { return Response(200, `{"ts":"1.2"}`), nil }}
	s := webhookStep(fake)
	if err := s.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	r := fake.Requests()[0]
	body, _ := io.ReadAll(r.Body)
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil || got["auth"] != apiToken {
		t.Errorf("body %s: %v", body, err)
	}
	if r.URL.Query().Get("token") != apiToken || r.URL.Scheme+"://"+r.URL.Host+r.URL.Path != hookURL {
		t.Errorf("sent %s", r.URL)
	}
	if s.ApplyRequest.secrets != nil || s.ApplyRequest.URL != "" {
		t.Errorf("the step's request was changed: %+v", s.ApplyRequest)
	}
}

// Secrets from SecretRefs, in the URL, the query and the body, are
// redacted in every error: a status error with the server echoing them, a
// network error quoting the URL, a failed output after the request
// succeeded, and one from Prepare.
func TestSecretRefsRedacted(t *testing.T) {
	echo := func(r *http.Request) string {
		body, _ := io.ReadAll(r.Body)
		return r.URL.String() + " " + string(body)
	}
	for name, c := range map[string]struct {
		answer  func(*http.Request) (*http.Response, error)
		prepare func(*engine.Env, *Request) error
		want    string
	}{
		"status": {
			answer: func(r *http.Request) (*http.Response, error) { return Response(500, echo(r)), nil },
			want:   "POST [redacted]?token=[redacted]: 500 Internal Server Error: [redacted]?token=[redacted] {",
		},
		"network": {
			answer: func(r *http.Request) (*http.Response, error) {
				return nil, &url.Error{Op: "Post", URL: r.URL.String(), Err: errors.New("connection refused")}
			},
			want: `Post "[redacted]?token=[redacted]": connection refused`,
		},
		"output": {
			answer: func(r *http.Request) (*http.Response, error) { return Response(200, `{}`), nil },
			want:   `POST [redacted]?token=... succeeded, so it isn't sent again, but output "ts"`,
		},
		"prepare": {
			prepare: func(_ *engine.Env, r *Request) error { return errors.New("no channel for " + r.Secret("hook")) },
			want:    "prepare the apply request: no channel for [redacted]",
		},
	} {
		s := webhookStep(&Fake{Func: c.answer})
		if c.prepare != nil {
			s.ApplyRequest.Prepare = c.prepare
		}
		err := s.Apply(t.Context(), &engine.Env{})
		msg := fmt.Sprint(err)
		if !strings.Contains(msg, c.want) {
			t.Errorf("%s: err = %s\nwant it to contain %s", name, msg, c.want)
		}
		for _, leak := range []string{"xYz-SeCrEt", "tk+", url.QueryEscape(apiToken), `tk+/\"9`} {
			if strings.Contains(msg, leak) {
				t.Errorf("%s: err shows %q: %s", name, leak, msg)
			}
		}
		if name == "network" {
			if _, ok := errors.AsType[*url.Error](err); !ok {
				t.Errorf("network: %T doesn't wrap the *url.Error", err)
			}
		}
	}
}

// The audit log and JSON events of a failed run show the secrets as
// [redacted].
func TestSecretRefsAuditAndEvents(t *testing.T) {
	fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		return Response(502, "bad gateway for "+r.URL.String()+" "+string(body)), nil
	}}
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	var events []byte
	env := &engine.Env{Events: func(e engine.Event) {
		line, _ := json.Marshal(e)
		events = append(append(events, line...), '\n')
	}}
	err := (&engine.Runner{Steps: []engine.Step{webhookStep(fake)}, Options: engine.Options{AuditPath: audit}}).Run(t.Context(), env)
	if err == nil {
		t.Fatal("no error")
	}
	logged, rerr := os.ReadFile(audit)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for what, text := range map[string]string{"error": err.Error(), "audit": string(logged), "events": string(events)} {
		if !strings.Contains(text, "[redacted]") {
			t.Errorf("%s has no [redacted]: %s", what, text)
		}
		for _, leak := range []string{"xYz-SeCrEt", "tk+", url.QueryEscape(apiToken)} {
			if strings.Contains(text, leak) {
				t.Errorf("%s shows %q: %s", what, leak, text)
			}
		}
	}
}

// SecretRefs need a Prepare to use them: without one the step fails at its
// check, before sending anything; and a reference that can't be resolved
// fails naming it.
func TestSecretRefsChecked(t *testing.T) {
	fake := &Fake{}
	s := &Step{
		StepName:     "x",
		CheckRequest: Request{URL: ticketsAPI + "/x", SecretRefs: map[string]string{"t": "env:T"}},
		ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/x"},
		Exec:         fake,
	}
	err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{DryRun: true, Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "the check request has SecretRefs but no Prepare to put them in it") {
		t.Errorf("err = %v", err)
	}
	s.CheckRequest.SecretRefs = nil
	s.ApplyRequest.SecretRefs = map[string]string{"t": "env:T"}
	if err := s.Apply(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "the apply request has SecretRefs but no Prepare") {
		t.Errorf("err = %v", err)
	}
	s.ApplyRequest.Prepare = func(*engine.Env, *Request) error { return nil }
	s.Secrets = secret.Fake{}
	if err := s.Apply(t.Context(), &engine.Env{}); err == nil || !strings.HasPrefix(err.Error(), "secret t of the apply request: ") {
		t.Errorf("err = %v", err)
	}
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func TestDocSecrets(t *testing.T) {
	s := webhookStep(nil)
	s.OAuth2 = &ClientCredentials{TokenURL: tokenURL + "?tenant=x", ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "keychain:api/client"}
	s.Outputs = nil
	want := "check: none, so apply always runs\n" +
		"apply: POST, its URL filled in when the step runs\n" +
		"secret: an OAuth2 token from POST " + tokenURL + "?tenant=..., with the client ID from env:CLIENT_ID and the secret from keychain:api/client\n" +
		"secret: hook from env:HOOK\n" +
		"secret: token from env:API_TOKEN"
	if got := s.Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
}

// A token the API refuses with 401 is dropped: the step fails, and its
// next attempt gets a new token.
func TestOAuth2TokenRefused(t *testing.T) {
	ts := &tokenServer{answer: func(n int) (int, string) { return 200, `{"access_token":"tok-` + itoa(n) + `"}` }}
	fake := ts.fake()
	inner := fake.Func
	fake.Func = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != tokenURL && r.Header.Get("Authorization") == "Bearer tok-1" {
			ts.api = append(ts.api, r)
			return Response(http.StatusUnauthorized, `{"error":"invalid_token"}`), nil
		}
		return inner(r)
	}
	c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
	s := engine.Limit(oauthStep("a", c, fake), engine.Limits{Attempts: 2, Wait: time.Millisecond})
	if err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if ts.issued != 2 || len(ts.api) != 2 {
		t.Errorf("%d tokens issued, %d API requests; want 2 and 2", ts.issued, len(ts.api))
	}

	// Another refusal, such as 403 for a missing scope, keeps the token.
	forbidden := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == tokenURL {
			return Response(200, `{"access_token":"tok-9"}`), nil
		}
		return Response(http.StatusForbidden, `{"error":"insufficient_scope"}`), nil
	}}
	c2 := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
	for range 2 {
		if err := oauthStep("b", c2, forbidden).Apply(t.Context(), &engine.Env{}); err == nil {
			t.Error("403: no error")
		}
	}
	if n := len(forbidden.Requests()); n != 3 {
		t.Errorf("403: %d requests, want 1 token request and 2 API requests", n)
	}

	// A refresh by another step isn't undone by a late 401 for the old
	// token.
	c.token = "tok-new"
	c.drop("tok-old")
	if c.token != "tok-new" {
		t.Errorf("token = %q", c.token)
	}
}

// Prepare asking for a secret SecretRefs doesn't name fails the step before
// it sends anything, in a dry run too, and isn't retried.
func TestSecretUnknownName(t *testing.T) {
	fake := &Fake{}
	s := webhookStep(fake)
	var prepared int
	s.CheckRequest = Request{SecretRefs: s.ApplyRequest.SecretRefs, Prepare: func(_ *engine.Env, r *Request) error {
		prepared++
		r.URL = r.Secret("hook") + "/status?token=" + url.QueryEscape(r.Secret("tokn"))
		return nil
	}}
	want := `prepare the check request: Secret("tokn"): SecretRefs has no such name`
	for _, dry := range []bool{true, false} {
		step := engine.Limit(s, engine.Limits{Attempts: 3, Wait: time.Millisecond})
		err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{DryRun: dry, Out: io.Discard})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("dry run %v: err = %v, want %s", dry, err, want)
		}
	}
	if n := len(fake.Requests()); n != 0 || prepared != 2 {
		t.Errorf("%d requests sent, Prepare called %d times for 2 runs", n, prepared)
	}

	// Outside Prepare, Secret returns "" and changes nothing.
	s = webhookStep(&Fake{Func: func(*http.Request) (*http.Response, error) { return Response(200, `{"ts":"1"}`), nil }})
	if v := s.ApplyRequest.Secret("nope") + s.ApplyRequest.Secret("hook"); v != "" {
		t.Errorf("Secret outside Prepare = %q", v)
	}
	if err := s.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Errorf("after Secret outside Prepare: %v", err)
	}
}

// A token server that echoes the token request's Authorization header, in
// base64 or decoded, has it redacted in the error, the text output and the
// JSON events.
func TestOAuth2BasicEchoRedacted(t *testing.T) {
	for _, decoded := range []bool{false, true} {
		fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
			echo := r.Header.Get("Authorization")
			if decoded {
				id, pw, _ := r.BasicAuth()
				echo = id + ":" + pw
			}
			return Response(401, `{"error":"invalid_client","error_description":"got `+echo+`"}`), nil
		}}
		c := &ClientCredentials{TokenURL: tokenURL, ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
		var text strings.Builder
		var events []byte
		run := func(env *engine.Env) error {
			return (&engine.Runner{Steps: []engine.Step{oauthStep("a", c, fake)}}).Run(t.Context(), env)
		}
		err1 := run(&engine.Env{Out: &text})
		err2 := run(&engine.Env{Events: func(e engine.Event) {
			line, _ := json.Marshal(e)
			events = append(append(events, line...), '\n')
		}})
		shown := fmt.Sprint(err1, "\n", text.String(), "\n", err2, "\n", string(events))
		want := "got Basic [redacted]"
		if decoded {
			want = "got [redacted]:[redacted]"
		}
		if !strings.Contains(shown, want) {
			t.Errorf("decoded %v: no %q in\n%s", decoded, want, shown)
		}
		for _, leak := range []string{"ZGVwbG95", "cs-Zx9", "Zx9%2B", "deploy-bot"} {
			if strings.Contains(shown, leak) {
				t.Errorf("decoded %v: shows %q:\n%s", decoded, leak, shown)
			}
		}
	}
}
