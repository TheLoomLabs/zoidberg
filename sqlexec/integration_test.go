//go:build integration

// Integration tests against a real PostgreSQL server started by pgtest.
// Run them with:
//
//	go test -tags integration ./sqlexec/
package sqlexec

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/pgtest"
)

// startPostgres starts a throwaway server and returns an open DB for its
// superuser.
func startPostgres(t *testing.T) *DB {
	t.Helper()
	return openAs(t, pgtest.Start(t), pgtest.Admin, pgtest.Admin)
}

// openAs opens the test server at port as user with password.
func openAs(t *testing.T, port int, user, password string) *DB {
	t.Helper()
	db, err := Open(pgtest.DSN(port, user, password))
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

// TestScramMatchesPostgres has the server hash each password itself, then
// checks scramVerifier gives the same verifier for the server's salt.
func TestScramMatchesPostgres(t *testing.T) {
	db := startPostgres(t)
	port := portOf(t, db)
	for i, pw := range []string{"pencil", `p'w\"; DROP ROLE zoidberg; --`, " spaced  out ", "~!@#$%^&*()_+{}|:<>?"} {
		lit, _ := Literal(pw)
		server := fmt.Sprintf("server%d", i)
		if err := db.Exec(t.Context(), "CREATE ROLE "+Ident(server)+" LOGIN PASSWORD "+lit); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := db.DB.QueryRowContext(t.Context(), "SELECT rolpassword FROM pg_authid WHERE rolname = $1", server).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		// stored is SCRAM-SHA-256$<iter>:<salt>$...; recompute it from its salt.
		var iter int
		var saltB64 string
		head, _, _ := strings.Cut(strings.TrimPrefix(stored, "SCRAM-SHA-256$"), "$")
		if _, err := fmt.Sscanf(strings.Replace(head, ":", " ", 1), "%d %s", &iter, &saltB64); err != nil {
			t.Fatalf("parse %q: %v", stored, err)
		}
		salt, err := base64.StdEncoding.DecodeString(saltB64)
		if err != nil {
			t.Fatal(err)
		}
		if mine, err := scramVerifier(pw, salt, iter); err != nil || mine != stored {
			t.Errorf("%q: scramVerifier = %s, %v; PostgreSQL stored %s", pw, mine, err, stored)
		}

		// A role created from ScramSHA256 logs in with the original password,
		// and the server stores exactly the verifier it was sent.
		verifier, err := ScramSHA256(pw)
		if err != nil {
			t.Fatal(err)
		}
		vlit, _ := Literal(verifier)
		client := fmt.Sprintf("client%d", i)
		if err := db.Exec(t.Context(), "CREATE ROLE "+Ident(client)+" LOGIN PASSWORD "+vlit); err != nil {
			t.Fatal(err)
		}
		if err := db.DB.QueryRowContext(t.Context(), "SELECT rolpassword FROM pg_authid WHERE rolname = $1", client).Scan(&stored); err != nil || stored != verifier {
			t.Errorf("%q: pg_authid holds %s, want the verifier %s (err %v)", pw, stored, verifier, err)
		}
		var who string
		if err := openAs(t, port, client, pw).DB.QueryRowContext(t.Context(), "SELECT current_user").Scan(&who); err != nil || who != client {
			t.Errorf("log in as %s with %q: user=%q err=%v", client, pw, who, err)
		}
	}
}

// A statement whose context ends is cancelled on the server, not left
// waiting: here an ALTER TABLE waiting for a lock that another session
// holds. Only closing the connection would let it run once the lock is
// released.
func TestCancelStopsStatementOnServer(t *testing.T) {
	db := startPostgres(t)
	if err := db.Exec(t.Context(), "CREATE TABLE waits (id int)"); err != nil {
		t.Fatal(err)
	}
	holder, err := db.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(t.Context(), "LOCK TABLE waits IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = db.Exec(ctx, "ALTER TABLE waits ADD COLUMN late int")
	if err == nil {
		t.Fatal("ALTER TABLE succeeded while another session held the lock")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Give a statement that wasn't cancelled time to get the lock and run.
	time.Sleep(500 * time.Millisecond)
	added, err := db.Exists(t.Context(), "SELECT 1 FROM information_schema.columns WHERE table_name = 'waits' AND column_name = 'late'")
	if err != nil {
		t.Fatal(err)
	}
	if added {
		t.Error("the cancelled ALTER TABLE ran once the lock was released")
	}
}

// Role and Grant against a real server, with names that need quoting: the
// first run applies both, the second finds both done.
func TestRoleAndGrantAgainstPostgres(t *testing.T) {
	db := startPostgres(t)
	const group, user = `Ops "Team"; --`, "ada lovelace"
	if err := db.Exec(t.Context(), "CREATE ROLE "+Ident(user)+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	steps := []engine.Step{Role("ops-role", db, group), Grant("grant-ops", db, group, user)}
	for i, want := range []string{"applied     ops-role\napplied     grant-ops\n", "skipped     ops-role\nskipped     grant-ops\n"} {
		var out strings.Builder
		if err := (&engine.Runner{Steps: steps}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if out.String() != want {
			t.Errorf("run %d = %q, want %q", i, out.String(), want)
		}
	}
	var canLogin bool
	if err := db.DB.QueryRowContext(t.Context(), "SELECT rolcanlogin FROM pg_roles WHERE rolname = $1", group).Scan(&canLogin); err != nil || canLogin {
		t.Errorf("group role %q: canLogin=%v err=%v; want a role that can't log in", group, canLogin, err)
	}

	// PostgreSQL cuts a name to 63 bytes in the check as in CREATE ROLE, so a
	// longer name is found again, and so is another that starts the same.
	long := strings.Repeat("r", 63)
	for i, s := range []engine.Step{Role("long", db, long+"-first"), Role("long", db, long+"-second")} {
		want := []string{"applied     long\n", "skipped     long\n"}[min(i, 1)]
		var out strings.Builder
		if err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("long name %d: %q, want %q", i, out.String(), want)
		}
	}
}
