// Package secret resolves references to secrets at run time, so a process
// never keeps a secret in its code, config or state. A reference names where
// the secret lives:
//
//	env:PGOPS_PASSWORD            the environment variable PGOPS_PASSWORD
//	keychain:pgops/admin          the macOS Keychain item with service pgops, account admin
//	op://Ops/pg-admin/password    a 1Password secret reference, read with the op CLI
//	vault:secret/pgops/admin#password
//	                              a field of a HashiCorp Vault KV secret, read with the vault CLI
//	vault-lease:database/creds/app#password
//	                              a field of a credential Vault makes for the run and revokes when it
//	                              ends (see lease.go)
//
// Resolve a reference in a step's Check or Apply, not when the action is
// registered or built, so `docs`, `--help` and `config show` never prompt for
// Keychain or 1Password access. A reference itself isn't secret and may be
// shown; the value it resolves to must never reach an error, log, audit line,
// state file or output.
package secret

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"unicode"

	"github.com/TheLoomLabs/zoidberg/shell"
)

// Resolver turns a reference into the secret it names.
type Resolver interface {
	Resolve(ctx context.Context, ref string) (string, error)
}

// schemes are the starts of the references Local resolves. The reference page
// docs/reference/secret-references.md has a row for each, and a test holds it
// to this list.
var schemes = []string{"env:", "keychain:", "op://", "vault:", "vault-lease:"}

// IsRef reports whether s starts with a scheme Local resolves: env:,
// keychain:, op://, vault: or vault-lease:.
func IsRef(s string) bool {
	for _, scheme := range schemes {
		if strings.HasPrefix(s, scheme) {
			return true
		}
	}
	return false
}

// RequireRef is a Validate for a parameter that takes a secret reference and not the secret:
// a value in a flag is in the shell's history, the run's header, the audit log, runs and the
// run's state, and a reference is not secret. The message does not show the value, which may be
// the secret itself.
func RequireRef(value string) error {
	if !IsRef(value) {
		return errors.New("use a secret reference, such as env:NAME, keychain:service/name or op://vault/item/field, not the value itself")
	}
	return nil
}

// Local resolves references on this machine: from the environment, the
// macOS Keychain (/usr/bin/security), the 1Password CLI (op) and the HashiCorp
// Vault CLI (vault).
//
// An empty secret is an error, from every source: it is almost always a
// variable or item that wasn't filled in.
type Local struct {
	// Exec runs security, op and vault. Nil means shell.Exec{}.
	Exec shell.Executor
	// LookupEnv reads env: references. Nil means os.LookupEnv.
	LookupEnv func(string) (string, bool)
	// Keychain is a keychain file to search instead of the user's keychain
	// search list, such as a temporary keychain in tests.
	Keychain string
}

// goos is runtime.GOOS, replaceable by tests.
var goos = runtime.GOOS

// Resolve returns the secret ref names. Its errors may contain ref, never
// the secret.
func (l *Local) Resolve(ctx context.Context, ref string) (string, error) {
	var (
		value string
		err   error
	)
	switch {
	case strings.HasPrefix(ref, "env:"):
		value, err = l.env(strings.TrimPrefix(ref, "env:"))
	case strings.HasPrefix(ref, "keychain:"):
		value, err = l.keychain(ctx, strings.TrimPrefix(ref, "keychain:"))
	case strings.HasPrefix(ref, "op://"):
		value, err = l.onePassword(ctx, ref)
	case strings.HasPrefix(ref, "vault:"):
		value, err = l.vault(ctx, strings.TrimPrefix(ref, "vault:"))
	case strings.HasPrefix(ref, "vault-lease:"):
		value, err = l.vaultLease(ctx, strings.TrimPrefix(ref, "vault-lease:"))
	default:
		// Don't quote it: a secret passed by mistake must not end up in
		// the error.
		return "", errors.New("not a secret reference: use env:NAME, keychain:service/account, op://vault/item/field, vault:mount/path#field or vault-lease:mount/path#field")
	}
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", ref, err)
	case value == "":
		return "", fmt.Errorf("%s: the secret is empty", ref)
	}
	return value, nil
}

