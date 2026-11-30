package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

const (
	adminPassword = "onboarder-0123456789abcdef"
	dnsToken      = "dns-token-0123456789abcdef"
	configToken   = "config-token-0123456789abcdef"
)

// world is the PostgreSQL server, the file server, the DNS provider and the
// config repository as the test's fakes see them. It keeps the state the real
// ones would, so a step that does nothing, or a check that says done too
// soon, shows as a world in the wrong state.
type world struct {
	mu        sync.Mutex
	roles     map[string]string // role -> its comment
	databases map[string]string // database -> owner
	grants    map[string]bool   // role -> the admin can SET ROLE to it
	folders   map[string]string // folder -> what its .client file says ("" for none)
	records   map[string]recordBody
	repo      map[string]bool // files merged in the config repository
	// failDB, failFolder and failPut make that many attempts fail.
	failDB, failFolder, failPut int
	failCreateDB                int // fail this many CREATE DATABASE statements
	dnsStatus                   int // answer every DNS request with this status, when set
	serverDown                  bool
	log                         []string // each change, in order
	statements                  []string
}

func newWorld() *world {
	return &world{
		roles: map[string]string{"postgres": ""}, databases: map[string]string{"postgres": "postgres"}, grants: map[string]bool{},
		folders: map[string]string{}, records: map[string]recordBody{}, repo: map[string]bool{},
	}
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

var (
	doRE     = regexp.MustCompile(`^DO \$do\$ BEGIN CREATE ROLE "([^"]+)" NOLOGIN; COMMENT ON ROLE "([^"]+)" IS '([^']+)'; END \$do\$$`)
	createRE = regexp.MustCompile(`^CREATE DATABASE "([^"]+)" OWNER "([^"]+)"$`)
	grantRE  = regexp.MustCompile(`^GRANT "([^"]+)" TO CURRENT_USER WITH INHERIT FALSE, SET TRUE$`)
)

func (w *world) db(c sqlstep.Call) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !c.Exists {
		w.statements = append(w.statements, c.SQL)
		if m := doRE.FindStringSubmatch(c.SQL); m != nil && m[1] == m[2] {
			if w.failDB > 0 {
				w.failDB--
				return false, errors.New("could not create role")
			}
			if _, ok := w.roles[m[1]]; ok {
				return false, errors.New("role already exists")
			}
			w.roles[m[1]] = m[3]
			w.did("create-role " + m[1])
			return false, nil
		}
		if m := grantRE.FindStringSubmatch(c.SQL); m != nil {
			if _, ok := w.roles[m[1]]; !ok {
				return false, errors.New("role does not exist")
			}
			w.grants[m[1]] = true
			w.did("grant " + m[1])
			return false, nil
		}
		if m := createRE.FindStringSubmatch(c.SQL); m != nil {
			// What PostgreSQL 16 and later do: the creator must be able to SET ROLE
			// to the owner.
			if w.failCreateDB > 0 {
				w.failCreateDB--
				return false, errors.New("could not create database")
			}
			if !w.grants[m[2]] {
				return false, errors.New(`must be able to SET ROLE "` + m[2] + `" (SQLSTATE 42501)`)
			}
			if w.failDB > 0 {
				w.failDB--
				return false, errors.New("could not create database")
			}
			if _, ok := w.databases[m[1]]; ok {
				return false, errors.New("database already exists")
			}
			if _, ok := w.roles[m[2]]; !ok {
				return false, errors.New("role does not exist")
			}
			w.databases[m[1]] = m[2]
			w.did("create-database " + m[1])
			return false, nil
		}
		return false, errors.New("unexpected statement: " + c.SQL)
	}
	switch c.SQL {
	case qRoleExists:
		_, ok := w.roles[c.Args[0].(string)]
		return ok, nil
	case qRoleIsOurs:
		comment, ok := w.roles[c.Args[0].(string)]
		return ok && comment == c.Args[1].(string), nil
	case qDBExists:
		_, ok := w.databases[c.Args[0].(string)]
		return ok, nil
	case qCanSetRole:
		return w.grants[c.Args[0].(string)], nil
	case qDBIsOurs:
		owner, ok := w.databases[c.Args[0].(string)]
		return ok && owner == c.Args[1].(string), nil
	}
	return false, errors.New("unexpected query: " + c.SQL)
}

var installRE = regexp.MustCompile(`'sh' '([^']*)' '([^']*)' '([^']*)'$`)

