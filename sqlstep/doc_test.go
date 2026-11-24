package sqlstep

import "testing"

func TestDoc(t *testing.T) {
	// Bind parameters show as placeholders, never their values.
	s := &Step{StepName: "x", CheckQuery: Query{SQL: "  SELECT 1 FROM t WHERE k = $1  ", Args: []any{"s3cret"}}, ApplyQuery: Query{SQL: "INSERT INTO t VALUES ($1)", Args: []any{"s3cret"}}}
	if got, want := s.Doc(), "check: SELECT 1 FROM t WHERE k = $1\napply: INSERT INTO t VALUES ($1)"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
	s = &Step{StepName: "x", ApplyQuery: Query{SQL: "VACUUM"}}
	if got, want := s.Doc(), "check: none, so apply always runs\napply: VACUUM"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
	s = &Step{StepName: "x", CheckQuery: Query{SQL: "SELECT 1 FROM a\n\t\tJOIN b ON 1=1"}, ApplyQuery: Query{SQL: "SELECT ?"}}
	if got, want := s.Doc(), "check: SELECT 1 FROM a\n  JOIN b ON 1=1\napply: SELECT ?"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
}

func TestSQLText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT 1", "SELECT 1"},
		{"SELECT 1\n\t\tFROM t\n\t\t\tWHERE x", "SELECT 1\n  FROM t\n  \tWHERE x"},
		{"\n  SELECT 1\n    FROM t\n  WHERE x\n", "SELECT 1\n    FROM t\n  WHERE x"},
		{"SELECT 1\n\n\t\tFROM t\n\t\t\n\t\tWHERE x", "SELECT 1\n\n  FROM t\n\n  WHERE x"},
	} {
		if got := sqlText(c.in); got != c.want {
			t.Errorf("sqlText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
