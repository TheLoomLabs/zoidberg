//go:build integration

// Integration tests that drive pgops commands against a real PostgreSQL
// server. Run them with:
//
//	go test -tags integration ./examples/postgres/
package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/pgtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// server is a test PostgreSQL server plus a pgops state directory.
type server struct {
	t        *testing.T
	port     int
	stateDir string
	admin    *sqlexec.DB
	// keychain, if set, is the keychain file keychain: references read.
	keychain string
	// passwordRef, if set, is PGOPS_PASSWORD_REF.
	passwordRef string
	// config, if set, is the targets file, and PGOPS_DSN is left unset:
	// PGOPS_TEST_DSN holds the admin's connection string instead.
	config string
}

func newServer(t *testing.T) *server {
	port := pgtest.Start(t)
	admin, err := sqlexec.Open(pgtest.DSN(port, pgtest.Admin, pgtest.Admin))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	return &server{t: t, port: port, stateDir: t.TempDir(), admin: admin}
}

// pgops runs one pgops command as the admin, with password as
// PGOPS_PASSWORD. wrap, if not nil, wraps the executor the command uses.
// env: references resolve from the variables here; PGOPS_TEST_PASSWORD
// holds pw.
func (s *server) pgops(password string, wrap func(sqlexec.Executor) sqlexec.Executor, args ...string) (string, error) {
	s.t.Helper()
	env := map[string]string{dsnEnv: pgtest.DSN(s.port, pgtest.Admin, pgtest.Admin), passwordEnv: password, passwordEnv + "_REF": s.passwordRef, "PGOPS_TEST_PASSWORD": pw}
	s.t.Setenv("XDG_CONFIG_HOME", s.t.TempDir())
	if s.config != "" {
		env["PGOPS_TEST_DSN"], env[dsnEnv] = env[dsnEnv], ""
		args = append([]string{"--config", s.config}, args...)
	}
	secrets := &secret.Local{
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		Keychain:  s.keychain,
	}
	connect := func(dsn string) (sqlexec.Executor, error) {
		db, err := sqlexec.Open(dsn)
		if err != nil {
			return nil, err
		}
		s.t.Cleanup(func() { db.Close() })
		if wrap != nil {
			return wrap(db), nil
		}
		return db, nil
	}
	root := newTool(func(k string) string { return env[k] }, secrets, connect)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", s.stateDir}, args...))
	err := root.ExecuteContext(s.t.Context())
	return out.String(), err
}

