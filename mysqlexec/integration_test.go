//go:build integration

// Integration tests against a real MySQL server started by mytest. Run them
// with:
//
//	go test -tags integration ./mysqlexec/
package mysqlexec

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/mytest"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
)

// startMySQL starts a throwaway server and returns its port and an open DB
// for its administrator.
func startMySQL(t *testing.T) (int, *DB) {
	t.Helper()
	port := mytest.Start(t)
	return port, openDSN(t, mytest.DSN(port, mytest.Admin, mytest.Admin))
}

func openDSN(t *testing.T, dsn string) *DB {
	t.Helper()
	db, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// withParam adds a parameter to dsn.
func withParam(dsn, name, value string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + name + "=" + url.QueryEscape(value)
}

// sqlModes are the modes that change how MySQL reads quotes and
// backslashes, alone and together.
var sqlModes = []string{"", "NO_BACKSLASH_ESCAPES", "ANSI_QUOTES", "ANSI_QUOTES,NO_BACKSLASH_ESCAPES"}

// withMode opens the server at port as the administrator with sql_mode set
// to mode on every connection.
func withMode(t *testing.T, port int, mode string) *DB {
	t.Helper()
	db := openDSN(t, withParam(mytest.DSN(port, mytest.Admin, mytest.Admin), "sql_mode", "'"+mode+"'"))
	var got string
	if err := db.DB.QueryRowContext(t.Context(), "SELECT @@SESSION.sql_mode").Scan(&got); err != nil || got != mode {
		t.Fatalf("sql_mode = %q, %v; want %q", got, err, mode)
	}
	return db
}

// nastyValues are strings that break naive quoting.
var nastyValues = []string{
	"plain", "", "it's", `back\slash`, `\'`, `'\`, "''", `"`, `\"`, "'; DROP DATABASE zoidberg; --",
	`p'w\;--`, "žluť 日本 😀", "line\nbreak", "nul\x00byte", "?", "`tick`", "/* c */", "#hash", "-- dash",
}

// Values passed as ? come back unchanged, in every sql_mode.
func TestValuesRoundTrip(t *testing.T) {
	port, _ := startMySQL(t)
	for _, mode := range sqlModes {
		db := withMode(t, port, mode)
		for _, v := range nastyValues {
			var got string
			if err := db.DB.QueryRowContext(t.Context(), "SELECT CAST(? AS CHAR CHARACTER SET utf8mb4)", v).Scan(&got); err != nil {
				t.Errorf("mode %q, %q: %v", mode, v, err)
				continue
			}
			if got != v {
				t.Errorf("mode %q: SELECT ? = %q, want %q", mode, got, v)
			}
			// Through a step's check too, which takes another path in the
			// driver (a query in a transaction).
			done, err := db.Exists(t.Context(), "SELECT 1 FROM DUAL WHERE CAST(? AS CHAR CHARACTER SET utf8mb4) = CAST(? AS BINARY)", v, []byte(v))
			if err != nil || !done {
				t.Errorf("mode %q, %q: Exists = %v, %v; want true", mode, v, done, err)
			}
		}
	}
}

// CREATE USER takes no bind parameters on the server, but ? works there
// because the driver puts the quoted value into the statement: each user is
// created with its password, in every sql_mode, and logs in with it.
func TestValuesInDDL(t *testing.T) {
	port, admin := startMySQL(t)
	passwords := []string{`p'w\;--`, "'; DROP DATABASE zoidberg; --", `\'`, `\"`, "žluť 😀", "?"}
	for i, mode := range sqlModes {
		db := withMode(t, port, mode)
		for j, pw := range passwords {
			user := fmt.Sprintf("u%d'%d", i, j) // the name needs quoting too
			step := &sqlstep.Step{
				StepName:   "user",
				CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM mysql.user WHERE user = ? AND host = ?", Args: []any{user, "127.0.0.1"}},
				ApplyQuery: sqlstep.Query{SQL: "CREATE USER ?@? IDENTIFIED BY ?", Args: []any{user, "127.0.0.1", pw}},
				Exec:       db,
			}
			for k, want := range []string{"applied     user\n", "skipped     user\n"} {
				var out strings.Builder
				if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
					t.Fatalf("mode %q, password %q, run %d: %v", mode, pw, k, err)
				}
				if out.String() != want {
					t.Errorf("mode %q, password %q, run %d = %q, want %q", mode, pw, k, out.String(), want)
				}
			}
			var who string
			// The new user has no privileges, so no default database.
			dsn := strings.Replace(mytest.DSN(port, user, pw), "/"+mytest.Admin, "/", 1)
			if err := openDSN(t, dsn).DB.QueryRowContext(t.Context(), "SELECT CURRENT_USER()").Scan(&who); err != nil || who != user+"@127.0.0.1" {
				t.Errorf("mode %q: log in as %q with %q: user=%q err=%v", mode, user, pw, who, err)
			}
		}
	}
	if done, err := admin.Exists(t.Context(), "SELECT 1 FROM information_schema.schemata WHERE schema_name = ?", mytest.Admin); err != nil || !done {
		t.Errorf("the database is gone: %v %v", done, err)
	}
}

