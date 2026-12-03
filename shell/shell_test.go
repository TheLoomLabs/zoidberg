package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestExec(t *testing.T) {
	tests := []struct {
		name       string
		argv       []string
		wantStdout string
		wantCode   int // -1: want a non-exit error; 0: want success
	}{
		{"echo", []string{"echo", "hi there"}, "hi there\n", 0},
		{"false", []string{"false"}, "", 1},
		{"exit code and stderr", []string{"sh", "-c", "echo oops >&2; exit 3"}, "", 3},
		{"no shell expansion", []string{"echo", "$HOME", "*"}, "$HOME *\n", 0},
		{"missing command", []string{"zoidberg-no-such-command"}, "", -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := Exec{}.Run(t.Context(), tt.argv[0], tt.argv[1:]...)
			if string(stdout) != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			ee, isExit := errors.AsType[*ExitError](err)
			switch {
			case tt.wantCode == 0 && err != nil:
				t.Fatalf("err = %v", err)
			case tt.wantCode == -1 && (err == nil || isExit):
				t.Fatalf("err = %v, want a non-exit error", err)
			case tt.wantCode > 0 && (!isExit || ee.Code != tt.wantCode):
				t.Fatalf("err = %v, want exit %d", err, tt.wantCode)
			}
		})
	}

	_, _, err := Exec{}.Run(t.Context(), "sh", "-c", "echo oops >&2; exit 3")
	if want := "sh -c echo oops >&2; exit 3: exit status 3: oops"; err.Error() != want {
		t.Errorf("message = %q, want %q", err, want)
	}
}

func TestExecCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, err := Exec{}.Run(ctx, "sleep", "5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if _, isExit := errors.AsType[*ExitError](err); isExit {
		t.Error("a killed command must not look like a non-zero exit")
	}
}

func TestStep(t *testing.T) {
	notDone := &ExitError{Argv: []string{"test"}, Code: 1}
	broken := errors.New("exec: not found")
	tests := []struct {
		name     string
		check    []string
		checkErr error
		wantDone bool
		wantErr  error
	}{
		{"exit 0 is done", []string{"test", "-d", "x"}, nil, true, nil},
		{"non-zero exit is not done", []string{"test", "-d", "x"}, notDone, false, nil},
		{"other error fails", []string{"test", "-d", "x"}, broken, false, broken},
		{"no check is never done", nil, nil, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, tt.checkErr }}
			s := &Step{StepName: "s", CheckArgv: tt.check, ApplyArgv: []string{"mkdir", "x"}, Exec: fake}
			done, err := s.Check(t.Context(), &engine.Env{})
			if done != tt.wantDone || !errors.Is(err, tt.wantErr) {
				t.Fatalf("Check = %v, %v; want %v, %v", done, err, tt.wantDone, tt.wantErr)
			}
			var wantCalls [][]string
			if tt.check != nil {
				wantCalls = [][]string{tt.check}
			}
			if !slices.EqualFunc(fake.Calls(), wantCalls, slices.Equal) {
				t.Errorf("calls = %v, want %v", fake.Calls(), wantCalls)
			}
		})
	}
}

func TestStepApply(t *testing.T) {
	fake := &Fake{Func: func(argv []string) ([]byte, []byte, error) { return []byte("made\n"), nil, nil }}
	s := &Step{StepName: "s", ApplyArgv: []string{"mkdir", "-p", "dir with space"}, Exec: fake}
	var out bytes.Buffer
	if err := s.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls(); len(got) != 1 || !slices.Equal(got[0], []string{"mkdir", "-p", "dir with space"}) {
		t.Errorf("calls = %v", got)
	}
	if out.String() != "made\n" {
		t.Errorf("out = %q", out.String())
	}
}

// TestStepRealCommands runs a Step through engine.Runner with real commands.
func TestStepRealCommands(t *testing.T) {
	dir := t.TempDir() + "/made"
	s := &Step{StepName: "mkdir", CheckArgv: []string{"test", "-d", dir}, ApplyArgv: []string{"mkdir", dir}}
	for i, want := range []string{"applied     mkdir\n", "skipped     mkdir\n"} {
		var out bytes.Buffer
		if err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if out.String() != want {
			t.Errorf("run %d output = %q, want %q", i, out.String(), want)
		}
	}
}