// must runs pgops and fails the test unless output is exactly want.
func (s *server) must(want, password string, args ...string) {
	s.t.Helper()
	out, err := s.pgops(password, nil, args...)
	if err != nil {
		s.t.Fatalf("pgops %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	if out != want {
		s.t.Errorf("pgops %s:\n%s\nwant:\n%s", strings.Join(args, " "), out, want)
	}
}

// exists reports whether query returns a row, run as the admin.
func (s *server) exists(query string, args ...any) bool {
	s.t.Helper()
	ok, err := s.admin.Exists(s.t.Context(), query, args...)
	if err != nil {
		s.t.Fatal(err)
	}
	return ok
}

// canLogIn reports whether user can log in with password and is a member of
// role.
func (s *server) canLogIn(user, password, role string) bool {
	s.t.Helper()
	db, err := sqlexec.Open(pgtest.DSN(s.port, user, password))
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	ok, err := db.Exists(s.t.Context(), "SELECT 1 WHERE current_user = $1 AND pg_has_role(current_user, $2, 'MEMBER')", user, role)
	if err != nil {
		s.t.Logf("log in as %q: %v", user, err)
		return false
	}
	return ok
}

const pw = "correct horse battery staple"

func TestRolesUsersExtensions(t *testing.T) {
	s := newServer(t)

	// Dry runs show the plan and change nothing on the server.
	s.must("with dsn=\"\" name=app\nwould-apply create-role\n    run: CREATE ROLE \"app\" NOLOGIN\n", "", "postgres", "role", "create", "--name", "app", "--dry-run")
	s.must("with dsn=\"\" name=pgcrypto\nwould-apply create-extension\n", "", "postgres", "extension", "enable", "--name", "pgcrypto", "--dry-run")
	if s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'app'") || s.exists("SELECT 1 FROM pg_extension WHERE extname = 'pgcrypto'") {
		t.Fatal("a dry run changed the server")
	}

	s.must("with dsn=\"\" name=app\napplied     create-role\n", "", "postgres", "role", "create", "--name", "app")
	s.must("with dsn=\"\" name=alice role=app\nskipped     require-role\napplied     create-user\napplied     grant-role\n",
		pw, "postgres", "user", "create", "--name", "alice", "--role", "app")
	s.must("with dsn=\"\" name=pgcrypto\napplied     create-extension\n", "", "postgres", "extension", "enable", "--name", "pgcrypto")

	// A dry run of a user that would be created leaves it absent.
	s.must("with dsn=\"\" name=bob role=app\nwould-skip  require-role\nwould-apply create-user\n"+
		"    create login role \"bob\", with the password from PGOPS_PASSWORD (not shown)\nwould-apply grant-role\n    run: GRANT \"app\" TO \"bob\"\n",
		pw, "postgres", "user", "create", "--name", "bob", "--role", "app", "--dry-run")
	if s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'bob'") {
		t.Error("dry run created bob")
	}

	// Re-running everything skips every step.
	s.must("with dsn=\"\" name=app\nskipped     create-role\n", "", "postgres", "role", "create", "--name", "app")
	s.must("with dsn=\"\" name=alice role=app\nskipped     require-role\nskipped     create-user\nskipped     grant-role\n",
		pw, "postgres", "user", "create", "--name", "alice", "--role", "app")
	s.must("with dsn=\"\" name=pgcrypto\nskipped     create-extension\n", "", "postgres", "extension", "enable", "--name", "pgcrypto")

	if !s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'app' AND NOT rolcanlogin") {
		t.Error("app is not a NOLOGIN role")
	}
	if !s.exists("SELECT 1 FROM pg_extension WHERE extname = 'pgcrypto'") {
		t.Error("pgcrypto is not enabled")
	}
	if !s.canLogIn("alice", pw, "app") {
		t.Error("alice can't log in with her password as a member of app")
	}
	if s.canLogIn("alice", "wrong", "app") {
		t.Error("alice logged in with the wrong password")
	}
	// The server got a SCRAM verifier, never the password.
	if !s.exists("SELECT 1 FROM pg_authid WHERE rolname = 'alice' AND rolpassword LIKE 'SCRAM-SHA-256$4096:%'") {
		t.Error("alice's stored password isn't a SCRAM-SHA-256 verifier")
	}

	// A login role exists but isn't a group role, and the message says so.
	if _, err := s.pgops(pw, nil, "postgres", "user", "create", "--name", "carol", "--role", "alice"); err == nil ||
		!strings.Contains(err.Error(), `role "alice" is a login role, not a group role`) {
		t.Errorf("login role as --role: err = %v", err)
	}
	if s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'carol'") {
		t.Error("carol was created with a login role as her group")
	}

	// The password appears in no output (checked above) and no state or audit file.
	filepath.WalkDir(s.stateDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data, _ := os.ReadFile(path); strings.Contains(string(data), pw) {
			t.Errorf("%s contains the password", path)
		}
		return nil
	})
}

// failGrant fails the first GRANT it sees, as if the connection dropped
// between the user's two steps.
type failGrant struct {
	sqlexec.Executor
	failed bool
}

func (f *failGrant) Exec(ctx context.Context, stmt string, args ...any) error {
	if strings.HasPrefix(stmt, "GRANT") && !f.failed {
		f.failed = true
		return context.DeadlineExceeded
	}
	return f.Executor.Exec(ctx, stmt, args...)
}

// TestPasswordFromReference creates users whose passwords come from secret
// references: an environment variable and, on macOS, a Keychain item in a
// temporary keychain (never the user's own).
func TestPasswordFromReference(t *testing.T) {
	s := newServer(t)
	s.must("with dsn=\"\" name=app\napplied     create-role\n", "", "postgres", "role", "create", "--name", "app")

	s.passwordRef = "env:PGOPS_TEST_PASSWORD"
	s.must("with dsn=\"\" name=alice role=app\nskipped     require-role\napplied     create-user\napplied     grant-role\n",
		"", "postgres", "user", "create", "--name", "alice", "--role", "app")
	if !s.canLogIn("alice", pw, "app") {
		t.Error("alice can't log in with the password from env:PGOPS_TEST_PASSWORD")
	}

	if runtime.GOOS != "darwin" {
		return
	}
	s.keychain = filepath.Join(t.TempDir(), "test.keychain-db")
	security := func(args ...string) {
		t.Helper()
		if _, _, err := (shell.Exec{}).Run(t.Context(), "/usr/bin/security", args...); err != nil {
			t.Fatal(err)
		}
	}
	security("create-keychain", "-p", "test", s.keychain)
	t.Cleanup(func() {
		_, _, _ = (shell.Exec{}).Run(context.Background(), "/usr/bin/security", "delete-keychain", s.keychain)
	})
	const bobPW = "Keychain pa55word"
	security("add-generic-password", "-s", "pgops-test", "-a", "bob", "-w", bobPW, "-A", s.keychain)
	s.passwordRef = "keychain:pgops-test/bob"
	s.must("with dsn=\"\" name=bob role=app\nskipped     require-role\napplied     create-user\napplied     grant-role\n",
		"", "postgres", "user", "create", "--name", "bob", "--role", "app")
	if !s.canLogIn("bob", bobPW, "app") {
		t.Error("bob can't log in with the password from the Keychain")
	}
}

