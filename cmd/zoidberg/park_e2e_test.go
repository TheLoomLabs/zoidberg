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

// parkAction is an action of a built tool: a step, a wait of two seconds that
// parks the run, and a step after it.
const parkAction = `package main

import (
	"context"
	"os"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
)

// zoidberg:action db soak cutover

type marker struct{ file string }

func (m marker) Name() string { return "mark-" + m.file }
func (m marker) Check(context.Context, *engine.Env) (bool, error) {
	_, err := os.Stat(m.file)
	return err == nil, nil
}
func (m marker) Apply(context.Context, *engine.Env) error { return os.WriteFile(m.file, nil, 0o600) }

func dbSoakCutover() cli.Action {
	return cli.Action{
		Name:  "cutover",
		Short: "lower the ttl, wait, cut over",
		Steps: []engine.Step{
			marker{"before"},
			engine.WaitFor("soak", 2*time.Second),
			marker{"after"},
		},
	}
}
`

// TestParkEndToEnd builds a tool with a step that parks the run and calls it
// as built, as a person and a cron line would: the first run exits 12, a resume
// before the time says so with the same code, a new run is refused with 4, and a
// resume after the time finishes the run. It needs the same setup as TestEndToEnd.
func TestParkEndToEnd(t *testing.T) {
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

	work := t.TempDir()
	bin, err := filepath.Abs("ops")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Env, c.Dir = env, work // the markers are files in the directory the tool runs in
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

	out, code := run("db", "soak", "cutover")
	if code != 12 || !strings.Contains(out, `parked at step "soak" until `) || !exists("before") || exists("after") {
		t.Fatalf("the run: exit %d\n%s", code, out)
	}
	if out, code := run("db", "soak", "cutover", "--resume"); code != 12 || !strings.Contains(out, "nothing to do yet") {
		t.Fatalf("too early: exit %d\n%s", code, out)
	}
	if out, code := run("db", "soak", "cutover"); code != 4 || !strings.Contains(out, "--resume") || !strings.Contains(out, "--abandon") {
		t.Fatalf("a new run: exit %d\n%s", code, out)
	}
	if runs, code := run("runs"); code != 0 || !strings.Contains(runs, "parked at soak until") {
		t.Fatalf("runs: exit %d\n%s", code, runs)
	}
	time.Sleep(2200 * time.Millisecond)
	if out, code := run("db", "soak", "cutover", "--resume"); code != 0 || !exists("after") {
		t.Fatalf("the resume: exit %d\n%s", code, out)
	}
	// A cron line that fires after the run finished does no harm.
	if out, code := run("db", "soak", "cutover", "--resume"); code != 0 || !strings.Contains(out, "resumed     soak") {
		t.Errorf("a resume of a finished run: exit %d\n%s", code, out)
	}
}
