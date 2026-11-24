package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

func TestArchiveStep(t *testing.T) {
	fake := &shell.Fake{}
	step := archiveStep("/srv/app", "/backups/app.tar.gz")
	step.Exec = fake
	if err := step.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"sh", "-c", `tar -czf "$2.tmp" -C "$1" . && mv "$2.tmp" "$2"`, "sh", "/srv/app", "/backups/app.tar.gz"}
	if calls := fake.Calls(); len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Errorf("ran %q", calls)
	}
}

func TestGrantStep(t *testing.T) {
	db := &sqlexec.Fake{} // every check finds no row; every statement succeeds
	r := &engine.Runner{Steps: []engine.Step{grantStep(db, "readers", `ada"; DROP TABLE x; --`)}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []any{"readers", `ada"; DROP TABLE x; --`}) {
		t.Fatalf("calls: %+v", calls)
	}
	if want := `GRANT "readers" TO "ada""; DROP TABLE x; --"`; calls[1].SQL != want {
		t.Errorf("apply ran %q, want %q", calls[1].SQL, want)
	}
}

func TestDatabaseStep(t *testing.T) {
	db := &sqlstep.Fake{}
	const name = "app`; DROP DATABASE x; --"
	r := &engine.Runner{Steps: []engine.Step{databaseStep(db, name)}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []any{name}) {
		t.Fatalf("calls: %+v", calls)
	}
	if want := "CREATE DATABASE `app``; DROP DATABASE x; --`"; calls[1].SQL != want {
		t.Errorf("apply ran %q, want %q", calls[1].SQL, want)
	}
}

func TestLoginStep(t *testing.T) {
	db := &sqlstep.Fake{}
	step, err := loginStep(db, "app]; DROP LOGIN sa; --", "it's ]secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []any{"app]; DROP LOGIN sa; --"}) {
		t.Fatalf("calls: %+v", calls)
	}
	if want := "CREATE LOGIN [app]]; DROP LOGIN sa; --] WITH PASSWORD = N'it''s ]secret'"; calls[1].SQL != want {
		t.Errorf("apply ran %q, want %q", calls[1].SQL, want)
	}
}

func TestSplitExecutor(t *testing.T) {
	checks, apply := &sqlstep.Fake{}, &sqlstep.Fake{}
	db := splitExecutor{checks: checks, apply: apply}
	if err := (&engine.Runner{Steps: []engine.Step{databaseStep(db, "app")}}).Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	if c, a := checks.Calls(), apply.Calls(); len(c) != 1 || !c[0].Exists || len(a) != 1 || a[0].Exists {
		t.Errorf("checks got %+v, apply got %+v", c, a)
	}
}

func TestDNSStep(t *testing.T) {
	step, err := dnsStep("www", "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return httpexec.Response(200, `{"type":"A","value":"192.0.2.99"}`), nil // the old address
		}
		return httpexec.Response(200, ""), nil
	}}
	step.Exec = api
	step.Secrets = secret.Fake{"env:DNS_TOKEN": "tok-dns"}

	r := &engine.Runner{Steps: []engine.Step{step}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	reqs := api.Requests()
	if len(reqs) != 2 || reqs[1].Method != http.MethodPut || reqs[1].Header.Get("Authorization") != "Bearer tok-dns" {
		t.Errorf("requests: %+v", reqs)
	}
}

func TestDNSStepDone(t *testing.T) {
	step, err := dnsStep("www", "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status int
		body   string
		done   bool
		fails  bool
	}{
		{404, "", false, false},
		{200, `{"type":"A","value":"192.0.2.10"}`, true, false},
		{200, `{"type":"A","value":"192.0.2.99"}`, false, false},
		{200, `not json`, false, true},
		{500, "", false, true},
	} {
		done, err := step.Done(tc.status, []byte(tc.body))
		if done != tc.done || (err != nil) != tc.fails {
			t.Errorf("%d %q: done %v, err %v", tc.status, tc.body, done, err)
		}
	}
}

