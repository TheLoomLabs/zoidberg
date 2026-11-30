package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

const (
	adminPassword = "rotator-0123456789abcdef"
	storeToken    = "store-token-0123456789abcdef"
	oldPassword   = "old-password-0123456789abcdef"
	newPassword   = "new-password-0123456789abcdef"
)

// role is a login role as the simulated server keeps it: what the catalog
// says, and the SCRAM verifier the server compares a password with.
type role struct {
	login    bool
	verifier string
}

// session is a client session in pg_stat_activity.
type session struct{ user, app string }

// world is the PostgreSQL server, the secret store and the application's host
// as the test's fakes see them. It keeps the state the real ones would, so a
// step that does nothing, or a check that says done too soon, shows as a
// world in the wrong state.
type world struct {
	mu       sync.Mutex
	roles    map[string]*role
	groupOf  map[string]string // role -> group role it is a member of
	sessions []session
	// The secret store holds what the application reads at start.
	store          creds
	storeBroken    int // answer this many requests with 503
	failPut        int // answer this many PUTs with 500
	storeStatus    int // answer every request with this status, when set
	restarts       int
	failRestart    int
	serverDown     bool
	denied         map[string]bool // roles pg_hba.conf refuses (28000), whatever their password
	log            []string        // each change, in order
	statements     []string        // every statement the admin connection ran
	logins         []string        // every connection string opened
	queriesAsAdmin int
}

func newWorld() *world {
	oldV, _ := sqlexec.ScramSHA256(oldPassword)
	w := &world{
		roles:   map[string]*role{"app_a": {login: true, verifier: oldV}, "app_b": {login: false}},
		groupOf: map[string]string{"app_a": "app", "app_b": "app"},
		store:   creds{Username: "app_a", Password: oldPassword},
	}
	w.sessions = []session{{"app_a", "shop"}, {"app_a", "shop"}, {"other", "billing"}}
	return w
}

func (w *world) did(what string) { w.log = append(w.log, what) }

func (w *world) count(prefix string) int {
	n := 0
	for _, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// matches says whether password is the one a SCRAM verifier was made from.
func matches(verifier, password string) bool {
	rest, ok := strings.CutPrefix(verifier, "SCRAM-SHA-256$")
	if !ok {
		return false
	}
	head, keys, _ := strings.Cut(rest, "$")
	iter, salt64, _ := strings.Cut(head, ":")
	n, _ := strconv.Atoi(iter)
	salt, _ := base64.StdEncoding.DecodeString(salt64)
	stored64, _, _ := strings.Cut(keys, ":")
	salted, err := pbkdf2.Key(sha256.New, password, salt, n, sha256.Size)
	if err != nil {
		return false
	}
	h := hmac.New(sha256.New, salted)
	h.Write([]byte("Client Key"))
	sum := sha256.Sum256(h.Sum(nil))
	return base64.StdEncoding.EncodeToString(sum[:]) == stored64
}

var alterRE = regexp.MustCompile(`^ALTER ROLE "([^"]+)" (LOGIN PASSWORD '(SCRAM-SHA-256\$[^']+)'|NOLOGIN PASSWORD NULL)$`)

// admin answers the connection the process makes as its admin user.
func (w *world) admin(c sqlstep.Call) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.queriesAsAdmin++
	if !c.Exists {
		w.statements = append(w.statements, c.SQL)
		m := alterRE.FindStringSubmatch(c.SQL)
		if m == nil {
			return false, errors.New("unexpected statement: " + c.SQL)
		}
		r := w.roles[m[1]]
		if r == nil {
			return false, fmt.Errorf("role %q does not exist", m[1])
		}
		if m[3] != "" {
			r.login, r.verifier = true, m[3]
			w.did("set-password " + m[1])
		} else {
			r.login, r.verifier = false, ""
			w.did("retire " + m[1])
		}
		return false, nil
	}
	switch c.SQL {
	case qRole:
		return w.roles[c.Args[0].(string)] != nil, nil
	case qMember:
		return w.groupOf[c.Args[1].(string)] == c.Args[0].(string), nil
	case qSession:
		user, app := c.Args[0].(string), c.Args[1].(string)
		for _, s := range w.sessions {
			if s.user == user && s.app == app {
				return true, nil
			}
		}
		return false, nil
	case qNoLogin:
		r := w.roles[c.Args[0].(string)]
		return r != nil && !r.login, nil
	}
	return false, errors.New("unexpected query: " + c.SQL)
}