func (w *world) ssh(command string) ([]byte, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	exit1 := func() ([]byte, []byte, error) { return nil, nil, &sshexec.ExitError{Command: command, Code: 1} }
	switch {
	case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
		return nil, nil, nil
	case strings.HasPrefix(command, "'sudo' '-n' 'test' '-d' "):
		folder := strings.Trim(strings.TrimPrefix(command, "'sudo' '-n' 'test' '-d' "), "'")
		if _, ok := w.folders[folder]; ok {
			return nil, nil, nil
		}
		return exit1()
	case strings.Contains(command, "cat "):
		m := regexp.MustCompile(`'sh' '([^']*)'$`).FindStringSubmatch(command)
		return []byte(w.folders[m[1]] + "\n"), nil, nil
	case strings.Contains(command, "mktemp -d"):
		if w.failFolder > 0 {
			w.failFolder--
			return nil, nil, &sshexec.ExitError{Command: command, Code: 1}
		}
		m := installRE.FindStringSubmatch(command)
		w.folders[m[1]] = m[2]
		w.did("create-folder " + m[1])
		return nil, nil, nil
	}
	return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
}

func (w *world) http(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if strings.HasPrefix(req.URL.Path, "/v1/zones/") {
		if req.Header.Get("Authorization") != "Bearer "+dnsToken {
			return httpexec.Response(401, `{"error":"bad token"}`), nil
		}
		if w.dnsStatus != 0 {
			return httpexec.Response(w.dnsStatus, `{"error":"unavailable"}`), nil
		}
		name := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
		switch req.Method {
		case http.MethodGet:
			rec, ok := w.records[name]
			if !ok {
				return httpexec.Response(404, `{"error":"no such record"}`), nil
			}
			b, _ := json.Marshal(rec)
			return httpexec.Response(200, string(b)), nil
		case http.MethodPut:
			if w.failPut > 0 {
				w.failPut--
				return httpexec.Response(500, `{"error":"try again"}`), nil
			}
			body, _ := io.ReadAll(req.Body)
			var b struct {
				Type, Value string
				TTL         int
			}
			if err := json.Unmarshal(body, &b); err != nil || b.Type != "A" || b.Value == "" {
				return httpexec.Response(400, `{"error":"bad record"}`), nil
			}
			w.records[name] = recordBody{Value: b.Value, TTL: b.TTL}
			w.did("create-dns " + name)
			return httpexec.Response(200, "{}"), nil
		}
	}
	if strings.HasPrefix(req.URL.Path, "/raw/config/clients/") {
		if req.Header.Get("Authorization") != "Bearer "+configToken {
			return httpexec.Response(401, `{"error":"bad token"}`), nil
		}
		if w.repo[req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]] {
			return httpexec.Response(200, "name: acme\n"), nil
		}
		return httpexec.Response(404, "not found"), nil
	}
	return httpexec.Response(404, ""), nil
}

// onboarding is the action run against w, with the real steps and fakes.
func onboarding(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldO, oldH, oldS, oldSSH := openDB, httpClient, secrets, sshHost
	t.Cleanup(func() { openDB, httpClient, secrets, sshHost = oldO, oldH, oldS, oldSSH })
	openDB = func(string) (sqlexec.Executor, error) {
		if w.serverDown {
			return nil, errors.New("dial tcp: connection refused")
		}
		return &sqlstep.Fake{Func: w.db}, nil
	}
	httpClient = &httpexec.Fake{Func: w.http}
	secrets = secret.Fake{"env:PG_ONBOARD_PASSWORD": adminPassword, "env:DNS_TOKEN": dnsToken, "env:CONFIG_TOKEN": configToken}
	sshHost = func(string, string) sshexec.Executor { return &sshexec.Fake{Func: w.ssh} }
	return processtest.New(t, clientAccountOnboard()).Answer("confirm-onboarding", true).Answer("add-to-config-repo", true).Answer("welcome-the-client", true)
}

