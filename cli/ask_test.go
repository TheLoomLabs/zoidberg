package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// askSystems has one action: a gate, a manual step, then a step.
func askSystems(last *fakeStep) []System {
	return []System{{Name: "db", Resources: []Resource{{Name: "users", Actions: []Action{{
		Name: "drop",
		Steps: []engine.Step{
			&engine.Gate{StepName: "confirm", Summary: "Drops every user."},
			&engine.Manual{StepName: "tell-users", Instruction: "Tell the users."},
			last,
		},
	}}}}}}
}

// runIn runs the tool with in as its stdin.
func runIn(t *testing.T, stateDir string, in io.Reader, systems []System, args ...string) (string, error) {
	t.Helper()
	root := New("tool", systems...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(in)
	root.SetArgs(append([]string{"--state-dir", stateDir}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestAskAnswered(t *testing.T) {
	last := &fakeStep{name: "drop"}
	out, err := runIn(t, t.TempDir(), strings.NewReader("yes\nyes\n"), askSystems(last), "db", "users", "drop")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if last.applies != 1 || !strings.Contains(out, "Drops every user.") || !strings.Contains(out, "Tell the users.") {
		t.Errorf("applies %d, output:\n%s", last.applies, out)
	}
}

func TestYesFlag(t *testing.T) {
	dir := t.TempDir()
	last := &fakeStep{name: "drop"}
	// --yes passes the gate; the manual step still takes the answer.
	out, err := runIn(t, dir, strings.NewReader("yes\n"), askSystems(last), "db", "users", "drop", "--yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "Drops every user.") || !strings.Contains(out, "Tell the users.") {
		t.Errorf("output:\n%s", out)
	}
	audit, err := os.ReadFile(filepath.Join(dir, "db", "users", "drop", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Line 0 is the run's start line.
	if lines := strings.Split(string(audit), "\n"); !strings.Contains(lines[1], `"yes":true`) || strings.Contains(lines[2], `"yes"`) {
		t.Errorf("audit:\n%s", audit)
	}
}

// A pipe or a file on stdin can't answer: the run fails at once.
func TestNotATerminalFailsFast(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close() // never written or closed early: a read would block

	file := filepath.Join(t.TempDir(), "answers")
	if err := os.WriteFile(file, []byte("yes\nyes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	for _, tt := range []struct {
		name string
		in   *os.File
		args []string
		want string
	}{
		{"gate, pipe", pr, nil, "rerun with --yes"},
		{"gate, file", f, nil, "rerun with --yes"},
		{"manual, pipe, --yes", pr, []string{"--yes"}, "a manual step needs a person"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			last := &fakeStep{name: "drop"}
			done := make(chan struct{})
			var out string
			var err error
			go func() {
				defer close(done)
				out, err = runIn(t, t.TempDir(), tt.in, askSystems(last), append([]string{"db", "users", "drop"}, tt.args...)...)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the run waited for an answer")
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) || last.checks != 0 {
				t.Errorf("err = %v, checks %d\n%s", err, last.checks, out)
			}
		})
	}
}

func TestTerminal(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if terminal(pr) != nil {
		t.Error("a pipe counts as a terminal")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if terminal(f) != nil {
		t.Error("a regular file counts as a terminal")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if terminal(null) != nil {
		t.Error("/dev/null counts as a terminal")
	}
	zero, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	if terminal(zero) != nil {
		t.Error("/dev/zero counts as a terminal")
	}
	r := strings.NewReader("")
	if terminal(r) != io.Reader(r) {
		t.Error("a reader that isn't a file was dropped")
	}
}

// Redirecting stdout, as in `tool ... > run.log`, leaves the question, the
// plan and the instruction on stderr, where the operator sees them; the log
// gets only the step results.
func TestPromptOnStderr(t *testing.T) {
	root := New("tool", askSystems(&fakeStep{name: "drop"})...)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader("yes\nyes\n"))
	root.SetArgs([]string{"--state-dir", t.TempDir(), "db", "users", "drop"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("%v\n%s%s", err, stdout.String(), stderr.String())
	}
	if want := "confirmed   confirm\nconfirmed   tell-users\napplied     drop\n"; stdout.String() != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
	for _, want := range []string{"Drops every user.", "Proceed?", "Tell the users.", "Type yes when this is done"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
}
