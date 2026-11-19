package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"

	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// run runs pgops with env and a fake database, and returns its output,
// whether it connected, and its error. env: references resolve from env;
// other references fail, so a unit test never reads the Keychain or op.
func run(t *testing.T, env map[string]string, fake *sqlexec.Fake, args ...string) (string, bool, error) {
	t.Helper()
	secrets := &secret.Local{
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		Exec: &shell.Fake{Func: func(argv []string) ([]byte, []byte, error) {
			return nil, nil, errors.New("unit tests run no commands")
		}},
	}
	out, dsn, err := runWith(t, env, secrets, fake, args...)
	return out, dsn != nil, err
}

// runWith is run with its own secrets. It returns the DSN pgops connected
// with, or nil if it didn't connect.
func runWith(t *testing.T, env map[string]string, secrets secret.Resolver, fake *sqlexec.Fake, args ...string) (string, *string, error) {
	t.Helper()
	var connected *string
	connect := func(dsn string) (sqlexec.Executor, error) {
		connected = &dsn
		return fake, nil
	}
	// No targets file but the one a test names with --config.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := newTool(func(k string) string { return env[k] }, secrets, connect)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", t.TempDir()}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), connected, err
}

// TestTarget: a target's dsn secret is resolved when a step connects, and
// so is --dsn, over PGOPS_DSN; --dsn takes a reference, never a connection
// string.
func TestTarget(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(cfg, []byte(`{"targets": {
		"staging": {"secrets": {"dsn": "keychain:pgops/staging"}},
		"prod": {"confirm": true, "secrets": {"dsn": "keychain:pgops/prod"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{dsnEnv: "postgres://u:envs3cret@env/db"}
	secrets := secret.Fake{
		"keychain:pgops/staging": "postgres://u:s3cret@staging/db",
		"keychain:pgops/prod":    "postgres://u:s3cret@prod/db",
		"keychain:pgops/other":   "postgres://u:s3cret@other/db",
	}
	tests := []struct {
		name    string
		args    []string
		want    string // the DSN it connects with
		wantOut string
	}{
		{"target", []string{"--target", "staging"}, "postgres://u:s3cret@staging/db",
			"with dsn=keychain:pgops/staging name=app\non target staging\napplied     create-role\n"},
		{"confirm", []string{"--target", "prod", "--yes"}, "postgres://u:s3cret@prod/db",
			"with dsn=keychain:pgops/prod name=app\non target prod\nconfirmed   target prod\napplied     create-role\n"},
		{"--dsn", []string{"--dsn", "keychain:pgops/other"}, "postgres://u:s3cret@other/db",
			"with dsn=keychain:pgops/other name=app\napplied     create-role\n"},
		{"PGOPS_DSN", nil, "postgres://u:envs3cret@env/db", "with dsn=\"\" name=app\napplied     create-role\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"--config", cfg, "postgres", "role", "create", "--name", "app"}, tt.args...)
			out, dsn, err := runWith(t, env, secrets, &sqlexec.Fake{}, args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if dsn == nil || *dsn != tt.want {
				t.Errorf("connected with %v, want %s", dsn, tt.want)
			}
			if out != tt.wantOut {
				t.Errorf("output:\n%s\nwant:\n%s", out, tt.wantOut)
			}
		})
	}

	// Nobody can answer prod's question: the run stops at it, exit 3,
	// without building the plan, so it resolves no secret and doesn't
	// connect.
	resolved := 0
	counting := resolverFunc(func(ctx context.Context, ref string) (string, error) {
		resolved++
		return secrets.Resolve(ctx, ref)
	})
	out, connected, err := runWith(t, env, counting, &sqlexec.Fake{}, "--config", cfg, "--target", "prod", "postgres", "role", "create", "--name", "app", "--non-interactive")
	if cli.ExitCode(err) != cli.ExitNeedsPerson || resolved != 0 || connected != nil {
		t.Errorf("prod without a person: err %v, %d secrets resolved, connected %v\n%s", err, resolved, connected, out)
	}

	// A connection string as --dsn is refused before anything runs, and
	// not shown.
	out, dsn, err := runWith(t, env, secrets, &sqlexec.Fake{}, "postgres", "role", "create", "--name", "app", "--dsn", "postgres://u:s3cret@x/db")
	want := "--dsn: use a secret reference to the connection string, such as keychain:pgops/prod, not the string itself"
	if err == nil || err.Error() != want || cli.ExitCode(err) != cli.ExitUsage || dsn != nil {
		t.Errorf("err = %v, want %q; connected %v", err, want, dsn)
	}
	if strings.Contains(out+err.Error(), "s3cret") {
		t.Errorf("shows the connection string:\n%s", out)
	}
}

// TestReferences: PGOPS_DSN_REF and PGOPS_PASSWORD_REF hold references,
// which are resolved when a step needs them.
func TestReferences(t *testing.T) {
	env := map[string]string{
		dsnEnv + "_REF": "keychain:pgops/dsn", passwordEnv + "_REF": "op://Ops/alice/password",
	}
	secrets := secret.Fake{"keychain:pgops/dsn": "postgres://u:dbs3cret@h/db", "op://Ops/alice/password": "it's s3cret"}
	fake := &sqlexec.Fake{Func: groupRoleOnly}
	out, dsn, err := runWith(t, env, secrets, fake, "postgres", "user", "create", "--name", "alice", "--role", "app")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if dsn == nil || *dsn != "postgres://u:dbs3cret@h/db" {
		t.Errorf("connected with %v, want the resolved DSN", dsn)
	}
	var execs []string
	for _, c := range fake.Calls() {
		if !c.Exists {
			execs = append(execs, c.SQL)
		}
	}
	if len(execs) != 2 || !strings.HasPrefix(execs[0], `CREATE ROLE "alice" LOGIN PASSWORD 'SCRAM-SHA-256$4096:`) {
		t.Errorf("statements:\n%s", strings.Join(execs, "\n"))
	}
	if all := strings.Join(execs, "\n") + out; strings.Contains(all, "s3cret") {
		t.Errorf("a secret reached the server or the output:\n%s", all)
	}

}

// TestPlainValuesAreLiteral: PGOPS_DSN and PGOPS_PASSWORD are never read as
// references, even when they look like one.
func TestPlainValuesAreLiteral(t *testing.T) {
	never := resolverFunc(func(_ context.Context, ref string) (string, error) {
		t.Errorf("resolved %s", ref)
		return "", errors.New("not here")
	})
	env := map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: "op://really/my/password"}
	fake := &sqlexec.Fake{Func: groupRoleOnly}
	out, _, err := runWith(t, env, never, fake, "postgres", "user", "create", "--name", "alice", "--role", "app")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	created := false
	for _, c := range fake.Calls() {
		created = created || strings.HasPrefix(c.SQL, `CREATE ROLE "alice" LOGIN PASSWORD 'SCRAM-SHA-256$`)
	}
	if !created {
		t.Errorf("alice wasn't created: %v", fake.Calls())
	}
}

func TestReferenceErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"password", map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv + "_REF": "env:NEW_PASSWORD"},
			"PGOPS_PASSWORD_REF: env:NEW_PASSWORD: the variable is not set"},
		{"DSN", map[string]string{dsnEnv + "_REF": "env:DSN", passwordEnv: "pw"}, "PGOPS_DSN_REF: env:DSN: the variable is not set"},
		{"keychain", map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv + "_REF": "keychain:pgops/alice"},
			"PGOPS_PASSWORD_REF: keychain:pgops/alice: unit tests run no commands"},
		{"not a reference", map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv + "_REF": "hunter2"},
			"PGOPS_PASSWORD_REF: not a secret reference"},
		{"both passwords", map[string]string{dsnEnv: "postgres://u@h/db", passwordEnv: "hunter2", passwordEnv + "_REF": "env:X"},
			"set PGOPS_PASSWORD or PGOPS_PASSWORD_REF, not both"},
		{"both DSNs", map[string]string{dsnEnv: "postgres://u:hunter2@h/db", dsnEnv + "_REF": "env:X"},
			"set PGOPS_DSN or PGOPS_DSN_REF, not both"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS != "darwin" && tt.name == "keychain" {
				t.Skip("macOS only")
			}
			fake := &sqlexec.Fake{Func: groupRoleOnly}
			_, _, err := run(t, tt.env, fake, "postgres", "user", "create", "--name", "alice", "--role", "app")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error shows a value: %v", err)
			}
			for _, c := range fake.Calls() {
				if !c.Exists {
					t.Errorf("ran %q", c.SQL)
				}
			}
		})
	}
}

