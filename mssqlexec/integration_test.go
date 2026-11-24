//go:build integration

// Integration tests against a real SQL Server, named by
// ZOIDBERG_TEST_MSSQL_DSN, a sqlserver:// URL for a login that may create
// databases and logins. SQL Server doesn't run on macOS; CI runs one in a
// container. Run them with:
//
//	ZOIDBERG_TEST_MSSQL_DSN='sqlserver://sa:...@127.0.0.1:1433' go test -tags integration ./mssqlexec/
package mssqlexec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
)

// server returns the test server's DSN, or skips the test.
func server(t *testing.T) *url.URL {
	t.Helper()
	dsn := os.Getenv("ZOIDBERG_TEST_MSSQL_DSN")
	if dsn == "" {
		t.Skip("no SQL Server to test against: set ZOIDBERG_TEST_MSSQL_DSN (CI runs one in a container; SQL Server doesn't run on macOS)")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "sqlserver" {
		t.Fatal("ZOIDBERG_TEST_MSSQL_DSN must be a sqlserver:// URL")
	}
	return u
}

func openURL(t *testing.T, u *url.URL) *DB {
	t.Helper()
	db, err := Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// unique returns a name no other test or run uses.
func unique(prefix string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// startDB makes a database of the test's own and returns the server's URL
// and a DB connected to that database. The database is dropped when the
// test ends.
func startDB(t *testing.T) (*url.URL, *DB) {
	t.Helper()
	u := server(t)
	admin := openURL(t, u)
	name := unique("zt")
	if err := admin.Exec(t.Context(), "CREATE DATABASE "+Ident(name)); err != nil {
		t.Fatal(err)
	}
	in := withDatabase(u, name)
	db, err := Open(in.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		ctx := context.Background()
		if err := admin.Exec(ctx, "ALTER DATABASE "+Ident(name)+" SET SINGLE_USER WITH ROLLBACK IMMEDIATE"); err != nil {
			t.Errorf("drop the test database: %v", err)
		}
		if err := admin.Exec(ctx, "DROP DATABASE "+Ident(name)); err != nil {
			t.Errorf("drop the test database: %v", err)
		}
	})
	var version string
	if err := db.DB.QueryRowContext(t.Context(), "SELECT CAST(SERVERPROPERTY('ProductVersion') AS nvarchar(50))").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQL Server %s, database %s", version, name)
	return u, db
}

// withDatabase returns u for database name.
func withDatabase(u *url.URL, name string) *url.URL {
	c := *u
	q := c.Query()
	q.Set("database", name)
	c.RawQuery = q.Encode()
	return &c
}

// as returns u for login user with password.
func as(u *url.URL, user, password string) *url.URL {
	c := *u
	c.User = url.UserPassword(user, password)
	return &c
}

// nastyValues are strings that break naive quoting.
var nastyValues = []string{
	"plain", "", "it's", `back\slash`, `\'`, `'\`, "''", `"`, "]", "[x]", "'; DROP DATABASE x; --",
	`p'w\;--`, "žluť 日本 😀", "line\nbreak", "@p1", "?", "/* c */", "-- dash", "N'x'",
}

// Values come back unchanged as parameters and through Literal, with
// QUOTED_IDENTIFIER on and off.
func TestValuesRoundTrip(t *testing.T) {
	_, db := startDB(t)
	conn, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, qi := range []string{"ON", "OFF"} {
		if _, err := conn.ExecContext(t.Context(), "SET QUOTED_IDENTIFIER "+qi); err != nil {
			t.Fatal(err)
		}
		for _, v := range nastyValues {
			var got string
			if err := conn.QueryRowContext(t.Context(), "SELECT @p1", v).Scan(&got); err != nil || got != v {
				t.Errorf("QUOTED_IDENTIFIER %s: SELECT @p1 = %q, %v; want %q", qi, got, err, v)
			}
			lit, err := Literal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRowContext(t.Context(), "SELECT "+lit).Scan(&got); err != nil || got != v {
				t.Errorf("QUOTED_IDENTIFIER %s: SELECT %s = %q, %v; want %q", qi, lit, got, err, v)
			}
		}
	}
	for _, v := range nastyValues {
		if found, err := db.Exists(t.Context(), "SELECT 1 WHERE @p1 = @p2", v, v); err != nil || !found {
			t.Errorf("%q through Exists: %v, %v", v, found, err)
		}
	}
}

// A login whose name and password need quoting is created by a step and
// logs in with that password; the second run finds it.
func TestLoginStep(t *testing.T) {
	u, db := startDB(t)
	for i, pw := range []string{`p'w\;--` + "Aa1", "'; DROP DATABASE x; --Aa1", "žluť ]Aa1", "ž ť Aa1x", "😀 Aa1x"} {
		login := unique(fmt.Sprintf("it's ]%d", i))
		lit, err := Literal(pw)
		if err != nil {
			t.Fatal(err)
		}
		step := &sqlstep.Step{
			StepName:   "login",
			CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM sys.server_principals WHERE name = @p1", Args: []any{login}},
			ApplyQuery: sqlstep.Query{SQL: "CREATE LOGIN " + Ident(login) + " WITH PASSWORD = " + lit + ", CHECK_POLICY = OFF"},
			Exec:       db,
		}
		t.Cleanup(func() { db.Exec(context.Background(), "DROP LOGIN "+Ident(login)) })
		for k, want := range []string{"applied     login\n", "skipped     login\n"} {
			var out strings.Builder
			if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
				t.Fatalf("password %q, run %d: %v", pw, k, err)
			}
			if out.String() != want {
				t.Errorf("password %q, run %d = %q, want %q", pw, k, out.String(), want)
			}
		}
		// Did CREATE LOGIN store this password? This separates the server's
		// side from how the driver sends the password when logging in.
		var stored int
		err = db.DB.QueryRowContext(t.Context(), "SELECT PWDCOMPARE(@p1, password_hash) FROM sys.sql_logins WHERE name = @p2", pw, login).Scan(&stored)
		if err != nil || stored != 1 {
			t.Errorf("login %q: PWDCOMPARE(%q) = %d, %v; want 1", login, pw, stored, err)
		}
		if strings.Contains(pw, "😀") {
			// Outside the Basic Multilingual Plane: CREATE LOGIN stored it,
			// but the driver can't log in with it, so Open refuses it.
			if _, err := Open(as(u, login, pw).String()); err == nil || !strings.Contains(err.Error(), "password has a character outside") {
				t.Errorf("Open with an emoji password: %v; want it refused", err)
			}
			continue
		}
		var who string
		err = openURL(t, as(u, login, pw)).DB.QueryRowContext(t.Context(), "SELECT SUSER_SNAME()").Scan(&who)
		if err != nil || who != login {
			t.Errorf("log in as %q with %q: %q, %v", login, pw, who, err)
		}
	}
}

