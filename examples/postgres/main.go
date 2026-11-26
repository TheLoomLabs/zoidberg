// Command pgops manages PostgreSQL roles, users and extensions as a process:
//
//	pgops postgres role create --name app
//	pgops postgres user create --name alice --role app
//	pgops postgres extension enable --name pgcrypto
//
// Every action checks before it changes anything, so re-running it is safe,
// --dry-run shows what would happen, and a run that fails part-way continues
// with --resume.
//
// Each server is a target in ~/.config/pgops/targets.json, whose dsn secret
// is a reference to its connection string:
//
//	{"targets": {"prod": {"confirm": true, "secrets": {"dsn": "keychain:pgops/prod"}}}}
//
//	pgops --target prod postgres role create --name app
//
// --dsn takes such a reference too, never the connection string itself:
// flags end up in shell history, and parameter values are written to the
// audit log. Without either, the connection string comes from PGOPS_DSN.
//
// A new user's password comes from PGOPS_PASSWORD. It never reaches the
// server either: pgops sends a SCRAM-SHA-256 verifier.
//
// PGOPS_DSN and PGOPS_PASSWORD are always used as they are. To keep either
// secret elsewhere, set PGOPS_DSN_REF or PGOPS_PASSWORD_REF instead, to a
// secret reference such as keychain:pgops/new-user, env:NAME,
// op://vault/item/field or vault:mount/path#field. Every reference is resolved when a step needs it.
// Setting both a variable and its _REF is an error.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

const (
	dsnEnv      = "PGOPS_DSN"
	passwordEnv = "PGOPS_PASSWORD"
	refSuffix   = "_REF" // PGOPS_DSN_REF, PGOPS_PASSWORD_REF
)

func main() {
	connect := func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }
	os.Exit(cli.ExitCode(newTool(os.Getenv, &secret.Local{}, connect).Execute()))
}