func TestUserResumesAfterFailedGrant(t *testing.T) {
	s := newServer(t)

	// The group role must exist first; nothing is created without it.
	out, err := s.pgops(pw, nil, "postgres", "user", "create", "--name", "alice", "--role", "app")
	if err == nil || !strings.Contains(err.Error(), `group role "app" doesn't exist; create it first with: pgops postgres role create --name app`) {
		t.Fatalf("missing role: err = %v\n%s", err, out)
	}
	if s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'alice'") {
		t.Fatal("alice was created without her group role")
	}

	s.must("with dsn=\"\" name=app\napplied     create-role\n", "", "postgres", "role", "create", "--name", "app")
	out, err = s.pgops(pw, func(e sqlexec.Executor) sqlexec.Executor { return &failGrant{Executor: e} },
		"postgres", "user", "create", "--name", "alice", "--role", "app")
	if err == nil || out != "with dsn=\"\" name=alice role=app\nskipped     require-role\napplied     create-user\nfailed      grant-role\nError: step \"grant-role\": apply: context deadline exceeded\n" {
		t.Fatalf("failing grant: err = %v\n%s", err, out)
	}
	if !s.exists("SELECT 1 FROM pg_roles WHERE rolname = 'alice'") || s.canLogIn("alice", pw, "app") {
		t.Fatal("want alice created but not yet a member of app")
	}

	s.must("with dsn=\"\" name=alice role=app\nresumed     require-role\nresumed     create-user\napplied     grant-role\n",
		pw, "postgres", "user", "create", "--name", "alice", "--role", "app", "--resume")
	if !s.canLogIn("alice", pw, "app") {
		t.Error("after resume, alice can't log in as a member of app")
	}
}

func TestHostileNamesAndPassword(t *testing.T) {
	s := newServer(t)
	role := `ro"le; DROP ROLE zoidberg; --`
	user := `us'er"; DROP ROLE zoidberg; --`
	hostilePW := `p'w\"; DROP ROLE zoidberg; --`

	if _, err := s.pgops("", nil, "postgres", "role", "create", "--name", role); err != nil {
		t.Fatal(err)
	}
	if out, err := s.pgops(hostilePW, nil, "postgres", "user", "create", "--name", user, "--role", role); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !s.canLogIn(user, hostilePW, role) {
		t.Error("the hostile user can't log in with the hostile password")
	}
	if !s.exists("SELECT 1 FROM pg_roles WHERE rolname = $1", pgtest.Admin) {
		t.Error("the admin role is gone")
	}
	// Exactly the two new roles exist besides the built-in ones and the admin.
	if !s.exists("SELECT 1 FROM pg_roles WHERE rolname = $1 AND NOT rolcanlogin", role) || !s.exists("SELECT 1 FROM pg_roles WHERE rolname = $1 AND rolcanlogin", user) {
		t.Error("roles were not created with their literal names")
	}
}

// TestTargetOnServer runs pgops against a target whose dsn secret is a reference,
// with PGOPS_DSN unset.
func TestTargetOnServer(t *testing.T) {
	s := newServer(t)
	s.config = filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(s.config, []byte(`{"targets": {"local": {"confirm": true, "secrets": {"dsn": "env:PGOPS_TEST_DSN"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.must("with dsn=env:PGOPS_TEST_DSN name=app\non target local\nconfirmed   target local\napplied     create-role\n",
		"", "--target", "local", "postgres", "role", "create", "--name", "app", "--yes")
	s.must("with dsn=env:PGOPS_TEST_DSN name=alice role=app\non target local\nconfirmed   target local\nskipped     require-role\napplied     create-user\napplied     grant-role\n",
		pw, "--target", "local", "postgres", "user", "create", "--name", "alice", "--role", "app", "--yes")
	if !s.canLogIn("alice", pw, "app") {
		t.Error("alice can't log in as a member of app")
	}

	// Without the target, there is no connection string.
	out, err := s.pgops("", nil, "postgres", "role", "create", "--name", "other")
	if err == nil || !strings.Contains(out, "use --target, or set PGOPS_DSN") {
		t.Errorf("without a target: %v\n%s", err, out)
	}
}
