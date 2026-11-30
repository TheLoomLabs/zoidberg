package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// zoidberg:action postgres role rotate

// The secret store is a REST API of one common shape, which you adapt to
// yours (storeURL, creds and the request in updateSecret are all of it):
//
//	GET {api}/secrets/{name}  ->  {"username": "app_a", "password": "..."}
//	PUT {api}/secrets/{name}  <-  {"username": "app_b", "password": "..."}
//
// with "Authorization: Bearer <token>", the token being a secret reference.
// The application reads the user and the password from there when it starts.

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no server: how a connection to PostgreSQL is
// opened, the secret store's HTTP client (nil is the real one), the secrets
// resolver, the executor for the application's host, and how often, and for
// how long, the process waits for the application to leave the old role.
var (
	openDB = func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }

	storeClient httpexec.Executor

	pgSecrets secret.Resolver = &secret.Local{}

	sshHost = func(host, user string) sshexec.Executor {
		return &sshexec.Client{Addr: host, User: user}
	}

	pollEvery  = 5 * time.Second
	waitWithin = 2 * time.Minute
)

// The questions asked of the server. Each returns a row when it is true.
const (
	qRole    = "SELECT 1 FROM pg_roles WHERE rolname = $1"
	qMember  = "SELECT 1 FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member WHERE g.rolname = $1 AND r.rolname = $2"
	qSession = "SELECT 1 FROM pg_stat_activity WHERE backend_type = 'client backend' AND usename = $1 AND application_name = $2"
	qNoLogin = "SELECT 1 FROM pg_roles WHERE rolname = $1 AND NOT rolcanlogin"
)

