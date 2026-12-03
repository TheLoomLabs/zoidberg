//go:build integration && (darwin || linux)

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestResumeDueEndToEnd builds the tool of TestParkEndToEnd and calls it as one
// cron line would: `runs resume-due` before the run is due does nothing and says
// so, one after it goes on with the run, and the next finds nothing. It needs the
// same setup as TestEndToEnd.
func TestResumeDueEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state := t.TempDir()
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
	cmd.SetArgs([]string{"new", "db", "soak", "cutover"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("db_soak_cutover_action.go", []byte(parkAction), 0o644); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	bin, err := filepath.Abs("ops")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	run := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Env, c.Dir = env, work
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
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(work, name)); return err == nil }

	if out, code := run("db", "soak", "cutover"); code != 12 {
		t.Fatalf("the run: exit %d\n%s", code, out)
	}
	if out, code := run("runs", "due"); code != 0 || !strings.Contains(out, "db soak cutover") || !strings.Contains(out, "(in ") {
		t.Fatalf("runs due: exit %d\n%s", code, out)
	}
	if out, code := run("runs", "resume-due"); code != 0 || !strings.Contains(out, "nothing is due") || exists("after") {
		t.Fatalf("before it is due: exit %d\n%s", code, out)
	}
	time.Sleep(2200 * time.Millisecond)
	if out, code := run("runs", "due"); code != 0 || !strings.Contains(out, "overdue by") {
		t.Fatalf("runs due, overdue: exit %d\n%s", code, out)
	}
	if out, code := run("runs", "resume-due"); code != 0 || !strings.Contains(out, "1 due: 1 resumed") || !exists("after") {
		t.Fatalf("when it is due: exit %d\n%s", code, out)
	}
	if out, code := run("runs", "resume-due"); code != 0 || !strings.Contains(out, "nothing is due") {
		t.Errorf("the next call: exit %d\n%s", code, out)
	}
	if out, code := run("runs", "due"); code != 0 || !strings.Contains(out, "no run is parked") {
		t.Errorf("after: exit %d\n%s", code, out)
	}
}
