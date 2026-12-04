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

// The command that goes on with the old run gives the values it needs and no more: the ones that
// changed and the ones typed as a flag, not one the environment gives again (the hint names it).
// Whichever way a value was given, the printed command, run as printed, resumes the old run.
func TestResumeHintCommandLeavesOutWhatTheEnvironmentGivesAndStillResumes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		env        string   // PW_VAR in the environment of both commands, "" for none
		pwFlag     []string // how the unchanged value pw is given
		wantIn     []string
		wantNotIn  []string
		wantViaEnv string
	}{
		{"the unchanged value comes from the environment", "hunter2", nil,
			[]string{"--env=prod", "--resume"}, []string{"hunter2", "--pw="}, "--pw from $PW_VAR"},
		{"the unchanged value is a flag typed today", "", []string{"--pw", "s3cret"},
			[]string{"--env=prod", "--pw=s3cret", "--resume"}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := true
			systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
				Name:   "deploy",
				Params: []Param{{Name: "env", Required: true}, {Name: "pw", Env: "PW_VAR"}, {Name: "lb"}},
				Build: func(v Values) ([]engine.Step, error) {
					var err error
					if fail && v["lb"] == "" {
						err = errors.New("load balancer not reachable")
					}
					return []engine.Step{&fakeStep{name: "one"}, &fakeStep{name: "drain", applyErr: err}}, nil
				},
			}}}}}}
			state := t.TempDir()
			t.Setenv("PW_VAR", tc.env)
			run := func(args ...string) (string, error) {
				_, _, err := execute(t.Context(), state, systems, strings.NewReader(""), append([]string{"s", "r", "deploy"}, args...)...)
				if err == nil {
					return "", nil
				}
				return err.Error(), err
			}
			base := append([]string{"--env", "prod"}, tc.pwFlag...)
			if _, err := run(base...); err == nil {
				t.Fatal("the first run should fail")
			}
			fail = false
			msg, err := run(append(append([]string{}, base...), "--lb", "1", "--resume")...)
			if ExitCode(err) != ExitUsage {
				t.Fatalf("exit %d: %v", ExitCode(err), err)
			}
			_, after, _ := strings.Cut(msg, "to go on with that run as it was: ")
			printed, _, _ := strings.Cut(after, " (it has its own values")
			for _, want := range tc.wantIn {
				if !strings.Contains(printed, want) {
					t.Errorf("the printed command %q lacks %q", printed, want)
				}
			}
			// The hint: the first line of the message, which gives today's values as it always did, is not it.
			_, hint, _ := strings.Cut(msg, "\nthe last run of ")
			for _, not := range tc.wantNotIn {
				if strings.Contains(hint, not) {
					t.Errorf("the hint has %q:\n%s", not, hint)
				}
			}
			if tc.wantViaEnv != "" && !strings.Contains(after, "(with the environment as it is now: "+tc.wantViaEnv+")") {
				t.Errorf("the message doesn't say what the environment gives:\n%s", after)
			}
			// Run as printed (without its --state-dir, which is this test's own), it resumes the old run.
			fields := strings.Fields(printed)[1:] // after the tool's name
			var args []string
			for i := 0; i < len(fields); i++ {
				if fields[i] == "--state-dir" {
					i++
					continue
				}
				args = append(args, fields[i])
			}
			if _, _, err := execute(t.Context(), state, systems, strings.NewReader(""), args...); err != nil {
				t.Errorf("the printed command %q doesn't resume the run: %v", printed, err)
			}
		})
	}
}
