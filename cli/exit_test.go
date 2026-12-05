package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// exitFixture holds what the exit-code actions need from a test.
type exitFixture struct {
	block  *blockingStep
	cancel context.CancelFunc
}

// cancelStep cancels the run's context, as a signal does, and fails.
type cancelStep struct{ fx *exitFixture }

func (cancelStep) Name() string                                     { return "cancel" }
func (cancelStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (s cancelStep) Apply(ctx context.Context, _ *engine.Env) error {
	s.fx.cancel()
	<-ctx.Done()
	return ctx.Err()
}

func exitSystems(fx *exitFixture) []System {
	act := func(name string, steps ...engine.Step) Action { return Action{Name: name, Steps: steps} }
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		act("ok", &fakeStep{name: "a"}),
		act("fail", &fakeStep{name: "a", applyErr: errors.New("boom")}),
		act("gate", &engine.Gate{StepName: "go"}),
		act("manual", &engine.Manual{StepName: "by-hand"}),
		act("hold", fx.block),
		act("cancel", cancelStep{fx}),
		{
			Name:   "params",
			Params: []Param{{Name: "name", Required: true}},
			Build: func(v Values) ([]engine.Step, error) {
				if v["name"] == "bad" {
					return nil, errors.New("no such name")
				}
				return []engine.Step{&fakeStep{name: "a"}}, nil
			},
		},
	}}}}}
}

// execute runs the tool with in as stdin and returns stdout and stderr
// apart.
func execute(ctx context.Context, dir string, systems []System, in io.Reader, args ...string) (stdout, stderr string, err error) {
	root := New("tool", systems...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(in)
	root.SetArgs(append([]string{"--state-dir", dir}, args...))
	err = root.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

func TestExitCodes(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()

	tests := []struct {
		name string
		args []string
		in   io.Reader // stdin; default empty
		// locked runs the case while another run of s r hold is in progress.
		locked bool
		code   int
		// parsed means the action ran its RunE, so --output json ends with
		// an end event.
		parsed bool
	}{
		{name: "ok", args: []string{"s", "r", "ok"}, code: ExitOK, parsed: true},
		{name: "dry run", args: []string{"s", "r", "fail", "--dry-run"}, code: ExitOK, parsed: true},
		{name: "step failed", args: []string{"s", "r", "fail"}, code: ExitFailed, parsed: true},
		{name: "gate refused", args: []string{"s", "r", "gate"}, in: strings.NewReader("no\n"), code: ExitFailed, parsed: true},
		{name: "input ended", args: []string{"s", "r", "gate"}, code: ExitFailed, parsed: true},
		{name: "gate passed with yes", args: []string{"s", "r", "gate", "--yes", "--non-interactive"}, code: ExitOK, parsed: true},
		{name: "gate non-interactive", args: []string{"s", "r", "gate", "--non-interactive"}, in: strings.NewReader("yes\n"), code: ExitNeedsPerson, parsed: true},
		{name: "manual non-interactive", args: []string{"s", "r", "manual", "--non-interactive"}, in: strings.NewReader("yes\n"), code: ExitNeedsPerson, parsed: true},
		{name: "manual with yes", args: []string{"s", "r", "manual", "--yes", "--non-interactive"}, code: ExitNeedsPerson, parsed: true},
		{name: "stdin not a terminal", args: []string{"s", "r", "manual"}, in: devNull, code: ExitNeedsPerson, parsed: true},
		{name: "state dir unusable", args: []string{"s", "r", "ok", "--state-dir", os.DevNull + "/state"}, code: ExitFailed, parsed: true},
		{name: "locked", args: []string{"s", "r", "hold"}, locked: true, code: ExitLocked, parsed: true},
		{name: "interrupted", args: []string{"s", "r", "cancel"}, code: ExitInterrupted, parsed: true},
		{name: "unknown flag", args: []string{"s", "r", "ok", "--nope"}, code: ExitUsage},
		{name: "unknown command", args: []string{"s", "r", "nope"}, code: ExitUsage},
		{name: "extra argument", args: []string{"s", "r", "ok", "extra"}, code: ExitUsage},
		{name: "bad output", args: []string{"s", "r", "ok", "--output", "xml"}, code: ExitUsage},
		{name: "allow-changed alone", args: []string{"s", "r", "ok", "--allow-changed"}, code: ExitUsage, parsed: true},
		{name: "nothing to resume", args: []string{"s", "r", "ok", "--resume"}, code: ExitUsage, parsed: true},
		{name: "missing param", args: []string{"s", "r", "params"}, code: ExitUsage, parsed: true},
		{name: "build error", args: []string{"s", "r", "params", "--name", "bad"}, code: ExitUsage, parsed: true},
		{name: "docs out of date", args: []string{"docs", "--check", os.DevNull}, code: ExitFailed},
		{name: "docs file missing", args: []string{"docs", "--check", "no-such-file"}, code: ExitFailed},
		{name: "help", args: []string{"--help"}, code: ExitOK},
		{name: "docs", args: []string{"docs"}, code: ExitOK},
	}
	for _, tc := range tests {
		for _, mode := range []string{"text", "json"} {
			if mode == "json" && !tc.parsed {
				continue
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				fx := &exitFixture{block: &blockingStep{started: make(chan struct{}), release: make(chan struct{})}, cancel: cancel}
				systems := exitSystems(fx)
				if tc.locked {
					first := make(chan error, 1)
					go func() {
						_, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "hold")
						first <- err
					}()
					<-fx.block.started
					defer func() {
						close(fx.block.release)
						if err := <-first; err != nil {
							t.Errorf("first run: %v", err)
						}
					}()
				}
				args := tc.args
				if mode == "json" {
					args = append(args[:len(args):len(args)], "--output", "json")
				}
				in := tc.in
				if in == nil {
					in = strings.NewReader("")
				}
				if r, ok := in.(*strings.Reader); ok {
					// Each mode reads the answers afresh.
					r.Seek(0, io.SeekStart)
				}
				stdout, stderr, err := execute(ctx, dir, systems, in, args...)
				if code := ExitCode(err); code != tc.code {
					t.Fatalf("exit code %d, want %d; err = %v\nstdout:\n%s\nstderr:\n%s", code, tc.code, err, stdout, stderr)
				}
				if mode == "json" {
					wantEnd(t, stdout, tc.code, err)
				}
			})
		}
	}
}