// newTool builds the pgops command tree. getenv, secrets and connect are
// parameters so tests can supply their own environment, secrets and
// database.
func newTool(getenv func(string) string, secrets secret.Resolver, connect func(dsn string) (sqlexec.Executor, error)) *cobra.Command {
	// setting returns the value of name, or resolves the reference in
	// name_REF. Only steps call it, so `config show`, `docs` and --help never
	// resolve a reference or prompt for Keychain or 1Password access.
	setting := func(ctx context.Context, name string) (string, error) {
		value, ref := getenv(name), getenv(name+refSuffix)
		switch {
		case value != "" && ref != "":
			return "", fmt.Errorf("set %s or %s, not both", name, name+refSuffix)
		case ref == "":
			return value, nil
		}
		value, err := secrets.Resolve(ctx, ref)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name+refSuffix, err)
		}
		return value, nil
	}
	// db returns a connection to the server ref names, or to PGOPS_DSN's
	// when ref is empty. Steps open it through connectOnUse, so `config
	// show`, `docs` and --help work without a server or a DSN.
	db := func(ref string) sqlexec.Executor {
		return connectOnUse(func(ctx context.Context) (sqlexec.Executor, error) {
			if ref != "" {
				dsn, err := secrets.Resolve(ctx, ref)
				if err != nil {
					return nil, fmt.Errorf("--dsn: %w", err)
				}
				return connect(dsn)
			}
			dsn, err := setting(ctx, dsnEnv)
			if err != nil {
				return nil, err
			}
			if dsn == "" {
				return nil, fmt.Errorf("use --target, or set %s to the server's connection string or %s to a reference to it", dsnEnv, dsnEnv+refSuffix)
			}
			return connect(dsn)
		})
	}
	dsn := cli.Param{
		Name:     "dsn",
		Usage:    "a secret reference to the connection string, such as keychain:pgops/prod; usually from the target (default: " + dsnEnv + ")",
		Validate: checkRef,
	}

	postgres := cli.System{
		Name:   "postgres",
		Short:  "Roles, users and extensions on a PostgreSQL server",
		Config: map[string]string{"connection": describeDSN(getenv(dsnEnv), getenv(dsnEnv+refSuffix))},
		Resources: []cli.Resource{
			{
				Name:  "role",
				Short: "Group roles, which hold privileges and can't log in",
				Actions: []cli.Action{{
					Name:   "create",
					Short:  "Create a NOLOGIN group role",
					Params: []cli.Param{{Name: "name", Usage: "role name", Required: true, Validate: checkName}, dsn},
					Examples: []cli.Example{
						{Args: "--name app --dry-run", Text: "See whether the app role would be created"},
						{Args: "--name app --target prod", Text: "Create the app role on the prod target"},
					},
					Build: func(v cli.Values) ([]engine.Step, error) {
						name := v["name"]
						exec := db(v["dsn"])
						return []engine.Step{
							engine.Purpose(sqlexec.Role("create-role", exec, name), "the role users are granted, which holds the privileges"),
						}, nil
					},
				}},
			},
			{
				Name:  "user",
				Short: "Login roles for people and applications",
				Actions: []cli.Action{{
					Name:  "create",
					Short: "Create a login role with a password and grant it a group role (password from " + passwordEnv + " or " + passwordEnv + refSuffix + ")",
					Params: []cli.Param{
						{Name: "name", Usage: "user name", Required: true, Validate: checkName},
						{Name: "role", Usage: "existing group role to grant", Required: true, Validate: checkName},
						dsn,
					},
					Examples: []cli.Example{
						{Args: "--name ada --role app", Text: "Create the login ada, with the password in PGOPS_PASSWORD, as a member of app"},
					},
					Build: func(v cli.Values) ([]engine.Step, error) {
						user, role := v["name"], v["role"]
						exec := db(v["dsn"])
						return []engine.Step{
							// Fails the run, before anything changes, if the group
							// role is missing.
							&requireRole{exec: exec, role: role},
							// Two steps with their own checks, so a failure after the
							// user exists resumes at the grant.
							&createUser{exec: exec, user: user, password: func(ctx context.Context) (string, error) { return setting(ctx, passwordEnv) }},
							sqlexec.Grant("grant-role", exec, role, user),
						}, nil
					},
				}},
			},
			{
				Name:  "extension",
				Short: "Extensions in the connected database",
				Actions: []cli.Action{{
					Name:   "enable",
					Short:  "Create an extension in the connected database",
					Params: []cli.Param{{Name: "name", Usage: "extension name, such as pgcrypto", Required: true, Validate: checkName}, dsn},
					Build: func(v cli.Values) ([]engine.Step, error) {
						name := v["name"]
						exec := db(v["dsn"])
						return []engine.Step{
							&sqlexec.Step{
								StepName:   "create-extension",
								CheckQuery: sqlexec.Query{SQL: "SELECT 1 FROM pg_extension WHERE extname = $1", Args: []any{name}},
								ApplyQuery: sqlexec.Query{SQL: "CREATE EXTENSION " + sqlexec.Ident(name)},
								Exec:       exec,
							},
						}, nil
					},
				}},
			},
		},
	}
	return cli.New("pgops", postgres)
}

// connectOnUse returns an Executor that calls open the first time a step
// uses it. Build stays free of side effects, as cli requires, and a missing
// or invalid PGOPS_DSN fails the first step instead.
func connectOnUse(open func(context.Context) (sqlexec.Executor, error)) sqlexec.Executor {
	return &lazyDB{open: open}
}

type lazyDB struct {
	open func(context.Context) (sqlexec.Executor, error)
	once sync.Once
	db   sqlexec.Executor
	err  error
}

// get opens the connection once, with the context of the first step that
// needs it.
func (l *lazyDB) get(ctx context.Context) (sqlexec.Executor, error) {
	l.once.Do(func() { l.db, l.err = l.open(ctx) })
	return l.db, l.err
}

func (l *lazyDB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	db, err := l.get(ctx)
	if err != nil {
		return false, err
	}
	return db.Exists(ctx, query, args...)
}

func (l *lazyDB) Exec(ctx context.Context, stmt string, args ...any) error {
	db, err := l.get(ctx)
	if err != nil {
		return err
	}
	return db.Exec(ctx, stmt, args...)
}

// requireRole is a step that only checks: it is done when the group role
// exists (a role that can't log in), and fails the run with a clear message
// when it doesn't.
type requireRole struct {
	exec sqlexec.Executor
	role string
}

func (r *requireRole) Name() string { return "require-role" }

