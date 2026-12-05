package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

type refs map[string]string

func (r refs) Resolve(_ context.Context, ref string) (string, error) {
	if v, ok := r[ref]; ok {
		return v, nil
	}
	return "", errors.New("no such reference " + ref)
}

const hunter = "hunter2-value"

func secretStep(f *Fake) *Step {
	return &Step{
		StepName: "s", ApplyArgv: []string{"sh", "-c", "run"}, CheckArgv: []string{"sh", "-c", "check"},
		Exec: f, Secrets: map[string]string{"DB_PASS": "env:PW"}, Resolver: refs{"env:PW": hunter},
	}
}

func TestSecretsReachTheCommandInItsEnvironmentAndNotItsArguments(t *testing.T) {
	f := &Fake{}
	st := secretStep(f)
	if _, err := st.Check(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	for i, env := range f.Envs() {
		if !slices.Contains(env, "DB_PASS="+hunter) {
			t.Errorf("command %d: the environment lacks the secret", i)
		}
	}
	for _, argv := range f.Calls() {
		if strings.Contains(strings.Join(argv, " "), hunter) {
			t.Errorf("the secret is in the arguments: %v", argv)
		}
	}
	if d := st.Doc(); strings.Contains(d, hunter) || !strings.Contains(d, "secret: DB_PASS from env:PW") {
		t.Errorf("doc: %s", d)
	}
}

func TestSecretsAreTakenOutOfOutputAndErrors(t *testing.T) {
	f := &Fake{Func: func(argv []string) ([]byte, []byte, error) {
		return []byte("out " + hunter + "\n"), []byte("err " + hunter), &ExitError{Argv: argv, Code: 2, Stderr: []byte("err " + hunter)}
	}}
	st := secretStep(f)
	var out bytes.Buffer
	err := st.Apply(t.Context(), &engine.Env{Out: &out})
	if err == nil || strings.Contains(err.Error(), hunter) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error: %v", err)
	}
	f.Func = func(argv []string) ([]byte, []byte, error) { return []byte("out " + hunter + "\n"), nil, nil }
	out.Reset()
	if err := st.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), hunter) || !strings.Contains(out.String(), "[redacted]") {
		t.Errorf("output: %q", out.String())
	}
}

func TestSecretsThatCannotBeResolvedStopTheStepWithoutRunningIt(t *testing.T) {
	f := &Fake{}
	st := secretStep(f)
	st.Secrets = map[string]string{"DB_PASS": "env:MISSING"}
	if err := st.Apply(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "env:MISSING") {
		t.Errorf("error: %v", err)
	}
	st = secretStep(f)
	st.Resolver = nil
	if err := st.Apply(t.Context(), &engine.Env{}); err == nil {
		t.Error("a step with secrets and no resolver ran")
	}
	st = secretStep(f)
	st.Secrets = map[string]string{"1BAD": "env:PW"}
	if err := st.Apply(t.Context(), &engine.Env{}); err == nil {
		t.Error("a bad variable name was accepted")
	}
	if n := len(f.Calls()); n != 0 {
		t.Errorf("%d commands ran", n)
	}
}

func TestAStepWithoutSecretsRunsAsBefore(t *testing.T) {
	f := &Fake{}
	st := &Step{StepName: "s", ApplyArgv: []string{"echo"}, Exec: f}
	if err := st.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	if envs := f.Envs(); len(envs) != 1 || envs[0] != nil {
		t.Errorf("environment given: %v", envs)
	}
}

func TestAWrappedExitErrorIsScrubbedToo(t *testing.T) {
	f := &Fake{Func: func(argv []string) ([]byte, []byte, error) {
		return nil, nil, fmt.Errorf("runner: %w", &ExitError{Argv: argv, Code: 2, Stderr: []byte("err " + hunter)})
	}}
	err := secretStep(f).Apply(t.Context(), &engine.Env{})
	if err == nil || strings.Contains(err.Error(), hunter) {
		t.Fatalf("error: %v", err)
	}
	exit, ok := errors.AsType[*ExitError](err)
	if !ok || strings.Contains(string(exit.Stderr), hunter) || exit.Code != 2 {
		t.Errorf("the exit error: %+v", exit)
	}
}
