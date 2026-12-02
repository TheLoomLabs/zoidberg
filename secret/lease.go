package secret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/TheLoomLabs/zoidberg/internal/cred"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// A vault-lease: reference names a field of a credential that Vault makes for
// the run that resolves it:
//
//	vault-lease:database/creds/app-prod#username
//	vault-lease:aws/creds/deploy?ttl=15m#access_key
//
// The path is the one `vault read` takes, and what follows ? are parameters for
// the request, as key=value pairs joined by &. The first reference to a path
// and its parameters in a run makes the credential, and every reference to
// them, whatever its field, is served from that credential, so a user name and
// its password are a pair. When the run ends the credential is revoked (the
// run does that: see package cred). A path that answers only to a write, such as
// the SSH and PKI engines, is written to, the same way.

// now is the time, replaceable by tests.
var now = time.Now

func (l *Local) vaultLease(ctx context.Context, ref string) (string, error) {
	path, params, field, err := parseLease(ref)
	if err != nil {
		return "", err
	}
	set := cred.From(ctx)
	if set == nil {
		return "", errors.New("a vault-lease: reference makes a credential for one run and revokes it when the run ends, so it can only be resolved in a run; use vault: for a standing secret")
	}
	key := path
	if len(params) > 0 {
		key += "?" + strings.Join(params, "&")
	}
	c, err := set.Get(ctx, key, func(ctx context.Context) (*cred.Cred, error) { return l.makeLease(ctx, path, params) })
	if err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(c.Data, &fields); err != nil {
		return "", errors.New("can't read the credential Vault made")
	}
	return pickField(fields, field)
}

// parseLease splits path?k=v&k=v#field.
func parseLease(ref string) (path string, params []string, field string, err error) {
	bad := errors.New("use vault-lease:mount/path#field, such as vault-lease:database/creds/app#password, with parameters after ? if the engine takes them: vault-lease:aws/creds/deploy?ttl=15m#access_key")
	rest, field, ok := strings.Cut(ref, "#")
	if !ok || field == "" {
		return "", nil, "", bad
	}
	path, query, hasQuery := strings.Cut(rest, "?")
	mount, _, hasPath := strings.Cut(path, "/")
	switch {
	case !hasPath || mount == "",
		strings.HasPrefix(path, "-") || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") || strings.Contains(path, "//"),
		strings.ContainsFunc(ref, unicode.IsControl), strings.ContainsAny(path, " \t"):
		return "", nil, "", bad
	}
	if hasQuery {
		for pair := range strings.SplitSeq(query, "&") {
			k, v, ok := strings.Cut(pair, "=")
			if !ok || k == "" || v == "" || strings.HasPrefix(k, "-") || strings.ContainsAny(pair, " \t") {
				return "", nil, "", bad
			}
			params = append(params, pair)
		}
		slices.Sort(params) // the same parameters in another order are the same credential
	}
	return path, params, field, nil
}

