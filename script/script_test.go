package script

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// writeScript writes an executable sh script and returns its path.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "step.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// run runs steps with a state file and returns the output and the error.
func run(t *testing.T, params map[string]string, steps ...engine.Step) (string, error) {
	t.Helper()
	dir := t.TempDir()
	r := &engine.Runner{Steps: steps, Options: engine.Options{
		StatePath: filepath.Join(dir, "state.json"),
		AuditPath: filepath.Join(dir, "audit.jsonl"),
		Params:    params,
	}}
	var out bytes.Buffer
	err := r.Run(t.Context(), &engine.Env{Out: &out})
	return out.String(), err
}

func TestExitCodes(t *testing.T) {
	tests := []struct {
		check, apply string // exit codes
		wantDone     bool
		wantErr      string
	}{
		{check: "0", wantDone: true},
		{check: "1", apply: "0"},
		{check: "2", wantErr: "check: exit status 2"},
		{check: "1", apply: "1", wantErr: "apply: exit status 1"},
		{check: "1", apply: "3", wantErr: "apply: exit status 3"},
	}
	for _, tt := range tests {
		path := writeScript(t, `case "$1" in check) exit `+tt.check+`;; apply) echo oops >&2; exit `+cmp.Or(tt.apply, "0")+`;; esac`)
		s := &Step{StepName: "s", Path: path}
		done, err := s.Check(t.Context(), &engine.Env{})
		if err == nil && !done {
			err = s.Apply(t.Context(), &engine.Env{})
		}
		switch {
		case tt.wantErr == "" && err != nil:
			t.Errorf("check %s apply %s: %v", tt.check, tt.apply, err)
		case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
			t.Errorf("check %s apply %s: err = %v, want %q", tt.check, tt.apply, err, tt.wantErr)
		case tt.wantErr == "" && done != tt.wantDone:
			t.Errorf("check %s: done = %v", tt.check, done)
		}
		if tt.apply != "" && tt.apply != "0" && err != nil && !strings.Contains(err.Error(), "oops") {
			t.Errorf("the error lacks the script's stderr: %v", err)
		}
	}
}

// setStep sets output "id" when applied.
type setStep struct{}

