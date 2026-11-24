package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/mssqlexec"
	"github.com/TheLoomLabs/zoidberg/mysqlexec"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// The steps below show each executor. The guide quotes them and the tests
// run them against fakes; the deploy action doesn't use them.

// archiveStep archives dir into file. The shell is explicit, for && and the
// rename, and the paths reach the script as arguments, never inside it.
func archiveStep(dir, file string) *shell.Step {
	return &shell.Step{
		StepName:  "archive",
		CheckArgv: []string{"test", "-f", file},
		ApplyArgv: []string{"sh", "-c", `tar -czf "$2.tmp" -C "$1" . && mv "$2.tmp" "$2"`, "sh", dir, file},
	}
}

// grantStep grants a role to a user. The check passes the names as bind
// parameters; the GRANT quotes them with Ident, since PostgreSQL can't bind
// names.
func grantStep(db sqlexec.Executor, role, user string) *sqlexec.Step {
	return &sqlexec.Step{
		StepName: "grant-" + role,
		CheckQuery: sqlexec.Query{
			SQL: `SELECT 1 FROM pg_auth_members m
				JOIN pg_roles r ON r.oid = m.roleid
				JOIN pg_roles u ON u.oid = m.member
				WHERE r.rolname = $1 AND u.rolname = $2`,
			Args: []any{role, user},
		},
		ApplyQuery: sqlexec.Query{SQL: "GRANT " + sqlexec.Ident(role) + " TO " + sqlexec.Ident(user)},
		Exec:       db,
	}
}

// databaseStep creates a MySQL database. MySQL takes ? parameters
// everywhere, so the check passes the name as one; the CREATE DATABASE
// quotes it with mysqlexec.Ident, since no database can bind a name.
func databaseStep(db sqlstep.Executor, name string) *sqlstep.Step {
	return &sqlstep.Step{
		StepName:   "database-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM information_schema.schemata WHERE schema_name = ?", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE DATABASE " + mysqlexec.Ident(name)},
		Exec:       db,
	}
}

// loginStep creates a SQL Server login. CREATE LOGIN takes no parameters,
// so the password goes in as a literal, quoted with mssqlexec.Literal, and
// the name with mssqlexec.Ident; the check binds the name as @p1.
func loginStep(db sqlstep.Executor, name, password string) (*sqlstep.Step, error) {
	pw, err := mssqlexec.Literal(password)
	if err != nil {
		return nil, err
	}
	return &sqlstep.Step{
		StepName:   "login-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM sys.server_principals WHERE name = @p1", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE LOGIN " + mssqlexec.Ident(name) + " WITH PASSWORD = " + pw},
		Exec:       db,
	}, nil
}

// splitExecutor runs checks on one connection and statements on another.
// Open checks with a login that can only read, and no check can write,
// whatever the database.
type splitExecutor struct {
	checks, apply sqlstep.Executor
}

func (s splitExecutor) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	return s.checks.Exists(ctx, query, args...)
}

func (s splitExecutor) Exec(ctx context.Context, stmt string, args ...any) error {
	return s.apply.Exec(ctx, stmt, args...)
}

// dnsRecord is a DNS provider's record, as its API sends and takes it.
type dnsRecord struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// dnsStep points name at ip through a DNS provider's API. The token is a
// secret reference, resolved each time a request is sent.
func dnsStep(name, ip string) (*httpexec.Step, error) {
	body, err := json.Marshal(dnsRecord{Type: "A", Value: ip})
	if err != nil {
		return nil, err
	}
	url := "https://dns.example.com/v1/records/" + name
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DNS_TOKEN"}}
	return &httpexec.Step{
		StepName:     "dns-" + name,
		CheckRequest: httpexec.Request{URL: url, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           url,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          body,
		},
		// Done only when the record points at ip: one that exists with
		// another address still needs the PUT.
		Done: func(status int, body []byte) (bool, error) {
			if status == http.StatusNotFound {
				return false, nil
			}
			if status != http.StatusOK {
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: url, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
			}
			var rec dnsRecord
			if err := json.Unmarshal(body, &rec); err != nil {
				return false, err
			}
			return rec.Type == "A" && rec.Value == ip, nil
		},
	}, nil
}

// incidentSteps opens a ticket for an incident and then assigns it. The
// tracker makes up the ticket's key when it creates it, so the first step
// saves the key as an output and the second builds its URL from it when it
// runs.
func incidentSteps(title, assignee string) ([]engine.Step, error) {
	create, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return nil, err
	}
	assign, err := json.Marshal(map[string]string{"assignee": assignee})
	if err != nil {
		return nil, err
	}
	api := "https://tickets.example.com/v1/tickets"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:TICKETS_TOKEN"}}
	// ticketURL is the URL of the ticket open-ticket created or found.
	ticketURL := func(env *engine.Env, r *httpexec.Request) error {
		key, err := env.Output("open-ticket", "key")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(key)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName: "open-ticket",
			// Done when a ticket with this title is open already; then its
			// key comes from the search.
			CheckRequest: httpexec.Request{URL: api + "?state=open&title=" + url.QueryEscape(title), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "key", JSON: "/items/0/key"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: create},
			Outputs:      []httpexec.Output{{Key: "key", JSON: "/key"}},
		},
		&httpexec.Step{
			StepName:     "assign-ticket",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: ticketURL},
			Done: func(_ int, body []byte) (bool, error) {
				var t struct {
					Assignee string `json:"assignee"`
				}
				err := json.Unmarshal(body, &t)
				return t.Assignee == assignee, err
			},
			ApplyRequest: httpexec.Request{Method: http.MethodPatch, SecretHeaders: auth, Body: assign, Prepare: ticketURL},
		},
	}, nil
}