// Names quoted with Ident make the objects they name, in every sql_mode,
// and statements with ? parameters still line up when a name holds a ?.
func TestHostileNames(t *testing.T) {
	port, admin := startMySQL(t)
	names := []string{"plain", "Mixed Case", "back`tick", "``", `"double"`, "it's", "semi; DROP DATABASE zoidberg; --", "q?mark", "žluť 日本", `back\slash`, "#hash", "/* c */"}
	for i, mode := range sqlModes {
		db := withMode(t, port, mode)
		for j, name := range names {
			table := fmt.Sprintf("%s %d.%d", name, i, j)
			if err := db.Exec(t.Context(), "CREATE TABLE "+Ident(mytest.Admin, table)+" (v varchar(50))"); err != nil {
				t.Errorf("mode %q: create table %q: %v", mode, table, err)
				continue
			}
			if err := db.Exec(t.Context(), "INSERT INTO "+Ident(table)+" (v) VALUES (?)", name); err != nil {
				t.Errorf("mode %q: insert into %q: %v", mode, table, err)
			}
			done, err := admin.Exists(t.Context(), "SELECT 1 FROM information_schema.tables WHERE table_schema = ? AND table_name = ?", mytest.Admin, table)
			if err != nil || !done {
				t.Errorf("mode %q: table %q exists = %v, %v", mode, table, done, err)
			}
			done, err = db.Exists(t.Context(), "SELECT 1 FROM "+Ident(mytest.Admin, table)+" WHERE v = ?", name)
			if err != nil || !done {
				t.Errorf("mode %q: row in %q = %v, %v", mode, table, done, err)
			}
		}
	}
	var n int
	if err := admin.DB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = ?", mytest.Admin).Scan(&n); err != nil || n != len(sqlModes)*len(names) {
		t.Errorf("tables = %d, %v; want %d", n, err, len(sqlModes)*len(names))
	}
}