// connect is the connection the process opens: as the admin user, or as an
// application role to try its password.
func (w *world) connect(dsn string) (sqlexec.Executor, error) {
	w.mu.Lock()
	w.logins = append(w.logins, dsn)
	down := w.serverDown
	w.mu.Unlock()
	if down {
		return nil, errors.New("dial tcp: connection refused")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, err
	}
	pw, _ := u.User.Password()
	if u.User.Username() == "rotator" {
		if pw != adminPassword {
			return nil, &pgconn.PgError{Code: "28P01", Message: "password authentication failed for user rotator"}
		}
		return &sqlstep.Fake{Func: w.admin}, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.roles[u.User.Username()]
	switch {
	case r == nil || !r.login || w.denied[u.User.Username()]:
		return nil, &pgconn.PgError{Code: "28000", Message: "role is not permitted to log in"}
	case !matches(r.verifier, pw):
		return nil, &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}
	}
	return &sqlstep.Fake{Func: func(sqlstep.Call) (bool, error) { return true, nil }}, nil
}

// secrets answers the secret store.
func (w *world) secrets(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Header.Get("Authorization") != "Bearer "+storeToken {
		return httpexec.Response(401, `{"error":"bad token"}`), nil
	}
	if w.storeStatus != 0 {
		return httpexec.Response(w.storeStatus, `{"error":"unavailable"}`), nil
	}
	if req.URL.Path != "/v1/secrets/prod/app-db" {
		return httpexec.Response(404, `{"error":"no such secret"}`), nil
	}
	switch req.Method {
	case http.MethodGet:
		b, _ := json.Marshal(w.store)
		return httpexec.Response(200, string(b)), nil
	case http.MethodPut:
		if w.failPut > 0 {
			w.failPut--
			return httpexec.Response(500, `{"error":"try again"}`), nil
		}
		body, _ := io.ReadAll(req.Body)
		var c creds
		if err := json.Unmarshal(body, &c); err != nil || c.Username == "" || c.Password == "" {
			return httpexec.Response(400, `{"error":"bad secret"}`), nil
		}
		w.store = c
		w.did("put-secret " + c.Username)
		return httpexec.Response(200, "{}"), nil
	}
	return httpexec.Response(405, ""), nil
}

// ssh answers the application's host: a restart makes the application read
// the secret and connect as the user it names, and drop its old sessions.
func (w *world) ssh(command string) ([]byte, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
		return nil, nil, nil
	case command == "'sudo' '-n' 'systemctl' 'restart' 'shop'":
		w.did("restart")
		if w.failRestart > 0 {
			w.failRestart--
			return nil, nil, &sshexec.ExitError{Command: command, Code: 1}
		}
		w.restarts++
		old := w.sessions
		w.sessions = nil
		for _, s := range old {
			if s.app != "shop" {
				w.sessions = append(w.sessions, s)
			}
		}
		w.sessions = append(w.sessions, session{w.store.Username, "shop"}, session{w.store.Username, "shop"})
		return nil, nil, nil
	}
	return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
}

// rotation is the action run against w, with the real steps and fakes.
func rotation(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldO, oldC, oldP, oldS, oldPoll, oldWithin := openDB, storeClient, pgSecrets, sshHost, pollEvery, waitWithin
	t.Cleanup(func() {
		openDB, storeClient, pgSecrets, sshHost, pollEvery, waitWithin = oldO, oldC, oldP, oldS, oldPoll, oldWithin
	})
	openDB = w.connect
	storeClient = &httpexec.Fake{Func: w.secrets}
	pgSecrets = secret.Fake{"env:PG_ROTATOR_PASSWORD": adminPassword, "env:SECRET_STORE_TOKEN": storeToken, "env:APP_DB_PASSWORD": newPassword}
	sshHost = func(string, string) sshexec.Executor { return &sshexec.Fake{Func: w.ssh} }
	pollEvery, waitWithin = time.Millisecond, 2*time.Second
	return processtest.New(t, postgresRoleRotate()).Answer("confirm-rotation", true)
}

var values = cli.Values{
	"host": "pg.example.invalid", "group": "app", "admin-password": "env:PG_ROTATOR_PASSWORD",
	"role-new": "app_b", "role-old": "app_a", "new-password": "env:APP_DB_PASSWORD",
	"store-api": "https://secrets.example.invalid/v1", "store-token": "env:SECRET_STORE_TOKEN", "secret-name": "prod/app-db",
	"app-host": "app.example.invalid", "app-unit": "shop", "app-name": "shop",
}

