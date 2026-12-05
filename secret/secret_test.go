package secret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/shell"
)

func TestIsRef(t *testing.T) {
	for s, want := range map[string]bool{
		"env:X": true, "keychain:a/b": true, "op://v/i/f": true, "vault:secret/a#f": true,
		"postgres://u@h/db": false, "host=h": false, "hunter2": false, "": false, "ENV:X": false, "op:/v/i/f": false,
	} {
		if IsRef(s) != want {
			t.Errorf("IsRef(%q) = %v", s, !want)
		}
	}
}

func TestEnv(t *testing.T) {
	env := map[string]string{"SET": "s3cret", "EMPTY": ""}
	l := &Local{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }}
	tests := []struct{ ref, want, wantErr string }{
		{"env:SET", "s3cret", ""},
		{"env:UNSET", "", "env:UNSET: the variable is not set"},
		{"env:EMPTY", "", "env:EMPTY: the secret is empty"},
		{"env:", "", "env:: use env:NAME"},
		{"env:A=B", "", "use env:NAME"},
	}
	for _, tt := range tests {
		got, err := l.Resolve(t.Context(), tt.ref)
		if got != tt.want || !matches(err, tt.wantErr) {
			t.Errorf("Resolve(%q) = %q, %v; want %q, %q", tt.ref, got, err, tt.want, tt.wantErr)
		}
	}
}

// TestEnvReal resolves from the real environment.
func TestEnvReal(t *testing.T) {
	t.Setenv("ZOIDBERG_SECRET_TEST", "from the environment")
	got, err := (&Local{}).Resolve(t.Context(), "env:ZOIDBERG_SECRET_TEST")
	if err != nil || got != "from the environment" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestNotARef(t *testing.T) {
	for _, ref := range []string{"hunter2", "", "envy", "op:/x/y/z"} {
		_, err := (&Local{}).Resolve(t.Context(), ref)
		if !matches(err, "not a secret reference") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		if ref != "" && strings.Contains(err.Error(), ref) {
			t.Errorf("Resolve(%q): the error repeats the input: %v", ref, err)
		}
	}
}

func TestKeychain(t *testing.T) {
	setGOOS(t, "darwin")
	tests := []struct {
		name     string
		keychain string
		ref      string
		out      string
		err      error
		want     string
		wantErr  string
		wantArgv []string // nil: no command runs
	}{
		{name: "found", ref: "keychain:pgops/admin", out: "password: \"pa ss\"\n", want: "pa ss",
			wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "pgops", "-a", "admin", "-g"}},
		{name: "own keychain", keychain: "/tmp/t.keychain-db", ref: "keychain:pgops/admin", out: "password: \"x\"\n", want: "x",
			wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "pgops", "-a", "admin", "-g", "/tmp/t.keychain-db"}},
		{name: "account with slash", ref: "keychain:svc/a/b", out: "password: \"x\"\n", want: "x",
			wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "svc", "-a", "a/b", "-g"}},
		{name: "missing", ref: "keychain:pgops/admin", err: &shell.ExitError{Code: 44}, wantErr: "keychain:pgops/admin: no such Keychain item",
			wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "pgops", "-a", "admin", "-g"}},
		{name: "other failure", ref: "keychain:pgops/admin", err: &shell.ExitError{Code: 51, Stderr: []byte("user interaction is not allowed")},
			wantErr: "user interaction is not allowed", wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "pgops", "-a", "admin", "-g"}},
		{name: "empty", ref: "keychain:pgops/admin", out: "password: \n", wantErr: "the secret is empty",
			wantArgv: []string{"/usr/bin/security", "find-generic-password", "-s", "pgops", "-a", "admin", "-g"}},
		{name: "no account", ref: "keychain:pgops", wantErr: "use keychain:service/account"},
		{name: "empty service", ref: "keychain:/admin", wantErr: "use keychain:service/account"},
		{name: "empty account", ref: "keychain:pgops/", wantErr: "use keychain:service/account"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// security -g prints the password on stderr.
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte("attributes:\n"), []byte(tt.out), tt.err }}
			got, err := (&Local{Exec: fake, Keychain: tt.keychain}).Resolve(t.Context(), tt.ref)
			if got != tt.want || !matches(err, tt.wantErr) {
				t.Errorf("got %q, %v; want %q, %q", got, err, tt.want, tt.wantErr)
			}
			checkCalls(t, fake, tt.wantArgv)
		})
	}
}

