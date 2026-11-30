package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// zoidberg:action client account onboard

// The DNS provider and the config repository are of one common shape each,
// which you adapt to yours:
//
//	GET {dns-api}/zones/{zone}/records/{name}  ->  {"value": "192.0.2.10", "ttl": 3600}   (404 when there is none)
//	PUT {dns-api}/zones/{zone}/records/{name}  <-  {"type": "A", "value": "192.0.2.10", "ttl": 3600}
//	GET {config-url}/{client}.yaml             ->  200 when the client's entry is merged, 404 when it isn't
//
// each with "Authorization: Bearer <token>", the token being a secret reference.

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no server, network or file server: how a connection
// to PostgreSQL is opened, the HTTP client (nil is the real one), the secrets
// resolver, and the executor for the file server.
var (
	openDB = func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }

	httpClient httpexec.Executor

	secrets secret.Resolver = &secret.Local{}

	sshHost = func(host, user string) sshexec.Executor {
		return &sshexec.Client{Addr: host, User: user}
	}
)

// names are the resources of one client, all derived from its name by this
// one function, so a step and its check can't disagree about them.
type names struct {
	client   string // acme-corp
	role     string // client_acme_corp: the role and the database it owns
	folder   string // /srv/clients/acme-corp
	marker   string // client:acme-corp, what says a resource is this client's
	dnsName  string // acme-corp, in the zone
	repoFile string // acme-corp.yaml in the config repository
}

func namesFor(v cli.Values) names {
	c := v["client"]
	return names{
		client:   c,
		role:     "client_" + strings.ReplaceAll(c, "-", "_"),
		folder:   v["clients-dir"] + "/" + c,
		marker:   "client:" + c,
		dnsName:  c,
		repoFile: c + ".yaml",
	}
}

// The questions asked of the server. Each returns a row when it is true.
const (
	// The role exists and its comment is the marker.
	qRoleIsOurs = "SELECT 1 FROM pg_roles r WHERE r.rolname = $1 AND shobj_description(r.oid, 'pg_authid') = $2"
	qRoleExists = "SELECT 1 FROM pg_roles WHERE rolname = $1"
	// The database exists and the client's role owns it.
	qDBIsOurs = "SELECT 1 FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE d.datname = $1 AND r.rolname = $2"
	qDBExists = "SELECT 1 FROM pg_database WHERE datname = $1"
	// The admin can SET ROLE to the client's role (PostgreSQL 16 and later give a
	// CREATEROLE user only ADMIN on a role it creates, and CREATE DATABASE ...
	// OWNER needs SET).
	qCanSetRole = "SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid WHERE r.rolname = $1 AND m.member = (SELECT oid FROM pg_roles WHERE rolname = current_user) AND m.set_option"
)

