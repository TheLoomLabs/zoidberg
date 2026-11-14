package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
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