// wantEnd checks that stdout is JSON events only, ending in an end event
// for code and err.
func wantEnd(t *testing.T, stdout string, code int, err error) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	var end endEvent
	for i, line := range lines {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("stdout line %d is not JSON: %q", i+1, line)
		}
		if e["v"] != float64(engine.EventVersion) {
			t.Errorf("line %d has v = %v, want %d", i+1, e["v"], engine.EventVersion)
		}
		if e["event"] == "end" && i != len(lines)-1 {
			t.Errorf("end event at line %d of %d", i+1, len(lines))
		}
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &end); err != nil {
		t.Fatal(err)
	}
	want := endEvent{V: engine.EventVersion, Event: "end", Result: endResults[code], ExitCode: code}
	if err != nil {
		want.Error = err.Error()
	}
	if end != want {
		t.Errorf("end event %+v, want %+v", end, want)
	}
}

func TestExitCodeOfPlainError(t *testing.T) {
	if code := ExitCode(errors.New("from cobra")); code != ExitUsage {
		t.Errorf("plain error: exit code %d, want %d", code, ExitUsage)
	}
	if code := ExitCode(nil); code != ExitOK {
		t.Errorf("nil: exit code %d, want %d", code, ExitOK)
	}
}

func TestJSONOutput(t *testing.T) {
	dir := t.TempDir()
	printer := &printStep{text: "step output\n"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "a",
		Params: []Param{{Name: "env"}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{printer}, nil },
	}}}}}}
	stdout, stderr, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "a", "--env", "prod", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	wantEnd(t, stdout, ExitOK, nil)
	if !strings.Contains(stdout, `"params":{"env":"prod"}`) || !strings.Contains(stdout, `"event":"step","step":"print","result":"applied"`) {
		t.Errorf("stdout:\n%s", stdout)
	}
	// What a person reads goes to stderr: the values and the step's output.
	if stderr != "with env=prod\nstep output\n" {
		t.Errorf("stderr = %q", stderr)
	}
}

// printStep writes text to the run's output when applied.
type printStep struct{ text string }

func (*printStep) Name() string                                     { return "print" }
func (*printStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (s *printStep) Apply(_ context.Context, env *engine.Env) error {
	_, err := io.WriteString(env.Out, s.text)
	return err
}

// failWriter fails every write, like stdout closed by the reader of a pipe.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestDocsWriteFails(t *testing.T) {
	root := New("tool")
	root.SetOut(failWriter{})
	root.SetErr(io.Discard)
	root.SetArgs([]string{"docs"})
	if code := ExitCode(root.ExecuteContext(t.Context())); code != ExitFailed {
		t.Errorf("exit code %d, want %d", code, ExitFailed)
	}
}

// A failed run prints its error with control characters as escapes: a
// shell or SSH error carries the program's stderr. The JSON end event
// keeps the text exact.
func TestErrorLineEscapesControlCharacters(t *testing.T) {
	stderr := "remote: \x1b]0;pwned\x07\x1b[2J\ngone"
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a", Steps: []engine.Step{&fakeStep{name: "x", applyErr: errors.New(stderr)}},
	}}}}}}
	_, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "a")
	if err == nil {
		t.Fatal("want a failure")
	}
	if strings.ContainsAny(errOut, "\x1b\x07") || !strings.Contains(errOut, `remote: \x1b]0;pwned\x07\x1b[2J`+"\ngone") {
		t.Errorf("stderr:\n%q", errOut)
	}
	if ExitCode(err) != ExitFailed {
		t.Errorf("exit code %d", ExitCode(err))
	}
	out, _, _ := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "a", "--output", "json")
	if !strings.Contains(out, `"error":"step \"x\": apply: remote: \u001b]0;pwned\u0007\u001b[2J\ngone"`) {
		t.Errorf("end event isn't exact:\n%s", out)
	}
}

// latestRun returns the ID of the newest run in dir.
func latestRun(t *testing.T, dir string, systems []System) string {
	t.Helper()
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	return jsonRuns(t, out)[0].ID
}