func with(v cli.Values, kv ...string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestRotateRunsEveryStepInOrder(t *testing.T) {
	w := newWorld()
	res := rotation(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("check-roles skipped", "confirm-rotation confirmed", "set-new-password applied", "update-secret applied",
		"restart-app applied", "wait-old-sessions-gone skipped", "retire-old-role applied")
	// The old role keeps working until the application is on the new one.
	if want := []string{"set-password app_b", "put-secret app_b", "restart", "retire app_a"}; strings.Join(w.log, ",") != strings.Join(want, ",") {
		t.Errorf("changes were %v, want %v", w.log, want)
	}
	if !w.roles["app_b"].login || !matches(w.roles["app_b"].verifier, newPassword) || w.roles["app_a"].login {
		t.Errorf("roles after the run: %+v %+v", w.roles["app_a"], w.roles["app_b"])
	}
	if w.store != (creds{"app_b", newPassword}) {
		t.Errorf("the secret is %+v", w.store)
	}
	for _, s := range w.sessions {
		if s.user == "app_a" {
			t.Errorf("a session is still on the old role: %v", w.sessions)
		}
	}
	// No password is in a statement, a command line or anything the run says.
	for _, s := range w.statements {
		if strings.Contains(s, newPassword) || strings.Contains(s, oldPassword) {
			t.Errorf("a statement holds a password: %s", s)
		}
	}
	out := res.Stdout + res.Stderr
	for _, secretValue := range []string{newPassword, oldPassword, adminPassword, storeToken} {
		if strings.Contains(out, secretValue) {
			t.Errorf("the run's output holds a secret: %q", secretValue)
		}
	}
}

// A finished rotation is not done again: nothing is set, stored, restarted or
// disabled, and only the gate asks.
func TestRotateARerunAfterAFinishedRotationChangesNothing(t *testing.T) {
	w := newWorld()
	tool := rotation(t, w)
	tool.Run(values).AssertOK()
	before := len(w.log)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-roles skipped", "confirm-rotation confirmed", "set-new-password skipped", "update-secret skipped",
		"restart-app skipped", "wait-old-sessions-gone skipped", "retire-old-role skipped")
	if len(w.log) != before {
		t.Errorf("a second run did %v", w.log[before:])
	}
}

// A failure at any change is finished by --resume or by a rerun, and nothing
// that was done is done again.
func TestRotateAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"store", "restart"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				w := newWorld()
				failed := "update-secret"
				if failure == "store" {
					w.failPut = 1
				} else {
					w.failRestart, failed = 1, "restart-app"
				}
				tool := rotation(t, w)
				res := tool.Run(values)
				res.AssertFailed(failed, "")
				if !w.roles["app_a"].login {
					t.Fatal("the old role was disabled before the application moved")
				}
				if again == "resume" {
					tool.Resume(values).AssertOK()
				} else {
					tool.Run(values).AssertOK()
				}
				if w.count("set-password") != 1 || w.count("retire") != 1 || w.roles["app_a"].login || w.store.Username != "app_b" {
					t.Errorf("after finishing: %v %+v", w.log, w.store)
				}
				if strings.Contains(res.Stdout+res.Stderr, newPassword) {
					t.Error("a failed request showed the password")
				}
			})
		}
	}
}

// The roles swapped, or two rotations at once: the application is using
// role-new now, and setting its password would fail every new connection.
func TestRotateRefusesSwappedRoles(t *testing.T) {
	for name, edit := range map[string]func(*world, cli.Values) cli.Values{
		"the secret names role-new with another password": func(w *world, v cli.Values) cli.Values {
			return with(v, "role-new", "app_a", "role-old", "app_b")
		},
		"the secret names neither role": func(w *world, v cli.Values) cli.Values {
			w.store.Username = "somebody_else"
			return v
		},
		"role-new has the application's sessions while the secret names role-old": func(w *world, v cli.Values) cli.Values {
			w.sessions = append(w.sessions, session{"app_b", "shop"})
			return v
		},
		"the same role twice": func(w *world, v cli.Values) cli.Values { return with(v, "role-new", "app_a") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			res := rotation(t, w).Run(edit(w, values))
			res.AssertFailed("check-roles", "")
			if len(w.statements) != 0 || len(w.log) != 0 || slicesContain(res.Steps(), "confirm-rotation confirmed") {
				t.Errorf("a refused run changed %v %v and asked %v", w.statements, w.log, res.Steps())
			}
		})
	}
}

