package sqlexec

import "testing"

func TestDoc(t *testing.T) {
	// Bind parameters show as placeholders, never their values.
	s := Grant("grant", nil, "app", "s3cret-arg")
	want := "check: SELECT 1 FROM pg_auth_members m\n" +
		"  JOIN pg_roles r ON r.oid = m.roleid\n" +
		"  JOIN pg_roles u ON u.oid = m.member\n" +
		"  WHERE r.rolname = $1 AND u.rolname = $2\n" +
		`apply: GRANT "app" TO "s3cret-arg"`
	if got := s.Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
	s = &Step{StepName: "x", CheckQuery: Query{SQL: "  SELECT 1 FROM t WHERE k = $1  ", Args: []any{"s3cret"}}, ApplyQuery: Query{SQL: "INSERT INTO t VALUES ($1)", Args: []any{"s3cret"}}}
	if got, want := s.Doc(), "check: SELECT 1 FROM t WHERE k = $1\napply: INSERT INTO t VALUES ($1)"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
	s = &Step{StepName: "x", ApplyQuery: Query{SQL: "VACUUM"}}
	if got, want := s.Doc(), "check: none, so apply always runs\napply: VACUUM"; got != want {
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