func TestKeychainPassword(t *testing.T) {
	tests := []struct{ out, want, wantErr string }{
		{`password: "plain"` + "\n", "plain", ""},
		{`password: "ff00"` + "\n", "ff00", ""},
		{`password: "0xdead"` + "\n", "0xdead", ""},
		{`password: "a"b"` + "\n", `a"b`, ""},
		{`password: 0x70612073732F77C3B67264  "pa ss/w\303\266rd"` + "\n", "pa ss/wörd", ""},
		{`password: 0x780A79  "x\012y"`, "x\ny", ""},
		{"keychain: \"x\"\npassword: \"later line\"\n", "later line", ""},
		{"password: \n", "", ""},
		{"", "", "can't read the password"},
		{`password: 0xZZ  "s3cret"`, "", "can't read the password"},
		{`password: s3cret`, "", "can't read the password"},
	}
	for _, tt := range tests {
		got, err := keychainPassword([]byte(tt.out))
		if got != tt.want || !matches(err, tt.wantErr) {
			t.Errorf("keychainPassword(%q) = %q, %v; want %q, %q", tt.out, got, err, tt.want, tt.wantErr)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error shows the output: %v", err)
		}
	}
}

func TestKeychainOnlyOnMacOS(t *testing.T) {
	setGOOS(t, "linux")
	fake := &shell.Fake{}
	_, err := (&Local{Exec: fake}).Resolve(t.Context(), "keychain:pgops/admin")
	if !matches(err, "keychain:pgops/admin: keychain: only available on macOS") {
		t.Errorf("err = %v", err)
	}
	checkCalls(t, fake, nil)
}

func TestOnePassword(t *testing.T) {
	tests := []struct {
		name     string
		ref      string
		out      string
		err      error
		want     string
		wantErr  string
		wantArgv []string
	}{
		{name: "field", ref: "op://Ops/pg-admin/password", out: "pa ss", want: "pa ss",
			wantArgv: []string{"op", "read", "--no-newline", "op://Ops/pg-admin/password"}},
		{name: "section and query", ref: "op://Ops/My Item/db/password?attribute=otp", out: "123456", want: "123456",
			wantArgv: []string{"op", "read", "--no-newline", "op://Ops/My Item/db/password?attribute=otp"}},
		{name: "not signed in", ref: "op://Ops/pg-admin/password", err: &shell.ExitError{Code: 1, Stderr: []byte("[ERROR] not signed in")},
			wantErr: "not signed in", wantArgv: []string{"op", "read", "--no-newline", "op://Ops/pg-admin/password"}},
		{name: "op missing", ref: "op://Ops/pg-admin/password", err: &exec.Error{Name: "op", Err: exec.ErrNotFound},
			wantErr: "op://Ops/pg-admin/password: the 1Password CLI (op) is not installed", wantArgv: []string{"op", "read", "--no-newline", "op://Ops/pg-admin/password"}},
		{name: "too short", ref: "op://Ops/pg-admin", wantErr: "use op://vault/item/field"},
		{name: "too long", ref: "op://a/b/c/d/e", wantErr: "use op://vault/item/field"},
		{name: "empty part", ref: "op://Ops//password", wantErr: "use op://vault/item/field"},
		{name: "trailing slash", ref: "op://Ops/item/field/", wantErr: "use op://vault/item/field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(tt.out), nil, tt.err }}
			got, err := (&Local{Exec: fake}).Resolve(t.Context(), tt.ref)
			if got != tt.want || !matches(err, tt.wantErr) {
				t.Errorf("got %q, %v; want %q, %q", got, err, tt.want, tt.wantErr)
			}
			checkCalls(t, fake, tt.wantArgv)
		})
	}
}