// The runner doesn't look again after an apply, so the apply proves the new role
// logs in: a pg_hba.conf that refuses it stops the run before the secret changes
// and the application moves onto a role it can't use.
func TestRotateStopsWhenTheNewRoleStillCantLogIn(t *testing.T) {
	w := newWorld()
	w.denied = map[string]bool{"app_b": true}
	res := rotation(t, w).Run(values)
	res.AssertFailed("set-new-password", "still can't log in")
	if w.store != (creds{"app_a", oldPassword}) || w.restarts != 0 || w.count("put-secret") != 0 || !w.roles["app_a"].login {
		t.Errorf("the secret %+v, restarts %d, changes %v", w.store, w.restarts, w.log)
	}
}

// A role the catalog says can log in, which the server refuses all the same
// (pg_hba.conf has no line for it), is an error that names pg_hba before
// anything is changed: it isn't a role whose password is yet to be set.
func TestRotateARoleThePgHbaRefusesFailsTheCheckBeforeAnyChange(t *testing.T) {
	w := newWorld()
	w.denied = map[string]bool{"app_b": true}
	v, _ := sqlexec.ScramSHA256(newPassword)
	w.roles["app_b"] = &role{login: true, verifier: v}
	res := rotation(t, w).Run(values)
	res.AssertFailed("set-new-password", "pg_hba.conf")
	if len(w.statements) != 0 || len(w.log) != 0 {
		t.Errorf("a refused run changed %v %v", w.statements, w.log)
	}
}

func TestRotateTheSameRoleTwiceSaysSo(t *testing.T) {
	w := newWorld()
	rotation(t, w).Run(with(values, "role-new", "app_a")).AssertFailed("check-roles", "are the same role")
}

func slicesContain(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// A missing role, or one that is not in the group, is refused before the question.
func TestRotateRefusesRolesThatAreNotSetUp(t *testing.T) {
	w := newWorld()
	delete(w.roles, "app_b")
	rotation(t, w).Run(values).AssertFailed("check-roles", "doesn't exist")
	w = newWorld()
	w.groupOf["app_b"] = "other_group"
	rotation(t, w).Run(values).AssertFailed("check-roles", "not a member")
}

// A server that can't be reached is an error, not "the password isn't set".
func TestRotateAServerThatIsDownFailsTheRun(t *testing.T) {
	w := newWorld()
	w.serverDown = true
	res := rotation(t, w).Run(values)
	res.AssertFailed("check-roles", "connection refused")
	if len(w.statements) != 0 {
		t.Errorf("statements ran: %v", w.statements)
	}
}

// A secret store that doesn't answer is an error, and the old role stays.
func TestRotateASecretStoreThatFailsFailsTheRun(t *testing.T) {
	w := newWorld()
	w.storeStatus = 503
	res := rotation(t, w).Run(values)
	res.AssertFailed("check-roles", "503")
	if len(w.log) != 0 {
		t.Errorf("changes were %v", w.log)
	}
}

// The application's old connections close in their own time: the run waits for
// them, and fails rather than disabling the role under a session still using it.
func TestRotateWaitsForTheOldSessionsAndFailsIfTheyStay(t *testing.T) {
	w := newWorld()
	tool := rotation(t, w)
	// After the restart, a session on the old role lingers for a moment.
	orig := sshHost
	sshHost = func(h, u string) sshexec.Executor {
		return &sshexec.Fake{Func: func(cmd string) ([]byte, []byte, error) {
			out, errOut, err := w.ssh(cmd)
			if err == nil && strings.Contains(cmd, "restart") {
				w.mu.Lock()
				w.sessions = append(w.sessions, session{"app_a", "shop"})
				w.mu.Unlock()
				go func() {
					time.Sleep(400 * time.Millisecond) // long enough that a loaded machine still sees the session at the first check
					w.mu.Lock()
					defer w.mu.Unlock()
					var keep []session
					for _, s := range w.sessions {
						if s.user != "app_a" {
							keep = append(keep, s)
						}
					}
					w.sessions = keep
				}()
			}
			return out, errOut, err
		}}
	}
	t.Cleanup(func() { sshHost = orig })
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-roles skipped", "confirm-rotation confirmed", "set-new-password applied", "update-secret applied",
		"restart-app applied", "wait-old-sessions-gone waiting", "wait-old-sessions-gone waited", "retire-old-role applied")

	// A session that never closes fails the wait, and the old role still works.
	w = newWorld()
	tool = rotation(t, w)
	sshHost = func(h, u string) sshexec.Executor {
		return &sshexec.Fake{Func: func(cmd string) ([]byte, []byte, error) {
			out, errOut, err := w.ssh(cmd)
			if err == nil && strings.Contains(cmd, "restart") {
				w.mu.Lock()
				w.sessions = append(w.sessions, session{"app_a", "shop"})
				w.mu.Unlock()
			}
			return out, errOut, err
		}}
	}
	waitWithin = 50 * time.Millisecond
	res = tool.Run(values)
	res.AssertFailed("wait-old-sessions-gone", "")
	if !w.roles["app_a"].login {
		t.Error("the old role was disabled under a session still using it")
	}
}