// Names quoted with Ident make the objects they name, with QUOTED_IDENTIFIER
// on and off.
func TestHostileNames(t *testing.T) {
	_, db := startDB(t)
	names := []string{"plain", "Mixed Case", "close]bracket", "]]", "[open", `"double"`, "it's", "semi; DROP DATABASE x; --", "žluť 日本", "@p1", "/* c */"}
	conn, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	n := 0
	for _, qi := range []string{"ON", "OFF"} {
		if _, err := conn.ExecContext(t.Context(), "SET QUOTED_IDENTIFIER "+qi); err != nil {
			t.Fatal(err)
		}
		for j, name := range names {
			table := fmt.Sprintf("%s %s.%d", name, qi, j)
			if _, err := conn.ExecContext(t.Context(), "CREATE TABLE "+Ident("dbo", table)+" (v nvarchar(50))"); err != nil {
				t.Errorf("QUOTED_IDENTIFIER %s: create table %q: %v", qi, table, err)
				continue
			}
			n++
			if _, err := conn.ExecContext(t.Context(), "INSERT INTO "+Ident(table)+" (v) VALUES (@p1)", name); err != nil {
				t.Errorf("insert into %q: %v", table, err)
			}
			if found, err := db.Exists(t.Context(), "SELECT 1 FROM "+Ident("dbo", table)+" WHERE v = @p1", name); err != nil || !found {
				t.Errorf("row in %q: %v, %v", table, found, err)
			}
			if found, err := db.Exists(t.Context(), "SELECT 1 FROM sys.tables WHERE name = @p1", table); err != nil || !found {
				t.Errorf("table %q in sys.tables: %v, %v", table, found, err)
			}
		}
	}
	var count int
	if err := db.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sys.tables").Scan(&count); err != nil || count != n {
		t.Errorf("tables = %d, %v; want %d", count, err, n)
	}
}

