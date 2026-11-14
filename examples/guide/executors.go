package main

import (
	"encoding/json/v2"
	"net/http"

	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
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
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: url, StatusCode: status}
			}
			var rec dnsRecord
			if err := json.Unmarshal(body, &rec); err != nil {
				return false, err
			}
			return rec.Type == "A" && rec.Value == ip, nil
		},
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
