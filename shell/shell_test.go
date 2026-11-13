package shell

import (
	"bytes"
	"context"
	"errors"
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
