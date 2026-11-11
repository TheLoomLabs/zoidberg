//go:build integration

// Integration tests against a real PostgreSQL server, started from the
// embedded-postgres binaries (downloaded on first use and cached in
// ~/.embedded-postgres-go). Run them with:
//
//	go test -tags integration ./sqlexec/
package sqlexec

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// startPostgres starts a throwaway server on a free port with its data in
// t.TempDir() and returns an open DB. It stops the server when the test ends.
// If the binaries can't be downloaded, the test is skipped.
func startPostgres(t *testing.T) *DB {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	dir := t.TempDir()
	var log bytes.Buffer
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Port(uint32(port)).
		RuntimePath(filepath.Join(dir, "runtime")).
		DataPath(filepath.Join(dir, "data")).
		Username("zoidberg").Password("zoidberg").Database("zoidberg").
		Logger(&log))
	if err := pg.Start(); err != nil {
		if fetchFailed(err) {
			t.Skipf("PostgreSQL binaries could not be downloaded (offline?): %v", err)
		}
		t.Fatalf("start PostgreSQL: %v\n%s", err, log.String())
	}
	t.Cleanup(func() {
		if err := pg.Stop(); err != nil {
			t.Errorf("stop PostgreSQL: %v", err)
		}
	})

	return openAs(t, port, "zoidberg", "zoidberg")
}

// openAs opens the test server as user with password.
func openAs(t *testing.T, port int, user, password string) *DB {
	t.Helper()
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password),
		Host: fmt.Sprintf("127.0.0.1:%d", port), Path: "zoidberg", RawQuery: "sslmode=disable"}
	db, err := Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// portOf returns the port the test server listens on.
func portOf(t *testing.T, db *DB) int {
	t.Helper()
	var port int
	if err := db.DB.QueryRowContext(t.Context(), "SELECT current_setting('port')::int").Scan(&port); err != nil {
		t.Fatal(err)
	}
	return port
}

// fetchFailed reports whether embedded-postgres failed while downloading its
// binaries. The library only returns string errors, so this matches their text.
func fetchFailed(err error) bool {
	// "unable to connect to <repository URL>" is the download failing; the
	// library also says "unable to connect to create database ..." when the
	// server it started is unreachable, which must fail the test instead.
	for _, s := range []string{"unable to connect to http", "download sha256", "error fetching postgres", "no version found"} {
		if strings.Contains(err.Error(), s) {
			return true
		}
	}
	return false
}