func TestEnableStep(t *testing.T) {
	// is-enabled fails: the unit isn't enabled yet.
	host := &sshexec.Fake{Func: func(command string) ([]byte, []byte, error) {
		if strings.Contains(command, "is-enabled") {
			return nil, nil, &sshexec.ExitError{Command: command, Code: 1}
		}
		return nil, nil, nil
	}}
	r := &engine.Runner{Steps: []engine.Step{enableStep(host, "app web.service")}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"'systemctl' 'is-enabled' '--quiet' 'app web.service'",
		"'sudo' 'systemctl' 'enable' '--now' 'app web.service'",
	}
	if calls := host.Calls(); !slices.Equal(calls, want) {
		t.Errorf("ran %q", calls)
	}
}

func TestEnableStepFails(t *testing.T) {
	host := &sshexec.Fake{Func: func(string) ([]byte, []byte, error) { return nil, nil, errors.New("host key mismatch") }}
	r := &engine.Runner{Steps: []engine.Step{enableStep(host, "app.service")}}
	if err := r.Run(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "host key mismatch") {
		t.Errorf("err = %v, want the check to fail the step", err)
	}
}

// TestIncidentSteps runs incidentSteps against a fake tracker: the first
// run opens the ticket and assigns it at the key the tracker gave, a second
// run finds both done, and a dry run before either can't know the key.
func TestIncidentSteps(t *testing.T) {
	var opened, assigned bool
	tracker := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/v1/tickets":
			if req.URL.Query().Get("title") != "disk full" || !opened {
				return httpexec.Response(200, `{"items":[]}`), nil
			}
			return httpexec.Response(200, `{"items":[{"key":"INC-42"}]}`), nil
		case req.Method == http.MethodPost && req.URL.Path == "/v1/tickets":
			opened = true
			return httpexec.Response(201, `{"key":"INC-42","state":"open"}`), nil
		case req.URL.Path == "/v1/tickets/INC-42" && opened:
			if req.Method == http.MethodPatch {
				assigned = true
			}
			if assigned {
				return httpexec.Response(200, `{"key":"INC-42","assignee":"ada"}`), nil
			}
			return httpexec.Response(200, `{"key":"INC-42","assignee":""}`), nil
		}
		return httpexec.Response(404, ""), nil
	}}
	steps := func() []engine.Step {
		steps, err := incidentSteps("disk full", "ada")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			s.(*httpexec.Step).Exec = tracker
			s.(*httpexec.Step).Secrets = secret.Fake{"env:TICKETS_TOKEN": "tok-tickets"}
		}
		return steps
	}
	run := func(dryRun bool) string {
		var out strings.Builder
		if err := (&engine.Runner{Steps: steps()}).Run(t.Context(), &engine.Env{Out: &out, DryRun: dryRun}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	if got, want := run(true), "would-apply open-ticket\n"+
		`unknown     assign-ticket (prepare the check request: step "open-ticket" has not set output "key" yet)`+"\n"; got != want {
		t.Errorf("dry run:\n%s\nwant:\n%s", got, want)
	}
	if got, want := run(false), `{"key":"INC-42","state":"open"}`+"\napplied     open-ticket\n"+
		`{"key":"INC-42","assignee":"ada"}`+"\napplied     assign-ticket\n"; got != want {
		t.Errorf("first run:\n%s\nwant:\n%s", got, want)
	}
	if got, want := run(false), "skipped     open-ticket\nskipped     assign-ticket\n"; got != want {
		t.Errorf("second run:\n%s\nwant:\n%s", got, want)
	}
	var posts, patches int
	for _, r := range tracker.Requests() {
		switch r.Method {
		case http.MethodPost:
			posts++
		case http.MethodPatch:
			patches++
			if r.URL.Path != "/v1/tickets/INC-42" || r.Header.Get("Authorization") != "Bearer tok-tickets" {
				t.Errorf("PATCH %s, Authorization %q", r.URL, r.Header.Get("Authorization"))
			}
		}
	}
	if posts != 1 || patches != 1 {
		t.Errorf("%d POSTs and %d PATCHes, want 1 each", posts, patches)
	}
}

// TestFlagSteps runs flagSteps against a fake authorization server and
// flags API: two flags take one token, and a second run finds both on.
func TestFlagSteps(t *testing.T) {
	var tokens int
	on := map[string]bool{}
	api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == "https://auth.example.com/oauth2/token" {
			if id, secret, _ := req.BasicAuth(); id != "flags-ci" || secret != "s3cret" {
				return httpexec.Response(401, `{"error":"invalid_client"}`), nil
			}
			tokens++
			return httpexec.Response(200, `{"access_token":"tok-flags","token_type":"bearer","expires_in":3600}`), nil
		}
		if req.Header.Get("Authorization") != "Bearer tok-flags" {
			return httpexec.Response(401, ""), nil
		}
		flag := strings.TrimPrefix(req.URL.Path, "/v1/flags/")
		if req.Method == http.MethodPatch {
			on[flag] = true
		}
		return httpexec.Response(200, fmt.Sprintf(`{"enabled":%v}`, on[flag])), nil
	}}
	run := func() string {
		steps := flagSteps("new-checkout", "dark-mode")
		for _, s := range steps {
			s.(*httpexec.Step).Exec = api
			s.(*httpexec.Step).Secrets = secret.Fake{"env:FLAGS_CLIENT_ID": "flags-ci", "env:FLAGS_CLIENT_SECRET": "s3cret"}
		}
		var out strings.Builder
		if err := (&engine.Runner{Steps: steps}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got, want := run(), "{\"enabled\":true}\napplied     enable-new-checkout\n{\"enabled\":true}\napplied     enable-dark-mode\n"; got != want || tokens != 1 {
		t.Errorf("first run, %d tokens:\n%s\nwant:\n%s", tokens, got, want)
	}
	if got, want := run(), "skipped     enable-new-checkout\nskipped     enable-dark-mode\n"; got != want {
		t.Errorf("second run:\n%s\nwant:\n%s", got, want)
	}

	// The guide quotes this error.
	step := flagSteps("x")[0].(*httpexec.Step)
	step.Exec = api
	step.Secrets = secret.Fake{"env:FLAGS_CLIENT_ID": "flags-ci", "env:FLAGS_CLIENT_SECRET": "wrong"}
	_, err := step.Check(t.Context(), &engine.Env{})
	if want := "get an OAuth2 token from https://auth.example.com/oauth2/token: 401 Unauthorized: invalid_client"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
}

// TestAnnounceStep posts to the webhook, and a failure doesn't show its
// URL.
func TestAnnounceStep(t *testing.T) {
	const hook = "https://chat.example.com/hooks/T01/B02/aBcD3fGh"
	status := http.StatusOK
	chat := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		return httpexec.Response(status, "no channel at "+req.URL.String()), nil
	}}
	step, err := announceStep("v1.4.2 is out")
	if err != nil {
		t.Fatal(err)
	}
	step.Exec = chat
	step.Secrets = secret.Fake{"env:CHAT_WEBHOOK_URL": hook}
	if err := step.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	r := chat.Requests()[0]
	body, _ := io.ReadAll(r.Body)
	if r.URL.String() != hook || string(body) != `{"text":"v1.4.2 is out"}` {
		t.Errorf("sent %s %s", r.URL, body)
	}
	status = http.StatusNotFound
	err = step.Apply(t.Context(), &engine.Env{})
	if want := "POST [redacted]: 404 Not Found: no channel at [redacted]"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	// The guide quotes the error for a misspelled name.
	prepare := step.ApplyRequest.Prepare
	step.ApplyRequest.Prepare = func(env *engine.Env, r *httpexec.Request) error {
		err := prepare(env, r)
		r.URL = r.Secret("hok")
		return err
	}
	if err, want := step.Apply(t.Context(), &engine.Env{}), `prepare the apply request: Secret("hok"): SecretRefs has no such name`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	step.ApplyRequest.Prepare = prepare
	if want := "check: none, so apply always runs\napply: POST, its URL filled in when the step runs\nsecret: webhook from env:CHAT_WEBHOOK_URL"; step.Doc() != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", step.Doc(), want)
	}
}

