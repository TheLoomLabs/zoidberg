package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// A --resume without a value that the run needs says so, and says where to see the values the run had.
func TestResumeWithoutAValueSaysHowToSeeTheRunsValues(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "env", Required: true}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "one"}}, nil },
	}}}}}}
	_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "deploy", "--resume")
	want := "s r deploy needs --env; a --resume gives the values the run had, and `tool runs --action \"s r deploy\"` lists them"
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("exit %d: %v\nwant %q", ExitCode(err), err, want)
	}
	// Not a resume: as before, no hint about the last run.
	_, _, err = execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "deploy")
	if err == nil || strings.Contains(err.Error(), "--resume") || !strings.Contains(err.Error(), "s r deploy needs --env") {
		t.Errorf("a first run: %v", err)
	}
}

// A person who fixes the cause by changing a value, then resumes, is told the run has other
// values: which differ, and the two ways on. Nothing is said when there is no such run.
func TestResumeWithOtherValuesSaysWhichRunAndHowToGoOn(t *testing.T) {
	fail := true
	one := &fakeStep{name: "one"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "env", Required: true}, {Name: "lb"}},
		Build: func(v Values) ([]engine.Step, error) {
			var err error
			if fail && v["lb"] == "" {
				err = errors.New("load balancer not reachable")
			}
			return []engine.Step{one, &fakeStep{name: "drain", applyErr: err}}, nil
		},
	}}}}}}
	state := t.TempDir()
	run := func(args ...string) (string, error) {
		_, _, err := execute(t.Context(), state, systems, strings.NewReader(""), append([]string{"s", "r", "deploy"}, args...)...)
		if err == nil {
			return "", nil
		}
		return err.Error(), err
	}

	// No run at all: as before, no hint.
	if msg, _ := run("--env", "stg", "--lb", "1", "--resume"); !strings.Contains(msg, "no previous run to resume") || strings.Contains(msg, "other values") {
		t.Errorf("no run: %q", msg)
	}
	// A run that failed with lb empty.
	if _, err := run("--env", "stg"); err == nil {
		t.Fatal("the first run should fail")
	}
	fail = false
	// The cause is fixed by a value, and then --resume: the run has other values.
	msg, err := run("--env", "stg", "--lb", "1", "--resume")
	if ExitCode(err) != ExitUsage {
		t.Fatalf("exit %d: %v", ExitCode(err), err)
	}
	for _, want := range []string{
		"no previous run to resume for s r deploy",
		"failed at drain",
		`has other values (lb was "", now "1")`,
		"A run is kept by its values, so --resume continues only a run that has the same ones",
		"to start a new run with these values: the same command without --resume. A step with a check that says its work is done is skipped; a step with no check runs again",
		"linting.md#no-check",
		"to go on with that run as it was: tool",
		"--env=stg --resume",
		"what the old value caused happens again",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message lacks %q:\n%s", want, msg)
		}
	}
	// The two ways on work: the run's own values resume it; the same values without --resume start a new run.
	if msg, err := run("--env=stg", "--resume"); err != nil {
		t.Errorf("resume with the run's values: %v", msg)
	}
	if msg, err := run("--env", "stg", "--lb", "1"); err != nil {
		t.Errorf("a new run with the new values: %v", msg)
	}
	// Once it has finished there is nothing to resume, and no hint about a run that can't be.
	if msg, _ := run("--env", "stg", "--lb", "2", "--resume"); !strings.Contains(msg, "no previous run to resume") || strings.Contains(msg, "other values") {
		t.Errorf("after the run finished: %q", msg)
	}
}
