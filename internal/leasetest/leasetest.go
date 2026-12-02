//go:build integration

// Package leasetest wires a Vault dev server to a PostgreSQL server for
// integration tests of credentials made for a run: Vault's database engine
// makes and drops real roles on the server. It is only built with the
// integration tag.
package leasetest

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/pgtest"
	"github.com/TheLoomLabs/zoidberg/internal/vaulttest"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// Path is where the credentials of the role app are made.
const Path = "database/creds/app"

// Lab is a Vault and a PostgreSQL server wired together. Vault has two roles:
//
//   - app (database/creds/app) grants what a service needs and says how to take
//     it back, so its credentials are revoked cleanly even when the role owns
//     an object;
//   - bare (database/creds/bare) has no grants and Vault's own revocation,
//     which fails when the role owns something;
//   - short (database/creds/short) has a password of 6 characters.
type Lab struct {
	Srv   *vaulttest.Server
	Port  int
	Admin *sqlexec.DB
}

// New starts both servers and sets the database engine up.
func New(t *testing.T) *Lab {
	t.Helper()
	srv := vaulttest.Start(t)
	port := pgtest.Start(t)
	admin, err := sqlexec.Open(pgtest.DSN(port, pgtest.Admin, pgtest.Admin))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	root := vaulttest.RootToken
	srv.Run(t, root, "", "secrets", "enable", "database")
	srv.Run(t, root, fmt.Sprintf(`{"plugin_name":"postgresql-database-plugin","allowed_roles":"*","username":%q,"password":%q,
		"connection_url":"postgresql://{{username}}:{{password}}@127.0.0.1:%d/%s?sslmode=disable"}`, pgtest.Admin, pgtest.Admin, port, pgtest.Admin),
		"write", "database/config/pg", "-")
	// A role that holds privileges or owns an object can't be dropped without
	// being told what to do with them.
	srv.Run(t, root, fmt.Sprintf(`{"db_name":"pg","default_ttl":"1h","max_ttl":"24h","creation_statements":[
		"CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'",
		"GRANT CONNECT ON DATABASE %[1]s TO \"{{name}}\"",
		"GRANT ALL ON SCHEMA public TO \"{{name}}\""],"revocation_statements":[
		"REASSIGN OWNED BY \"{{name}}\" TO %[1]s",
		"DROP OWNED BY \"{{name}}\"",
		"DROP ROLE IF EXISTS \"{{name}}\""]}`, pgtest.Admin), "write", "database/roles/app", "-")
	srv.Run(t, root, `{"db_name":"pg","default_ttl":"1h","max_ttl":"24h","creation_statements":[
		"CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'"]}`, "write", "database/roles/bare", "-")
	// short has Vault make passwords of 6 characters, which its password policy
	// allows: a secret as short as that must still be kept out of what is shown.
	srv.Run(t, root, "length = 6\nrule \"charset\" {\n  charset = \"abcdefghij\"\n}\n", "write", "sys/policies/password/short", "policy=-")
	srv.Run(t, root, fmt.Sprintf(`{"plugin_name":"postgresql-database-plugin","allowed_roles":"*","username":%q,"password":%q,"password_policy":"short",
		"connection_url":"postgresql://{{username}}:{{password}}@127.0.0.1:%d/%s?sslmode=disable"}`, pgtest.Admin, pgtest.Admin, port, pgtest.Admin),
		"write", "database/config/pg-short", "-")
	srv.Run(t, root, `{"db_name":"pg-short","default_ttl":"1h","max_ttl":"24h","creation_statements":[
		"CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'"]}`, "write", "database/roles/short", "-")
	lb := &Lab{Srv: srv, Port: port, Admin: admin}
	lb.Login(t, root)
	return lb
}

// Login points the vault command that the code under test runs at the server
// with token, and at nothing of the person's.
func (lb *Lab) Login(t *testing.T, token string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.Symlink(lb.Srv.Bin, bin+"/vault"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("VAULT_ADDR", lb.Srv.Addr)
	t.Setenv("VAULT_TOKEN", token)
	t.Setenv("VAULT_NAMESPACE", "")
	t.Setenv("PATH", bin)
}

// Roles are the roles Vault made on the server that still exist.
func (lb *Lab) Roles(t *testing.T) []string {
	t.Helper()
	rows, err := lb.Admin.DB.QueryContext(t.Context(), "SELECT rolname FROM pg_roles WHERE rolname LIKE 'v-%' ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// LeaseGone reports whether Vault no longer knows the lease.
func (lb *Lab) LeaseGone(id string) bool {
	cmd := exec.Command(lb.Srv.Bin, "lease", "lookup", id)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.TempDir()}, lb.Srv.Env(vaulttest.RootToken)...)
	return cmd.Run() != nil
}
