//go:build integration

package secret

import (
	"os"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/vaulttest"
)

// TestVaultReal reads from a Vault dev server with the real vault CLI: KV
// version 2 and 1, odd values, and each way a read fails, so the messages
// match what the CLI really prints.
func TestVaultReal(t *testing.T) {
	srv := vaulttest.Start(t)
	root := vaulttest.RootToken
	put := func(path, json string) { t.Helper(); srv.Run(t, root, json, "kv", "put", path, "-") }

	put("secret/app/db", `{"password":"pa ss","empty":"","odd":" q\"u'o$te\\`+"`"+` #\n two lines\n ünï 🙂 ","api key":"k","port":5432,"data":"d","conn":{"user":"u","password":"s3cr3t"}}`)
	put("secret/gone", `{"password":"x"}`)
	srv.Run(t, root, "", "kv", "delete", "secret/gone")
	srv.Run(t, root, "", "secrets", "enable", "-path=legacy", "-version=1", "kv")
	put("legacy/app/db", `{"password":"from v1"}`)
	put("secret/other", `{"password":"not for you"}`)
	srv.Run(t, root, `path "secret/data/app/*" { capabilities = ["read"] }`, "policy", "write", "app-reader", "-")
	limited := strings.TrimSpace(srv.Run(t, root, "", "token", "create", "-policy=app-reader", "-field=token"))

	setEnv := func(token string) {
		t.Setenv("HOME", t.TempDir()) // no token file of the person's
		t.Setenv("VAULT_ADDR", srv.Addr)
		t.Setenv("VAULT_TOKEN", token)
		t.Setenv("VAULT_NAMESPACE", "")
		t.Setenv("PATH", binDir(t, srv.Bin))
	}
	l := &Local{}

	t.Run("found", func(t *testing.T) {
		setEnv(root)
		for ref, want := range map[string]string{
			"vault:secret/app/db#password": "pa ss",
			"vault:legacy/app/db#password": "from v1",
			"vault:secret/app/db#api key":  "k",
			"vault:secret/app/db#port":     "5432",
			"vault:secret/app/db#data":     "d",
			"vault:secret/app/db#odd":      " q\"u'o$te\\` #\n two lines\n ünï 🙂 ",
		} {
			if got, err := l.Resolve(t.Context(), ref); err != nil || got != want {
				t.Errorf("%s: got %q, %v; want %q", ref, got, err, want)
			}
		}
	})
	// A person's own output settings must not change the value: the call asks
	// for JSON itself, whatever VAULT_FORMAT says.
	t.Run("VAULT_FORMAT", func(t *testing.T) {
		put("secret/fmt", `{"sp":"  x  ","esc":"a\u001b[31mred","n":12345}`)
		for _, format := range []string{"json", "yaml", "table", "raw", "pretty"} {
			setEnv(root)
			t.Setenv("VAULT_FORMAT", format)
			for ref, want := range map[string]string{
				"vault:secret/fmt#sp":  "  x  ",
				"vault:secret/fmt#esc": "a\x1b[31mred",
				"vault:secret/fmt#n":   "12345",
			} {
				if got, err := l.Resolve(t.Context(), ref); err != nil || got != want {
					t.Errorf("VAULT_FORMAT=%s %s: got %q, %v; want %q", format, ref, got, err, want)
				}
			}
			if _, err := l.Resolve(t.Context(), "vault:secret/fmt#nosuch"); !matches(err, `the secret has no field "nosuch"`) {
				t.Errorf("VAULT_FORMAT=%s: err = %v", format, err)
			}
		}
	})
	t.Run("a policy per path", func(t *testing.T) {
		setEnv(limited)
		if got, err := l.Resolve(t.Context(), "vault:secret/app/db#password"); err != nil || got != "pa ss" {
			t.Errorf("allowed path: got %q, %v", got, err)
		}
		_, err := l.Resolve(t.Context(), "vault:secret/other#password")
		if !matches(err, "Vault denied access") || strings.Contains(err.Error(), "not for you") {
			t.Errorf("denied path: err = %v", err)
		}
	})
	t.Run("failures", func(t *testing.T) {
		for _, tt := range []struct{ name, token, ref, want string }{
			{"missing field", root, "vault:secret/app/db#nope", `the secret has no field "nope"`},
			{"an object", root, "vault:secret/app/db#conn", `the field "conn" isn't a string or a number`},
			{"empty field", root, "vault:secret/app/db#empty", "the secret is empty"},
			{"API form of the path", root, "vault:secret/data/app/db#password", "without data/"},
			{"deleted secret", root, "vault:secret/gone#password", "may have been deleted"},
			{"missing path", root, "vault:secret/nowhere#password", "Vault has no secret at that path"},
			{"no login", "", "vault:secret/app/db#password", "you may not be logged in"},
			{"bad token", "hvs.not-a-token", "vault:secret/app/db#password", "Vault doesn't accept your login"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				setEnv(tt.token)
				got, err := l.Resolve(t.Context(), tt.ref)
				if got != "" || !matches(err, tt.want) {
					t.Errorf("got %q, %v; want %q", got, err, tt.want)
				}
				if err != nil && (strings.Contains(err.Error(), "pa ss") || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), limited) || strings.Contains(err.Error(), root)) {
					t.Errorf("the error shows a secret or a token: %v", err)
				}
			})
		}
	})
	t.Run("server down", func(t *testing.T) {
		setEnv(root)
		t.Setenv("VAULT_ADDR", "http://127.0.0.1:1")
		if _, err := l.Resolve(t.Context(), "vault:secret/app/db#password"); err == nil || strings.Contains(err.Error(), root) {
			t.Errorf("err = %v", err)
		}
	})
}

// binDir is a PATH holding only the vault binary at bin.
func binDir(t *testing.T, bin string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink(bin, dir+"/vault"); err != nil {
		t.Fatal(err)
	}
	return dir
}
