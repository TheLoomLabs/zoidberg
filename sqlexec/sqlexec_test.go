package sqlexec

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestIdent(t *testing.T) {
	tests := []struct {
		parts []string
		want  string
	}{
		{[]string{"alice"}, `"alice"`},
		{[]string{"Alice"}, `"Alice"`},
		{[]string{`bad"; DROP ROLE x; --`}, `"bad""; DROP ROLE x; --"`},
		{[]string{"app", "users"}, `"app"."users"`},
	}
	for _, tt := range tests {
		if got := Ident(tt.parts...); got != tt.want {
			t.Errorf("Ident(%q) = %s, want %s", tt.parts, got, tt.want)
		}
	}
}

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
	stmt := "CREATE ROLE " + Ident("alice") + " LOGIN"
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
		ApplyQuery: Query{SQL: "CREATE ROLE " + Ident("alice")},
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

func TestOpenNeverLeaksPassword(t *testing.T) {
	const secret = "s3cr3t-pw"
	if _, err := Open("postgres://u:" + secret + "@localhost:notaport/db"); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("bad DSN: err = %v", err)
	}

	// A valid DSN for a server that isn't there: the error from the first
	// query must not carry the password either.
	db, err := Open("postgres://u:" + secret + "@127.0.0.1:1/db?connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = db.Exists(ctx, "SELECT 1")
	if err == nil {
		t.Fatal("want a connection error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("connection error leaks the password: %v", err)
	}
}

func TestLiteral(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", `'plain'`},
		{"", `''`},
		{"it's", `'it''s'`},
		{`back\slash`, ` E'back\\slash'`},
		{`\'`, ` E'\\'''`},
		{"'; DROP ROLE x; --", `'''; DROP ROLE x; --'`},
		{"žluť 日本", `'žluť 日本'`},
	}
	for _, tt := range tests {
		got, err := Literal(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("Literal(%q) = %s, %v; want %s", tt.in, got, err, tt.want)
		}
	}
	if _, err := Literal("a\x00b"); err == nil {
		t.Error("Literal with NUL: want error")
	}
}

func TestScramSHA256(t *testing.T) {
	v1, err := ScramSHA256("pencil")
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := ScramSHA256("pencil")
	parts := strings.Split(v1, "$")
	if len(parts) != 3 || parts[0] != "SCRAM-SHA-256" || !strings.HasPrefix(parts[1], "4096:") || strings.Count(parts[2], ":") != 1 {
		t.Errorf("verifier %q isn't SCRAM-SHA-256$<iter>:<salt>$<StoredKey>:<ServerKey>", v1)
	}
	if v1 == v2 {
		t.Error("two verifiers share a salt")
	}
	if strings.Contains(v1, "pencil") {
		t.Error("the verifier contains the password")
	}
	for _, bad := range []string{"žluť", "a\x00b"} {
		if _, err := ScramSHA256(bad); err == nil {
			t.Errorf("ScramSHA256(%q): want error", bad)
		}
	}
}

// Role and Grant pass names to the check as bind parameters and quote them
// in the statement; their check says done when the query finds a row.
func TestRoleAndGrant(t *testing.T) {
	hostile := `ops"; DROP ROLE x; --`
	for _, c := range []struct {
		step      *Step
		checkArgs []any
		apply     string
	}{
		{Role("ops-role", nil, hostile), []any{hostile}, `CREATE ROLE "ops""; DROP ROLE x; --" NOLOGIN`},
		{Grant("grant-ops", nil, hostile, "ada"), []any{hostile, "ada"}, `GRANT "ops""; DROP ROLE x; --" TO "ada"`},
	} {
		s := c.step
		for _, found := range []bool{true, false} {
			db := &Fake{Func: func(Call) (bool, error) { return found, nil }}
			s.Exec = db
			done, err := s.Check(t.Context(), nil)
			if err != nil || done != found {
				t.Errorf("%s: check with a row %v: done %v, err %v", s.Name(), found, done, err)
			}
			if call := db.Calls()[0]; !call.Exists || !slices.Equal(call.Args, c.checkArgs) || strings.Contains(call.SQL, "ada") {
				t.Errorf("%s: check call %+v; names must go as arguments", s.Name(), call)
			}
		}
		db := &Fake{}
		s.Exec = db
		if err := s.Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if got := db.Calls()[0].SQL; got != c.apply {
			t.Errorf("%s: apply ran %q, want %q", s.Name(), got, c.apply)
		}
		s.Exec = &Fake{Func: func(Call) (bool, error) { return false, errors.New("permission denied to create role") }}
		if err := s.Apply(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: failing apply: err = %v", s.Name(), err)
		}
	}
}

// Role and Grant say the statement they would run; a step built by hand
// says what its author set, or nothing.
func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		step *Step
		want string
	}{
		{Role("r", nil, `app"readers`), `run: CREATE ROLE "app""readers" NOLOGIN`},
		{Grant("g", nil, "readers", "alice"), `run: GRANT "readers" TO "alice"`},
		{&Step{StepName: "s", ApplyQuery: Query{SQL: "SELECT 1"}}, ""},
		{&Step{StepName: "s", Change: "vacuum the table"}, "vacuum the table"},
	} {
		got, err := c.step.Describe(t.Context(), nil)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.step.StepName, got, err, c.want)
		}
	}
}