// TestInternalClient reaches a server that wants a client certificate,
// with the CA, certificate and key from files; and the default client
// can't.
func TestInternalClient(t *testing.T) {
	dir := t.TempDir()
	write := func(name, kind string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "deploy-bot"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, _ := x509.ParseCertificate(der)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello "+r.TLS.PeerCertificates[0].Subject.CommonName)
	}))
	clients := x509.NewCertPool()
	clients.AddCert(clientCert)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
	srv.StartTLS()
	defer srv.Close()

	client, err := internalClient(write("ca.pem", "CERTIFICATE", srv.Certificate().Raw),
		write("client.pem", "CERTIFICATE", der), write("client.key", "PRIVATE KEY", keyDER))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	step := &httpexec.Step{StepName: "x", ApplyRequest: httpexec.Request{URL: srv.URL}, Exec: client}
	if err := step.Apply(t.Context(), &engine.Env{Out: &out}); err != nil || out.String() != "hello deploy-bot\n" {
		t.Errorf("err %v, output %q", err, out.String())
	}
	if client.Timeout != httpexec.DefaultTimeout || client.CheckRedirect == nil {
		t.Errorf("not NewClient's client: timeout %v", client.Timeout)
	}

	step.Exec = nil
	if err := step.Apply(t.Context(), &engine.Env{}); err == nil {
		t.Error("the default client reached the server")
	}
	if _, err := internalClient(write("bad.pem", "NOTHING", nil), "", ""); err == nil || !strings.HasSuffix(err.Error(), "bad.pem: no certificates") {
		t.Errorf("err = %v", err)
	}
}

