package sqlstep

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestStepCheck(t *testing.T) {
	broken := errors.New("connection refused")
	tests := []struct {
		name     string
		check    Query
		exists   bool
		err      error
		wantDone bool
		wantErr  error
		wantCall bool
	}{
		{"row means done", Query{SQL: "SELECT 1 FROM pg_roles WHERE rolname = $1", Args: []any{"alice"}}, true, nil, true, nil, true},
		{"no row means not done", Query{SQL: "SELECT 1", Args: nil}, false, nil, false, nil, true},
		{"error fails", Query{SQL: "SELECT 1"}, false, broken, false, broken, true},
		{"no check is never done", Query{}, false, nil, false, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &Fake{Func: func(Call) (bool, error) { return tt.exists, tt.err }}
			s := &Step{StepName: "s", CheckQuery: tt.check, Exec: fake}
			done, err := s.Check(t.Context(), &engine.Env{})
			if done != tt.wantDone || !errors.Is(err, tt.wantErr) {
				t.Fatalf("Check = %v, %v; want %v, %v", done, err, tt.wantDone, tt.wantErr)
			}
			calls := fake.Calls()
			if !tt.wantCall {
				if len(calls) != 0 {
					t.Errorf("calls = %v, want none", calls)
				}
				return
			}
			if len(calls) != 1 || !calls[0].Exists || calls[0].SQL != tt.check.SQL || !slices.Equal(calls[0].Args, tt.check.Args) {
				t.Errorf("calls = %+v, want one Exists of %+v", calls, tt.check)
			}
		})
	}
}

func TestStepApply(t *testing.T) {
	fake := &Fake{}
	stmt := `CREATE ROLE "alice" LOGIN`
	s := &Step{StepName: "s", ApplyQuery: Query{SQL: stmt}, Exec: fake}
	if err := s.Apply(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	if calls := fake.Calls(); len(calls) != 1 || calls[0].Exists || calls[0].SQL != stmt {
		t.Errorf("calls = %+v", calls)
	}

	for _, s := range []*Step{{StepName: "no stmt", Exec: fake}, {StepName: "no exec", ApplyQuery: Query{SQL: "SELECT 1"}}} {
		if err := s.Apply(t.Context(), nil); err == nil {
			t.Errorf("%s: want error", s.StepName)
		}
	}
	if _, err := (&Step{StepName: "no exec", CheckQuery: Query{SQL: "SELECT 1"}}).Check(t.Context(), nil); err == nil {
		t.Error("check without executor: want error")
	}
}

// TestStepThroughRunner runs fake SQL steps through the engine: the role
// step is applied once, then skipped.
func TestStepThroughRunner(t *testing.T) {
	created := false
	fake := &Fake{Func: func(c Call) (bool, error) {
		if c.Exists {
			return created, nil
		}
		created = true
		return false, nil
	}}
	step := &Step{
		StepName:   "role",
		CheckQuery: Query{SQL: "SELECT 1 FROM pg_roles WHERE rolname = $1", Args: []any{"alice"}},
		ApplyQuery: Query{SQL: `CREATE ROLE "alice"`},
		Exec:       fake,
	}
	for i, want := range []string{"applied     role\n", "skipped     role\n"} {
		var out strings.Builder
		if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("run %d = %q, want %q", i, out.String(), want)
		}
	}
}

// A step built by hand says what its author set for a dry run, or nothing.
func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		step *Step
		want string
	}{
		{&Step{StepName: "s", ApplyQuery: Query{SQL: "SELECT 1"}}, ""},
		{&Step{StepName: "s", Change: "vacuum the table"}, "vacuum the table"},
	} {
		got, err := c.step.Describe(t.Context(), nil)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.step.StepName, got, err, c.want)
		}
	}
}