var values = cli.Values{
	"client": "acme-corp", "host": "pg.example.invalid", "admin-password": "env:PG_ONBOARD_PASSWORD",
	"folder-host": "files.example.invalid", "clients-dir": "/srv/clients",
	"dns-api": "https://dns.example.invalid/v1", "dns-token": "env:DNS_TOKEN", "zone": "example.invalid", "address": "192.0.2.30",
	"config-url": "https://git.example.invalid/raw/config/clients", "config-token": "env:CONFIG_TOKEN",
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

func TestOnboardRunsEveryStepInOrder(t *testing.T) {
	w := newWorld()
	res := onboarding(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("check-names skipped", "confirm-onboarding confirmed", "create-role applied", "grant-role-to-admin applied", "create-database applied", "create-folder applied",
		"create-dns-record applied", "add-to-config-repo confirmed", "welcome-the-client confirmed")
	if w.roles["client_acme_corp"] != "client:acme-corp" || w.databases["client_acme_corp"] != "client_acme_corp" ||
		w.folders["/srv/clients/acme-corp"] != "client:acme-corp" || w.records["acme-corp"] != (recordBody{Value: "192.0.2.30", TTL: 3600}) {
		t.Errorf("world after the run: %+v %+v %+v %+v", w.roles, w.databases, w.folders, w.records)
	}
	if want := "create-role client_acme_corp,grant client_acme_corp,create-database client_acme_corp,create-folder /srv/clients/acme-corp,create-dns acme-corp"; strings.Join(w.log, ",") != want {
		t.Errorf("changes were %v", w.log)
	}
	out := res.Stdout + res.Stderr
	for _, s := range []string{adminPassword, dnsToken, configToken} {
		if strings.Contains(out, s) {
			t.Errorf("the run's output holds a secret: %q", s)
		}
	}
}

// A rerun after a finished onboarding finds everything its own, and changes
// nothing: only the gate, and the config entry (merged by now) and the welcome.
func TestOnboardARerunAfterAFinishedOnboardingChangesNothing(t *testing.T) {
	w := newWorld()
	tool := onboarding(t, w)
	tool.Run(values).AssertOK()
	w.repo["acme-corp.yaml"] = true // a person merged it
	before := len(w.log)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-names skipped", "confirm-onboarding confirmed", "create-role skipped", "grant-role-to-admin skipped", "create-database skipped", "create-folder skipped",
		"create-dns-record skipped", "add-to-config-repo skipped", "welcome-the-client confirmed")
	if len(w.log) != before {
		t.Errorf("a second run did %v", w.log[before:])
	}
}

// A name that something else holds is refused before the question, and nothing
// is created: another client's, one made by hand, and one that comes out the
// same name (made by hand or by another tool).
func TestOnboardRefusesANameSomethingElseHolds(t *testing.T) {
	for name, edit := range map[string]func(*world){
		"a role made by hand":                   func(w *world) { w.roles["client_acme_corp"] = "" },
		"another tool's role (the same name)":   func(w *world) { w.roles["client_acme_corp"] = "client:acme_corp" },
		"a database another role owns":          func(w *world) { w.databases["client_acme_corp"] = "postgres" },
		"a folder without a mark":               func(w *world) { w.folders["/srv/clients/acme-corp"] = "" },
		"a folder another client marked":        func(w *world) { w.folders["/srv/clients/acme-corp"] = "client:acme" },
		"a DNS name that points somewhere else": func(w *world) { w.records["acme-corp"] = recordBody{Value: "198.51.100.7", TTL: 300} },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			edit(w)
			before := len(w.log)
			res := onboarding(t, w).Run(values)
			res.AssertFailed("check-names", "nothing was changed")
			if len(w.log) != before || len(w.statements) != 0 {
				t.Errorf("a refused run changed %v %v", w.log[before:], w.statements)
			}
			for _, s := range res.Steps() {
				if strings.HasPrefix(s, "confirm-onboarding") {
					t.Errorf("the question was asked: %v", res.Steps())
				}
			}
		})
	}
}

// A partly onboarded client is finished by a rerun: what is its own is kept,
// what is missing is made.
func TestOnboardAPartlyOnboardedClientIsFinished(t *testing.T) {
	w := newWorld()
	w.roles["client_acme_corp"] = "client:acme-corp"
	w.folders["/srv/clients/acme-corp"] = "client:acme-corp"
	res := onboarding(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("check-names skipped", "confirm-onboarding confirmed", "create-role skipped", "grant-role-to-admin applied", "create-database applied", "create-folder skipped",
		"create-dns-record applied", "add-to-config-repo confirmed", "welcome-the-client confirmed")
}

// A failure at any creation is finished by --resume or by a rerun, and nothing
// that was made is made again.
func TestOnboardAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"database", "folder", "dns"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				w := newWorld()
				failed := map[string]string{"database": "create-role", "folder": "create-folder", "dns": "create-dns-record"}[failure]
				switch failure {
				case "database":
					w.failDB = 1
				case "folder":
					w.failFolder = 1
				case "dns":
					w.failPut = 1
				}
				tool := onboarding(t, w)
				tool.Run(values).AssertFailed(failed, "")
				if again == "resume" {
					tool.Resume(values).AssertOK()
				} else {
					tool.Run(values).AssertOK()
				}
				for _, what := range []string{"create-role", "grant", "create-database", "create-folder", "create-dns"} {
					if n := w.count(what); n != 1 {
						t.Errorf("%s happened %d times: %v", what, n, w.log)
					}
				}
			})
		}
	}
}

// The config entry is a person's work: the step asks, and is skipped when the
// entry is already merged; a person who says no stops the run there.
// A CREATE DATABASE that fails after the grant is finished by a rerun without
// granting again.
func TestOnboardAFailedDatabaseAfterTheGrantIsFinishedWithoutGrantingAgain(t *testing.T) {
	w := newWorld()
	w.failCreateDB = 1
	tool := onboarding(t, w)
	tool.Run(values).AssertFailed("create-database", "could not create")
	tool.Resume(values).AssertOK()
	if w.count("grant") != 1 || w.count("create-database") != 1 || w.count("create-role") != 1 {
		t.Errorf("changes were %v", w.log)
	}
}