func (setStep) Name() string                                     { return "create-db" }
func (setStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (setStep) Apply(_ context.Context, env *engine.Env) error {
	env.SetOutput("id", "db-42")
	return nil
}

func TestEnvironment(t *testing.T) {
	path := writeScript(t, `[ "$1" = check ] && exit 1
printf 'param=%s output=%s token=%s\n' "$ZOIDBERG_PARAM_TENANT_NAME" "$ZOIDBERG_OUTPUT_CREATE_DB_ID" "${API_TOKEN:+set}"
`)
	s := &Step{StepName: "s", Path: path,
		Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
		Resolver: secret.Fake{"env:TOKEN": "tok-123"}}
	out, err := run(t, map[string]string{"tenant-name": "acme"}, setStep{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "param=acme output=db-42 token=set\n") {
		t.Errorf("output:\n%s", out)
	}
}

// Secrets go in the environment, never the command line.
func TestSecretsNotInArgv(t *testing.T) {
	fake := &shell.Fake{}
	s := &Step{StepName: "s", Path: "/bin/true", Args: []string{"x"}, Exec: fake,
		Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
		Resolver: secret.Fake{"env:TOKEN": "tok-123"}}
	if err := s.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls, envs := fake.Calls(), fake.Envs()
	if len(calls) != 1 || !slices.Equal(calls[0], []string{"/bin/true", "x", "apply"}) {
		t.Fatalf("calls = %q", calls)
	}
	if !slices.Contains(envs[0], "API_TOKEN=tok-123") {
		t.Errorf("env = %q", envs[0])
	}
	if strings.Contains(strings.Join(calls[0], " "), "tok-123") {
		t.Error("the secret is in argv")
	}
}

type readStep struct {
	from, key string
	got       string
}

func (r *readStep) Name() string                                     { return "read" }
func (r *readStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (r *readStep) Apply(_ context.Context, env *engine.Env) error {
	v, err := env.Output(r.from, r.key)
	r.got = v
	return err
}

func TestOutputsWrittenBack(t *testing.T) {
	path := writeScript(t, `[ "$1" = check ] && exit 1
echo "id=db-7" >> "$ZOIDBERG_OUTPUT_FILE"
echo "" >> "$ZOIDBERG_OUTPUT_FILE"
echo "note=a=b c" >> "$ZOIDBERG_OUTPUT_FILE"
`)
	read, note := &readStep{from: "s", key: "id"}, &readStep{from: "s", key: "note"}
	if _, err := run(t, nil, &Step{StepName: "s", Path: path}, read); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, nil, &Step{StepName: "s", Path: path}, note); err != nil {
		t.Fatal(err)
	}
	if read.got != "db-7" || note.got != "a=b c" {
		t.Errorf("got %q and %q", read.got, note.got)
	}

	// A check that says done sets the outputs too (exit 0).
	path = writeScript(t, `echo "id=existing" >> "$ZOIDBERG_OUTPUT_FILE"; exit 0`)
	read = &readStep{from: "s", key: "id"}
	if _, err := run(t, nil, &Step{StepName: "s", Path: path}, read); err != nil || read.got != "existing" {
		t.Errorf("got %q, err %v", read.got, err)
	}

	path = writeScript(t, `echo "no equals sign" >> "$ZOIDBERG_OUTPUT_FILE"; exit 0`)
	if _, err := (&Step{StepName: "s", Path: path}).Check(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "line 1: want KEY=VALUE") {
		t.Errorf("err = %v", err)
	}
}

func TestOutputHoldingSecretRefused(t *testing.T) {
	path := writeScript(t, `echo "token=Bearer $API_TOKEN" >> "$ZOIDBERG_OUTPUT_FILE"; exit 0`)
	s := &Step{StepName: "s", Path: path,
		Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
		Resolver: secret.Fake{"env:TOKEN": "tok-123"}}
	_, err := s.Check(t.Context(), &engine.Env{})
	if err == nil || !strings.Contains(err.Error(), `output "token" holds a secret`) || strings.Contains(err.Error(), "tok-123") {
		t.Errorf("err = %v", err)
	}
}

func TestRedaction(t *testing.T) {
	path := writeScript(t, `[ "$1" = check ] && exit 1
echo "using $API_TOKEN"
echo "also $API_TOKEN on stderr" >&2
exit 4
`)
	s := &Step{StepName: "s", Path: path,
		Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
		Resolver: secret.Fake{"env:TOKEN": "tok-123"}}
	out, err := run(t, nil, s)
	if err == nil {
		t.Fatal("want the apply to fail")
	}
	for _, text := range []string{out, err.Error()} {
		if strings.Contains(text, "tok-123") {
			t.Errorf("the secret leaked: %q", text)
		}
	}
	if !strings.Contains(out, "using [redacted]\nalso [redacted] on stderr\n") || !strings.Contains(err.Error(), "also [redacted] on stderr") {
		t.Errorf("output:\n%s\nerr: %v", out, err)
	}
}

func TestMissingExecutable(t *testing.T) {
	s := &Step{StepName: "s", Path: filepath.Join(t.TempDir(), "nope.sh")}
	if _, err := s.Check(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "nope.sh") {
		t.Errorf("err = %v", err)
	}
	if _, err := (&Step{StepName: "s"}).Check(t.Context(), &engine.Env{}); err == nil {
		t.Error("an empty Path didn't fail")
	}
}

func TestCancel(t *testing.T) {
	path := writeScript(t, `exec sleep 30`)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := (&Step{StepName: "s", Path: path}).Check(ctx, &engine.Env{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestNames(t *testing.T) {
	if got := envName("create-db.v2"); got != "CREATE_DB_V2" {
		t.Errorf("envName = %q", got)
	}
	s := &Step{StepName: "s", Path: "/bin/true", Exec: &shell.Fake{}}
	if _, err := run(t, map[string]string{"a-b": "1", "a_b": "2"}, s); err == nil || !strings.Contains(err.Error(), "both passed as ZOIDBERG_PARAM_A_B") {
		t.Errorf("colliding params: err = %v", err)
	}
	for _, name := range []string{"ZOIDBERG_X", "1A", "A-B", ""} {
		s := &Step{StepName: "s", Path: "/bin/true", Exec: &shell.Fake{},
			Secrets: map[string]string{name: "env:X"}, Resolver: secret.Fake{"env:X": "v"}}
		if _, err := s.Check(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), "secret variable name") {
			t.Errorf("secret name %q: err = %v", name, err)
		}
	}
}

// A ZOIDBERG_ variable from the caller's environment never reaches the
// script, so it can't pass for this run's parameter or output.
func TestInheritedVariablesDropped(t *testing.T) {
	t.Setenv("ZOIDBERG_OUTPUT_WRITE_GREETING_PATH", "/from/outside")
	t.Setenv("ZOIDBERG_PARAM_NAME", "outsider")
	t.Setenv("ZOIDBERG_TEST_OTHER", "x")
	t.Setenv("KEEP_ME", "kept")
	path := writeScript(t, `[ "$1" = check ] && exit 1
echo "path=${ZOIDBERG_OUTPUT_WRITE_GREETING_PATH:-unset} name=${ZOIDBERG_PARAM_NAME:-unset} other=${ZOIDBERG_TEST_OTHER:-unset} keep=${KEEP_ME:-unset}"
`)
	out, err := run(t, map[string]string{"name": "ada"}, &Step{StepName: "s", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "path=unset name=ada other=unset keep=kept\n") {
		t.Errorf("output:\n%s", out)
	}
}

// Only the end of a long stderr goes into the error, which the audit log
// records.
func TestLongStderrCut(t *testing.T) {
	path := writeScript(t, `head -c 100000 /dev/zero | tr '\0' x >&2; echo " the cause" >&2; exit 3`)
	_, err := (&Step{StepName: "s", Path: path}).Check(t.Context(), &engine.Env{})
	if err == nil || len(err.Error()) > maxErrorText+200 || !strings.HasSuffix(err.Error(), "the cause") {
		t.Errorf("err (%d bytes) ends %q", len(err.Error()), err.Error()[max(0, len(err.Error())-40):])
	}
}

// stdout goes to the run's output and stderr to the operator, as a script
// run in a terminal would print them.
func TestStderrToPrompt(t *testing.T) {
	path := writeScript(t, `echo "to stdout"; echo "to stderr with $API_TOKEN" >&2; exit 0`)
	s := &Step{StepName: "s", Path: path,
		Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
		Resolver: secret.Fake{"env:TOKEN": "tok-123"}}
	var out, prompt bytes.Buffer
	if _, err := s.Check(t.Context(), &engine.Env{Out: &out, Prompt: &prompt}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "to stdout\n" || prompt.String() != "to stderr with [redacted]\n" {
		t.Errorf("out %q, prompt %q", out.String(), prompt.String())
	}
}

// An output a later script couldn't receive is refused when it's written,
// naming the output, instead of failing the innocent next step.
func TestUnpassableOutputsRefused(t *testing.T) {
	for _, tt := range []struct{ body, want string }{
		{`printf 'k=a\000b\n' >> "$ZOIDBERG_OUTPUT_FILE"`, `output "k" holds a NUL byte`},
		{`head -c 70000 /dev/zero | tr '\0' x | sed 's/^/big=/' >> "$ZOIDBERG_OUTPUT_FILE"`, `output "big" is longer than 65536 bytes`},
	} {
		path := writeScript(t, tt.body+"\nexit 0\n")
		_, err := (&Step{StepName: "s", Path: path}).Check(t.Context(), &engine.Env{})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("err = %v, want %q", err, tt.want)
		}
	}
}

func TestKilledBySignal(t *testing.T) {
	path := writeScript(t, `kill -KILL $$`)
	_, err := (&Step{StepName: "s", Path: path}).Check(t.Context(), &engine.Env{})
	if err == nil || !strings.Contains(err.Error(), "check: ended by a signal (killed)") {
		t.Errorf("err = %v", err)
	}
}

// Output kept only up to the limit can end inside a secret; the part
// before the cut is redacted too.
func TestSecretCutByLimitRedacted(t *testing.T) {
	for _, k := range []int{1, 5, 12} { // bytes of the secret before the cut
		path := writeScript(t, fmt.Sprintf(`head -c %d /dev/zero | tr '\0' a; printf 'SECRETVALUE42'
head -c %d /dev/zero | tr '\0' a >&2; printf 'SECRETVALUE42' >&2; exit 0`, limit.Max-k, limit.Max-k))
		s := &Step{StepName: "s", Path: path,
			Secrets:  map[string]string{"API_TOKEN": "env:TOKEN"},
			Resolver: secret.Fake{"env:TOKEN": "SECRETVALUE42"}}
		var out, prompt bytes.Buffer
		if _, err := s.Check(t.Context(), &engine.Env{Out: &out, Prompt: &prompt}); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{"stdout": out.String(), "stderr": prompt.String()} {
			// Ending in "a[redacted]" means no start of the secret is shown.
			if !strings.HasSuffix(text, "a[redacted]\n[output cut at 1 MiB]\n") {
				t.Errorf("k=%d %s ends %q", k, name, text[len(text)-50:])
			}
		}
	}
}

// An output that a Go step set with a NUL byte fails the script step that
// would get it, naming the output.
func TestGoOutputWithNULNamed(t *testing.T) {
	_, err := run(t, nil, nulStep{}, &Step{StepName: "s", Path: "/bin/true", Exec: &shell.Fake{}})
	if err == nil || !strings.Contains(err.Error(), `output "k" of step "go" holds a NUL byte, which a script can't get`) {
		t.Errorf("err = %v", err)
	}
}

type nulStep struct{}

func (nulStep) Name() string                                     { return "go" }
func (nulStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (nulStep) Apply(_ context.Context, env *engine.Env) error {
	env.SetOutput("k", "a\x00b")
	return nil
}