func (r *requireRole) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	exists, err := r.exec.Exists(ctx, "SELECT 1 FROM pg_roles WHERE rolname = $1", r.role)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, fmt.Errorf("group role %q doesn't exist; create it first with: pgops postgres role create --name %s", r.role, r.role)
	}
	group, err := r.exec.Exists(ctx, "SELECT 1 FROM pg_roles WHERE rolname = $1 AND NOT rolcanlogin", r.role)
	if err != nil {
		return false, err
	}
	if !group {
		return false, fmt.Errorf("role %q is a login role, not a group role; grant users a role that can't log in", r.role)
	}
	return true, nil
}

// Doc says what the check looks for, for docs.
func (r *requireRole) Doc() string {
	return "check: SELECT 1 FROM pg_roles WHERE rolname = $1, then that it can't log in\napply: none, the run fails when the role is missing"
}

func (r *requireRole) Apply(context.Context, *engine.Env) error {
	return errors.New("require-role only checks") // not reached: Check fails instead
}

// createUser creates a login role. It reads the password only when it has
// to create the user, so dry runs and resumes past it don't need one, and it
// sends the server a SCRAM verifier instead of the password: a statement
// with a cleartext PASSWORD can end up in the server log, for example when
// it fails.
type createUser struct {
	exec     sqlexec.Executor
	user     string
	password func(context.Context) (string, error)
}

func (c *createUser) Name() string { return "create-user" }

func (c *createUser) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	return c.exec.Exists(ctx, "SELECT 1 FROM pg_roles WHERE rolname = $1", c.user)
}

// Doc says what the step runs, for docs, without the password.
func (c *createUser) Doc() string {
	return "check: SELECT 1 FROM pg_roles WHERE rolname = $1\n" +
		"apply: CREATE ROLE " + sqlexec.Ident(c.user) + " LOGIN PASSWORD '<a SCRAM verifier of the password>'\n" +
		"secret: the password from " + passwordEnv + ", or the reference in " + passwordEnv + refSuffix
}

// Describe says what a dry run would create. It names the user, never the
// password, and doesn't read it.
func (c *createUser) Describe(context.Context, *engine.Env) (string, error) {
	return "create login role " + sqlexec.Ident(c.user) + ", with the password from " + passwordEnv + " (not shown)", nil
}

func (c *createUser) Apply(ctx context.Context, _ *engine.Env) error {
	password, err := c.password(ctx)
	if err != nil {
		return err
	}
	if password == "" {
		return fmt.Errorf("set %s to the new user's password, or %s to a reference to it", passwordEnv, passwordEnv+refSuffix)
	}
	verifier, err := sqlexec.ScramSHA256(password)
	if err != nil {
		return err
	}
	pw, err := sqlexec.Literal(verifier)
	if err != nil {
		return err
	}
	return c.exec.Exec(ctx, "CREATE ROLE "+sqlexec.Ident(c.user)+" LOGIN PASSWORD "+pw)
}

// checkName rejects names PostgreSQL would silently truncate: it keeps 63
// bytes of an identifier, so two longer names that start the same would be
// one role.
func checkName(name string) error {
	if len(name) > 63 {
		return fmt.Errorf("%q is longer than PostgreSQL's 63-byte limit", name)
	}
	return nil
}

// checkRef refuses a --dsn that isn't a secret reference: the connection
// string holds a password, and a flag's value ends up in shell history and
// the audit log.
func checkRef(value string) error {
	if !secret.IsRef(value) {
		return errors.New("use a secret reference to the connection string, such as keychain:pgops/prod, not the string itself")
	}
	return nil
}

// describeDSN shows which server and database a DSN points at, without its
// password. For a reference, it shows the reference: resolving it here could
// prompt for Keychain or 1Password access.
func describeDSN(dsn, ref string) string {
	switch {
	case dsn != "" && ref != "":
		return "both " + dsnEnv + " and " + dsnEnv + refSuffix + " are set"
	case ref != "" && !secret.IsRef(ref):
		// Maybe a DSN set in the wrong variable: don't show it.
		return "not a secret reference (" + dsnEnv + refSuffix + ")"
	case ref != "":
		return ref + " (" + dsnEnv + refSuffix + ")"
	case dsn == "":
		return "not set (" + dsnEnv + " or " + dsnEnv + refSuffix + ")"
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "invalid (" + dsnEnv + ")"
	}
	return fmt.Sprintf("%s@%s:%d/%s", cfg.User, cfg.Host, cfg.Port, cfg.Database)
}