// TestNoResolveWithoutSteps: docs, config show, --help and a dry run that
// doesn't create the user never resolve a reference, so they never prompt.
func TestNoResolveWithoutSteps(t *testing.T) {
	env := map[string]string{dsnEnv + "_REF": "keychain:pgops/dsn", passwordEnv + "_REF": "op://Ops/alice/password"}
	never := resolverFunc(func(_ context.Context, ref string) (string, error) {
		t.Errorf("resolved %s", ref)
		return "", errors.New("not here")
	})
	for _, args := range [][]string{
		{"docs"}, {"--help"}, {"postgres", "--help"}, {"postgres", "user", "create", "--help"},
	} {
		if _, _, err := runWith(t, env, never, &sqlexec.Fake{}, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	out, _, err := runWith(t, env, never, &sqlexec.Fake{}, "postgres", "config", "show")
	if err != nil || out != "connection=keychain:pgops/dsn (PGOPS_DSN_REF)\n" {
		t.Errorf("config show = %q, %v", out, err)
	}
	// The DSN is resolved to check the server, the password isn't.
	secrets := secret.Fake{"keychain:pgops/dsn": "postgres://u@h/db"}
	if out, _, err := runWith(t, env, secrets, &sqlexec.Fake{Func: groupRoleOnly},
		"postgres", "user", "create", "--name", "alice", "--role", "app", "--dry-run"); err != nil {
		t.Errorf("dry run: %v\n%s", err, out)
	}
}

type resolverFunc func(context.Context, string) (string, error)

func (f resolverFunc) Resolve(ctx context.Context, ref string) (string, error) { return f(ctx, ref) }

func TestConfigShowHidesPassword(t *testing.T) {
	tests := []struct{ dsn, want string }{
		{"postgres://admin:s3cret@db.example:6432/app", "connection=admin@db.example:6432/app\n"},
		{"host=db.example user=admin password=s3cret dbname=app", "connection=admin@db.example:5432/app\n"},
		{"", "connection=not set (PGOPS_DSN or PGOPS_DSN_REF)\n"},
		{"postgres://admin:s3cret@db.example:notaport/app", "connection=invalid (PGOPS_DSN)\n"},
	}
	for _, tt := range tests {
		out, _, err := run(t, map[string]string{dsnEnv: tt.dsn}, nil, "postgres", "config", "show")
		if err != nil || out != tt.want {
			t.Errorf("dsn %q: config show = %q, %v; want %q", tt.dsn, out, err, tt.want)
		}
	}
	refs := []struct{ ref, want string }{
		{"keychain:pgops/dsn", "connection=keychain:pgops/dsn (PGOPS_DSN_REF)\n"},
		// A DSN in the wrong variable isn't shown.
		{"postgres://admin:s3cret@db.example/app", "connection=not a secret reference (PGOPS_DSN_REF)\n"},
	}
	for _, tt := range refs {
		out, _, err := run(t, map[string]string{dsnEnv + "_REF": tt.ref}, nil, "postgres", "config", "show")
		if err != nil || out != tt.want {
			t.Errorf("ref %q: config show = %q, %v; want %q", tt.ref, out, err, tt.want)
		}
	}
	out, _, err := run(t, map[string]string{dsnEnv: "postgres://admin:s3cret@h/db", dsnEnv + "_REF": "env:X"}, nil, "postgres", "config", "show")
	if want := "connection=both PGOPS_DSN and PGOPS_DSN_REF are set\n"; err != nil || out != want {
		t.Errorf("both set: config show = %q, %v; want %q", out, err, want)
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
		{"long name", dsn, []string{"role", "create", "--name", strings.Repeat("r", 64)}, `--name: "` + strings.Repeat("r", 64) + `" is longer than PostgreSQL's 63-byte limit`},
		{"long role", dsn, []string{"user", "create", "--name", "app", "--role", strings.Repeat("r", 64)}, "--role: "},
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
	if want := "with dsn=\"\" name=alice role=app\nwould-skip  require-role\nwould-apply create-user\n" +
		"    create login role \"alice\", with the password from PGOPS_PASSWORD (not shown)\nwould-apply grant-role\n    run: GRANT \"app\" TO \"alice\"\n"; err != nil || out != want {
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
