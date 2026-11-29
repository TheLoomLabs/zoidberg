package shell

import (
	"context"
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
