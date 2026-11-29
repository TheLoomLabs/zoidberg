package sshexec

import (
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestLint(t *testing.T) {
	for _, tc := range []struct {
		name string
		step *Step
		want string // the rule, or "" for none
	}{
		{"a check and an apply", &Step{CheckCommand: "test -f /x", ApplyCommand: "touch /x"}, ""},
		{"no check", &Step{ApplyCommand: "touch /x"}, engine.RuleNoCheck},
		{"a blank check", &Step{CheckCommand: "  ", ApplyCommand: "touch /x"}, engine.RuleNoCheck},
		{"the check is the apply", &Step{CheckCommand: "touch /x", ApplyCommand: "touch /x "}, engine.RuleCheckIsApply},
	} {
		tc.step.StepName = "s"
		got := tc.step.Lint()
		switch {
		case tc.want == "" && len(got) != 0, tc.want != "" && (len(got) != 1 || got[0].Rule != tc.want):
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
}
