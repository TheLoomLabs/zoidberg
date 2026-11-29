package engine

import (
	"testing"
	"time"
)

// linted is a step that says one thing is wrong with it.
type linted struct{ fakeStep }

func (linted) Lint() []Finding { return []Finding{{Rule: RuleNoCheck, Message: "no check"}} }

func TestLintOf(t *testing.T) {
	if got := LintOf(&fakeStep{name: "plain"}); len(got) != 0 {
		t.Errorf("a step that isn't a Linter: %v", got)
	}
	want := []Finding{{Rule: RuleNoCheck, Message: "no check"}}
	s := &linted{fakeStep{name: "x"}}
	if got := LintOf(s); len(got) != 1 || got[0] != want[0] {
		t.Errorf("LintOf = %v", got)
	}
	// Limit and Purpose, in either order, and both, speak for the step they wrap.
	for name, wrapped := range map[string]Step{
		"limit":         Limit(s, Limits{Timeout: time.Second}),
		"purpose":       Purpose(s, "why"),
		"limit+purpose": Purpose(Limit(s, Limits{Timeout: time.Second}), "why"),
		"purpose+limit": Limit(Purpose(s, "why"), Limits{Timeout: time.Second}),
	} {
		if got := LintOf(wrapped); len(got) != 1 || got[0] != want[0] {
			t.Errorf("%s: LintOf = %v, want %v", name, got, want)
		}
	}
	// A wrapped step that isn't a Linter still says nothing.
	if got := LintOf(Purpose(&fakeStep{name: "plain"}, "why")); len(got) != 0 {
		t.Errorf("a wrapped plain step: %v", got)
	}
}
