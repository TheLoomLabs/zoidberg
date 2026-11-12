package main

import (
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// run runs pgops with env and a fake database, and returns its output,
// whether it connected, and its error.
func run(t *testing.T, env map[string]string, fake *sqlexec.Fake, args ...string) (string, bool, error) {
	t.Helper()
	connected := false
	connect := func(string) (sqlexec.Executor, error) {
		connected = true
		return fake, nil
	}
	root := newTool(func(k string) string { return env[k] }, connect)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", t.TempDir()}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), connected, err
}

func TestConfigShowHidesPassword(t *testing.T) {
	tests := []struct{ dsn, want string }{
		{"postgres://admin:s3cret@db.example:6432/app", "connection=admin@db.example:6432/app\n"},
		{"host=db.example user=admin password=s3cret dbname=app", "connection=admin@db.example:5432/app\n"},
		{"", "connection=not set (PGOPS_DSN)\n"},
		{"postgres://admin:s3cret@db.example:notaport/app", "connection=invalid (PGOPS_DSN)\n"},
	}
	for _, tt := range tests {
		out, _, err := run(t, map[string]string{dsnEnv: tt.dsn}, nil, "postgres", "config", "show")
		if err != nil || out != tt.want {
			t.Errorf("dsn %q: config show = %q, %v; want %q", tt.dsn, out, err, tt.want)
		}
	}
}

func TestMissingSettingsFailBeforeConnecting(t *testing.T) {
	dsn := map[string]string{dsnEnv: "postgres://u@h/db"}
	tests := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no DSN", nil, []string{"role", "create", "--name", "app"}, "set PGOPS_DSN to the server's connection string"},
		{"long name", dsn, []string{"role", "create", "--name", strings.Repeat("r", 64)}, "longer than PostgreSQL's 63-byte limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, connected, err := run(t, tt.env, &sqlexec.Fake{}, append([]string{"postgres"}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if connected {
				t.Error("connected before the settings were valid")
			}
		})
	}
}

// TestUserCreateSQL checks the statements user create sends, with a role
// that exists and a user that doesn't.
func TestUserCreateSQL(t *testing.T) {
	fake := &sqlexec.Fake{Func: groupRoleOnly}
	env := map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: "it's s3cret"}
	out, _, err := run(t, env, fake, "postgres", "user", "create", "--name", "Alice", "--role", "app")
	if err != nil {
		t.Fatal(err)
	}
	var execs []string
	for _, c := range fake.Calls() {
		if !c.Exists {
			execs = append(execs, c.SQL)
		}
	}
	if len(execs) != 2 ||
		!strings.HasPrefix(execs[0], `CREATE ROLE "Alice" LOGIN PASSWORD 'SCRAM-SHA-256$4096:`) ||
		execs[1] != `GRANT "app" TO "Alice"` {
		t.Errorf("statements:\n%s", strings.Join(execs, "\n"))
	}
	if strings.Contains(strings.Join(execs, "\n")+out, "s3cret") {
		t.Errorf("the password reached the server or the output:\n%s\n%s", strings.Join(execs, "\n"), out)
	}
}

// TestUserPasswordOnlyWhenCreating: the password is needed only when the
// user is actually created, and a bad one fails before any statement runs.
func TestUserPasswordOnlyWhenCreating(t *testing.T) {
	args := []string{"postgres", "user", "create", "--name", "alice", "--role", "app"}
	for _, tt := range []struct{ name, password, want string }{
		{"no password", "", "set PGOPS_PASSWORD to the new user's password"},
		{"non-ASCII", "žluť", "ASCII passwords without NUL only"},
		{"NUL", "a\x00b", "ASCII passwords without NUL only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &sqlexec.Fake{Func: groupRoleOnly}
			env := map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: tt.password}
			_, _, err := run(t, env, fake, args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			for _, c := range fake.Calls() {
				if !c.Exists {
					t.Errorf("ran %q", c.SQL)
				}
			}
		})
	}

	// A dry run doesn't need the password.
	fake := &sqlexec.Fake{Func: groupRoleOnly}
	out, _, err := run(t, map[string]string{dsnEnv: "postgres://u@h/db"}, fake, append(args, "--dry-run")...)
	if want := "with name=alice role=app\nwould-skip  require-role\nwould-apply create-user\nwould-apply grant-role\n"; err != nil || out != want {
		t.Errorf("dry run without a password = %q, %v; want %q", out, err, want)
	}
}

// groupRoleOnly answers checks as if the group role "app" exists and nothing
// else does.
func groupRoleOnly(c sqlexec.Call) (bool, error) {
	return c.Exists && len(c.Args) == 1 && c.Args[0] == "app", nil
}

func TestRequireRoleMessages(t *testing.T) {
	tests := []struct {
		name   string
		exists func(c sqlexec.Call) bool
		want   string
	}{
		{"missing", func(sqlexec.Call) bool { return false },
			`group role "app" doesn't exist; create it first with: pgops postgres role create --name app`},
		{"login role", func(c sqlexec.Call) bool { return !strings.Contains(c.SQL, "NOT rolcanlogin") },
			`role "app" is a login role, not a group role`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &sqlexec.Fake{Func: func(c sqlexec.Call) (bool, error) { return c.Exists && tt.exists(c), nil }}
			env := map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: "pw"}
			_, _, err := run(t, env, fake, "postgres", "user", "create", "--name", "alice", "--role", "app")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			for _, c := range fake.Calls() {
				if !c.Exists {
					t.Errorf("ran %q", c.SQL)
				}
			}
		})
	}
}

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/postgres docs > examples/postgres/DOCS.md
//
// It runs with a DSN that holds a password, as a user would: the docs must
// be the same without one, and must not show it.
func TestDocs(t *testing.T) {
	for _, env := range []map[string]string{nil, {dsnEnv: "postgres://admin:s3cret@db.example/app"}} {
		_, connected, err := run(t, env, &sqlexec.Fake{}, "docs", "--check", "DOCS.md")
		if err != nil {
			t.Errorf("env %v: %v", env, err)
		}
		if connected {
			t.Errorf("env %v: docs connected to the database", env)
		}
	}
}