// postgresRoleRotate changes the password the application connects with.
//
// PostgreSQL keeps one password per role, and a changed password applies to
// the next connection: a connection already open stays open, a new one needs
// the new password. Changing the password of the role the application uses
// would fail every connection it opens until it has been given the new one
// and restarted. So there are two login roles with the same privileges (both
// members of one group role), and the application uses one at a time: the new
// password is set on the other, the application is moved to it, and only then
// is the old one disabled. The next rotation swaps them.
func postgresRoleRotate() cli.Action {
	return cli.Action{
		Name:  "rotate",
		Short: "Move an application to a new database password with no failed connections: set it on the spare role, store it, restart the application, disable the old role",
		Params: []cli.Param{
			{Name: "host", Usage: "the PostgreSQL server, a host name or address without a port; from the target", Required: true, Validate: checkBareHost},
			{Name: "port", Usage: "the port PostgreSQL listens on", Type: cli.Int, Default: "5432", Validate: checkPort},
			{Name: "database", Usage: "the database to connect to", Default: "postgres", Validate: checkPGName},
			{Name: "sslmode", Usage: "how the connections are secured: verify-full, verify-ca or require", Default: "verify-full", Validate: checkSSLMode},
			{Name: "admin-user", Usage: "the PostgreSQL user that changes roles: it needs CREATEROLE and to be able to see pg_stat_activity (pg_monitor)", Default: "rotator", Validate: checkPGName},
			{Name: "admin-password", Usage: "a secret reference to its password, such as env:PG_ROTATOR_PASSWORD; from the target", Required: true, Validate: checkRef},
			{Name: "group", Usage: "the group role both login roles are members of, which holds the privileges; from the target", Required: true, Validate: checkPGName},
			{Name: "role-new", Usage: "the login role the application moves to: the one it is NOT using now", Required: true, Validate: checkPGName},
			{Name: "role-old", Usage: "the login role the application uses now, which is disabled at the end", Required: true, Validate: checkPGName},
			{Name: "new-password", Usage: "a secret reference to the new password for role-new, which you made in your store first: this process neither makes nor shows a password", Required: true, Validate: checkRef},
			{Name: "store-api", Usage: "the secret store's API address, such as https://secrets.example.invalid/v1; from the target", Required: true, Validate: checkAPI},
			{Name: "store-token", Usage: "a secret reference to the secret store's token; from the target", Required: true, Validate: checkRef},
			{Name: "secret-name", Usage: "the name of the secret the application reads, such as prod/app-db; from the target", Required: true, Validate: checkSecretName},
			{Name: "app-host", Usage: "the application server's address for ssh; from the target", Required: true, Validate: checkHost},
			{Name: "app-unit", Usage: "the application's systemd unit, which is restarted so it reads the secret", Required: true, Validate: checkUnit},
			{Name: "app-name", Usage: "the application_name the application's connections carry: it shows which sessions are the application's", Required: true, Validate: checkAppName},
			{Name: "user", Usage: "the ssh user, which can run sudo -n systemctl without a password", Default: "deploy", Validate: checkUser},
		},
		Examples: []cli.Example{
			{Args: "--target staging --role-new app_b --role-old app_a --new-password env:APP_DB_PASSWORD --dry-run", Text: "See where staging stands, changing nothing: the roles, what the secret holds, the new password's login"},
			{Args: "--target prod --role-new app_b --role-old app_a --new-password env:APP_DB_PASSWORD", Text: "Rotate prod from app_a to app_b; the next rotation is --role-new app_a --role-old app_b"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			newRole, oldRole, app := v["role-new"], v["role-old"], v["app-name"]
			admin := &lazyDB{open: func(ctx context.Context) (sqlexec.Executor, error) {
				pw, err := pgSecrets.Resolve(ctx, v["admin-password"])
				if err != nil {
					return nil, fmt.Errorf("admin-password: %w", err)
				}
				return openDB(dsn(v, v["admin-user"], pw))
			}}
			// The new password is resolved by the checks as well as the apply:
			// whether it already works is how a step knows it is done, so a dry run
			// reads it from where you put it. It is never shown.
			newPassword := func(ctx context.Context) (string, error) {
				pw, err := pgSecrets.Resolve(ctx, v["new-password"])
				if err != nil {
					return "", fmt.Errorf("new-password: %w", err)
				}
				return pw, nil
			}
			store := storeAPI{v: v}
			appHost := sshHost(v["app-host"], v["user"])

			return []engine.Step{
				// Only a check, before any question or change.
				&funcStep{
					name: "check-roles",
					doc: "check: both roles exist and are members of " + v["group"] + "; the secret " + v["secret-name"] + " names " + oldRole + " (a rotation not yet started), or " + newRole + " with the new password (one that is finished or resumed); and when it names " + oldRole + ", " + newRole + " holds no session of " + app + "\n" +
						"apply: none, the run fails when something is wrong",
					check: func(ctx context.Context) (bool, error) {
						if oldRole == newRole {
							return false, errors.New("--role-new and --role-old are the same role: the application needs a second role to move to")
						}
						for _, role := range []string{newRole, oldRole} {
							if ok, err := admin.Exists(ctx, qRole, role); err != nil || !ok {
								return false, orErr(err, fmt.Errorf("role %q doesn't exist: create both login roles first, with the same group role", role))
							}
							if ok, err := admin.Exists(ctx, qMember, v["group"], role); err != nil || !ok {
								return false, orErr(err, fmt.Errorf("role %q is not a member of %q: both roles need the same privileges", role, v["group"]))
							}
						}
						pw, err := newPassword(ctx)
						if err != nil {
							return false, err
						}
						cur, err := store.get(ctx)
						if err != nil {
							return false, err
						}
						switch {
						case cur.Username == oldRole:
							// A rotation not started. The application is on role-old, so
							// role-new must not hold its sessions.
							if inUse, err := admin.Exists(ctx, qSession, newRole, app); err != nil || inUse {
								return false, orErr(err, fmt.Errorf("%s holds sessions of %s while the secret names %s: the application is on %s, so --role-new and --role-old are swapped, or two rotations overlap", newRole, app, oldRole, newRole))
							}
						case cur.Username == newRole && cur.Password == pw:
							// A rotation that is finished or was resumed: the secret is already
							// the new one.
						default:
							return false, fmt.Errorf("the secret %s names %q, which is not %s (the role to move away from) or %s with the new password: if the application is using %s now, --role-new and --role-old are swapped and nothing was changed", v["secret-name"], cur.Username, oldRole, newRole, newRole)
						}
						return true, nil
					},
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-rotation",
					Summary:  fmt.Sprintf("Rotate the password the application %s uses on %s: set a new password on %s, store it as %s, restart %s on %s, then disable %s.\nNo connection fails: %s keeps working until the application is on %s.", app, v["host"], newRole, v["secret-name"], v["app-unit"], v["app-host"], oldRole, oldRole, newRole),
				},
				engine.Purpose(&funcStep{
					name: "set-new-password",
					doc: "check: a login as " + newRole + " with the new password works on " + v["host"] + " (a refused password is not done; any other error fails)\n" +
						"apply: ALTER ROLE " + sqlexec.Ident(newRole) + " LOGIN PASSWORD '<a SCRAM verifier of the new password>', as " + v["admin-user"] + ", then the same login again: the run stops here if the new role still can't log in",
					check: func(ctx context.Context) (bool, error) {
						pw, err := newPassword(ctx)
						if err != nil {
							return false, err
						}
						ok, err := canLogIn(ctx, dsn(v, newRole, pw))
						if errors.Is(err, errRefused) {
							// 28000 is a role that may not log in (not yet: setting its
							// password is what makes it one), and it is also a pg_hba.conf
							// with no line for it. The catalog tells them apart.
							noLogin, qerr := admin.Exists(ctx, qNoLogin, newRole)
							if qerr != nil {
								return false, qerr
							}
							if noLogin {
								return false, nil
							}
							return false, fmt.Errorf("the server refuses %s although the catalog says it can log in: check pg_hba.conf and its CONNECT privilege on %s (%w)", newRole, v["database"], err)
						}
						return ok, err
					},
					apply: func(ctx context.Context) error {
						pw, err := newPassword(ctx)
						if err != nil {
							return err
						}
						// A verifier, not the password: the server never sees it, so it can't
						// reach the server's log.
						verifier, err := sqlexec.ScramSHA256(pw)
						if err != nil {
							return err
						}
						lit, err := sqlexec.Literal(verifier)
						if err != nil {
							return err
						}
						if err := admin.Exec(ctx, "ALTER ROLE "+sqlexec.Ident(newRole)+" LOGIN PASSWORD "+lit); err != nil {
							return err
						}
						// The runner doesn't check again after an apply, and everything
						// after this moves the application onto the role: so the proof that
						// it can log in is here. A pg_hba.conf that admits the old role and
						// not the new one, or a missing CONNECT privilege, stops the run now,
						// with the secret and the application untouched.
						ok, err := canLogIn(ctx, dsn(v, newRole, pw))
						if errors.Is(err, errRefused) {
							ok, err = false, nil
						}
						if err != nil || !ok {
							return orErr(err, fmt.Errorf("%s still can't log in after ALTER ROLE: check pg_hba.conf and its CONNECT privilege on %s. The secret and the application were not touched", newRole, v["database"]))
						}
						return nil
					},
				}, "the spare role can log in with a password nobody else has used"),
				engine.Purpose(&funcStep{
					name: "update-secret",
					doc: "check: the secret " + v["secret-name"] + " in the store holds " + newRole + " and the new password\n" +
						"apply: PUT it to the store, with the token from " + v["store-token"],
					check: func(ctx context.Context) (bool, error) {
						pw, err := newPassword(ctx)
						if err != nil {
							return false, err
						}
						cur, err := store.get(ctx)
						if err != nil {
							return false, err
						}
						return cur.Username == newRole && cur.Password == pw, nil
					},
					apply: func(ctx context.Context) error { return store.put(ctx, newRole) },
				}, "the application reads the new user and password the next time it starts"),
				engine.Limit(engine.Purpose(&funcStep{
					name: "restart-app",
					doc: "check: " + v["host"] + " has a client session of " + app + " as " + newRole + "\n" +
						"apply: sudo systemctl restart " + v["app-unit"] + " on " + v["app-host"],
					check: func(ctx context.Context) (bool, error) { return admin.Exists(ctx, qSession, newRole, app) },
					apply: func(ctx context.Context) error {
						_, _, err := appHost.Run(ctx, sshexec.Quote("sudo", "-n", "systemctl", "restart", v["app-unit"]))
						return err
					},
				}, "the application connects as the new role"), engine.Limits{Timeout: 2 * time.Minute}),
				engine.Limit(engine.Purpose(&funcStep{
					name: "wait-old-sessions-gone",
					doc: "check: " + v["host"] + " has no client session of " + app + " as " + oldRole + "\n" +
						"apply: none, the run waits for the application's old connections to close",
					check: func(ctx context.Context) (bool, error) {
						open, err := admin.Exists(ctx, qSession, oldRole, app)
						return !open, err
					},
				}, "nothing of the application is left on the old role"), engine.Limits{Poll: pollEvery, Within: waitWithin}),
				engine.Purpose(&funcStep{
					name: "retire-old-role",
					doc: "check: " + oldRole + " can't log in (the catalog, pg_roles.rolcanlogin)\n" +
						"apply: ALTER ROLE " + sqlexec.Ident(oldRole) + " NOLOGIN PASSWORD NULL",
					check: func(ctx context.Context) (bool, error) { return admin.Exists(ctx, qNoLogin, oldRole) },
					apply: func(ctx context.Context) error {
						return admin.Exec(ctx, "ALTER ROLE "+sqlexec.Ident(oldRole)+" NOLOGIN PASSWORD NULL")
					},
				}, "the old password no longer opens anything"),
			}, nil
		},
	}
}

// dsn is the connection string for a user, with the host and port from the
// parameters.
func dsn(v cli.Values, user, password string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(v["host"], v["port"]),
		Path:     "/" + v["database"],
		RawQuery: "sslmode=" + v["sslmode"],
	}
	return u.String()
}