// makeLease asks Vault for the credential: a read, or when the path takes only
// writes (the answer is 405), a write.
func (l *Local) makeLease(ctx context.Context, path string, params []string) (*cred.Cred, error) {
	argv := func(verb string) []string { return append([]string{verb, "-format=json", path}, params...) }
	out, _, err := l.run(ctx, "vault", argv("read")...)
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		msg := string(exit.Stderr)
		switch {
		case strings.Contains(msg, "Code: 405"), strings.Contains(msg, "unsupported operation"):
			out, _, err = l.run(ctx, "vault", argv("write")...)
		case strings.Contains(msg, "permission denied"):
			// A token for a write-style engine may update the path and not read
			// it, so the read is denied. If the write is too, the denial is the answer.
			if wout, _, werr := l.run(ctx, "vault", argv("write")...); werr == nil {
				out, err = wout, nil
			}
		}
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("the Vault CLI (vault) is not installed")
	}
	if err != nil {
		return nil, leaseError(path, err)
	}
	var doc struct {
		LeaseID       string          `json:"lease_id"`
		LeaseDuration int64           `json:"lease_duration"`
		Data          json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || len(doc.Data) == 0 {
		return nil, errors.New("can't read the output of vault for " + path)
	}
	if doc.LeaseID == "" {
		return nil, errors.New("Vault made no lease at " + path + ", so there is nothing to revoke when the run ends: use vault: for a standing secret, and a path that makes credentials (such as database/creds/<role>) here")
	}
	id := doc.LeaseID
	c := &cred.Cred{
		ID:      id,
		Path:    path,
		Expires: now().Add(time.Duration(doc.LeaseDuration) * time.Second),
		Data:    doc.Data,
		Revoke:  func(ctx context.Context) error { return l.RevokeLease(ctx, id) },
	}
	// Before anything uses it: the usual grant is to read the credentials and
	// not to revoke them, and the person should hear that now, not when the run
	// ends. A token can always ask what it may do; if the answer can't be had,
	// nothing is said.
	if out, _, err := l.run(ctx, "vault", "token", "capabilities", RevokePath(id)+"/x"); err == nil && !canRevoke(string(out)) {
		c.Warning = fmt.Sprintf("this token can't revoke the credential %s, so it stays valid until %s: add %s to its policy", path, c.Expires.Local().Format("2006-01-02 15:04:05"), RevokePolicy(id))
	}
	return c, nil
}

// canRevoke reads the output of vault token capabilities: a list such as
// "update" or "deny".
func canRevoke(out string) bool {
	for c := range strings.SplitSeq(strings.TrimSpace(out), ",") {
		switch strings.TrimSpace(c) {
		case "update", "root", "sudo":
			return true
		}
	}
	return false
}

// RevokeLease ends a lease now, and waits until Vault has. Revoking a lease
// that has ended already is not an error.
func (l *Local) RevokeLease(ctx context.Context, id string) error {
	if id == "" || strings.HasPrefix(id, "-") || strings.ContainsFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return errors.New("not a lease ID")
	}
	_, _, err := l.run(ctx, "vault", "lease", "revoke", "-sync", id)
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("the Vault CLI (vault) is not installed")
	}
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		msg := string(exit.Stderr)
		switch {
		case strings.Contains(msg, "invalid token"), strings.Contains(msg, "token is expired"), strings.Contains(msg, "missing client token"):
			return errors.New("Vault doesn't accept your login, which may have expired: run vault login")
		case strings.Contains(msg, "permission denied"), strings.Contains(msg, "Code: 403"):
			return fmt.Errorf("Vault denied the revoke: the token's policy needs %s", RevokePolicy(id))
		}
	}
	return err
}

// RevokePath is the path of Vault's API that revokes lease id, without its last
// part: the policy that lets a token revoke the lease is on it.
func RevokePath(id string) string {
	prefix := id
	if i := strings.LastIndex(id, "/"); i > 0 {
		prefix = id[:i]
	}
	return "sys/leases/revoke/" + prefix
}

// RevokePolicy is the policy line that lets a token revoke the lease id.
func RevokePolicy(id string) string {
	return fmt.Sprintf(`path "%s/*" { capabilities = ["update"] }`, RevokePath(id))
}

// leaseError says in plain words why Vault wouldn't make the credential.
func leaseError(path string, err error) error {
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		msg := string(exit.Stderr)
		switch {
		case strings.Contains(msg, "invalid token"), strings.Contains(msg, "token is expired"), strings.Contains(msg, "missing client token"):
			return errors.New("Vault doesn't accept your login, which may have expired: run vault login")
		case strings.Contains(msg, "permission denied"):
			return errors.New("Vault denied access: you may not be logged in (run vault login), or your token's policy doesn't allow reading " + path)
		case strings.Contains(msg, "No value found"), strings.Contains(msg, "unknown role"), strings.Contains(msg, "no handler for route"):
			return errors.New("Vault has no credentials at " + path + ": check the path and the name of the role")
		}
	}
	return err
}