// What a check changes is rolled back: data, schema, users and logins.
// Statements that can't run in a transaction are refused. A check that
// commits is reported, but what it did after the commit is kept.
func TestCheckCannotWrite(t *testing.T) {
	u, db := startDB(t)
	if err := db.Exec(t.Context(), "CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	login := unique("sneaky")
	for _, sneaky := range []string{
		"INSERT INTO kept VALUES (1)",
		"INSERT INTO kept OUTPUT inserted.id VALUES (2)", // returns a row
		"UPDATE kept SET id = 2",
		"DELETE FROM kept",
		"TRUNCATE TABLE kept",
		"CREATE TABLE sneaky (id int)",
		"ALTER TABLE kept ADD sneaky int",
		"EXEC sp_rename 'kept', 'sneaky'",
		"DROP TABLE kept",
		"CREATE SCHEMA sneaky",
		"CREATE USER sneaky WITHOUT LOGIN",
		"CREATE LOGIN " + Ident(login) + " WITH PASSWORD = N'Sneaky-pw-1', CHECK_POLICY = OFF",
		"SELECT 1; INSERT INTO kept VALUES (3)", // a batch of two
		"SELECT 1 FROM kept WITH (TABLOCKX)",
	} {
		step := &sqlstep.Step{StepName: "sneaky", CheckQuery: sqlstep.Query{SQL: sneaky}, Exec: db}
		_, err := step.Check(t.Context(), nil)
		t.Logf("check %q: %v", sneaky, err)
	}
	for _, refused := range []string{"CREATE DATABASE sneaky", "BACKUP DATABASE master TO DISK = 'NUL'", "RECONFIGURE"} {
		if _, err := db.Exists(t.Context(), refused); err == nil {
			t.Errorf("check %q: no error, want SQL Server to refuse it in a transaction", refused)
		} else {
			t.Logf("check %q: %v", refused, err)
		}
	}
	for _, q := range []string{
		"SELECT 1 FROM kept",
		"SELECT 1 FROM sys.tables WHERE name = 'sneaky'",
		"SELECT 1 FROM sys.columns WHERE name = 'sneaky'",
		"SELECT 1 FROM sys.schemas WHERE name = 'sneaky'",
		"SELECT 1 FROM sys.database_principals WHERE name = 'sneaky'",
		"SELECT 1 FROM sys.databases WHERE name = 'sneaky'",
	} {
		if found, err := db.Exists(t.Context(), q); err != nil || found {
			t.Errorf("%s = %v, %v; a check changed something", q, found, err)
		}
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM sys.server_principals WHERE name = @p1", login); err != nil || found {
		t.Errorf("login %s = %v, %v; a check created it", login, found, err)
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM sys.tables WHERE name = 'kept'"); err != nil || !found {
		t.Fatalf("table kept is gone: %v, %v", found, err)
	}

	// A check that commits is reported; what it ran after the commit stays.
	_, err := db.Exists(t.Context(), "SELECT 1; COMMIT; CREATE TABLE committed (id int)")
	if !errors.Is(err, errEnded) {
		t.Errorf("a check that commits: %v; want errEnded", err)
	}
	t.Logf("check that commits: %v", err)
	// Also when the check fails after it committed.
	if _, err := db.Exists(t.Context(), "COMMIT; DELETE FROM kept; SELECT 1/0"); !errors.Is(err, errEnded) {
		t.Errorf("a check that commits, then fails: %v; want errEnded too", err)
	}

	// Nothing a check sets on its session reaches a later statement, even
	// with one connection in the pool for every call to share.
	db.DB.SetMaxOpenConns(1)
	for _, q := range []string{"SET IMPLICIT_TRANSACTIONS ON; SELECT 1", "SET LOCK_TIMEOUT 0; SELECT 1"} {
		if _, err := db.Exists(t.Context(), q); err != nil {
			t.Errorf("check %q: %v", q, err)
		}
	}
	if err := db.Exec(t.Context(), "INSERT INTO kept VALUES (8)"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := openURL(t, u).DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+Ident(dbName(t, db), "dbo", "kept")).Scan(&n); err != nil || n != 1 {
		t.Errorf("another session sees %d rows, %v; want 1 (the INSERT was left in an open transaction)", n, err)
	}
	var lockTimeout int
	if err := db.DB.QueryRowContext(t.Context(), "SELECT @@LOCK_TIMEOUT").Scan(&lockTimeout); err != nil || lockTimeout != -1 {
		t.Errorf("@@LOCK_TIMEOUT = %d, %v; a check's setting stayed", lockTimeout, err)
	}
}

// dbName returns the database db is connected to.
func dbName(t *testing.T, db *DB) string {
	t.Helper()
	var name string
	if err := db.DB.QueryRowContext(t.Context(), "SELECT DB_NAME()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// A statement whose context ends is stopped on the server, not left
// waiting: here statements waiting for a lock another session holds.
func TestCancelStopsStatementOnServer(t *testing.T) {
	_, db := startDB(t)
	if err := db.Exec(t.Context(), "CREATE TABLE waits (id int)"); err != nil {
		t.Fatal(err)
	}
	holder, err := db.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(t.Context(), "SELECT 1 FROM waits WITH (TABLOCKX, HOLDLOCK)"); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func(context.Context) error{
		func(ctx context.Context) error { return db.Exec(ctx, "ALTER TABLE waits ADD late int") },
		func(ctx context.Context) error { return db.Exec(ctx, "INSERT INTO waits VALUES (@p1)", 1) },
		func(ctx context.Context) error {
			_, err := db.Exists(ctx, "SELECT 1 FROM waits")
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		start := time.Now()
		err := run(ctx)
		cancel()
		if err == nil {
			t.Fatal("the statement ran while another session held the lock")
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("cancel took %v to return", elapsed)
		}
		t.Logf("cancelled: %v", err)
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM sys.dm_exec_requests WHERE wait_type LIKE 'LCK%' AND database_id = DB_ID()"); err != nil || found {
		t.Errorf("a cancelled statement still waits on the server: %v, %v", found, err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM sys.columns WHERE object_id = OBJECT_ID('waits') AND name = 'late'"); err != nil || found {
		t.Errorf("the cancelled ALTER TABLE ran once the lock was released: %v, %v", found, err)
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM waits"); err != nil || found {
		t.Errorf("the cancelled INSERT ran once the lock was released: %v, %v", found, err)
	}
	for range 5 {
		if found, err := db.Exists(t.Context(), "SELECT 1"); err != nil || !found {
			t.Fatalf("after a cancel: %v, %v", found, err)
		}
	}
}

// No value shows in an error, bound or quoted, not even part of one.
func TestValuesNeverInErrors(t *testing.T) {
	_, db := startDB(t)
	const secret = "E2E-Secret-PW-9q7"
	lit, _ := Literal(secret)
	if err := db.Exec(t.Context(), "CREATE TABLE u (v nvarchar(400) PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "INSERT INTO u VALUES (@p1)", secret); err != nil {
		t.Fatal(err)
	}
	login := unique("zz")
	tests := []struct {
		name string
		run  func() error
	}{
		{"duplicate key", func() error { return db.Exec(t.Context(), "INSERT INTO u VALUES (@p1)", secret) }},
		{"conversion", func() error { return db.Exec(t.Context(), "INSERT INTO u SELECT CAST(@p1 AS int)", secret) }},
		{"too long", func() error { return db.Exec(t.Context(), "INSERT INTO u VALUES (@p1)", strings.Repeat(secret, 30)) }},
		{"typo before a literal password", func() error {
			return db.Exec(t.Context(), "CREATE LOGINN "+Ident(login)+" WITH PASSWORD = "+lit)
		}},
		{"typo after a literal password", func() error {
			return db.Exec(t.Context(), "CREATE LOGIN "+Ident(login)+" WITH PASSWORD = "+lit+" CHECK_POLICYY = OFF")
		}},
		{"weak literal password", func() error {
			return db.Exec(t.Context(), "CREATE LOGIN "+Ident(login)+" WITH PASSWORD = N'"+secret[:3]+"'")
		}},
		{"conversion in a check", func() error {
			_, err := db.Exists(t.Context(), "SELECT 1 WHERE CAST(@p1 AS int) = 1", secret)
			return err
		}},
	}
	for _, tt := range tests {
		err := tt.run()
		if err == nil {
			t.Errorf("%s: no error", tt.name)
			continue
		}
		t.Logf("%s: %v", tt.name, err)
		if strings.Contains(err.Error(), secret[:3]) {
			t.Errorf("%s: the error shows the value: %v", tt.name, err)
		}
		if _, ok := errors.AsType[mssql.Error](err); !ok {
			t.Errorf("%s: not a server error any more: %#v", tt.name, err)
		}
	}
	db.Exec(context.Background(), "DROP LOGIN "+Ident(login))
}

// Errors never hold the DSN.
func TestErrorsHideTheDSN(t *testing.T) {
	u := server(t)
	const secret = "S3CRETpw-x"
	bad := []*url.URL{as(u, "sa", secret), as(u, "nobody", secret)}
	off := *as(u, "sa", secret)
	off.Host = "127.0.0.1:1"
	bad = append(bad, &off)
	for _, b := range bad {
		db := openURL(t, b)
		_, err := db.Exists(t.Context(), "SELECT 1")
		if err == nil {
			t.Errorf("%s: want an error", b.Redacted())
			continue
		}
		t.Logf("%v", err)
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error shows the password: %v", err)
		}
	}
}