// TestFailureHidesOutput: when a command fails, whatever it printed on
// stdout (where the secret would be) stays out of the error.
func TestFailureHidesOutput(t *testing.T) {
	setGOOS(t, "darwin")
	fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) {
		return []byte("s3cret"), []byte("failed"), &shell.ExitError{Code: 2, Stderr: []byte("failed")}
	}}
	for _, ref := range []string{"keychain:a/b", "op://v/i/f", "vault:secret/a#f"} {
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if err == nil || strings.Contains(fmt.Sprint(err), "s3cret") {
			t.Errorf("%s: err = %v", ref, err)
		}
	}
}

func TestContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, ctx.Err() }}
	if _, err := (&Local{Exec: fake}).Resolve(ctx, "op://v/i/f"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestFake(t *testing.T) {
	f := Fake{"env:X": "x"}
	if v, err := f.Resolve(t.Context(), "env:X"); v != "x" || err != nil {
		t.Errorf("got %q, %v", v, err)
	}
	if _, err := f.Resolve(t.Context(), "env:Y"); !matches(err, "env:Y: no such secret") {
		t.Errorf("err = %v", err)
	}
}

// TestKeychainReal reads from a temporary keychain file, never from the
// user's keychains. Creating one doesn't change the keychain search list.
func TestKeychainReal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	ctx := t.Context()
	keychain := filepath.Join(t.TempDir(), "test.keychain-db")
	security := func(args ...string) {
		t.Helper()
		if _, _, err := (shell.Exec{}).Run(ctx, "/usr/bin/security", args...); err != nil {
			t.Fatal(err)
		}
	}
	security("create-keychain", "-p", "test", keychain)
	t.Cleanup(func() {
		_, _, _ = (shell.Exec{}).Run(context.Background(), "/usr/bin/security", "delete-keychain", keychain)
	})
	// -A lets any program read the item, so reading it never prompts.
	l := &Local{Keychain: keychain}
	// Printable passwords come back quoted, others in hex: check both, and
	// a printable one that looks like hex.
	for i, password := range []string{"pa ss", "pa ss/wörd", "ff00", `a"b`, "two\nlines"} {
		account := fmt.Sprint("user", i)
		// -A lets any program read the item, so reading it never prompts.
		security("add-generic-password", "-s", "zoidberg-test", "-a", account, "-w", password, "-A", keychain)
		if got, err := l.Resolve(ctx, "keychain:zoidberg-test/"+account); err != nil || got != password {
			t.Errorf("%q: got %q, %v", password, got, err)
		}
	}
	if _, err := l.Resolve(ctx, "keychain:zoidberg-test/nobody"); !matches(err, "no such Keychain item") {
		t.Errorf("missing item: err = %v", err)
	}
}

func matches(err error, want string) bool {
	if want == "" {
		return err == nil
	}
	return err != nil && strings.Contains(err.Error(), want)
}

func checkCalls(t *testing.T, fake *shell.Fake, want []string) {
	t.Helper()
	calls := fake.Calls()
	switch {
	case want == nil && len(calls) > 0:
		t.Errorf("ran %v, want no command", calls)
	case want != nil && (len(calls) != 1 || !slices.Equal(calls[0], want)):
		t.Errorf("ran %v, want %v", calls, want)
	}
}

func setGOOS(t *testing.T, os string) {
	old := goos
	goos = os
	t.Cleanup(func() { goos = old })
}

func TestVaultRefs(t *testing.T) {
	for _, ref := range []string{
		"vault:", "vault:secret", "vault:secret/app", "vault:secret/app#", "vault:#password", "vault:/app/db#f",
		"vault:secret//db#f", "vault:secret/db/#f", "vault:-version/x#f", "vault:secret/a b#f", "vault:secret/a\tb#f", "vault:secret/a\nb#f",
	} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "use vault:mount/path#field") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
}