func (l *Local) env(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "= \t\n") {
		return "", errors.New("use env:NAME with a variable name")
	}
	lookup := l.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	value, ok := lookup(name)
	if !ok {
		return "", errors.New("the variable is not set")
	}
	return value, nil
}

func (l *Local) keychain(ctx context.Context, item string) (string, error) {
	service, account, ok := strings.Cut(item, "/")
	if !ok || service == "" || account == "" {
		return "", errors.New("use keychain:service/account")
	}
	if goos != "darwin" {
		return "", errors.New("keychain: only available on macOS")
	}
	// -g prints the password on stderr, quoted when it is printable ASCII
	// and in hex otherwise. -w would print either form bare, so a password
	// that looks like hex couldn't be told apart from one in hex.
	argv := []string{"find-generic-password", "-s", service, "-a", account, "-g"}
	if l.Keychain != "" {
		argv = append(argv, l.Keychain)
	}
	_, stderr, err := l.run(ctx, "/usr/bin/security", argv...)
	if exit, ok := errors.AsType[*shell.ExitError](err); ok && exit.Code == 44 {
		return "", errors.New("no such Keychain item")
	}
	if err != nil {
		return "", err
	}
	return keychainPassword(stderr)
}

// keychainPassword finds the password in the output of security -g:
//
//	password: "printable"
//	password: 0x70612073732F77C3B67264  "pa ss/w\303\266rd"
func keychainPassword(out []byte) (string, error) {
	for line := range strings.Lines(string(out)) {
		rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "password: ")
		if !ok {
			continue
		}
		if hexValue, ok := strings.CutPrefix(rest, "0x"); ok {
			hexValue, _, _ = strings.Cut(hexValue, " ")
			b, err := hex.DecodeString(hexValue)
			if err != nil {
				break
			}
			return string(b), nil
		}
		if len(rest) >= 2 && strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`) {
			return rest[1 : len(rest)-1], nil
		}
		if rest == "" {
			return "", nil
		}
		break
	}
	// Don't include the output: it may hold the password.
	return "", errors.New("can't read the password from the output of security")
}

func (l *Local) onePassword(ctx context.Context, ref string) (string, error) {
	// op://vault/item/field, or op://vault/item/section/field.
	path, _, _ := strings.Cut(strings.TrimPrefix(ref, "op://"), "?")
	parts := strings.Split(path, "/")
	if len(parts) < 3 || len(parts) > 4 || strings.Contains(path, "//") || strings.HasSuffix(path, "/") {
		return "", errors.New("use op://vault/item/field or op://vault/item/section/field")
	}
	out, _, err := l.run(ctx, "op", "read", "--no-newline", ref)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("the 1Password CLI (op) is not installed")
	}
	return string(out), err
}

// vault reads one field of a KV secret with `vault kv get -format=json`, so Vault's
// own login (token helper, VAULT_TOKEN), VAULT_ADDR, VAULT_NAMESPACE and TLS
// settings apply. ref is mount/path#field, the path as `vault kv get` takes
// it, which works for KV version 1 and version 2 alike (the CLI adds data/
// for version 2).
func (l *Local) vault(ctx context.Context, ref string) (string, error) {
	path, field, ok := strings.Cut(ref, "#")
	mount, _, hasPath := strings.Cut(path, "/")
	switch {
	case !ok || !hasPath || mount == "" || field == "",
		strings.HasPrefix(path, "-") || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") || strings.Contains(path, "//"),
		strings.ContainsFunc(ref, unicode.IsControl), strings.ContainsAny(path, " \t"):
		return "", errors.New("use vault:mount/path#field, such as vault:secret/app/db#password")
	}
	out, _, err := l.run(ctx, "vault", "kv", "get", "-format=json", path)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("the Vault CLI (vault) is not installed")
	}
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		// Say what went wrong in our words for the common cases. Vault's
		// own text names the request URL and quotes the field, never the
		// secret or the token, but it is long. Without a token Vault says
		// "permission denied", the same as for a policy that forbids the
		// path, so that message names both.
		msg := string(exit.Stderr)
		switch {
		case strings.Contains(msg, "No value found"):
			return "", errors.New("Vault has no secret at that path" + dataHint(path))
		case strings.Contains(msg, "No data found"):
			// KV version 2: the secret was deleted (vault kv delete).
			return "", errors.New("Vault has no data at that path: the secret may have been deleted" + dataHint(path))
		case strings.Contains(msg, "invalid token"), strings.Contains(msg, "token is expired"), strings.Contains(msg, "missing client token"):
			return "", errors.New("Vault doesn't accept your login, which may have expired: run vault login")
		case strings.Contains(msg, "permission denied"):
			return "", errors.New("Vault denied access: you may not be logged in (run vault login), or your token's policy doesn't allow reading that path")
		}
	}
	if err != nil {
		return "", err
	}
	return vaultField(out, field)
}

// vaultField finds one field in the JSON of vault kv get. The whole secret is
// in out, so nothing from it goes into an error. The field must be a string
// or a number: an object or list would otherwise be used as the secret in
// whatever form the CLI prints it.
func vaultField(out []byte, field string) (string, error) {
	var doc struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || doc.Data == nil {
		return "", errors.New("can't read the output of vault kv get")
	}
	fields := doc.Data
	// KV version 2 wraps the secret: {"data": {"data": {...}, "metadata": {...}}}.
	if inner, ok := fields["data"]; ok {
		var meta struct {
			Version json.RawMessage `json:"version"`
		}
		if json.Unmarshal(fields["metadata"], &meta) == nil && meta.Version != nil {
			if bytes.Equal(bytes.TrimSpace(inner), []byte("null")) {
				// vault kv delete leaves the version's metadata and no data.
				return "", errors.New("Vault has no data at that path: the secret may have been deleted")
			}
			fields = nil
			if err := json.Unmarshal(inner, &fields); err != nil {
				return "", errors.New("can't read the output of vault kv get")
			}
		}
	}
	return pickField(fields, field)
}

// pickField is the value of one field of a secret: a string or a number.
func pickField(fields map[string]json.RawMessage, field string) (string, error) {
	raw, ok := fields[field]
	if !ok {
		return "", errors.New("the secret has no field " + strconv.Quote(field))
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return "", errors.New("can't read the output of vault kv get")
		}
		return str, nil
	}
	if len(raw) > 0 && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
		return string(raw), nil // a number, as Vault has it
	}
	return "", fmt.Errorf("the field %s isn't a string or a number (it holds an object, a list, true, false or null)", strconv.Quote(field))
}

// dataHint says what to do when the path has data/ after the mount, the form
// of Vault's API and of policies, which vault kv get doesn't take.
func dataHint(path string) string {
	if _, rest, _ := strings.Cut(path, "/"); rest == "data" || strings.HasPrefix(rest, "data/") {
		return "; write the path as vault kv get takes it, without data/ (vault:secret/app/db#field, not vault:secret/data/app/db#field)"
	}
	return ""
}

// run runs a command and returns its output, which holds the secret, so it
// never goes into an error. A non-zero exit gives *shell.ExitError, whose
// stderr is an error message: security and op print no secret when they
// fail.
func (l *Local) run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	executor := l.Exec
	if executor == nil {
		executor = shell.Exec{}
	}
	return executor.Run(ctx, name, args...)
}

// Fake resolves references from a map, for tests.
type Fake map[string]string

func (f Fake) Resolve(_ context.Context, ref string) (string, error) {
	value, ok := f[ref]
	if !ok {
		return "", fmt.Errorf("%s: no such secret", ref)
	}
	return value, nil
}
