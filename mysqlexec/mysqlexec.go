// Package mysqlexec runs SQL for process steps against MySQL and MariaDB, on
// database/sql with the go-sql-driver/mysql driver. It is a package of its
// own so that a process using only PostgreSQL never downloads this driver.
// Its tests run against MySQL 8.4; it uses only statements MariaDB has too,
// but isn't tested against MariaDB.
//
// Its DB is a sqlstep.Executor, so steps are sqlstep.Step values, as for
// PostgreSQL:
//
//	db, err := mysqlexec.Open(dsn)
//	step := &sqlstep.Step{
//		StepName:   "app-user",
//		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM mysql.user WHERE user = ? AND host = ?", Args: []any{name, "%"}},
//		ApplyQuery: sqlstep.Query{SQL: "CREATE USER ?@? IDENTIFIED BY ?", Args: []any{name, "%", password}},
//		Exec:       db,
//	}
//
// Never put a value into SQL text as it is; pass it as a ? parameter. Open
// makes the driver put parameters into the statement itself, quoted as
// strings for the connection's sql_mode (NO_BACKSLASH_ESCAPES and
// ANSI_QUOTES included), so ? works in every statement, CREATE USER and
// GRANT among them, not only where MySQL takes a bind parameter.
// Identifiers such as database, table and role names can't be parameters;
// quote them with Ident.
//
// Since parameters are in the statement text, MySQL can quote them in an
// error: a syntax error quotes the statement from where it went wrong, a
// password included. So when a statement has parameters, a server error's
// message is cut at its first quote; the error number stays. The server's
// own statement logs, such as the general log, still show the values.
//
// Check queries run in a read-only transaction on a read-only session, so
// MySQL refuses a check that tries to change data, schema or accounts,
// including during a dry run. Statements that change the server rather than
// its data (SET GLOBAL, FLUSH, KILL) and stored procedures, which can turn
// read-only off, still run, so keep checks to plain queries.
//
// When a statement's context ends (a step's timeout, Ctrl-C), DB stops the
// statement on the server with KILL QUERY, as well as closing the
// connection: a closed connection alone can leave a statement that waits for
// a lock to run once it gets it.
package mysqlexec

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// DB runs queries for sqlstep steps. It implements sqlstep.Executor.
type DB struct {
	DB *sql.DB

	// connector opens the connection that sends KILL QUERY, outside DB's
	// pool, so a full pool can't hold up a cancel. Open sets it; without it
	// the kill goes through DB.
	connector driver.Connector
}

// Open connects lazily to the MySQL or MariaDB server described by dsn, in
// the driver's form: user:password@tcp(host:3306)/dbname?param=value. The
// DSN may hold a password, so it never appears in errors.
//
// Open turns the driver's interpolateParams on and multiStatements off,
// whatever the DSN says. Character sets in which a multibyte character can
// hide a backslash, and so let a value out of its quotes (big5, cp932,
// gb18030, gbk, sjis), are refused: here when the DSN's charset or collation
// names one, and before every statement when the session uses one, however
// it was set (a DSN parameter such as character_set_client, or SET NAMES in
// an earlier statement). Use utf8mb4.
func Open(dsn string) (*DB, error) {
	cfg, err := config(dsn)
	if err != nil {
		return nil, err
	}
	c, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("mysqlexec: invalid connection settings (a charset such as gbk or sjis can't be used; use utf8mb4)")
	}
	return &DB{DB: sql.OpenDB(c), connector: c}, nil
}

// config parses dsn and sets what Open promises.
func config(dsn string) (*mysql.Config, error) {
	// The driver's parse errors can quote the DSN, so they are not passed on.
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, errors.New("mysqlexec: invalid connection string")
	}
	cfg.InterpolateParams = true
	cfg.MultiStatements = false
	return cfg, nil
}

// cancelGrace is how long a cancel waits for the server to end the
// statement. It is a variable so a test can shorten it.
var cancelGrace = 5 * time.Second

// Close closes the underlying handle.
func (d *DB) Close() error { return d.DB.Close() }

// Exists runs query in a read-only transaction and reports whether it
// returns at least one row. The session is read-only too: MySQL commits a
// transaction before a statement such as CREATE TABLE or CREATE USER and
// runs it outside, so a read-only transaction by itself doesn't stop those.
// The connection is closed afterwards, never reused, so nothing a check sets
// on its session (autocommit, sql_mode, a GET_LOCK lock) reaches a later
// statement.
func (d *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	var found bool
	err := d.run(ctx, func(conn *sql.Conn) error {
		defer conn.Raw(func(any) error { return driver.ErrBadConn })
		if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback() // nothing to commit
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return hideValues(err, args)
		}
		defer rows.Close()
		found = rows.Next()
		if err := rows.Err(); err != nil {
			return hideValues(err, args)
		}
		return hideValues(rows.Close(), args)
	})
	return found, err
}