// TestExportSteps runs exportSteps against a fake data API: the export is
// started once and waited for, a rerun finds it done, and a failed export
// fails the wait at once.
func TestExportSteps(t *testing.T) {
	t.Setenv("DATA_TOKEN", "tok-data")
	var posts, polls int
	state := "running"
	api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Header.Get("Authorization") != "Bearer tok-data":
			return httpexec.Response(401, ""), nil
		case req.Method == http.MethodGet && req.URL.Path == "/v1/exports":
			if posts == 0 {
				return httpexec.Response(200, `{"items":[]}`), nil
			}
			return httpexec.Response(200, `{"items":[{"id":"exp-1"}]}`), nil
		case req.Method == http.MethodPost:
			posts++
			return httpexec.Response(202, `{"id":"exp-1"}`), nil
		case req.URL.Path == "/v1/exports/exp-1":
			polls++
			if polls == 3 && state == "running" {
				state = "done"
			}
			return httpexec.Response(200, `{"id":"exp-1","state":"`+state+`"}`), nil
		}
		return httpexec.Response(404, ""), nil
	}}
	run := func() (string, error) {
		steps, err := exportSteps("orders-2026", api)
		if err != nil {
			t.Fatal(err)
		}
		limits := engine.LimitsOf(steps[1])
		if limits.Poll != 10*time.Second || limits.Within != 30*time.Minute || limits.Attempts != 5 {
			t.Fatalf("limits %+v", limits)
		}
		// The same step, checking every millisecond.
		limits.Poll, limits.Wait = time.Millisecond, time.Millisecond
		steps[1] = engine.Limit(steps[1], limits)
		var out strings.Builder
		err = (&engine.Runner{Steps: steps}).Run(t.Context(), &engine.Env{Out: &out})
		return out.String(), err
	}

	out, err := run()
	want := `{"id":"exp-1"}` + "\napplied     start-export\n" +
		"waiting     wait-export (not done; checking every 1ms for up to 30m)\n" +
		"waited      wait-export (done after 0s, 3 checks)\n"
	if err != nil || out != want || posts != 1 {
		t.Errorf("first run: err %v, %d POSTs, output:\n%s\nwant:\n%s", err, posts, out, want)
	}
	if out, err := run(); err != nil || out != "skipped     start-export\nskipped     wait-export\n" || posts != 1 {
		t.Errorf("second run: err %v, %d POSTs, output:\n%s", err, posts, out)
	}

	state, polls = "failed", 0
	out, err = run()
	if err == nil || !strings.Contains(err.Error(), "the export failed") || polls != 1 {
		t.Errorf("failed export: err %v after %d checks, output:\n%s", err, polls, out)
	}
}