// kv2 and kv1 are what vault kv get -format=json prints for a secret.
func kv2(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"data": map[string]any{"data": fields, "metadata": map[string]any{"version": 3}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func kv1(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"data": fields})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVault(t *testing.T) {
	argv := func(path string) []string { return []string{"vault", "kv", "get", "-format=json", path} }
	const odd = " p\"a'ss\\$`#\n é 🙂 \n"
	tests := []struct {
		name    string
		ref     string
		out     string
		err     error
		want    string
		wantErr string
	}{
		{name: "found", ref: "vault:secret/app/db#password", out: kv2(t, map[string]any{"password": "pa ss", "user": "u"}), want: "pa ss"},
		{name: "KV version 1", ref: "vault:legacy/app/db#password", out: kv1(t, map[string]any{"password": "pa ss"}), want: "pa ss"},
		{name: "odd characters", ref: "vault:kv/team/x#api key", out: kv2(t, map[string]any{"api key": odd}), want: odd},
		{name: "hash in the field", ref: "vault:secret/app#a#b", out: kv2(t, map[string]any{"a#b": "x"}), want: "x"},
		{name: "a field called data", ref: "vault:secret/app#data", out: kv2(t, map[string]any{"data": "d"}), want: "d"},
		{name: "version 1 with data and metadata fields", ref: "vault:legacy/app#password", out: kv1(t, map[string]any{"data": "d", "metadata": "m", "password": "p"}), want: "p"},
		{name: "a number", ref: "vault:secret/app/db#port", out: kv2(t, map[string]any{"port": 5432}), want: "5432"},
		{name: "empty", ref: "vault:secret/app/db#password", out: kv2(t, map[string]any{"password": ""}), wantErr: "vault:secret/app/db#password: the secret is empty"},
		{name: "deleted, in the output", ref: "vault:secret/gone#password", out: `{"data":{"data":null,"metadata":{"version":2,"deletion_time":"2026-11-26T09:00:00Z"}}}`, wantErr: "the secret may have been deleted"},
		{name: "missing field", ref: "vault:secret/app/db#nope", out: kv2(t, map[string]any{"password": "p"}), wantErr: `the secret has no field "nope"`},
		{name: "an object", ref: "vault:secret/app/db#conn", out: kv2(t, map[string]any{"conn": map[string]any{"user": "u", "password": "s3cr3t"}}), wantErr: `the field "conn" isn't a string or a number`},
		{name: "a list", ref: "vault:secret/app/db#l", out: kv2(t, map[string]any{"l": []string{"s3cr3t"}}), wantErr: "isn't a string or a number"},
		{name: "true", ref: "vault:secret/app/db#b", out: kv2(t, map[string]any{"b": true}), wantErr: "isn't a string or a number"},
		{name: "null", ref: "vault:secret/app/db#n", out: kv2(t, map[string]any{"n": nil}), wantErr: "isn't a string or a number"},
		{name: "not JSON", ref: "vault:secret/app/db#password", out: "s3cr3t", wantErr: "can't read the output of vault kv get"},
		{name: "no data", ref: "vault:secret/app/db#password", out: `{"warnings":["s3cr3t"]}`, wantErr: "can't read the output of vault kv get"},
		{name: "no secret", ref: "vault:secret/app/db#password", wantErr: "Vault has no secret at that path",
			err: &shell.ExitError{Code: 2, Stderr: []byte("No value found at secret/data/app/db\n")}},
		{name: "no secret, API form", ref: "vault:secret/data/app/db#password", wantErr: "without data/",
			err: &shell.ExitError{Code: 2, Stderr: []byte("No value found at secret/data/data/app/db\n")}},
		{name: "deleted", ref: "vault:secret/gone#password", wantErr: "the secret may have been deleted",
			err: &shell.ExitError{Code: 2, Stderr: []byte("No data found at secret/data/gone\n")}},
		{name: "denied", ref: "vault:secret/app/db#password", wantErr: "Vault denied access",
			err: &shell.ExitError{Code: 2, Stderr: []byte("Error reading secret/data/app/db: Error making API request.\n\nCode: 403. Errors:\n\n* 1 error occurred:\n\t* permission denied\n")}},
		{name: "not logged in", ref: "vault:secret/app/db#password", wantErr: "Vault doesn't accept your login",
			err: &shell.ExitError{Code: 2, Stderr: []byte("Error reading secret/data/app/db: missing client token\n")}},
		{name: "expired", ref: "vault:secret/app/db#password", wantErr: "run vault login",
			err: &shell.ExitError{Code: 2, Stderr: []byte("* invalid token\n")}},
		{name: "other failure", ref: "vault:secret/app/db#password", wantErr: "connection refused",
			err: &shell.ExitError{Code: 2, Stderr: []byte("dial tcp 127.0.0.1:8200: connection refused")}},
		{name: "vault missing", ref: "vault:secret/app/db#password", wantErr: "vault:secret/app/db#password: the Vault CLI (vault) is not installed",
			err: &exec.Error{Name: "vault", Err: exec.ErrNotFound}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(tt.out), nil, tt.err }}
			got, err := (&Local{Exec: fake}).Resolve(t.Context(), tt.ref)
			if got != tt.want || !matches(err, tt.wantErr) {
				t.Errorf("got %q, %v; want %q, %q", got, err, tt.want, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("the error shows the secret: %v", err)
			}
			path, _, _ := strings.Cut(strings.TrimPrefix(tt.ref, "vault:"), "#")
			checkCalls(t, fake, argv(path))
		})
	}
}

