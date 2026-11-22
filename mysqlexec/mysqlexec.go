// Package mysqlexec runs SQL for process steps against MySQL and MariaDB, on
// database/sql with the go-sql-driver/mysql driver. It is a package of its
// own so that a process using only PostgreSQL never downloads this driver.
// Its tests run against MySQL 8.4; it uses only statements MariaDB has too,
// but isn't tested against MariaDB.
//
// Its DB is a sqlexec.Executor, so steps are sqlexec.Step values, as for
// PostgreSQL:
//
//	db, err := mysqlexec.Open(dsn)
//	step := &sqlexec.Step{
//		StepName:   "app-user",
//		CheckQuery: sqlexec.Query{SQL: "SELECT 1 FROM mysql.user WHERE user = ? AND host = ?", Args: []any{name, "%"}},
//		ApplyQuery: sqlexec.Query{SQL: "CREATE USER ?@? IDENTIFIED BY ?", Args: []any{name, "%", password}},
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
	"cmp"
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

// DB runs queries for sqlexec steps. It implements sqlexec.Executor.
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
// whatever the DSN says. With interpolation the driver refuses character sets
// in which a multibyte character can hide a quote (big5, cp932, gb2312, gbk,
// sjis); use utf8mb4.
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

// cancelGrace is how long a cancel waits for the server to stop the
// statement.
const cancelGrace = 5 * time.Second

// Close closes the underlying handle.
func (d *DB) Close() error { return d.DB.Close() }

// Exists runs query in a read-only transaction and reports whether it
// returns at least one row. The session is read-only too, for the query
// alone: MySQL commits a transaction before a statement such as CREATE TABLE
// or CREATE USER and runs it outside, so a read-only transaction by itself
// doesn't stop those.
func (d *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	var found bool
	err := d.run(ctx, func(conn *sql.Conn) (err error) {
		if _, err := conn.ExecContext(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
			return err
		}
		defer func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
			defer cancel()
			if _, rerr := conn.ExecContext(rctx, "SET SESSION TRANSACTION READ WRITE"); rerr != nil {
				// A read-only connection must not go back to the pool, where
				// Exec would get it.
				conn.Raw(func(any) error { return driver.ErrBadConn })
				err = cmp.Or(err, rerr)
			}
		}()
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback() // nothing to commit
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		found = rows.Next()
		if err := rows.Err(); err != nil {
			return err
		}
		return rows.Close()
	})
	return found, err
}

// Exec runs a statement.
func (d *DB) Exec(ctx context.Context, stmt string, args ...any) error {
	return d.run(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, stmt, args...)
		return err
	})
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
	if err := conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
		return err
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
// own.
func (d *DB) kill(ctx context.Context, id uint64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
	defer cancel()
	db := d.DB
	if d.connector != nil {
		db = sql.OpenDB(d.connector)
		defer db.Close()
	}
	_, err := db.ExecContext(ctx, "KILL QUERY "+strconv.FormatUint(id, 10))
	if me, ok := errors.AsType[*mysql.MySQLError](err); ok && me.Number == errUnknownThread {
		return nil // the server has already ended that connection
	}
	return err
}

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
