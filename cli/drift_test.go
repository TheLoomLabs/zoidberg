package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// checkFailStep's Check fails.
type checkFailStep struct{ fakeStep }

func (checkFailStep) Check(context.Context, *engine.Env) (bool, error) {
	return false, errors.New("can't read the config")
}

// --dry-run --exit-code exits 0 when nothing would change, 5 when a step
// would, and 1 when a check fails. A gate isn't a change.
func TestDryRunExitCode(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []engine.Step
		code  int
		say   string // on stderr
	}{
		{"nothing to do", []engine.Step{&fakeStep{name: "a", done: true}}, ExitOK, ""},
		{"only a gate", []engine.Step{&engine.Gate{StepName: "go"}, &fakeStep{name: "a", done: true}}, ExitOK, ""},
		{"drift", []engine.Step{&fakeStep{name: "a", done: true}, &fakeStep{name: "b"}, &fakeStep{name: "c"}}, ExitWouldChange, "2 steps would change something\n"},
		{"check fails", []engine.Step{&fakeStep{name: "a"}, &checkFailStep{fakeStep{name: "config"}}}, ExitFailed, "can't read the config"},
	} {
		systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "x", Steps: c.steps}}}}}}
		out, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "x", "--dry-run", "--exit-code")
		if ExitCode(err) != c.code || !strings.Contains(errOut, c.say) {
			t.Errorf("%s: exit %d (%v), want %d\nstdout:\n%s\nstderr:\n%s", c.name, ExitCode(err), err, c.code, out, errOut)
		}
		if c.code == ExitWouldChange && strings.Contains(errOut, "Error:") {
			t.Errorf("%s: drift is printed as an error:\n%s", c.name, errOut)
		}
		// Without --exit-code, a dry run that would change things exits 0.
		if c.code == ExitWouldChange {
			if _, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "x", "--dry-run"); err != nil {
				t.Errorf("%s without --exit-code: %v", c.name, err)
			}
		}
	}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "x", Steps: []engine.Step{&fakeStep{name: "a"}}}}}}}}
	if _, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "x", "--exit-code"); ExitCode(err) != ExitUsage {
		t.Errorf("--exit-code without --dry-run: %v", err)
	}
}

// The JSON end event says would-change, with exit code 5 and no error.
func TestDryRunExitCodeJSON(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "x", Steps: []engine.Step{&fakeStep{name: "a"}}}}}}}}
	out, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "s", "r", "x", "--dry-run", "--exit-code", "--output", "json")
	if ExitCode(err) != ExitWouldChange {
		t.Fatalf("exit %d: %v", ExitCode(err), err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var end map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &end); err != nil {
		t.Fatal(err)
	}
	if end["event"] != "end" || end["result"] != "would-change" || end["exit_code"] != float64(5) || end["error"] != nil {
		t.Errorf("end event: %v", end)
	}
}
