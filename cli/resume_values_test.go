package cli

import (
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