// flagSteps turn feature flags on through an API that takes OAuth2 client
// credentials. The steps share one ClientCredentials, so the run asks for
// one token, and for another only when that one expires.
func flagSteps(flags ...string) []engine.Step {
	creds := &httpexec.ClientCredentials{
		TokenURL:        "https://auth.example.com/oauth2/token",
		ClientIDRef:     "env:FLAGS_CLIENT_ID",
		ClientSecretRef: "env:FLAGS_CLIENT_SECRET",
		Scopes:          []string{"flags:write"},
	}
	var steps []engine.Step
	for _, flag := range flags {
		u := "https://flags.example.com/v1/flags/" + url.PathEscape(flag)
		steps = append(steps, &httpexec.Step{
			StepName:     "enable-" + flag,
			CheckRequest: httpexec.Request{URL: u},
			Done: func(status int, body []byte) (bool, error) {
				if status != http.StatusOK {
					return false, &httpexec.StatusError{Method: http.MethodGet, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
				}
				var f struct {
					Enabled bool `json:"enabled"`
				}
				err := json.Unmarshal(body, &f)
				return f.Enabled, err
			},
			ApplyRequest: httpexec.Request{
				Method: http.MethodPatch,
				URL:    u,
				Header: map[string]string{"Content-Type": "application/json"},
				Body:   []byte(`{"enabled":true}`),
			},
			OAuth2: creds,
		})
	}
	return steps
}

// announceStep posts text to a chat channel's incoming webhook. The
// webhook's URL is the secret: it comes from SecretRefs, and Prepare puts
// it in place when the step runs.
func announceStep(text string) (*httpexec.Step, error) {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, err
	}
	return &httpexec.Step{
		StepName: "announce",
		ApplyRequest: httpexec.Request{
			Method:     http.MethodPost,
			Header:     map[string]string{"Content-Type": "application/json"},
			Body:       body,
			SecretRefs: map[string]string{"webhook": "env:CHAT_WEBHOOK_URL"},
			Prepare: func(_ *engine.Env, r *httpexec.Request) error {
				r.URL = r.Secret("webhook")
				return nil
			},
		},
	}, nil
}

// internalClient is for an internal API whose server certificate comes
// from the company's own CA, and which wants a client certificate (mutual
// TLS). It is NewClient's client, keeping its timeout and redirect rule,
// with Go's default transport set up for both.
func internalClient(caFile, certFile, keyFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New(caFile + ": no certificates")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{cert}}
	client := httpexec.NewClient()
	client.Transport = transport
	return client, nil
}

// exportSteps start a data export and wait for it to finish. The API
// answers the POST at once with the export's ID and does the work in the
// background, so a second step checks the export until it is done. Two
// steps, so that a rerun, or --resume after the wait ran out, finds the
// export started and only waits. exec sends the requests: nil for the real
// API, a fake in tests.
func exportSteps(name string, exec httpexec.Executor) ([]engine.Step, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	api := "https://data.example.com/v1/exports"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DATA_TOKEN"}}
	exportURL := func(env *engine.Env, r *httpexec.Request) error {
		id, err := env.Output("start-export", "id")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(id)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName:     "start-export",
			CheckRequest: httpexec.Request{URL: api + "?name=" + url.QueryEscape(name), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "id", JSON: "/items/0/id"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: body},
			Outputs:      []httpexec.Output{{Key: "id", JSON: "/id"}},
			Exec:         exec,
		},
		engine.Limit(&httpexec.Step{
			StepName:     "wait-export",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: exportURL},
			Done: func(_ int, body []byte) (bool, error) {
				var export struct {
					State string `json:"state"`
				}
				if err := json.Unmarshal(body, &export); err != nil {
					return false, err
				}
				if export.State == "failed" {
					return false, engine.NoRetry(errors.New("the export failed"))
				}
				return export.State == "done", nil
			},
			Exec: exec,
		}, engine.Limits{
			Poll:     10 * time.Second, // check every 10s
			Within:   30 * time.Minute, // fail if it isn't done by then
			Attempts: 5,                // a check that fails is tried again
			Wait:     10 * time.Second,
		}),
	}, nil
}

// enableStep enables and starts a systemd unit on a host. Quote makes the
// unit name one argument for the remote shell, whatever it contains.
func enableStep(host sshexec.Executor, unit string) *sshexec.Step {
	return &sshexec.Step{
		StepName:     "enable-" + unit,
		CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
		ApplyCommand: sshexec.Quote("sudo", "systemctl", "enable", "--now", unit),
		Exec:         host,
	}
}

// webHost is the host enableStep runs on in production. Host keys are
// checked against the team's known_hosts file; the login comes from
// ssh-agent.
func webHost() *sshexec.Client {
	return &sshexec.Client{Addr: "web-1.example.com", User: "deploy", KnownHosts: "/etc/ops/known_hosts"}
}