// errRefused is a login the server refused as not permitted (SQLSTATE 28000):
// a role that can't log in, or no line for it in pg_hba.conf.
var errRefused = errors.New("the server refused the login")

// canLogIn says whether the server accepts a login with this connection
// string. A refused password (28P01) is "not yet"; a login refused as not
// permitted (28000) is errRefused, for the caller to tell a NOLOGIN role from
// a pg_hba.conf that has no line for it; a server that can't be reached, or
// any other error, is an error: it isn't a reason to set the password.
func canLogIn(ctx context.Context, connection string) (bool, error) {
	db, err := openDB(connection)
	if err == nil {
		if c, ok := db.(io.Closer); ok {
			defer c.Close()
		}
		_, err = db.Exists(ctx, "SELECT 1")
		if err == nil {
			return true, nil
		}
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "28P01":
			return false, nil
		case "28000":
			return false, fmt.Errorf("%w: %s", errRefused, pg.Message)
		}
	}
	return false, err
}

// orErr returns err if there is one: a query that failed is not an answer.
func orErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// creds is what the secret store holds and the application reads.
type creds struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// storeAPI reads and writes the application's secret in the store.
type storeAPI struct{ v cli.Values }

func (s storeAPI) url() string {
	return storeURL(s.v["store-api"], s.v["secret-name"])
}

