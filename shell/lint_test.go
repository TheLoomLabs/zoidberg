package shell

import (
	"context"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func rules(fs []engine.Finding) []string {
	var r []string
	for _, f := range fs {
		r = append(r, f.Rule)
	}
	return r
}

func TestLint(t *testing.T) {
	for _, tc := range []struct {
		name string
		step *Step
		want []string
	}{
		{"a check and an apply", &Step{CheckArgv: []string{"test", "-f", "/x"}, ApplyArgv: []string{"touch", "/x"}}, nil},
		{"the same command with other arguments", &Step{CheckArgv: []string{"ls", "/x"}, ApplyArgv: []string{"ls", "/y"}}, nil},
		{"no check", &Step{ApplyArgv: []string{"touch", "/x"}}, []string{engine.RuleNoCheck}},
		{"an empty check", &Step{CheckArgv: []string{}, ApplyArgv: []string{"touch", "/x"}}, []string{engine.RuleNoCheck}},
		{"the check is the apply", &Step{CheckArgv: []string{"touch", "/x"}, ApplyArgv: []string{"touch", "/x"}}, []string{engine.RuleCheckIsApply}},
	} {
		tc.step.StepName = "s"
		got := rules(engine.LintOf(tc.step))
		if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A step of your own that embeds a ready-made one and has its own Check and
// Apply isn't judged by the fields it no longer uses.
type embeds struct{ *Step }

func (embeds) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (embeds) Apply(context.Context, *engine.Env) error         { return nil }

func TestLintLeavesAnEmbeddingStepAlone(t *testing.T) {
	mine := embeds{&Step{StepName: "mine"}} // the embedded step has no check, and isn't what runs
	if got := engine.LintOf(mine); len(got) != 0 {
		t.Errorf("an embedding step: %v", got)
	}
	if got := engine.LintOf(engine.Purpose(mine, "why")); len(got) != 0 {
		t.Errorf("an embedding step with a purpose: %v", got)
	}
	if got := engine.LintOf(mine.Step); len(got) != 1 {
		t.Errorf("the ready-made step itself: %v", got)
	}
}

// A step made from a script (it has From) is told to fill in its Check, the field next to its
// command; a step written by hand is told what it always was.
func TestLintNoCheckNamesTheFieldTheStepHas(t *testing.T) {
	imported := &Step{StepName: "s", ApplyArgv: []string{"bash", "-c", "x"}, From: "deploy.sh line 9"}
	got := engine.LintOf(imported)
	if len(got) != 1 || got[0].Rule != engine.RuleNoCheck || !strings.Contains(got[0].Message, "fill in the step's Check, next to its command") {
		t.Errorf("a step from a script: %+v", got)
	}
	// From is a public field: a step written by hand that sets it is told its own field as well.
	if !strings.Contains(got[0].Message, "CheckArgv") {
		t.Errorf("a step written by hand with From is not told CheckArgv: %q", got[0].Message)
	}
	by := &Step{StepName: "s", ApplyArgv: []string{"touch", "/x"}}
	if got := engine.LintOf(by); len(got) != 1 || !strings.Contains(got[0].Message, "CheckArgv is empty") {
		t.Errorf("a step written by hand: %+v", got)
	}
	withCheck := &Step{StepName: "s", CheckArgv: []string{"test", "-d", "/x"}, ApplyArgv: []string{"mkdir", "/x"}, From: "deploy.sh line 9"}
	if got := engine.LintOf(withCheck); len(got) != 0 {
		t.Errorf("a step from a script with its check: %+v", got)
	}
}