// Exec runs a statement.
func (d *DB) Exec(ctx context.Context, stmt string, args ...any) error {
	return d.run(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, stmt, args...)
		return hideValues(err, args)
	})
}

// hideValues cuts a server error's message at its first quote when the
// statement had parameters. The driver puts parameters into the statement
// text, and MySQL quotes from it in errors: a syntax error quotes the
// statement from where it went wrong (a password in CREATE USER included),
// and others quote the value they refused (Duplicate entry '...'), cut short
// when long. Everything after the first quote goes, so no part of a value
// can show; the error number stays.
func hideValues(err error, args []any) error {
	if err == nil || len(args) == 0 {
		return err
	}
	me, ok := errors.AsType[*mysql.MySQLError](err)
	if !ok {
		return err // the driver's own errors don't quote statements
	}
	msg := me.Message
	if i := strings.IndexAny(msg, "'\"`"); i >= 0 {
		msg = strings.TrimRight(msg[:i], " ") + " ... (the rest is cut: it can hold a value passed as ?)"
	}
	return &mysql.MySQLError{Number: me.Number, SQLState: me.SQLState, Message: msg}
}

// run calls f with a connection of its own. If ctx ends before f returns,
// it kills the statement f is running on the server and waits for that.
func (d *DB) run(ctx context.Context, f func(*sql.Conn) error) error {
	conn, err := d.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var id uint64
	var client, connection string
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID(), @@SESSION.character_set_client, @@SESSION.character_set_connection").Scan(&id, &client, &connection); err != nil {
		return err
	}
	for _, cs := range []string{client, connection} {
		if unsafeCharsets[strings.ToLower(cs)] {
			conn.Raw(func(any) error { return driver.ErrBadConn })
			return fmt.Errorf("mysqlexec: the connection's character set is %s, in which quoting values isn't safe; use utf8mb4", cs)
		}
	}
	var killErr error
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(killed)
		killErr = d.kill(ctx, id)
	})
	err = f(conn)
	if stop() {
		return err
	}
	// Wait for the kill, so it can't reach a later statement on this
	// connection. A kill that arrives after the statement finished does
	// nothing.
	<-killed
	if killErr != nil {
		return errors.Join(err, fmt.Errorf("mysqlexec: the statement may still be running on the server: %w", killErr))
	}
	return err
}

// kill stops the statement running on connection id, on a connection of its
// own, and returns once the server has ended it: KILL QUERY only tells the
// server to, and the server ends the statement a little later. A caller that
// is told "stopped" has the statement gone, so a lock it releases next can't
// be taken by it. It fails if the statement is still there after cancelGrace.
func (d *DB) kill(ctx context.Context, id uint64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
	defer cancel()
	db := d.DB
	if d.connector != nil {
		db = sql.OpenDB(d.connector)
		defer db.Close()
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.ExecContext(ctx, "KILL QUERY "+strconv.FormatUint(id, 10))
	if me, ok := errors.AsType[*mysql.MySQLError](err); ok && me.Number == errUnknownThread {
		return nil // the server has already ended that connection
	}
	if err != nil {
		return err
	}
	// The connection's statement is on the processlist until it has ended, and
	// the connection itself until the server has cleaned it up. The caller's
	// own connection was closed by the driver or is Sleep once it is over.
	query := "SELECT 1 FROM information_schema.processlist WHERE id = " + strconv.FormatUint(id, 10) + " AND command <> 'Sleep'"
	for wait := time.Millisecond; ; wait = min(2*wait, 25*time.Millisecond) {
		var one int
		err := conn.QueryRowContext(ctx, query).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the server didn't end it within %v", cancelGrace)
		case <-time.After(wait):
		}
	}
}

// unsafeCharsets are the character sets in which the second byte of a
// multibyte character can be a backslash, as the driver lists them.
var unsafeCharsets = map[string]bool{"big5": true, "cp932": true, "gb18030": true, "gbk": true, "sjis": true}

// errUnknownThread is ER_NO_SUCH_THREAD, the answer to KILL for a
// connection that is gone.
const errUnknownThread = 1094

// Ident quotes an identifier, such as a database, table or role name, for
// use in SQL text, with backticks, which MySQL and MariaDB read as quotes
// whatever the sql_mode. Pass several parts for a qualified name:
// Ident("app", "users") gives `app`.`users`.
func Ident(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteByte('`')
		b.WriteString(strings.ReplaceAll(p, "`", "``"))
		b.WriteByte('`')
	}
	return b.String()
}
