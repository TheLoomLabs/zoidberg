package secret

import (
	"context"
	"errors"
	"fmt"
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
		"env:X": true, "keychain:a/b": true, "op://v/i/f": true,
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
	for _, ref := range []string{"hunter2", "", "envy", "vault:x", "op:/x/y/z"} {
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
	for _, ref := range []string{"keychain:a/b", "op://v/i/f"} {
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
