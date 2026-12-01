//go:build integration && (darwin || linux)

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSecondPersonEndToEnd builds a tool from a runbook and runs it as built
// against a target whose rules hand the manual steps to a person the machine
// doesn't have: the run says who must confirm and how, and stops with exit 3;
// the history shows the run waiting; and this user, who isn't that person,
// can neither confirm nor decline it (exit 9). Another person confirming
// succeeds in the tests that can say who the program is (the program has one
// operating system user here). It needs the same setup as TestEndToEnd.
func TestSecondPersonEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("runbook.md", []byte(orders), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(cfg, []byte(`{"targets": {"prod": {"rules": {"confirm": [{"users": ["nobody-has-this-name"]}]}}, "staging": {}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state)
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	cmd := command()
	cmd.SetOut(&strings.Builder{})
	cmd.SetArgs([]string{"new", "db", "orders", "restore", "--from", "../runbook.md"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")

	ops := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", append([]string{"--config", cfg}, args...)...)
		c.Env = env
		out, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return string(out), 0
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		}
		t.Fatal(err)
		return "", -1
	}

	out, code := ops("--target", "prod", "db", "orders", "restore", "--confirm-wait", "1s")
	for _, want := range []string{"awaiting    page-the-on-call", "waiting for user nobody-has-this-name", "they type: ops runs confirm ", "not confirmed within 1s"} {
		if code != 3 || !strings.Contains(out, want) {
			t.Fatalf("run: exit %d, lacks %q:\n%s", code, want, out)
		}
	}
	runs, code := ops("runs", "--output", "json")
	if code != 0 {
		t.Fatalf("runs: %d\n%s", code, runs)
	}
	id := runs[strings.Index(runs, `"run_id":"`)+len(`"run_id":"`):]
	id = id[:strings.Index(id, `"`)]
	show, _ := ops("runs", "show", id)
	if !strings.Contains(show, "waiting for") {
		t.Errorf("runs show:\n%s", show)
	}
	for _, verb := range [][]string{{"confirm", id, "page-the-on-call", "--yes"}, {"decline", id, "page-the-on-call", "--reason", "no"}} {
		out, code := ops(append([]string{"runs"}, verb...)...)
		if code != 9 || !strings.Contains(out, "rules.confirm of target prod allows user nobody-has-this-name") {
			t.Errorf("%s by someone the rule doesn't name: exit %d\n%s", verb[0], code, out)
		}
	}
	audit, err := os.ReadFile(filepath.Join(state, "ops", "db", "orders", "restore", "target-prod", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), `"result":"awaiting"`) || strings.Contains(string(audit), `"via":"confirm"`) || strings.Count(string(audit), "tried to ") != 2 {
		t.Errorf("audit log:\n%s", audit)
	}
	// A run with no rule against it, on a terminal-less stdin, asks as before.
	if out, code := ops("--target", "staging", "db", "orders", "restore"); code != 1 && code != 3 {
		t.Errorf("staging: exit %d\n%s", code, out)
	}
}