func TestOnboardTheConfigEntryIsAPersonsWork(t *testing.T) {
	w := newWorld()
	w.repo["acme-corp.yaml"] = true
	res := onboarding(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("check-names skipped", "confirm-onboarding confirmed", "create-role applied", "grant-role-to-admin applied", "create-database applied", "create-folder applied",
		"create-dns-record applied", "add-to-config-repo skipped", "welcome-the-client confirmed")

	w = newWorld()
	res = onboarding(t, w).Answer("add-to-config-repo", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	for _, s := range res.Steps() {
		if strings.HasPrefix(s, "welcome-the-client") {
			t.Errorf("the welcome came before the entry was merged: %v", res.Steps())
		}
	}
}

func TestOnboardAnUnreachableServerOrProviderFailsTheRun(t *testing.T) {
	w := newWorld()
	w.serverDown = true
	onboarding(t, w).Run(values).AssertFailed("check-names", "connection refused")
	w = newWorld()
	w.dnsStatus = 503
	onboarding(t, w).Run(values).AssertFailed("check-names", "503")
	if len(w.log) != 0 {
		t.Errorf("changes were %v", w.log)
	}
}

func TestOnboardADeclinedGateChangesNothing(t *testing.T) {
	w := newWorld()
	res := onboarding(t, w).Answer("confirm-onboarding", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(w.log) != 0 {
		t.Errorf("a declined gate did %v", w.log)
	}
}

// Every value that reaches a statement, a path, a command or a request is
// refused when it doesn't belong.
func TestOnboardRefusesValuesThatCouldBecomeStatementsOrCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"client":         {"Acme", "a", "acme corp", "acme;id", "acme\"; DROP ROLE x; --", "../x", "-acme", "acme-", "a--b", "1acme", "acme_corp", "acme/corp", "$(id)"},
		"host":           {"pg;id", "$(id)", "pg:5432", "a b"},
		"port":           {"0", "65536", "x"},
		"sslmode":        {"disable", "prefer"},
		"admin-password": {adminPassword, "plain"},
		"folder-host":    {"a;b", "$(id)", "-x"},
		"clients-dir":    {"relative", "/", "/srv/../etc", "/srv/clients/", "/srv/a b", "/srv/x;id", "/srv/$(id)"},
		"folder-group":   {"root; id", "Clients", "$(id)"},
		"user":           {"root; id", "Deploy", "$(id)"},
		"dns-api":        {"http://dns.example.invalid/v1", "https://a b", "https://x/v1?a=b"},
		"dns-token":      {dnsToken, "plain"},
		"zone":           {"example.invalid;id", "a b", "../x", "-x"},
		"address":        {"192.0.2.30; id", "999.1.1.1", "::1", "192.000.002.030"},
		"ttl":            {"59", "86401", "x"},
		"config-url":     {"http://git.example.invalid/x", "https://a b", "https://x/y?z=1"},
		"config-token":   {configToken, "plain"},
	} {
		for _, v := range bad {
			w := newWorld()
			if res := onboarding(t, w).Run(with(values, field, v)); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(w.log) != 0 || len(w.statements) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}

func TestOnboardCommandsAndStatements(t *testing.T) {
	w := newWorld()
	tool := onboarding(t, w)
	var cmds []string
	sshHost = func(string, string) sshexec.Executor {
		return &sshexec.Fake{Func: func(c string) ([]byte, []byte, error) { cmds = append(cmds, c); return w.ssh(c) }}
	}
	tool.Run(with(values, "folder-group", "staff")).AssertOK()
	all := strings.Join(cmds, "\n")
	for _, want := range []string{"'sudo' '-n' 'test' '-d' '/srv/clients/acme-corp'", "mktemp -d", "mv -T", "'sh' '/srv/clients/acme-corp' 'client:acme-corp' 'staff'", `"$2" > "$tmp/.client"`} {
		if !strings.Contains(all, want) {
			t.Errorf("no command has %q:\n%s", want, all)
		}
	}
	if len(w.statements) != 3 || !strings.HasPrefix(w.statements[0], "DO $do$ BEGIN CREATE ROLE \"client_acme_corp\" NOLOGIN; COMMENT ON ROLE") {
		t.Errorf("statements were %v", w.statements)
	}
	// The admin may become the client's role to create its database, and does
	// not inherit its privileges: it can't read the client's data.
	if len(w.statements) < 2 || w.statements[1] != `GRANT "client_acme_corp" TO CURRENT_USER WITH INHERIT FALSE, SET TRUE` {
		t.Errorf("the grant was %v", w.statements)
	}
}
