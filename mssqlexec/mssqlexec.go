// Package mssqlexec runs SQL for process steps against Microsoft SQL Server,
// on database/sql with the go-mssqldb driver. It is a package of its own so
// that a process that doesn't use SQL Server never downloads this driver.
//
// Its DB is a sqlexec.Executor, so steps are sqlexec.Step values, as for
// PostgreSQL:
//
//	db, err := mssqlexec.Open(dsn)
//	step := &sqlexec.Step{
//		StepName:   "app-db",
//		CheckQuery: sqlexec.Query{SQL: "SELECT 1 FROM sys.databases WHERE name = @p1", Args: []any{name}},
//		ApplyQuery: sqlexec.Query{SQL: "CREATE DATABASE " + mssqlexec.Ident(name)},
//		Exec:       db,
//	}
//
// Never put a value into SQL text as it is. Pass values as bind parameters
// (@p1, @p2, ... and Args); the server gets them apart from the statement.
// SQL Server doesn't take parameters in some statements, such as CREATE
// LOGIN ... WITH PASSWORD; quote those values with Literal. Names can never
// be parameters; quote them with Ident.
//
// SQL Server has no read-only transaction. A check runs in a transaction
// that is always rolled back, on a connection that is closed afterwards, so
// what it changes in data, schema or logins is undone, and SQL Server
// refuses statements that can't run in a transaction (CREATE DATABASE,
// ALTER DATABASE, BACKUP, RECONFIGURE). That doesn't undo what isn't
// transactional: sequence and identity values a check uses up, procedures
// with effects outside the database (xp_cmdshell, sp_send_dbmail), or a
// check that commits the transaction itself, which DB reports as an error
// after the fact. For a guarantee, open the DB that runs checks with a login
// that can only read.
//
// SQL Server can quote a value in an error, bound or not (The duplicate key
// value is (...), Conversion failed when converting the nvarchar value
// '...'). So when a statement has parameters or a quote (' or "), a server
// error's messages are cut at their first quote or parenthesis; the error
// number stays.
//
// When a statement's context ends (a step's timeout, Ctrl-C), the driver
// asks the server to stop it and waits for the server to confirm, so a
// statement waiting for a lock doesn't run once it gets it.
package mssqlexec

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	mssql "github.com/microsoft/go-mssqldb"
)

// DB runs queries for sqlexec steps. It implements sqlexec.Executor.
type DB struct {
	DB *sql.DB
}

// Open connects lazily to the SQL Server described by dsn, a URL
// (sqlserver://user:password@host:1433?database=app) or an ADO connection
// string (server=host;user id=app;password=...;database=app). The DSN may
// hold a password, so it never appears in errors.
func Open(dsn string) (*DB, error) {
	// The driver's parse errors can quote parts of the DSN, so they are not
	// passed on.
	c, err := mssql.NewConnector(dsn)
	if err != nil {
		return nil, errors.New("mssqlexec: invalid connection string")
	}
	return &DB{DB: sql.OpenDB(c)}, nil
}

// Close closes the underlying handle.
func (d *DB) Close() error { return d.DB.Close() }

// Exists runs query in a transaction that is always rolled back, on a
// connection of its own that is closed afterwards, and reports whether the
// query returns at least one row.
func (d *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	conn, err := d.DB.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	// Closing the connection also rolls back anything still open on it, and
	// drops whatever the check set on its session.
	defer conn.Raw(func(any) error { return driver.ErrBadConn })
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // never commit what a check did
	found, err := exists(ctx, tx, query, args)
	err = hideValues(err, query, args)
	// The transaction must still be open. A check that committed it has run
	// outside it since, and what it did then is kept; SQL Server also ends a
	// transaction itself on some errors (a deadlock). Say so even when the
	// check failed later on.
	var open int
	if cerr := tx.QueryRowContext(ctx, "SELECT @@TRANCOUNT").Scan(&open); cerr != nil {
		if err == nil {
			return false, cerr
		}
	} else if open != 1 {
		err = errors.Join(err, errEnded)
	}
	if err != nil {
		return false, err
	}
	return found, nil
}

var errEnded = errors.New("mssqlexec: the check's transaction ended before it finished (a COMMIT or ROLLBACK in the check, or an error that ends transactions, such as a deadlock); what it did after a COMMIT is kept")

func exists(ctx context.Context, tx *sql.Tx, query string, args []any) (bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	if err := rows.Err(); err != nil {
		return false, err
	}
	// Close reads the rest of the batch, so its errors count too.
	return found, rows.Close()
}

// Exec runs a statement.
func (d *DB) Exec(ctx context.Context, stmt string, args ...any) error {
	_, err := d.DB.ExecContext(ctx, stmt, args...)
	return hideValues(err, stmt, args)
}

// hideValues cuts a server error's messages at their first quote or
// parenthesis when stmt has parameters or may hold a string literal: a ' or,
// with QUOTED_IDENTIFIER OFF, a ". SQL Server quotes values there.
func hideValues(err error, stmt string, args []any) error {
	if err == nil || (len(args) == 0 && !strings.ContainsAny(stmt, `'"`)) {
		return err
	}
	me, ok := errors.AsType[mssql.Error](err)
	if !ok {
		return err // the driver's own errors don't quote values
	}
	cut := func(e mssql.Error) mssql.Error {
		if i := strings.IndexAny(e.Message, `'"(`); i >= 0 {
			e.Message = strings.TrimRight(e.Message[:i], " ") + " ... (the rest is cut: it can hold a value)"
		}
		e.All = nil
		return e
	}
	out := cut(me)
	for _, e := range me.All {
		out.All = append(out.All, cut(e))
	}
	return out
}

// Ident quotes an identifier, such as a database, table, login or user name,
// for use in SQL text, with brackets, which SQL Server reads as quotes
// whatever QUOTED_IDENTIFIER is. Pass several parts for a qualified name:
// Ident("app", "dbo", "users") gives [app].[dbo].[users].
func Ident(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteByte('[')
		b.WriteString(strings.ReplaceAll(p, "]", "]]"))
		b.WriteByte(']')
	}
	return b.String()
}

// Literal quotes s as a Unicode string literal (N'...') for SQL text, for
// values SQL Server won't take as parameters, such as a login's PASSWORD. It
// doubles single quotes; SQL Server has no other escape in a string. A NUL
// character is an error.
func Literal(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("mssqlexec: a SQL literal can't contain a NUL character")
	}
	return "N'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}
