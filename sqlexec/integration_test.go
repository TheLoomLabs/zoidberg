//go:build integration

// Integration tests against a real PostgreSQL server, started from the
// embedded-postgres binaries (downloaded on first use and cached in
// ~/.embedded-postgres-go). Run them with:
//
//	go test -tags integration ./sqlexec/
package sqlexec

import (
	"bytes"
	"fmt"
	"net"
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

	db, err := Open(fmt.Sprintf("postgres://zoidberg:zoidberg@127.0.0.1:%d/zoidberg?sslmode=disable", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// fetchFailed reports whether embedded-postgres failed while downloading its
// binaries. The library only returns string errors, so this matches their text.
func fetchFailed(err error) bool {
	for _, s := range []string{"unable to connect to", "download sha256", "error fetching postgres", "no version found"} {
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
