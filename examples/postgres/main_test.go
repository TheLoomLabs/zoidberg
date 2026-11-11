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
		{"no password", dsn, []string{"user", "create", "--name", "alice", "--role", "app"}, "set PGOPS_PASSWORD to the new user's password"},
		{"long name", dsn, []string{"role", "create", "--name", strings.Repeat("r", 64)}, "longer than PostgreSQL's 63-byte limit"},
		{"NUL in password", map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: "a\x00b"}, []string{"user", "create", "--name", "alice", "--role", "app"}, "NUL"},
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
	fake := &sqlexec.Fake{Func: func(c sqlexec.Call) (bool, error) {
		return c.Exists && strings.Contains(c.SQL, "NOT rolcanlogin"), nil // only the group role exists
	}}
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
	want := []string{`CREATE ROLE "Alice" LOGIN PASSWORD 'it''s s3cret'`, `GRANT "app" TO "Alice"`}
	if strings.Join(execs, "\n") != strings.Join(want, "\n") {
		t.Errorf("statements:\n%s\nwant:\n%s", strings.Join(execs, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(out, "s3cret") {
		t.Errorf("output shows the password: %s", out)
	}
}