// TestVaultFakeCLI runs a stand-in for the vault CLI found on PATH, the way
// the real one is, and checks what it is given and that its failures keep
// the secret and the token out of the error.
func TestVaultFakeCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
# argv: kv get -format=json PATH
[ "$1 $2 $3" = "kv get -format=json" ] || { echo "unexpected: $*" >&2; exit 9; }
case "$4" in
  secret/app/db) printf '%s' "$FAKE_VAULT_JSON" ;;
  secret/denied) echo "Error reading secret/data/denied: Code: 403. Errors: * permission denied" >&2; echo "s3cret-stdout"; exit 2 ;;
  *) echo "No value found at $4" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "vault"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l := &Local{}
	ctx := t.Context()

	for _, value := range []string{"plain", " lead and trail ", "two\nlines\n", `q"u'o$te\` + "`", "ünï 🙂"} {
		t.Setenv("FAKE_VAULT_JSON", kv2(t, map[string]any{"password": value}))
		if got, err := l.Resolve(ctx, "vault:secret/app/db#password"); err != nil || got != value {
			t.Errorf("%q: got %q, %v", value, got, err)
		}
	}
	t.Setenv("FAKE_VAULT_JSON", kv2(t, map[string]any{"password": "s3cret-value"}))
	for ref, want := range map[string]string{
		"vault:secret/app/db#user":    `the secret has no field "user"`,
		"vault:secret/other#password": "Vault has no secret at that path",
		"vault:secret/denied#x":       "Vault denied access",
	} {
		got, err := l.Resolve(ctx, ref)
		if got != "" || !matches(err, want) {
			t.Errorf("%s: got %q, %v; want %q", ref, got, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error shows a secret: %v", ref, err)
		}
	}

	t.Setenv("PATH", t.TempDir())
	if _, err := l.Resolve(ctx, "vault:secret/app/db#password"); !matches(err, "the Vault CLI (vault) is not installed") {
		t.Errorf("no vault on PATH: err = %v", err)
	}
}

func TestRequireRefAcceptsReferencesAndNeverShowsTheValue(t *testing.T) {
	for _, ref := range []string{"env:PW", "keychain:svc/acct", "op://Ops/pg/password", "vault:secret/pg#password", "vault-lease:database/creds/app#password"} {
		if err := RequireRef(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	for _, literal := range []string{"hunter2-not-a-reference", "", "postgres://u:s3cret@host/db"} {
		err := RequireRef(literal)
		if err == nil {
			t.Errorf("%q was accepted", literal)
			continue
		}
		if literal != "" && strings.Contains(err.Error(), literal) {
			t.Errorf("the error shows the value: %v", err)
		}
	}
}
