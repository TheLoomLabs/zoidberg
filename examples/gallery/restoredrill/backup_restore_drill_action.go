package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// zoidberg:action backup restore drill

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no server: how a connection to PostgreSQL is
// opened, the secrets resolver, and the executor for the scratch server's
// host.
var (
	openDB = func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }

	secrets secret.Resolver = &secret.Local{}

	sshHost = func(host, user string) sshexec.Executor {
		return &sshexec.Client{Addr: host, User: user}
	}
)

// The questions asked of the scratch server. Each returns a row when it is true.
const (
	qClusterName = "SELECT 1 FROM pg_settings WHERE name = 'cluster_name' AND setting = $1"
	qDBExists    = "SELECT 1 FROM pg_database WHERE datname = $1"
	// The database exists and was restored from this dump (its comment says so).
	qRestoredFrom = "SELECT 1 FROM pg_database WHERE datname = $1 AND shobj_description(oid, 'pg_database') = $2"
)

// backupRestoreDrill restores the newest backup into a scratch database and
// checks it. It runs against a scratch server only: the server must say so
// (its cluster_name setting), it must not be the production host, and the
// database it makes, and drops, has to be named drill_something.
//
// The restore host is the scratch server itself, so pg_restore runs there as
// the postgres user over the local socket: no password is on a command line
// or in the environment.
func backupRestoreDrill() cli.Action {
	return cli.Action{
		Name:  "drill",
		Short: "Restore the newest backup into a scratch database on a scratch server, check the data, write a report and drop the scratch database",
		Params: []cli.Param{
			{Name: "scratch-host", Usage: "the scratch server, a host name or address without a port: the database, the dumps' disk and pg_restore are all here; from the target", Required: true, Validate: checkBareHost},
			{Name: "port", Usage: "the port PostgreSQL listens on at the scratch server", Type: cli.Int, Default: "5432", Validate: checkPort},
			{Name: "sslmode", Usage: "how the connection is secured: verify-full, verify-ca or require", Default: "verify-full", Validate: checkSSLMode},
			{Name: "db-user", Usage: "the PostgreSQL user that makes and drops the scratch database: it needs CREATEDB", Default: "drill", Validate: checkPGName},
			{Name: "db-password", Usage: "a secret reference to its password, such as env:PG_DRILL_PASSWORD; from the target", Required: true, Validate: checkRef},
			{Name: "scratch-name", Usage: "what the scratch server's cluster_name setting must be: a server that isn't set up to say so is refused", Default: "restore-drill", Validate: checkClusterName},
			{Name: "prod-host", Usage: "the production server's host name, which the scratch host must not be; from the target", Required: true, Validate: checkBareHost},
			{Name: "drill-id", Usage: "the name of the scratch database, which must start with drill_, such as drill_20261130", Required: true, Validate: checkDrillID},
			{Name: "backup-dir", Usage: "the directory on the scratch server that holds the dumps (*.dump, pg_dump -Fc), an absolute path; from the target", Required: true, Validate: checkPath},
			{Name: "max-backup-age-hours", Usage: "the newest dump must be younger than this (1 to 720)", Type: cli.Int, Default: "26", Validate: checkHours},
			{Name: "table", Usage: "a table that must have rows after the restore, as name or schema.name; from the target", Required: true, Validate: checkTable},
			{Name: "min-rows", Usage: "the least rows it must have", Type: cli.Int, Default: "1", Validate: checkRows},
			{Name: "newest-column", Usage: "a timestamp column of that table whose newest value shows how fresh the data is; from the target", Required: true, Validate: checkPGName},
			{Name: "max-data-age-hours", Usage: "the newest value of that column must be younger than this (1 to 720)", Type: cli.Int, Default: "48", Validate: checkHours},
			{Name: "report-dir", Usage: "the directory on the scratch server where the report <drill-id>.txt is written, an absolute path; from the target", Required: true, Validate: checkPath},
			{Name: "user", Usage: "the ssh user, which can run sudo -n without a password for sh, test, mkdir, mv and for pg_restore as postgres", Default: "deploy", Validate: checkUser},
		},
		Examples: []cli.Example{
			{Args: "--target drill --drill-id drill_20261130 --dry-run", Text: "See whether the scratch server and the newest backup are what the drill needs, changing nothing"},
			{Args: "--target drill --drill-id drill_20261130", Text: "Restore the newest backup into drill_20261130, check it, write the report and drop it"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			id, host := v["drill-id"], v["scratch-host"]
			minRows, _ := strconv.Atoi(v["min-rows"])
			backupHours, _ := strconv.Atoi(v["max-backup-age-hours"])
			dataHours, _ := strconv.Atoi(v["max-data-age-hours"])
			report := v["report-dir"] + "/" + id + ".txt"
			dsn := func(database string) func(context.Context) (sqlexec.Executor, error) {
				return func(ctx context.Context) (sqlexec.Executor, error) {
					pw, err := secrets.Resolve(ctx, v["db-password"])
					if err != nil {
						return nil, fmt.Errorf("db-password: %w", err)
					}
					u := url.URL{Scheme: "postgres", User: url.UserPassword(v["db-user"], pw), Host: net.JoinHostPort(host, v["port"]), Path: "/" + database, RawQuery: "sslmode=" + v["sslmode"]}
					return openDB(u.String())
				}
			}
			admin := &lazyDB{open: dsn("postgres")} // to make and drop the scratch database
			drill := &lazyDB{open: dsn(id)}         // to look inside it
			files := sshHost(host, v["user"])

			// reported says whether the drill's report is written, which is the
			// drill being finished: a rerun after that changes nothing.
			reported := func(ctx context.Context) (bool, error) {
				_, _, err := files.Run(ctx, sshexec.Quote("sudo", "-n", "test", "-f", report))
				return ranOK(err)
			}
			// orFinished makes a check done when the drill is finished too, since
			// the scratch database is gone by then.
			orFinished := func(check func(context.Context, *engine.Env) (bool, error)) func(context.Context, *engine.Env) (bool, error) {
				return func(ctx context.Context, env *engine.Env) (bool, error) {
					if done, err := reported(ctx); done || err != nil {
						return done, err
					}
					return check(ctx, env)
				}
			}

			return []engine.Step{
				// Only a check, before anything else: this is the scratch server and
				// not production. Nothing in the drill runs if it isn't.
				&funcStep{
					name: "check-target",
					doc: "check: " + host + " is not " + v["prod-host"] + ", and its cluster_name setting is " + v["scratch-name"] + "\n" +
						"apply: none, the run fails when the target isn't the scratch server",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						if strings.EqualFold(host, v["prod-host"]) {
							return false, fmt.Errorf("%s is the production host: the drill only runs on a scratch server, so nothing was changed", host)
						}
						ok, err := admin.Exists(ctx, qClusterName, v["scratch-name"])
						if err != nil {
							return false, err
						}
						if !ok {
							return false, fmt.Errorf("%s doesn't say it is the scratch server (its cluster_name is not %q): the drill only runs there, so nothing was changed", host, v["scratch-name"])
						}
						return true, nil
					},
				},
				// Only a check. It picks the newest dump, and the steps after it
				// restore that dump and no other: the file is the step's output.
				&funcStep{
					name: "check-backup",
					doc: "check: the newest *.dump in " + v["backup-dir"] + " on " + host + " is younger than " + v["max-backup-age-hours"] + "h; its path is kept for the steps that follow\n" +
						"apply: none, the run fails when there is no such dump",
					check: orFinished(func(ctx context.Context, env *engine.Env) (bool, error) {
						out, _, err := files.Run(ctx, sshexec.Quote("sudo", "-n", "-u", "postgres", "sh", "-c",
							`ls -1t "$1"/*.dump 2>/dev/null | head -n 50`, "sh", v["backup-dir"]))
						if err != nil {
							return false, err
						}
						var dumps []string // one path to a line: a name may hold a space
						for _, line := range strings.Split(string(out), "\n") {
							if line = strings.TrimSpace(line); line != "" {
								dumps = append(dumps, line)
							}
						}
						if len(dumps) == 0 {
							return false, fmt.Errorf("there is no dump in %s: nothing can be restored, so nothing was changed", v["backup-dir"])
						}
						// A scratch database that already holds a dump is a drill under way,
						// resumed or run again: it goes on with that dump, never a newer one
						// that landed since, which pg_restore would fail to load into it.
						for _, d := range dumps {
							if held, err := admin.Exists(ctx, qRestoredFrom, id, d); err != nil {
								return false, err
							} else if held {
								env.SetOutput("dump", d)
								return true, nil
							}
						}
						// A drill that starts takes the newest dump, if it is young enough.
						_, _, err = files.Run(ctx, sshexec.Quote("sudo", "-n", "-u", "postgres", "sh", "-c",
							`[ -n "$(find "$1" -mmin -"$2")" ]`, "sh", dumps[0], strconv.Itoa(backupHours*60)))
						if ok, err := ranOK(err); err != nil {
							return false, err
						} else if !ok {
							return false, fmt.Errorf("the newest dump in %s, %s, is older than %dh: a backup that is old can't show that backups are being made, so nothing was changed", v["backup-dir"], dumps[0], backupHours)
						}
						env.SetOutput("dump", dumps[0])
						return true, nil
					}),
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-drill",
					Summary:  fmt.Sprintf("Restore the newest dump in %s into the scratch database %s on %s, check %s has at least %d rows and data from the last %dh, write %s and drop %s.\nProduction is not touched: %s is the scratch server (cluster_name %s).", v["backup-dir"], id, host, v["table"], minRows, dataHours, report, id, host, v["scratch-name"]),
				},
				engine.Purpose(&funcStep{
					name: "create-scratch-db",
					doc: "check: the database " + id + " exists on " + host + ", or the drill is finished\n" +
						"apply: CREATE DATABASE " + sqlexec.Ident(id),
					check: orFinished(func(ctx context.Context, _ *engine.Env) (bool, error) { return admin.Exists(ctx, qDBExists, id) }),
					apply: func(ctx context.Context, _ *engine.Env) error {
						return admin.Exec(ctx, "CREATE DATABASE "+sqlexec.Ident(id))
					},
				}, "an empty database to restore into, which is not any database that has real data"),
				engine.Limit(engine.Purpose(&funcStep{
					name: "restore-backup",
					doc: "check: the database " + id + " was restored from the dump check-backup chose (its comment is that file), or the drill is finished\n" +
						"apply: sudo -u postgres pg_restore --single-transaction --exit-on-error --no-owner --no-privileges --role " + v["db-user"] + " into " + id + ", then comment the database with the file, over the local socket",
					check: orFinished(func(ctx context.Context, env *engine.Env) (bool, error) {
						dump, err := env.Output("check-backup", "dump")
						if err != nil {
							return false, err
						}
						return admin.Exists(ctx, qRestoredFrom, id, dump)
					}),
					apply: func(ctx context.Context, env *engine.Env) error {
						dump, err := env.Output("check-backup", "dump")
						if err != nil {
							return err
						}
						// All or nothing (--single-transaction), so a failed restore leaves an
						// empty database, never half a backup. --role makes every table belong to
						// db-user, who must read them to verify (a restore as postgres with
						// --no-owner leaves them the superuser's); --no-privileges skips the
						// dump's GRANTs to roles this server may not have. The comment names the dump
						// the database holds, and is what the check above reads.
						_, _, err = files.Run(ctx, sshexec.Quote("sudo", "-n", "-u", "postgres", "sh", "-c",
							`pg_restore --single-transaction --exit-on-error --no-owner --no-privileges --role "$3" --dbname "$1" "$2" && printf '%s\n' "COMMENT ON DATABASE :\"id\" IS :'f';" | psql -X -q -v ON_ERROR_STOP=1 -v id="$1" -v f="$2" -d postgres`,
							"sh", id, dump, v["db-user"]))
						return err
					},
				}, "the backup's data is in a real database"), engine.Limits{Timeout: 30 * time.Minute}),
				// Only a check: the restore worked if the data is there and fresh.
				&funcStep{
					name: "verify-restore",
					doc: "check: in " + id + ", " + v["table"] + " has at least " + v["min-rows"] + " rows and its newest " + v["newest-column"] + " is younger than " + v["max-data-age-hours"] + "h, or the drill is finished\n" +
						"apply: none, the run fails when the data isn't there",
					check: orFinished(func(ctx context.Context, _ *engine.Env) (bool, error) {
						ok, err := drill.Exists(ctx, "SELECT 1 FROM (SELECT count(*) AS n, max("+sqlexec.Ident(v["newest-column"])+") AS newest FROM "+sqlexec.Ident(strings.Split(v["table"], ".")...)+") t WHERE t.n >= $1 AND t.newest > now() - make_interval(hours => $2::int)", minRows, dataHours)
						if err != nil {
							return false, err
						}
						if !ok {
							return false, fmt.Errorf("the restored %s has fewer than %d rows, or nothing newer than %dh: the backup restored, but its data is not what a backup should hold", v["table"], minRows, dataHours)
						}
						return true, nil
					}),
				},
				engine.Purpose(&funcStep{
					name: "record-result",
					doc: "check: the report " + report + " exists on " + host + "\n" +
						"apply: write it: the drill, the dump restored, what was checked and when",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) { return reported(ctx) },
					apply: func(ctx context.Context, env *engine.Env) error {
						dump, err := env.Output("check-backup", "dump")
						if err != nil {
							return err
						}
						// A temporary file moved into place, so a report is there whole or
						// not at all.
						_, _, err = files.Run(ctx, sshexec.Quote("sudo", "-n", "sh", "-c",
							`mkdir -p "$1" && printf 'drill %s\nrestored %s\nchecked %s: at least %s rows, newest %s younger than %sh\nat %s\n' "$2" "$3" "$4" "$5" "$6" "$7" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$1/.$2.tmp" && mv "$1/.$2.tmp" "$1/$2.txt"`,
							"sh", v["report-dir"], id, dump, v["table"], v["min-rows"], v["newest-column"], v["max-data-age-hours"]))
						return err
					},
				}, "the evidence that this backup restores, kept when the scratch database is gone"),
				engine.Purpose(&funcStep{
					name: "drop-scratch-db",
					doc: "check: the database " + id + " doesn't exist on " + host + "\n" +
						"apply: DROP DATABASE " + sqlexec.Ident(id) + " WITH (FORCE) (PostgreSQL 13 and later: it ends a session someone left open)",
					check: func(ctx context.Context, _ *engine.Env) (bool, error) {
						exists, err := admin.Exists(ctx, qDBExists, id)
						return !exists, err
					},
					apply: func(ctx context.Context, _ *engine.Env) error {
						return admin.Exec(ctx, "DROP DATABASE "+sqlexec.Ident(id)+" WITH (FORCE)")
					},
				}, "the scratch database is gone, so the next drill starts clean"),
			}, nil
		},
	}
}

