// Package sqlexec runs SQL for process steps, on database/sql with the pgx
// driver for PostgreSQL. The steps themselves, Step and Query, are in package
// sqlstep, which has no driver, and are aliased here; a process for another
// database uses sqlstep and not this package, so it doesn't download pgx.
//
// Never put a value into SQL text as it is. In queries and DML (SELECT,
// INSERT, UPDATE, DELETE), pass values as bind parameters ($1, $2, ...).
// PostgreSQL doesn't accept bind parameters in DDL and other utility
// statements (CREATE ROLE ... PASSWORD $1 is a syntax error), so there quote
// string values with Literal, and format numbers with strconv. Identifiers
// such as role, database and extension names can never be bound; quote them
// with Ident:
//
//	sqlexec.Query{SQL: "SELECT 1 FROM pg_roles WHERE rolname = $1", Args: []any{name}}
//
//	pw, err := sqlexec.Literal(password)
//	sqlexec.Query{SQL: "CREATE ROLE " + sqlexec.Ident(name) + " LOGIN PASSWORD " + pw}
//
// Check queries run in a read-only transaction, so a check can't write data
// or schema, including during a dry run. Functions with other side effects
// (pg_reload_conf, for example) still run, so keep checks to plain queries.
package sqlexec

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/TheLoomLabs/zoidberg/sqlstep"
)

// The types below have no PostgreSQL in them: they are the steps and the fake
// of package sqlstep, which MySQL and SQL Server processes use too without
// downloading the PostgreSQL driver. These are aliases, so code that names
// them here keeps working.
type (
	// Executor runs queries for steps. See [sqlstep.Executor].
	Executor = sqlstep.Executor
	// Query is SQL text with its bind parameters. See [sqlstep.Query].
	Query = sqlstep.Query
	// Step is an engine.Step made of a check query and an apply statement.
	// See [sqlstep.Step].
	Step = sqlstep.Step
	// Call is one query or statement a Fake received. See [sqlstep.Call].
	Call = sqlstep.Call
	// Fake records calls and answers them with Func, for tests. See [sqlstep.Fake].
	Fake = sqlstep.Fake
)

// DB is an Executor over a database/sql handle.
type DB struct {
	DB *sql.DB
}

// Open connects lazily to the PostgreSQL server described by dsn, a URL
// (postgres://...) or a key=value connection string. The DSN may hold a
// password, so it never appears in errors.
func Open(dsn string) (*DB, error) {
	// Validate first: pgx's parse errors can quote the DSN, so they are not
	// passed on.
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("sqlexec: invalid connection string")
	}
	// When ctx ends (a step's timeout, Ctrl-C), ask the server to cancel the
	// statement too. Only closing the connection, pgx's default, leaves a
	// statement waiting on a lock to run, and commit, once it gets it.
	cfg.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: cancelGrace}
	}
	return &DB{DB: stdlib.OpenDB(*cfg)}, nil
}

// cancelGrace is how long a cancelled statement waits for the server to
// confirm the cancel before the connection is closed.
const cancelGrace = 5 * time.Second

// Close closes the underlying handle.
func (d *DB) Close() error { return d.DB.Close() }

// Exists runs query in a read-only transaction, so PostgreSQL rejects any
// write it attempts.
func (d *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	tx, err := d.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // nothing to commit
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	if err := rows.Err(); err != nil {
		return false, err
	}
	return found, rows.Close()
}

func (d *DB) Exec(ctx context.Context, stmt string, args ...any) error {
	_, err := d.DB.ExecContext(ctx, stmt, args...)
	return err
}

// Ident quotes an identifier, such as a role or database name, for use in
// SQL text. Pass several parts for a qualified name: Ident("app", "users")
// gives "app"."users".
func Ident(parts ...string) string {
	return pgx.Identifier(parts).Sanitize()
}

// Literal quotes s as a string literal for SQL text, for values PostgreSQL
// won't take as bind parameters, such as a role's PASSWORD. It doubles single
// quotes and, when s holds a backslash, doubles those too and uses the E'...'
// form, so the result is correct whatever standard_conforming_strings is.
// PostgreSQL text can't hold a NUL byte, so s with one is an error.
func Literal(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", errors.New("sqlexec: a SQL literal can't contain a NUL byte")
	}
	s = strings.ReplaceAll(s, `'`, `''`)
	if strings.Contains(s, `\`) {
		// The leading space keeps E from joining a preceding identifier.
		return ` E'` + strings.ReplaceAll(s, `\`, `\\`) + `'`, nil
	}
	return `'` + s + `'`, nil
}

// Role returns a step that makes sure the group role role exists: a role
// that can't log in, which holds privileges for its members. The check
// passes the name as a bind parameter and finds any role of that name; the
// CREATE ROLE quotes it with Ident. PostgreSQL keeps only the first 63 bytes
// of a name, in the statement and in the check alike, so two names that
// differ only after that are the same role: reject longer names before
// building the step.
func Role(name string, db Executor, role string) *Step {
	return &Step{
		StepName:   name,
		CheckQuery: Query{SQL: "SELECT 1 FROM pg_roles WHERE rolname = $1", Args: []any{role}},
		ApplyQuery: Query{SQL: "CREATE ROLE " + Ident(role) + " NOLOGIN"},
		Exec:       db,
		Change:     "run: CREATE ROLE " + Ident(role) + " NOLOGIN",
	}
}

// Grant returns a step that makes sure member is a member of role, so it
// has role's privileges. Both must exist. The check passes the names as
// bind parameters; the GRANT quotes them with Ident.
func Grant(name string, db Executor, role, member string) *Step {
	return &Step{
		StepName: name,
		CheckQuery: Query{SQL: `SELECT 1 FROM pg_auth_members m
			JOIN pg_roles r ON r.oid = m.roleid
			JOIN pg_roles u ON u.oid = m.member
			WHERE r.rolname = $1 AND u.rolname = $2`, Args: []any{role, member}},
		ApplyQuery: Query{SQL: "GRANT " + Ident(role) + " TO " + Ident(member)},
		Exec:       db,
		Change:     "run: GRANT " + Ident(role) + " TO " + Ident(member),
	}
}
