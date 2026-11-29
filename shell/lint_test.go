package shell

import (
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
		got := rules(tc.step.Lint())
		if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// It is what lint sees through engine.LintOf.
	if got := engine.LintOf(&Step{StepName: "s", ApplyArgv: []string{"x"}}); len(got) != 1 {
		t.Errorf("LintOf: %v", got)
	}
}