// ranOK reads the result of a command that is a test: it ran and said yes, it
// ran and said no (an exit status), or it could not run, which is an error.
func ranOK(err error) (bool, error) {
	var exit *sshexec.ExitError
	if err == nil {
		return true, nil
	}
	if errors.As(err, &exit) {
		return false, nil
	}
	return false, err
}

// lazyDB opens the connection to the server the first time a step uses it, so
// Build stays free of side effects and docs, --help and a dry run of a target
// need no password. It keeps that first result, error included, for the whole
// run.
type lazyDB struct {
	open func(context.Context) (sqlexec.Executor, error)
	once sync.Once
	db   sqlexec.Executor
	err  error
}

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

// funcStep is a step of functions, so its check can read the server and tell
// "not done" from "couldn't tell". A step with no apply only checks.
type funcStep struct {
	name, doc string
	check     func(ctx context.Context, env *engine.Env) (bool, error)
	apply     func(ctx context.Context, env *engine.Env) error
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	return s.check(ctx, env)
}

func (s *funcStep) Apply(ctx context.Context, env *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails instead
	}
	return s.apply(ctx, env)
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	bareHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	userRE     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	pgNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	drillRE    = regexp.MustCompile(`^drill_[a-z0-9_]{1,50}$`)
	clusterRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	pathRE     = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,200}$`)
)

func checkBareHost(s string) error {
	if len(s) > 253 || !bareHostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address without a port", s)
	}
	return nil
}

func checkUser(s string) error {
	if !userRE.MatchString(s) {
		return fmt.Errorf("%q is not a user name", s)
	}
	return nil
}

func checkPGName(s string) error {
	if !pgNameRE.MatchString(s) {
		return fmt.Errorf("%q is not a PostgreSQL name (letters, digits, _ and -)", s)
	}
	return nil
}

func checkTable(s string) error {
	for _, part := range strings.Split(s, ".") {
		if !pgNameRE.MatchString(part) {
			return fmt.Errorf("%q is not a table name or schema.name (letters, digits, _ and -)", s)
		}
	}
	if strings.Count(s, ".") > 1 {
		return fmt.Errorf("%q has more than a schema and a name", s)
	}
	return nil
}

func checkDrillID(s string) error {
	if !drillRE.MatchString(s) {
		return fmt.Errorf("%q is not a scratch database name: it must start with drill_, then lower-case letters, digits and _", s)
	}
	return nil
}

func checkClusterName(s string) error {
	if !clusterRE.MatchString(s) {
		return fmt.Errorf("%q is not a cluster name", s)
	}
	return nil
}

func checkPath(s string) error {
	if !pathRE.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, "/") || s == "/" {
		return fmt.Errorf("%q is not an absolute directory path", s)
	}
	return nil
}

func checkRef(s string) error {
	if !secret.IsRef(s) {
		return errors.New("use a secret reference, such as env:NAME, keychain:service/name or op://vault/item/field, not the value itself")
	}
	return nil
}

func checkSSLMode(s string) error {
	switch s {
	case "verify-full", "verify-ca", "require":
		return nil
	}
	return fmt.Errorf("%q is not verify-full, verify-ca or require", s)
}

func checkPort(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q is not a port from 1 to 65535", s)
	}
	return nil
}

func checkHours(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 720 {
		return fmt.Errorf("%q is not a number of hours from 1 to 720", s)
	}
	return nil
}

func checkRows(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 1_000_000_000 {
		return fmt.Errorf("%q is not a number of rows from 1 to 1000000000", s)
	}
	return nil
}