func TestFakeRecordsEnv(t *testing.T) {
	f := &Fake{EnvFunc: func(argv, env []string) ([]byte, []byte, error) {
		return []byte(strings.Join(env, ",")), nil, nil
	}}
	out, _, _ := f.RunEnv(t.Context(), []string{"A=1"}, "cmd", "x")
	f.Run(t.Context(), "other")
	if string(out) != "A=1" {
		t.Errorf("EnvFunc got %q", out)
	}
	if envs := f.Envs(); len(envs) != 2 || len(envs[0]) != 1 || envs[0][0] != "A=1" || envs[1] != nil {
		t.Errorf("Envs() = %q", envs)
	}
}

// A step with From says where the command is from, and leads with what the command
// said, for every kind of way it can fail.
func TestStepFrom(t *testing.T) {
	apply := func(from string, err error) error {
		s := &Step{StepName: "x", ApplyArgv: []string{"bash", "-c", "export A=1\nset -e\nthe generated prelude\nfalse"}, From: from,
			Exec: &Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, err }}}
		return s.Apply(t.Context(), nil)
	}
	argv := []string{"bash", "-c", "the generated prelude"}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"exit with stderr", &ExitError{Argv: argv, Code: 1, Stderr: []byte("load balancer not reachable\n")}, "load balancer not reachable (deploy.sh line 21, exit status 1)"},
		{"exit without stderr", &ExitError{Argv: argv, Code: 3}, "deploy.sh line 21: exit status 3"},
		{"signal with stderr", &ExitError{Argv: argv, Code: -1, Signal: "killed", Stderr: []byte("hung")}, "hung (deploy.sh line 21, ended by a signal (killed))"},
		{"signal", &ExitError{Argv: argv, Code: -1, Signal: "terminated"}, "deploy.sh line 21: ended by a signal (terminated)"},
		{"not found", errors.New(`exec: "bash": executable file not found in $PATH`), `deploy.sh line 21: exec: "bash": executable file not found in $PATH`},
	}
	for _, c := range cases {
		err := apply("deploy.sh line 21", c.err)
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if strings.Contains(fmt.Sprint(err), "prelude") {
			t.Errorf("%s: the message has the generated command: %v", c.name, err)
		}
		_, wasExit := c.err.(*ExitError)
		if ee, isExit := errors.AsType[*ExitError](err); isExit != wasExit || isExit && (len(ee.Argv) != 3 || ee.From != "deploy.sh line 21") {
			t.Errorf("%s: an exit error stays one, with its Argv: %v", c.name, err)
		}
		if !wasExit && !errors.Is(err, c.err) {
			t.Errorf("%s: %v no longer wraps %v", c.name, err, c.err)
		}
	}
	// A context that ended still matches.
	ended := fmt.Errorf("bash: %w: %w", context.Canceled, errors.New("signal: killed"))
	if err := apply("deploy.sh line 21", ended); !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "deploy.sh line 21: ") {
		t.Errorf("a cancelled run: %v", err)
	}
	// Without From it reads as it did.
	plain := &ExitError{Argv: []string{"sh", "-c", "exit 3"}, Code: 3, Stderr: []byte("oops")}
	if err := apply("", plain); err != plain || err.Error() != "sh -c exit 3: exit status 3: oops" {
		t.Errorf("no From: %v", err)
	}
	// A check that isn't done is still just not done; one that can't run says where it is from.
	check := func(err error) (bool, error) {
		s := &Step{StepName: "x", CheckArgv: []string{"bash", "-c", "x"}, From: "deploy.sh line 21",
			Exec: &Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, err }}}
		return s.Check(t.Context(), nil)
	}
	if done, err := check(&ExitError{Argv: argv, Code: 1}); done || err != nil {
		t.Errorf("a check that exits 1: %v, %v", done, err)
	}
	notFound := errors.New("exec: not found")
	if _, err := check(notFound); !errors.Is(err, notFound) || err.Error() != "deploy.sh line 21: exec: not found" {
		t.Errorf("a check that can't run: %v", err)
	}
}
