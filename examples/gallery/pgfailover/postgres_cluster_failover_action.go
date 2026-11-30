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

// zoidberg:action postgres cluster failover

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no server: how a connection to the candidate is
// opened, how the secret store is read, and the executor for a host.
var (
	openDB = func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }

	pgSecrets secret.Resolver = &secret.Local{}

	sshHost = func(host, user string) sshexec.Executor {
		return &sshexec.Client{Addr: host, User: user}
	}
)

// The questions asked of the candidate. Each is a query that returns a row
// when it is true.
const (
	qPromoted = "SELECT 1 WHERE NOT pg_is_in_recovery()"
	qStandby  = "SELECT 1 WHERE pg_is_in_recovery()"
	// Everything the standby has received it has replayed, and it replayed a
	// transaction within max-lag seconds.
	qCaughtUp = "SELECT 1 WHERE pg_is_in_recovery() AND pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn() AND now() - pg_last_xact_replay_timestamp() < make_interval(secs => $1::int)"
	qSession  = "SELECT 1 FROM pg_stat_activity WHERE backend_type = 'client backend' AND application_name = $1"
)

// postgresClusterFailover fails over to a standby. The old primary is fenced
// before the candidate is promoted, so two servers never take writes.
func postgresClusterFailover() cli.Action {
	return cli.Action{
		Name:  "failover",
		Short: "Promote a standby to primary, with the old primary fenced first, and point the application at it",
		Params: []cli.Param{
			{Name: "old-primary", Usage: "the current primary's address for ssh, a name or address with an optional :port; from the target", Required: true, Validate: checkHost},
			{Name: "old-unit", Usage: "the old primary's systemd unit, which must be stopped before the promotion", Default: "postgresql", Validate: checkUnit},
			{Name: "old-port", Usage: "the port PostgreSQL listens on at the old primary, which nothing may listen on", Type: cli.Int, Default: "5432", Validate: checkPort},
			{Name: "candidate", Usage: "the standby to promote, a host name or address as PostgreSQL clients reach it, without a port: it is also what the application's host variable is set to; from the target", Required: true, Validate: checkBareHost},
			{Name: "candidate-port", Usage: "the port PostgreSQL listens on at the candidate", Type: cli.Int, Default: "5432", Validate: checkPort},
			{Name: "pg-user", Usage: "the PostgreSQL user the process connects to the candidate as: a superuser, or a role that may run pg_promote and read pg_stat_activity (pg_monitor)", Default: "failover", Validate: checkPGName},
			{Name: "password", Usage: "a secret reference to that user's password, such as env:PG_FAILOVER_PASSWORD; from the target", Required: true, Validate: checkToken},
			{Name: "database", Usage: "the database to connect to", Default: "postgres", Validate: checkPGName},
			{Name: "sslmode", Usage: "how the connection to the candidate is secured: verify-full, verify-ca or require", Default: "verify-full", Validate: checkSSLMode},
			{Name: "max-lag", Usage: "the candidate must have replayed a transaction within this many seconds (1 to 3600)", Type: cli.Int, Default: "30", Validate: checkLag},
			{Name: "app-host", Usage: "the application server's address for ssh; from the target", Required: true, Validate: checkHost},
			{Name: "app-unit", Usage: "the application's systemd unit, which is restarted", Required: true, Validate: checkUnit},
			{Name: "env-file", Usage: "the application's environment file, an absolute path, which names the database host", Required: true, Validate: checkPath},
			{Name: "env-var", Usage: "the variable in that file that holds the database host", Default: "DATABASE_HOST", Validate: checkVar},
			{Name: "app-name", Usage: "the application_name the application's connections carry, which shows it is connected to the new primary", Required: true, Validate: checkAppName},
			{Name: "user", Usage: "the ssh user, which can run sudo -n without a password for systemctl, grep, sed, cp and mv", Default: "deploy", Validate: checkUser},
		},
		Examples: []cli.Example{
			{Args: "--target staging --dry-run", Text: "See where staging stands: the candidate's state, the fence and the app's setting, changing nothing"},
			{Args: "--target prod", Text: "Fail prod over to its standby: it stops at the gate, then at the fence until the old primary is down"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			maxLag, _ := strconv.Atoi(v["max-lag"])
			oldPort, _ := strconv.Atoi(v["old-port"])
			candidate, user := v["candidate"], v["user"]
			candidateAddr := net.JoinHostPort(candidate, v["candidate-port"])
			db := &lazyDB{open: func(ctx context.Context) (sqlexec.Executor, error) {
				pw, err := pgSecrets.Resolve(ctx, v["password"])
				if err != nil {
					return nil, fmt.Errorf("password: %w", err)
				}
				// The host is the candidate parameter, not part of a secret: the
				// process can only ever connect to the server it was told to promote.
				u := url.URL{Scheme: "postgres", User: url.UserPassword(v["pg-user"], pw), Host: candidateAddr, Path: "/" + v["database"], RawQuery: "sslmode=" + v["sslmode"]}
				return openDB(u.String())
			}}
			oldHost := sshHost(v["old-primary"], user)
			appHost := sshHost(v["app-host"], user)
			setting := v["env-var"] + "=" + candidate

			return []engine.Step{
				// Only a check, before any question or change: the candidate is a
				// standby that has caught up, or it already is the primary.
				&funcStep{
					name: "check-candidate",
					doc: "check: on " + candidate + ", it is already the primary, or it is a standby that has replayed everything it received and replayed a transaction within " + v["max-lag"] + "s\n" +
						"apply: none, the run fails when the candidate is neither",
					check: func(ctx context.Context) (bool, error) {
						if hostOf(v["old-primary"]) == candidate {
							return false, fmt.Errorf("the candidate and the old primary are both %s: a failover needs two servers, so nothing was changed", candidate)
						}
						if done, err := db.Exists(ctx, qPromoted); done || err != nil {
							return done, err
						}
						ok, err := db.Exists(ctx, qCaughtUp, maxLag)
						if err != nil {
							return false, err
						}
						if !ok {
							return false, fmt.Errorf("%s is not a standby that has caught up within %ds (it has received WAL it has not replayed, or it replayed nothing recently): promoting it could lose writes, so nothing was changed. If the primary is already down, the last replay is as old as the outage: pass --max-lag above the time since it went down", candidate, maxLag)
						}
						return true, nil
					},
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-failover",
					Summary:  fmt.Sprintf("Fail over to %s.\nThe old primary %s must be stopped first (the next step waits for it), then %s is promoted, %s on %s is pointed at it (%s) and restarted.\nBefore this question the candidate had replayed everything it received and a transaction within %ds. Writes the old primary made after that, and any it never sent, are lost. (A primary that is already down replays nothing, so this limit has to be longer than the outage: --max-lag.)", candidate, v["old-primary"], candidate, v["app-unit"], v["app-host"], setting, maxLag),
				},
				// Fencing comes before the promotion: promoting while the old primary
				// can still take writes is the split brain this process is for.
				&engine.Manual{
					StepName:    "fence-old-primary",
					Instruction: fmt.Sprintf("Stop %s on %s so that it can take no more writes: stop the unit, or power the host off, or cut it off at the network. The check is the unit stopped and port %d closed; if you cut the host off at the network, answer yes.", v["old-unit"], v["old-primary"], oldPort),
					// Only what is read at the old primary counts, never what the
					// candidate is: a candidate that something else promoted says nothing
					// about whether the old primary still takes writes. A rerun after a
					// finished failover, with the old primary rebuilt and running, asks
					// a person here: that is the honest cost.
					Done: func(ctx context.Context, _ *engine.Env) (bool, error) {
						return stopped(ctx, oldHost, v["old-unit"], oldPort), nil
					},
				},
				engine.Limit(engine.Purpose(&funcStep{
					name: "promote-candidate",
					doc: "check: on " + candidate + ", it is not in recovery\n" +
						"apply: it is a standby (else this fails), then SELECT pg_promote(true, 60), then it is not in recovery",
					check: func(ctx context.Context) (bool, error) { return db.Exists(ctx, qPromoted) },
					apply: func(ctx context.Context) error {
						standby, err := db.Exists(ctx, qStandby)
						if err != nil {
							return err
						}
						if !standby {
							return fmt.Errorf("%s is not a standby, so there is nothing to promote", candidate)
						}
						if err := db.Exec(ctx, "SELECT pg_promote(true, 60)"); err != nil {
							return err
						}
						// pg_promote returns false when it didn't finish in time: the
						// answer is read from the server, not from the call.
						if done, err := db.Exists(ctx, qPromoted); err != nil || !done {
							return fmt.Errorf("pg_promote returned but %s is still in recovery: %v", candidate, err)
						}
						return nil
					},
				}, "the new primary takes writes"), engine.Limits{Timeout: 2 * time.Minute}),
				engine.Purpose(&funcStep{
					name: "repoint-app",
					doc: "check: " + v["env-file"] + " on " + v["app-host"] + " has the line " + setting + "\n" +
						"apply: write a copy of the file with that line changed, and move it over the file (sudo -n)",
					check: func(ctx context.Context) (bool, error) {
						_, _, err := appHost.Run(ctx, sshexec.Quote("sudo", "-n", "grep", "-qxF", setting, v["env-file"]))
						return ranOK(err)
					},
					apply: func(ctx context.Context) error {
						// A copy keeps the file's owner and mode; the line is checked
						// in the copy before it replaces the file, and a file that has
						// no such variable is left as it was.
						_, _, err := appHost.Run(ctx, sshexec.Quote("sudo", "-n", "sh", "-c",
							`tmp=$(mktemp "$3.XXXXXX") && cp -p "$3" "$tmp" && sed "s|^$1=.*|$2|" "$3" > "$tmp" && grep -qxF "$2" "$tmp" && mv "$tmp" "$3" || { rm -f "$tmp"; echo "$1 is not in $3" >&2; exit 1; }`,
							"sh", v["env-var"], setting, v["env-file"]))
						return err
					},
				}, "the application reads the new primary's address the next time it starts"),
				engine.Limit(engine.Purpose(&funcStep{
					name: "restart-app",
					doc: "check: " + candidate + " has a client session with application_name " + v["app-name"] + "\n" +
						"apply: sudo systemctl restart " + v["app-unit"] + " on " + v["app-host"],
					check: func(ctx context.Context) (bool, error) { return db.Exists(ctx, qSession, v["app-name"]) },
					apply: func(ctx context.Context) error {
						_, _, err := appHost.Run(ctx, sshexec.Quote("sudo", "-n", "systemctl", "restart", v["app-unit"]))
						return err
					},
				}, "the application connects to the new primary"), engine.Limits{Timeout: 2 * time.Minute}),
				// Nothing can read this back, so it has no Done: it is asked every run.
				&engine.Manual{
					StepName:    "rebuild-old-primary",
					Instruction: fmt.Sprintf("Do not start %s as a primary: its data may hold writes the new primary doesn't have.\nRebuild it as a standby of %s (pg_rewind or a fresh base backup), or retire it.", v["old-primary"], candidate),
				},
			}, nil
		},
	}
}

// hostOf is an address without its :port.
func hostOf(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// stopped says whether the old primary is down: its unit is loaded and is
// inactive or failed, and nothing listens on its PostgreSQL port. A unit that
// doesn't exist (a typo in the name) is not a stopped unit, and a host that
// can't be reached is not shown to be stopped: both are "not done", and a
// person is asked.
func stopped(ctx context.Context, host sshexec.Executor, unit string, port int) bool {
	out, _, err := host.Run(ctx, sshexec.Quote("systemctl", "show", "-p", "LoadState", "-p", "ActiveState", unit))
	if err != nil {
		return false
	}
	state := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			state[k] = v
		}
	}
	if state["LoadState"] != "loaded" || (state["ActiveState"] != "inactive" && state["ActiveState"] != "failed") {
		return false
	}
	listening, _, err := host.Run(ctx, sshexec.Quote("ss", "-H", "-ltn", "sport", "=", ":"+strconv.Itoa(port)))
	return err == nil && strings.TrimSpace(string(listening)) == ""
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

// lazyDB opens the connection to the candidate the first time a step uses it,
// so Build stays free of side effects and docs, --help and a dry run of a
// target need no password. It keeps that first result, error included, for the
// whole run: a refused connection fails the run, and no later step reconnects
// after a blip (run it again, or --resume).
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

// funcStep is a step of functions, so its check can read the database and
// tell "not done" from "couldn't tell". A step with no apply only checks.
type funcStep struct {
	name, doc string
	check     func(ctx context.Context) (bool, error)
	apply     func(ctx context.Context) error
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, _ *engine.Env) (bool, error) { return s.check(ctx) }

func (s *funcStep) Apply(ctx context.Context, _ *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails instead
	}
	return s.apply(ctx)
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	hostRE     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	bareHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	userRE     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	unitRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,99}$`)
	pgNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	pathRE     = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,200}$`)
	varRE      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	appNameRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,63}$`)
)

func checkHost(s string) error {
	if len(s) > 261 || !hostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address, with an optional :port", s)
	}
	return nil
}

func checkBareHost(s string) error {
	if len(s) > 253 || !bareHostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address without a port (the port is --candidate-port)", s)
	}
	return nil
}

func checkUser(s string) error {
	if !userRE.MatchString(s) {
		return fmt.Errorf("%q is not a user name", s)
	}
	return nil
}

func checkUnit(s string) error {
	if !unitRE.MatchString(s) {
		return fmt.Errorf("%q is not a systemd unit name", s)
	}
	return nil
}

func checkPGName(s string) error {
	if !pgNameRE.MatchString(s) {
		return fmt.Errorf("%q is not a PostgreSQL user or database name (letters, digits, _ and -)", s)
	}
	return nil
}

func checkToken(s string) error {
	if !secret.IsRef(s) {
		return errors.New("use a secret reference to the password, such as env:PG_FAILOVER_PASSWORD, not the password itself")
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

func checkLag(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 3600 {
		return fmt.Errorf("%q is not a number of seconds from 1 to 3600", s)
	}
	return nil
}

func checkPort(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q is not a port from 1 to 65535", s)
	}
	return nil
}

func checkPath(s string) error {
	if !pathRE.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, "/") {
		return fmt.Errorf("%q is not an absolute file path", s)
	}
	return nil
}

func checkVar(s string) error {
	if !varRE.MatchString(s) {
		return fmt.Errorf("%q is not an environment variable name in capitals", s)
	}
	return nil
}

func checkAppName(s string) error {
	if !appNameRE.MatchString(s) {
		return fmt.Errorf("%q is not an application_name (letters, digits, . _ -)", s)
	}
	return nil
}
