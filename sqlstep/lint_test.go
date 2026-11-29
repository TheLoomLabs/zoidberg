package sqlstep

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
		{"a check and an apply", &Step{CheckQuery: Query{SQL: "SELECT 1 FROM roles WHERE name = $1", Args: []any{"app"}}, ApplyQuery: Query{SQL: "CREATE ROLE app"}}, ""},
		{"the same statement for other values", &Step{CheckQuery: Query{SQL: "SELECT $1", Args: []any{1}}, ApplyQuery: Query{SQL: "SELECT $1", Args: []any{2}}}, ""},
		{"no check", &Step{ApplyQuery: Query{SQL: "CREATE ROLE app"}}, engine.RuleNoCheck},
		{"a blank check", &Step{CheckQuery: Query{SQL: " \n"}, ApplyQuery: Query{SQL: "CREATE ROLE app"}}, engine.RuleNoCheck},
		{"the check is the apply", &Step{CheckQuery: Query{SQL: "DELETE FROM t", Args: []any{1}}, ApplyQuery: Query{SQL: " DELETE FROM t\n", Args: []any{1}}}, engine.RuleCheckIsApply},
	} {
		tc.step.StepName = "s"
		got := tc.step.Lint()
		switch {
		case tc.want == "" && len(got) != 0, tc.want != "" && (len(got) != 1 || got[0].Rule != tc.want):
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
}