func TestRoleStepAgainstPostgres(t *testing.T) {
	db := startPostgres(t)

	var version string
	if err := db.DB.QueryRowContext(t.Context(), "SHOW server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("PostgreSQL %s", version)

	// A name that needs quoting proves Ident and bind parameters line up.
	const role = `App "Reader"`
	step := &Step{
		StepName:   "role",
		CheckQuery: Query{SQL: "SELECT 1 FROM pg_roles WHERE rolname = $1", Args: []any{role}},
		ApplyQuery: Query{SQL: "CREATE ROLE " + Ident(role) + " LOGIN"},
		Exec:       db,
	}

	if done, err := step.Check(t.Context(), nil); err != nil || done {
		t.Fatalf("check before apply = %v, %v; want not done", done, err)
	}
	for i, want := range []string{"applied     role\n", "skipped     role\n"} {
		var out strings.Builder
		if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if out.String() != want {
			t.Errorf("run %d = %q, want %q", i, out.String(), want)
		}
	}
	if done, err := step.Check(t.Context(), nil); err != nil || !done {
		t.Fatalf("check after apply = %v, %v; want done", done, err)
	}

	var canLogin bool
	if err := db.DB.QueryRowContext(t.Context(), "SELECT rolcanlogin FROM pg_roles WHERE rolname = $1", role).Scan(&canLogin); err != nil || !canLogin {
		t.Errorf("role %q: canLogin=%v err=%v", role, canLogin, err)
	}
}

func TestErrorsFromPostgres(t *testing.T) {
	db := startPostgres(t)
	if _, err := db.Exists(t.Context(), "SELEC 1"); err == nil {
		t.Error("syntax error in a check: want error")
	}
	err := db.Exec(t.Context(), "CREATE ROLE "+Ident("dup"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "CREATE ROLE "+Ident("dup")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate role: err = %v", err)
	}
}

// nastyValues are strings that break naive quoting.
var nastyValues = []string{
	"plain", "", "it's", `back\slash`, `\'`, `'\`, "''", "'; DROP ROLE zoidberg; --",
	`p'w\;--`, "žluť 日本 😀", "line\nbreak", "$1", "$$dollar$$",
}

// TestLiteralRoundTrip sends each value through Literal and back, with
// standard_conforming_strings both on and off.
func TestLiteralRoundTrip(t *testing.T) {
	db := startPostgres(t)
	conn, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, scs := range []string{"on", "off"} {
		if _, err := conn.ExecContext(t.Context(), "SET standard_conforming_strings = "+scs); err != nil {
			t.Fatal(err)
		}
		for _, v := range nastyValues {
			lit, err := Literal(v)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			if err := conn.QueryRowContext(t.Context(), "SELECT "+lit).Scan(&got); err != nil {
				t.Errorf("scs=%s %q: SELECT %s: %v", scs, v, lit, err)
				continue
			}
			if got != v {
				t.Errorf("scs=%s: SELECT %s = %q, want %q", scs, lit, got, v)
			}
		}
	}
}

// TestLiteralPassword creates login roles whose passwords need quoting in
// DDL, then logs in as each.
func TestLiteralPassword(t *testing.T) {
	db := startPostgres(t)
	port := portOf(t, db)
	for i, pw := range []string{`p'w\;--`, "'; DROP ROLE zoidberg; --", `\'`, "žluť 😀"} {
		role := fmt.Sprintf("login%d", i)
		lit, err := Literal(pw)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(t.Context(), "CREATE ROLE "+Ident(role)+" LOGIN PASSWORD "+lit); err != nil {
			t.Fatalf("create role with password %q: %v", pw, err)
		}
		var who string
		if err := openAs(t, port, role, pw).DB.QueryRowContext(t.Context(), "SELECT current_user").Scan(&who); err != nil || who != role {
			t.Errorf("log in as %s with %q: user=%q err=%v", role, pw, who, err)
		}
	}
	if done, err := db.Exists(t.Context(), "SELECT 1 FROM pg_roles WHERE rolname = 'zoidberg'"); err != nil || !done {
		t.Errorf("the admin role is gone: %v %v", done, err)
	}
}

// TestCheckCannotWrite: a check that tries to change something fails, and
// nothing changes.
func TestCheckCannotWrite(t *testing.T) {
	db := startPostgres(t)
	step := &Step{StepName: "sneaky", CheckQuery: Query{SQL: "CREATE ROLE sneaky"}, Exec: db}
	if _, err := step.Check(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "read-only transaction") {
		t.Errorf("write in a check: err = %v, want a read-only error", err)
	}
	if done, err := db.Exists(t.Context(), "SELECT 1 FROM pg_roles WHERE rolname = 'sneaky'"); err != nil || done {
		t.Errorf("role sneaky exists=%v err=%v; the check must not create it", done, err)
	}
}

func TestFetchFailed(t *testing.T) {
	tests := []struct {
		msg  string
		want bool
	}{
		{"unable to connect to https://repo1.maven.org/maven2", true},
		{"error fetching postgres: timeout", true},
		{"unable to connect to create database with custom name zoidberg with the following error client", false},
		{"could not start postgres using ...", false},
	}
	for _, tt := range tests {
		if got := fetchFailed(errors.New(tt.msg)); got != tt.want {
			t.Errorf("fetchFailed(%q) = %v, want %v", tt.msg, got, tt.want)
		}
	}
}