func (s storeAPI) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: s.v["store-token"]}}
}

// storeURL is the secret's address in the store's API. The name is validated,
// and its slashes kept: they are the store's folders.
func storeURL(api, name string) string {
	u, _ := url.Parse(api)
	return u.JoinPath("secrets", name).String()
}

// get reads the secret. Anything but a 200 with a user and a password is an
// error, never "not done".
func (s storeAPI) get(ctx context.Context) (creds, error) {
	var out creds
	step := &httpexec.Step{
		StepName:     "read-secret",
		CheckRequest: httpexec.Request{URL: s.url(), SecretHeaders: s.auth()},
		Done: func(status int, body []byte) (bool, error) {
			if status != http.StatusOK {
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: s.url(), StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
			}
			if err := json.Unmarshal(body, &out); err != nil || out.Username == "" || out.Password == "" {
				return false, errors.New("the secret store's answer is not a user and a password")
			}
			return true, nil
		},
		Exec:    storeClient,
		Secrets: pgSecrets,
	}
	if _, err := step.Check(ctx, &engine.Env{}); err != nil {
		return creds{}, err
	}
	return out, nil
}

// put writes the new user and password. The password goes into the body when
// the request is sent, from its reference, and is replaced by [redacted] in
// anything the run says.
func (s storeAPI) put(ctx context.Context, user string) error {
	step := &httpexec.Step{
		StepName: "write-secret",
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           s.url(),
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: s.auth(),
			SecretRefs:    map[string]string{"password": s.v["new-password"]},
			Prepare: func(_ *engine.Env, r *httpexec.Request) error {
				body, err := json.Marshal(creds{Username: user, Password: r.Secret("password")})
				r.Body = body
				return err
			},
		},
		Exec:    storeClient,
		Secrets: pgSecrets,
	}
	return step.Apply(ctx, &engine.Env{})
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
	check     func(ctx context.Context) (bool, error)
	apply     func(ctx context.Context) error
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, _ *engine.Env) (bool, error) { return s.check(ctx) }

func (s *funcStep) Apply(ctx context.Context, _ *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails or waits instead
	}
	return s.apply(ctx)
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	bareHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	hostRE     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	userRE     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	unitRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,99}$`)
	pgNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	appNameRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,63}$`)
	apiRE      = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
	secretRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)
)

func checkBareHost(s string) error {
	if len(s) > 253 || !bareHostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address without a port", s)
	}
	return nil
}

func checkHost(s string) error {
	if len(s) > 261 || !hostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address, with an optional :port", s)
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
		return fmt.Errorf("%q is not a PostgreSQL role or database name (letters, digits, _ and -)", s)
	}
	return nil
}

func checkAppName(s string) error {
	if !appNameRE.MatchString(s) {
		return fmt.Errorf("%q is not an application_name (letters, digits, . _ -)", s)
	}
	return nil
}

func checkAPI(s string) error {
	if !apiRE.MatchString(s) {
		return fmt.Errorf("%q is not an https API address such as https://secrets.example.invalid/v1", s)
	}
	return nil
}

func checkSecretName(s string) error {
	if len(s) > 200 || !secretRE.MatchString(s) {
		return fmt.Errorf("%q is not a secret name such as prod/app-db", s)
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