// clientAccountOnboard creates what a client needs. Every resource it makes
// is marked as the client's, so a rerun, which finds its own, passes, and a
// different client whose name comes out the same is refused instead of quietly
// getting the first client's database and folder.
func clientAccountOnboard() cli.Action {
	return cli.Action{
		Name:  "onboard",
		Short: "Create a client's PostgreSQL role and database, its folder and its DNS name, wait for its config entry to be merged, and hand over to a person for the welcome",
		Params: []cli.Param{
			{Name: "client", Usage: "the client's name: lower-case letters, digits and hyphens, such as acme-corp; every resource's name comes from it", Required: true, Validate: checkClient},
			{Name: "host", Usage: "the PostgreSQL server, a host name or address without a port; from the target", Required: true, Validate: checkBareHost},
			{Name: "port", Usage: "the port PostgreSQL listens on", Type: cli.Int, Default: "5432", Validate: checkPort},
			{Name: "sslmode", Usage: "how the connection is secured: verify-full, verify-ca or require", Default: "verify-full", Validate: checkSSLMode},
			{Name: "admin-user", Usage: "the PostgreSQL user that creates the role and the database: it needs CREATEROLE and CREATEDB", Default: "onboarder", Validate: checkPGName},
			{Name: "admin-password", Usage: "a secret reference to its password, such as env:PG_ONBOARD_PASSWORD; from the target", Required: true, Validate: checkRef},
			{Name: "folder-host", Usage: "the file server's address for ssh; from the target", Required: true, Validate: checkHost},
			{Name: "clients-dir", Usage: "the directory on the file server that holds a folder for each client, an absolute path; from the target", Required: true, Validate: checkPath},
			{Name: "folder-group", Usage: "the group that owns the client's folder", Default: "clients", Validate: checkGroup},
			{Name: "user", Usage: "the ssh user, which can run sudo -n without a password for install, sh, test and cat", Default: "deploy", Validate: checkUser},
			{Name: "dns-api", Usage: "the DNS provider's API address, such as https://dns.example.invalid/v1; from the target", Required: true, Validate: checkAPI},
			{Name: "dns-token", Usage: "a secret reference to the DNS provider's token; from the target", Required: true, Validate: checkRef},
			{Name: "zone", Usage: "the DNS zone, such as example.invalid; from the target", Required: true, Validate: checkZone},
			{Name: "address", Usage: "the IPv4 address the client's name points at; from the target", Required: true, Validate: checkIPv4},
			{Name: "ttl", Usage: "the record's TTL in seconds (60 to 86400)", Type: cli.Int, Default: "3600", Validate: checkTTL},
			{Name: "config-url", Usage: "where the config repository serves its files, such as https://git.example.invalid/raw/config/clients: the client's entry is <client>.yaml there; from the target", Required: true, Validate: checkAPI},
			{Name: "config-token", Usage: "a secret reference to a token that reads the config repository; from the target", Required: true, Validate: checkRef},
		},
		Examples: []cli.Example{
			{Args: "--target staging --client acme-corp --dry-run", Text: "See what is there and what would be made for a new client on staging, changing nothing"},
			{Args: "--target prod --client acme-corp", Text: "Onboard acme-corp on prod: it stops at the config repository until the entry is merged"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			n := namesFor(v)
			ttl, _ := strconv.Atoi(v["ttl"])
			admin := &lazyDB{open: func(ctx context.Context) (sqlexec.Executor, error) {
				pw, err := secrets.Resolve(ctx, v["admin-password"])
				if err != nil {
					return nil, fmt.Errorf("admin-password: %w", err)
				}
				u := url.URL{Scheme: "postgres", User: url.UserPassword(v["admin-user"], pw), Host: net.JoinHostPort(v["host"], v["port"]), Path: "/postgres", RawQuery: "sslmode=" + v["sslmode"]}
				return openDB(u.String())
			}}
			files := sshHost(v["folder-host"], v["user"])
			dns := dnsRecord{api: v["dns-api"], zone: v["zone"], name: n.dnsName, token: v["dns-token"]}

			return []engine.Step{
				// Only a check, before any question or change. A resource that is
				// there and is this client's is what a rerun finds; one that is there
				// and isn't is another client's, or made by hand, and is refused.
				&funcStep{
					name: "check-names",
					doc: "check: " + n.role + " (role and database), " + n.folder + " and the DNS name " + n.dnsName + "." + v["zone"] + " are either missing or this client's: the role's comment is " + n.marker + ", the database is owned by the role, the folder holds a file .client with " + n.marker + ", the record has the address " + v["address"] + "\n" +
						"apply: none, the run fails when a name is taken by something else",
					check: func(ctx context.Context) (bool, error) {
						if exists, err := admin.Exists(ctx, qRoleExists, n.role); err != nil {
							return false, err
						} else if ours, err := admin.Exists(ctx, qRoleIsOurs, n.role, n.marker); err != nil {
							return false, err
						} else if exists && !ours {
							return false, taken("role "+n.role, n.marker)
						}
						if exists, err := admin.Exists(ctx, qDBExists, n.role); err != nil {
							return false, err
						} else if ours, err := admin.Exists(ctx, qDBIsOurs, n.role, n.role); err != nil {
							return false, err
						} else if exists && !ours {
							return false, taken("database "+n.role, n.marker)
						}
						state, err := folderState(ctx, files, n)
						if err != nil {
							return false, err
						}
						if state == folderOther {
							return false, taken("folder "+n.folder, n.marker)
						}
						rec, found, err := dns.get(ctx)
						if err != nil {
							return false, err
						}
						if found && rec.Value != v["address"] {
							return false, fmt.Errorf("the DNS name %s.%s already points at %s, not at %s: it is taken, and DNS can't carry a mark, so nothing was changed", n.dnsName, v["zone"], rec.Value, v["address"])
						}
						return true, nil
					},
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-onboarding",
					Summary:  fmt.Sprintf("Onboard the client %s: create the role and database %s on %s, the folder %s on %s, and the DNS name %s.%s pointing at %s.\nA person then merges the client's entry in the config repository (%s/%s) and sends the welcome.", n.client, n.role, v["host"], n.folder, v["folder-host"], n.dnsName, v["zone"], v["address"], v["config-url"], n.repoFile),
				},
				engine.Purpose(&funcStep{
					name: "create-role",
					doc: "check: the role " + n.role + " exists and its comment is " + n.marker + "\n" +
						"apply: CREATE ROLE " + sqlexec.Ident(n.role) + " NOLOGIN and COMMENT ON ROLE it as " + n.marker + ", in one statement",
					check: func(ctx context.Context) (bool, error) { return admin.Exists(ctx, qRoleIsOurs, n.role, n.marker) },
					apply: func(ctx context.Context) error {
						lit, err := sqlexec.Literal(n.marker)
						if err != nil {
							return err
						}
						// One statement, so the role is never there without its mark.
						return admin.Exec(ctx, "DO $do$ BEGIN CREATE ROLE "+sqlexec.Ident(n.role)+" NOLOGIN; COMMENT ON ROLE "+sqlexec.Ident(n.role)+" IS "+lit+"; END $do$")
					},
				}, "the owner of everything the client has, which nobody can log in as"),
				engine.Purpose(&funcStep{
					name: "grant-role-to-admin",
					doc: "check: " + v["admin-user"] + " can SET ROLE to " + n.role + " (pg_auth_members.set_option)\n" +
						"apply: GRANT " + sqlexec.Ident(n.role) + " TO CURRENT_USER WITH INHERIT FALSE, SET TRUE (PostgreSQL 16 and later)",
					check: func(ctx context.Context) (bool, error) { return admin.Exists(ctx, qCanSetRole, n.role) },
					apply: func(ctx context.Context) error {
						return admin.Exec(ctx, "GRANT "+sqlexec.Ident(n.role)+" TO CURRENT_USER WITH INHERIT FALSE, SET TRUE")
					},
				}, "CREATE DATABASE ... OWNER needs the creator to be able to SET ROLE to the owner, which a role made by a CREATEROLE user does not give it; INHERIT FALSE keeps the admin from reading the client's data without SET ROLE"),
				engine.Purpose(&funcStep{
					name: "create-database",
					doc: "check: the database " + n.role + " exists and the role " + n.role + " owns it\n" +
						"apply: CREATE DATABASE " + sqlexec.Ident(n.role) + " OWNER " + sqlexec.Ident(n.role),
					check: func(ctx context.Context) (bool, error) { return admin.Exists(ctx, qDBIsOurs, n.role, n.role) },
					apply: func(ctx context.Context) error {
						return admin.Exec(ctx, "CREATE DATABASE "+sqlexec.Ident(n.role)+" OWNER "+sqlexec.Ident(n.role))
					},
				}, "the client's own database, owned by its role: the owner is the mark"),
				engine.Purpose(&funcStep{
					name: "create-folder",
					doc: "check: " + n.folder + " exists on " + v["folder-host"] + " and its .client file says " + n.marker + "\n" +
						"apply: build the folder beside it with mode 0750, group " + v["folder-group"] + " and the .client file in it, and move it into place in one command",
					check: func(ctx context.Context) (bool, error) {
						state, err := folderState(ctx, files, n)
						return state == folderOurs, err
					},
					apply: func(ctx context.Context) error {
						// Built beside the folder, with its mark in it, and moved into place
						// in one step: a failed write leaves no folder without its mark, which
						// every rerun would refuse as taken. (mv -T is GNU: adapt it elsewhere.)
						_, _, err := files.Run(ctx, sshexec.Quote("sudo", "-n", "sh", "-c",
							`tmp=$(mktemp -d "$1.XXXXXX") && chmod 0750 "$tmp" && chgrp "$3" "$tmp" && printf '%s\n' "$2" > "$tmp/.client" && mv -T "$tmp" "$1" || { rm -rf "$tmp"; exit 1; }`,
							"sh", n.folder, n.marker, v["folder-group"]))
						return err
					},
				}, "the client's own place for files, with the mark in it"),
				engine.Purpose(&funcStep{
					name: "create-dns-record",
					doc: "check: " + n.dnsName + "." + v["zone"] + " exists and points at " + v["address"] + "\n" +
						"apply: PUT the record, type A, TTL " + v["ttl"],
					check: func(ctx context.Context) (bool, error) {
						rec, found, err := dns.get(ctx)
						if err != nil || !found {
							return false, err
						}
						if rec.Value != v["address"] {
							return false, fmt.Errorf("%s.%s points at %s, not at %s", n.dnsName, v["zone"], rec.Value, v["address"])
						}
						return true, nil
					},
					apply: func(ctx context.Context) error { return dns.put(ctx, v["address"], ttl) },
				}, "the client reaches its service by name"),
				// Nothing here can make the change, only see it: a person opens and
				// merges the pull request, and the step is skipped when the entry is
				// already there.
				&engine.Manual{
					StepName:    "add-to-config-repo",
					Instruction: fmt.Sprintf("Add %s to the config repository (open a pull request with the client's entry and merge it).\nThe run goes on when %s/%s can be read.", n.repoFile, v["config-url"], n.repoFile),
					Done: func(ctx context.Context, _ *engine.Env) (bool, error) {
						return fileMerged(ctx, v["config-url"], n.repoFile, v["config-token"])
					},
				},
				// Nothing can read this back, so it has no Done: it is asked every run.
				&engine.Manual{
					StepName:    "welcome-the-client",
					Instruction: fmt.Sprintf("Send %s the welcome: the address %s.%s, how to get their login for the database %s, and who to ask for help.", n.client, n.dnsName, v["zone"], n.role),
				},
			}, nil
		},
	}
}

// taken says what a refused name is.
func taken(what, marker string) error {
	return fmt.Errorf("%s exists and is not marked %q: it is another client's, or made by hand or by another tool, so nothing was changed", what, marker)
}

type folderKind int

const (
	folderMissing folderKind = iota
	folderOurs
	folderOther
)

// folderState reads the client's folder: missing, this client's (its .client
// file says so), or something else (present without the mark, or with another
// client's).
func folderState(ctx context.Context, host sshexec.Executor, n names) (folderKind, error) {
	if _, _, err := host.Run(ctx, sshexec.Quote("sudo", "-n", "test", "-d", n.folder)); err != nil {
		var exit *sshexec.ExitError
		if errors.As(err, &exit) && exit.Code == 1 {
			return folderMissing, nil
		}
		return folderMissing, err
	}
	out, _, err := host.Run(ctx, sshexec.Quote("sudo", "-n", "sh", "-c", `cat "$1/.client" 2>/dev/null || true`, "sh", n.folder))
	if err != nil {
		return folderMissing, err
	}
	if strings.TrimSpace(string(out)) == n.marker {
		return folderOurs, nil
	}
	return folderOther, nil
}

// dnsRecord is one record at the provider.
type dnsRecord struct{ api, zone, name, token string }

type recordBody struct {
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

func (d dnsRecord) url() string {
	return strings.TrimSuffix(d.api, "/") + "/zones/" + url.PathEscape(d.zone) + "/records/" + url.PathEscape(d.name)
}

func (d dnsRecord) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: d.token}}
}