// A check that tries to change something fails, and nothing changes: data,
// schema (whose statements commit on their own in MySQL) and accounts.
func TestCheckCannotWrite(t *testing.T) {
	port, db := startMySQL(t)
	if err := db.Exec(t.Context(), "CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	for _, sneaky := range []string{
		"INSERT INTO kept VALUES (1)",
		"UPDATE kept SET id = 2",
		"DELETE FROM kept",
		"CREATE TABLE sneaky (id int)",
		"ALTER TABLE kept ADD COLUMN sneaky int",
		"DROP TABLE kept",
		"TRUNCATE TABLE kept",
		"RENAME TABLE kept TO sneaky",
		"CREATE DATABASE sneaky",
		"CREATE USER sneaky",
		"CREATE ROLE sneaky",
		"GRANT SELECT ON *.* TO zoidberg@'127.0.0.1'",
		"SELECT 1 FROM kept FOR UPDATE",
	} {
		step := &sqlstep.Step{StepName: "sneaky", CheckQuery: sqlstep.Query{SQL: sneaky}, Exec: db}
		if _, err := step.Check(t.Context(), nil); err == nil {
			t.Errorf("check %q: no error, want MySQL to refuse it", sneaky)
		} else {
			t.Logf("check %q: %v", sneaky, err)
		}
	}
	// One row in kept means the INSERT ran, among others.
	for _, q := range []string{
		"SELECT 1 FROM kept",
		"SELECT 1 FROM information_schema.tables WHERE table_name = 'sneaky'",
		"SELECT 1 FROM information_schema.columns WHERE column_name = 'sneaky'",
		"SELECT 1 FROM information_schema.schemata WHERE schema_name = 'sneaky'",
		"SELECT 1 FROM mysql.user WHERE user = 'sneaky'",
	} {
		if found, err := db.Exists(t.Context(), q); err != nil || found {
			t.Errorf("%s = %v, %v; a check changed something", q, found, err)
		}
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM information_schema.tables WHERE table_name = 'kept'"); err != nil || !found {
		t.Errorf("table kept is gone: %v, %v", found, err)
	}

	// Nothing a check sets on its session reaches the next statement, even
	// with one connection in the pool for every call to share: not read-only
	// mode, not autocommit (or the INSERT below would never be committed),
	// sql_mode or a named lock.
	db.DB.SetMaxOpenConns(1)
	for _, q := range []string{"SET SESSION autocommit = 0", "SET SESSION sql_mode = 'ANSI_QUOTES'", "SELECT GET_LOCK('held', 0)"} {
		if _, err := db.Exists(t.Context(), q); err != nil {
			t.Errorf("check %q: %v", q, err)
		}
	}
	if err := db.Exec(t.Context(), "INSERT INTO kept VALUES (8)"); err != nil {
		t.Fatal(err)
	}
	other := openDSN(t, mytest.DSN(port, mytest.Admin, mytest.Admin))
	for _, c := range []struct {
		db      *DB
		q, want string
	}{
		{other, "SELECT COUNT(*) FROM kept", "1"},
		{other, "SELECT IS_FREE_LOCK('held')", "1"},
		{db, "SELECT @@SESSION.sql_mode = 'ANSI_QUOTES'", "0"},
	} {
		var got string
		if err := c.db.DB.QueryRowContext(t.Context(), c.q).Scan(&got); err != nil || got != c.want {
			t.Errorf("after the checks, %s = %q, %v; want %s", c.q, got, err, c.want)
		}
	}
	if err := db.Exec(t.Context(), "DELETE FROM kept"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := db.Exists(t.Context(), "SELECT 1"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exists(t.Context(), "CREATE TABLE refused (id int)"); err == nil {
			t.Fatal("a write in a check: want an error")
		}
		if err := db.Exec(t.Context(), fmt.Sprintf("CREATE TABLE after%d (id int)", i)); err != nil {
			t.Errorf("Exec after a check: %v", err)
		}
	}
}

// A statement whose context ends is stopped on the server, not left
// waiting: here an ALTER TABLE waiting for a lock that another session
// holds. Only closing the connection would let it run once the lock is
// released.
func TestCancelStopsStatementOnServer(t *testing.T) {
	_, db := startMySQL(t)
	if err := db.Exec(t.Context(), "CREATE TABLE waits (id int)"); err != nil {
		t.Fatal(err)
	}
	holder, err := db.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(t.Context(), "LOCK TABLES waits WRITE"); err != nil {
		t.Fatal(err)
	}

	for _, run := range []func(context.Context) error{
		func(ctx context.Context) error { return db.Exec(ctx, "ALTER TABLE waits ADD COLUMN late int") },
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
	// Nothing of ours is left running on the server. The kill is sent as the
	// cancelled call returns, and the server takes a moment to end the
	// statement, so look until it is gone, for up to ten seconds.
	var found bool
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var err error
		found, err = db.Exists(t.Context(), "SELECT 1 FROM information_schema.processlist WHERE info LIKE '%waits%' AND info NOT LIKE '%processlist%'")
		if err != nil {
			t.Fatal(err)
		}
		if !found || time.Now().After(deadline) {
			break
		}
	}
	if found {
		t.Error("a cancelled statement is still on the server ten seconds after the cancel")
	}
	if _, err := holder.ExecContext(t.Context(), "UNLOCK TABLES"); err != nil {
		t.Fatal(err)
	}
	// Give a statement that wasn't stopped time to get the lock and run.
	time.Sleep(500 * time.Millisecond)
	added, err := db.Exists(t.Context(), "SELECT 1 FROM information_schema.columns WHERE table_name = 'waits' AND column_name = 'late'")
	if err != nil {
		t.Fatal(err)
	}
	if added {
		t.Error("the cancelled ALTER TABLE ran once the lock was released")
	}
	// The pool still works after the kills.
	for range 5 {
		if found, err := db.Exists(t.Context(), "SELECT 1"); err != nil || !found {
			t.Fatalf("after a cancel: %v, %v", found, err)
		}
	}
}

// Errors from the server come back as they are, and never hold the DSN.
func TestErrorsFromMySQL(t *testing.T) {
	port, db := startMySQL(t)
	if _, err := db.Exists(t.Context(), "SELEC 1"); err == nil {
		t.Error("syntax error in a check: want error")
	}
	if err := db.Exec(t.Context(), "CREATE USER dup"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "CREATE USER dup"); err == nil || !strings.Contains(err.Error(), "1396") {
		t.Errorf("duplicate user: err = %v", err)
	}
	// Two statements in one string are refused, whatever the DSN asks for.
	multi := openDSN(t, withParam(mytest.DSN(port, mytest.Admin, mytest.Admin), "multiStatements", "true"))
	if err := multi.Exec(t.Context(), "SELECT 1; CREATE USER multi"); err == nil {
		t.Error("two statements in one Exec: want an error")
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM mysql.user WHERE user = 'multi'"); err != nil || found {
		t.Errorf("the second statement ran: %v, %v", found, err)
	}

	const secret = "S3CRETpw"
	for _, dsn := range []string{
		mytest.DSN(port, mytest.Admin, secret),                             // wrong password
		mytest.DSN(port, "nobody"+secret, secret),                          // no such user: the server names the user
		mytest.DSN(1, mytest.Admin, secret),                                // nothing listening
		withParam(mytest.DSN(port, mytest.Admin, secret), "timeout", "1s"), // with parameters
	} {
		bad := openDSN(t, dsn)
		_, err := bad.Exists(t.Context(), "SELECT 1")
		if err == nil {
			t.Errorf("%s: want an error", dsn)
			continue
		}
		if strings.Contains(err.Error(), secret+"@") || strings.Contains(err.Error(), ":"+secret) || strings.Contains(err.Error(), "@tcp(") {
			t.Errorf("error shows the DSN: %v", err)
		}
	}
}

// No value passed as ? shows in an error, not even part of one: here a
// password around a syntax error, a duplicate value and a duplicate user,
// in a step's apply and in a check.
func TestValuesNeverInErrors(t *testing.T) {
	_, db := startMySQL(t)
	const secret = "E2E-Secret-PW-9q7"
	long := strings.Repeat(secret, 10) // MySQL cuts long values short in errors
	if err := db.Exec(t.Context(), "CREATE TABLE u (v varchar(200) PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "INSERT INTO u VALUES (?), (?)", secret, long); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "CREATE USER ?@? IDENTIFIED BY ?", "zz", "%", secret); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		run  func() error
		num  uint16
	}{
		{"syntax error in CREATE USER", func() error {
			return db.Exec(t.Context(), "CREATE USERR ?@? IDENTIFIED BY ?", "zz", "%", secret)
		}, 1064},
		{"syntax error after the password", func() error {
			return db.Exec(t.Context(), "CREATE USER ?@? IDENTIFIED BY ? PASWORD EXPIRE", "zz2", "%", secret)
		}, 1064},
		{"duplicate entry", func() error { return db.Exec(t.Context(), "INSERT INTO u VALUES (?)", secret) }, 1062},
		{"long duplicate entry", func() error { return db.Exec(t.Context(), "INSERT INTO u VALUES (?)", long) }, 1062},
		{"duplicate user", func() error {
			return db.Exec(t.Context(), "CREATE USER ?@? IDENTIFIED BY ?", "zz", "%", secret)
		}, 1396},
		{"syntax error in a check", func() error {
			_, err := db.Exists(t.Context(), "SELEC 1 FROM u WHERE v = ?", secret)
			return err
		}, 1064},
	}
	for _, tt := range tests {
		err := tt.run()
		if err == nil {
			t.Errorf("%s: no error", tt.name)
			continue
		}
		t.Logf("%s: %v", tt.name, err)
		if strings.Contains(err.Error(), secret[:4]) {
			t.Errorf("%s: the error shows the value: %v", tt.name, err)
		}
		if me, ok := errors.AsType[*mysql.MySQLError](err); !ok || me.Number != tt.num {
			t.Errorf("%s: error %v, want number %d", tt.name, err, tt.num)
		}
	}
}

// A connection made read-only on purpose stays read-only after a check.
func TestReadOnlyConnectionStaysReadOnly(t *testing.T) {
	port, admin := startMySQL(t)
	if err := admin.Exec(t.Context(), "CREATE TABLE kept (id int)"); err != nil {
		t.Fatal(err)
	}
	db := openDSN(t, withParam(mytest.DSN(port, mytest.Admin, mytest.Admin), "transaction_read_only", "1"))
	db.DB.SetMaxOpenConns(1)
	for i := range 2 {
		if err := db.Exec(t.Context(), "INSERT INTO kept VALUES (1)"); err == nil {
			t.Fatalf("Exec %d on a read-only connection succeeded", i)
		}
		if _, err := db.Exists(t.Context(), "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	}
}

// A session character set in which a multibyte character can hide a
// backslash is refused before any statement, however it was set: in gbk,
// the value below would end its quotes and match every row.
func TestUnsafeCharsetRefused(t *testing.T) {
	port, _ := startMySQL(t)
	dsn := mytest.DSN(port, mytest.Admin, mytest.Admin)
	const breakout = "\xbf' OR 1=1 -- "
	for _, d := range []string{
		withParam(dsn, "character_set_client", "gbk"),
		withParam(dsn, "character_set_connection", "big5"),
		withParam(dsn, "collation_connection", "sjis_japanese_ci"),
		withParam(dsn, "@@session.character_set_client", "cp932"),
		withParam(withParam(dsn, "character_set_client", "gb18030"), "character_set_connection", "gb18030"),
	} {
		db := openDSN(t, d)
		found, err := db.Exists(t.Context(), "SELECT 1 FROM DUAL WHERE ? = 'x'", breakout)
		if err == nil || !strings.Contains(err.Error(), "use utf8mb4") {
			t.Errorf("%s: Exists = %v, %v; want the charset refused", d, found, err)
		}
		if err := db.Exec(t.Context(), "DO ?", breakout); err == nil {
			t.Errorf("%s: Exec ran", d)
		}
	}

	// Set by an earlier statement on the same connection.
	db := openDSN(t, dsn)
	db.DB.SetMaxOpenConns(1)
	if err := db.Exec(t.Context(), "SET NAMES gbk"); err != nil {
		t.Fatal(err)
	}
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM DUAL WHERE ? = 'x'", breakout); err == nil || found {
		t.Errorf("after SET NAMES gbk: Exists = %v, %v; want the charset refused", found, err)
	}
	// The refused connection is dropped; the next one is utf8mb4 again.
	if found, err := db.Exists(t.Context(), "SELECT 1 FROM DUAL WHERE ? = 'x'", breakout); err != nil || found {
		t.Errorf("on a new connection: Exists = %v, %v; want false, nil", found, err)
	}

	// Character sets that can't hide a backslash are fine.
	for _, cs := range []string{"latin1", "gb2312", "utf8mb4"} {
		db := openDSN(t, withParam(dsn, "character_set_client", cs))
		if found, err := db.Exists(t.Context(), "SELECT 1 FROM DUAL WHERE ? = 'x'", breakout); err != nil || found {
			t.Errorf("%s: Exists = %v, %v; want false, nil", cs, found, err)
		}
	}
}