func TestRotateADeclinedGateChangesNothing(t *testing.T) {
	w := newWorld()
	res := rotation(t, w).Answer("confirm-rotation", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(w.log) != 0 || len(w.statements) != 0 || w.restarts != 0 {
		t.Errorf("a declined gate did %v", w.log)
	}
}

// Every value that reaches a statement, a connection string, a request or a
// command is refused when it doesn't belong.
func TestRotateRefusesValuesThatCouldBecomeStatementsOrCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"host":           {"pg;id", "$(id)", "pg:5432", "a b", "pg/db", "user@pg"},
		"port":           {"0", "65536", "x", "5432; id"},
		"database":       {"a b", "x/y", "x?y", "x;id"},
		"sslmode":        {"disable", "prefer", "verify-full&x=1"},
		"admin-password": {adminPassword, "plain"},
		"group":          {"a b", "x;id", "x\"y", "x'y"},
		"role-new":       {"a b", "x;id", "x\"; DROP ROLE app_a; --", "x'y"},
		"role-old":       {"a b", "x;id", "x\"y"},
		"new-password":   {newPassword, "plain"},
		"store-api":      {"http://secrets.example.invalid/v1", "https://a b", "https://x/v1?a=b", "secrets.example.invalid"},
		"store-token":    {storeToken, "plain"},
		"secret-name":    {"../x", "/abs", "a//b", "a b", "x;id", "a/../b"},
		"app-host":       {"a;b", "$(id)", "-x"},
		"app-unit":       {"shop; id", "$(id)", "a b"},
		"app-name":       {"a b", "x;id", "x'y"},
		"user":           {"root; id", "Deploy", "$(id)"},
	} {
		for _, v := range bad {
			w := newWorld()
			if res := rotation(t, w).Run(with(values, field, v)); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(w.logins) != 0 || len(w.log) != 0 || len(w.statements) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}

// The connection strings are built from the parameters: the host and port, the
// database, the mode, and a password that is URL-escaped.
func TestRotateConnectionStrings(t *testing.T) {
	w := newWorld()
	rotation(t, w).Run(with(values, "port", "6432", "database", "shop", "sslmode", "require")).AssertOK()
	for _, dsn := range w.logins {
		if !strings.Contains(dsn, "@pg.example.invalid:6432/shop?sslmode=require") {
			t.Errorf("the connection string was %s", dsn)
		}
	}
	if len(w.logins) < 2 {
		t.Errorf("connections opened: %v", w.logins)
	}
}

func TestRotateCommandsAndRequests(t *testing.T) {
	w := newWorld()
	tool := rotation(t, w)
	fake := &httpexec.Fake{Func: w.secrets}
	storeClient = fake
	tool.Run(values).AssertOK()
	reqs := fake.Requests()
	var put *http.Request
	for _, r := range reqs {
		if r.Method == http.MethodPut {
			put = r
		}
	}
	if put == nil || put.URL.String() != "https://secrets.example.invalid/v1/secrets/prod/app-db" || put.Header.Get("Content-Type") != "application/json" {
		t.Errorf("the PUT was %v", put)
	}
}

func TestLoginAnswers(t *testing.T) {
	// A refused password and a role that may not log in are "not yet"; anything
	// else is an error.
	for name, c := range map[string]struct {
		err  error
		want bool
		fail bool
	}{
		"fine":           {nil, true, false},
		"wrong password": {&pgconn.PgError{Code: "28P01"}, false, false},
		"cannot log in":  {&pgconn.PgError{Code: "28000"}, false, true},
		"too many":       {&pgconn.PgError{Code: "53300"}, false, true},
		"network":        {errors.New("connection refused"), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			old := openDB
			t.Cleanup(func() { openDB = old })
			openDB = func(string) (sqlexec.Executor, error) {
				return &sqlstep.Fake{Func: func(sqlstep.Call) (bool, error) { return c.err == nil, c.err }}, nil
			}
			got, err := canLogIn(t.Context(), "postgres://x")
			if got != c.want || (err != nil) != c.fail {
				t.Errorf("canLogIn = %v, %v", got, err)
			}
		})
	}
}