// get reads the record. A 404 is "no such record"; any other answer but a 200
// with a record is an error, never "missing".
func (d dnsRecord) get(ctx context.Context) (recordBody, bool, error) {
	var rec recordBody
	found := false
	step := &httpexec.Step{
		StepName:     "read-record",
		CheckRequest: httpexec.Request{URL: d.url(), SecretHeaders: d.auth()},
		Done: func(status int, body []byte) (bool, error) {
			switch status {
			case http.StatusNotFound:
				return false, nil
			case http.StatusOK:
				if err := json.Unmarshal(body, &rec); err != nil || rec.Value == "" {
					return false, errors.New("the provider's answer is not a record")
				}
				found = true
				return true, nil
			}
			return false, &httpexec.StatusError{Method: http.MethodGet, URL: d.url(), StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
		},
		Exec:    httpClient,
		Secrets: secrets,
	}
	if _, err := step.Check(ctx, &engine.Env{}); err != nil {
		return recordBody{}, false, err
	}
	return rec, found, nil
}

func (d dnsRecord) put(ctx context.Context, value string, ttl int) error {
	body, _ := json.Marshal(map[string]any{"type": "A", "value": value, "ttl": ttl})
	step := &httpexec.Step{
		StepName:     "write-record",
		ApplyRequest: httpexec.Request{Method: http.MethodPut, URL: d.url(), Header: map[string]string{"Content-Type": "application/json"}, SecretHeaders: d.auth(), Body: body},
		Exec:         httpClient,
		Secrets:      secrets,
	}
	return step.Apply(ctx, &engine.Env{})
}

// fileMerged says whether the config repository serves the client's file: a
// 200 is merged, a 404 is not yet, anything else is an error.
func fileMerged(ctx context.Context, base, file, token string) (bool, error) {
	u := strings.TrimSuffix(base, "/") + "/" + url.PathEscape(file)
	step := &httpexec.Step{
		StepName:     "read-config-entry",
		CheckRequest: httpexec.Request{URL: u, SecretHeaders: []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: token}}},
		Done: func(status int, body []byte) (bool, error) {
			switch status {
			case http.StatusOK:
				return true, nil
			case http.StatusNotFound:
				return false, nil
			}
			return false, &httpexec.StatusError{Method: http.MethodGet, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
		},
		Exec:    httpClient,
		Secrets: secrets,
	}
	return step.Check(ctx, &engine.Env{})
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
		return errors.New(s.name + " only checks") // not reached: its check fails instead
	}
	return s.apply(ctx)
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	clientRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,28}[a-z0-9]$`)
	bareHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	hostRE     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	userRE     = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	pgNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,62}$`)
	pathRE     = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,200}$`)
	apiRE      = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
	zoneRE     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

func checkClient(s string) error {
	if !clientRE.MatchString(s) || strings.Contains(s, "--") {
		return fmt.Errorf("%q is not a client name: 2 to 30 lower-case letters, digits and single hyphens, starting with a letter", s)
	}
	return nil
}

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

func checkGroup(s string) error { return checkUser(s) }

func checkPGName(s string) error {
	if !pgNameRE.MatchString(s) {
		return fmt.Errorf("%q is not a PostgreSQL user name (letters, digits, _ and -)", s)
	}
	return nil
}

func checkPath(s string) error {
	if !pathRE.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, "/") || s == "/" {
		return fmt.Errorf("%q is not an absolute directory path", s)
	}
	return nil
}

func checkAPI(s string) error {
	if !apiRE.MatchString(s) {
		return fmt.Errorf("%q is not an https address such as https://dns.example.invalid/v1", s)
	}
	return nil
}

func checkZone(s string) error {
	if !zoneRE.MatchString(s) {
		return fmt.Errorf("%q is not a zone name", s)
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

func checkTTL(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 60 || n > 86400 {
		return fmt.Errorf("%q is not a TTL from 60 to 86400 seconds", s)
	}
	return nil
}

func checkIPv4(s string) error {
	if ip := net.ParseIP(s); ip == nil || ip.To4() == nil || strings.Contains(s, ":") || ip.String() != s {
		return fmt.Errorf("%q is not an IPv4 address in its usual form", s)
	}
	return nil
}
