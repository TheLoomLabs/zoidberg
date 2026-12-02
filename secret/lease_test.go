package secret

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/cred"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func TestParseLease(t *testing.T) {
	good := []struct {
		ref, path, field string
		params           []string
	}{
		{"database/creds/app#username", "database/creds/app", "username", nil},
		{"aws/creds/deploy?ttl=15m#access_key", "aws/creds/deploy", "access_key", []string{"ttl=15m"}},
		// The same parameters in another order are the same credential.
		{"pki/issue/web?ttl=1h&common_name=a.example#certificate", "pki/issue/web", "certificate", []string{"common_name=a.example", "ttl=1h"}},
		{"a/b#api key", "a/b", "api key", nil},
		{"a/b?c=3&a=1&b=2#f", "a/b", "f", []string{"a=1", "b=2", "c=3"}},
		{"a/b?a=1&b=2#f", "a/b", "f", []string{"a=1", "b=2"}},
	}
	for _, tt := range good {
		path, params, field, err := parseLease(tt.ref)
		if err != nil || path != tt.path || field != tt.field || !slices.Equal(params, tt.params) {
			t.Errorf("%s: got %q %q %q, %v", tt.ref, path, params, field, err)
		}
	}
	for _, ref := range []string{
		"", "database/creds/app", "database/creds/app#", "#f", "creds#f", "/creds/app#f", "-x/y#f", "a//b#f", "a/b/#f",
		"a/b c#f", "a/b\t#f", "a/b\n#f", "a/b?#f", "a/b?ttl#f", "a/b?=1#f", "a/b?ttl=#f", "a/b?-ttl=1#f", "a/b?ttl=1&#f", "a/b?t t=1#f", "a/b?t=1 2#f",
	} {
		if _, _, _, err := parseLease(ref); err == nil || !strings.Contains(err.Error(), "use vault-lease:mount/path#field") {
			t.Errorf("%q: err = %v", ref, err)
		}
	}
}

// leaseVault answers the vault CLI of a Local as a Vault would, by the verb.
type leaseVault struct {
	readErr   *shell.ExitError // what a read answers
	writeErr  *shell.ExitError
	doc       string
	caps      string
	capsErr   error
	mountPath string // the mount's path, with its slash; the first part of the path when ""
	mount     string // the type of the mount that holds the path, "" when Vault won't say
	revoke    *shell.ExitError
	calls     [][]string
}

func (v *leaseVault) fake() *shell.Fake {
	return &shell.Fake{Func: func(argv []string) ([]byte, []byte, error) {
		v.calls = append(v.calls, argv)
		switch argv[1] {
		case "read":
			if strings.HasPrefix(argv[3], "sys/internal/ui/mounts/") {
				if v.mount == "" {
					e := &shell.ExitError{Code: 2, Stderr: []byte("permission denied")}
					return nil, e.Stderr, e
				}
				mp := v.mountPath
				if mp == "" {
					mp = strings.SplitAfter(argv[3], "/")[len(strings.Split("sys/internal/ui/mounts", "/"))] // the first part of the path, with its slash
				}
				return []byte(`{"data":{"type":"` + v.mount + `","path":"` + mp + `"}}`), nil, nil
			}
			if v.readErr != nil {
				return nil, v.readErr.Stderr, v.readErr
			}
			return []byte(v.doc), nil, nil
		case "write":
			if v.writeErr != nil {
				return nil, v.writeErr.Stderr, v.writeErr
			}
			return []byte(v.doc), nil, nil
		case "token":
			return []byte(v.caps), nil, v.capsErr
		case "lease":
			if v.revoke != nil {
				return nil, v.revoke.Stderr, v.revoke
			}
			return []byte("All revocation operations queued successfully!"), nil, nil
		}
		panic("unexpected command " + strings.Join(argv, " "))
	}}
}

const dbDoc = `{"lease_id":"database/creds/app/AbC123","lease_duration":3600,"renewable":true,"data":{"username":"v-app-1","password":"hunter2-secret"}}`

func inRun(t *testing.T) (context.Context, *cred.Set) {
	t.Helper()
	set := cred.NewSet(cred.Hooks{})
	return cred.With(t.Context(), set), set
}

func TestALeaseIsMadeOnceAndEveryFieldComesFromIt(t *testing.T) {
	v := &leaseVault{doc: dbDoc, caps: "update"}
	l := &Local{Exec: v.fake()}
	ctx, set := inRun(t)
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })

	user, err := l.Resolve(ctx, "vault-lease:database/creds/app#username")
	pass, err2 := l.Resolve(ctx, "vault-lease:database/creds/app#password")
	if err != nil || err2 != nil || user != "v-app-1" || pass != "hunter2-secret" {
		t.Fatalf("got %q %q, %v %v", user, pass, err, err2)
	}
	reads := 0
	for _, c := range v.calls {
		if c[1] == "read" {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("%d reads for one credential: %v", reads, v.calls)
	}
	made := set.Made()
	if len(made) != 1 || made[0].ID != "database/creds/app/AbC123" || made[0].Path != "database/creds/app" || !made[0].Expires.Equal(at.Add(time.Hour)) || made[0].Warning != "" {
		t.Fatalf("made %+v", made)
	}
	if got := v.calls[0]; !slices.Equal(got, []string{"vault", "read", "-format=json", "database/creds/app"}) {
		t.Errorf("first call %v", got)
	}
	// Other parameters are another credential.
	if _, err := l.Resolve(ctx, "vault-lease:database/creds/app?ttl=5m#username"); err != nil || len(set.Made()) != 2 {
		t.Errorf("a credential with other parameters: %v, made %d", err, len(set.Made()))
	}
}

func TestAWriteOnlyPathIsWrittenToAfterTheReadAnswers405(t *testing.T) {
	for _, stderr := range []string{"Error reading ssh/creds/otp: Error making API request.\nCode: 405. Errors:\n* 1 error occurred:\n\t* unsupported operation", "unsupported operation", "Error writing: Code: 405. Errors:\n* nope"} {
		v := &leaseVault{
			mount:   "ssh",
			readErr: &shell.ExitError{Code: 2, Stderr: []byte(stderr)},
			doc:     `{"lease_id":"ssh/creds/otp/x1","lease_duration":120,"data":{"username":"u","key":"otp-key"}}`,
			caps:    "update",
		}
		l := &Local{Exec: v.fake()}
		ctx, _ := inRun(t)
		got, err := l.Resolve(ctx, "vault-lease:ssh/creds/otp?ip=127.0.0.1#key")
		if err != nil || got != "otp-key" {
			t.Fatalf("got %q, %v", got, err)
		}
		if want := []string{"vault", "write", "-format=json", "ssh/creds/otp", "ip=127.0.0.1"}; !slices.Equal(v.calls[2], want) {
			t.Errorf("third call %v, want %v", v.calls[2], want)
		}
	}
}

func TestATokenThatMayWriteAPathAndNotReadItStillMakesTheCredential(t *testing.T) {
	denied := &shell.ExitError{Code: 2, Stderr: []byte("Code: 403. Errors:\n* 1 error occurred:\n\t* permission denied")}
	v := &leaseVault{mount: "ssh", readErr: denied, doc: `{"lease_id":"ssh/creds/otp/x1","lease_duration":120,"data":{"key":"otp-key"}}`, caps: "update"}
	ctx, _ := inRun(t)
	got, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:ssh/creds/otp?ip=127.0.0.1#key")
	if err != nil || got != "otp-key" {
		t.Fatalf("got %q, %v", got, err)
	}
	// Denied for the write too: the answer is that the policy doesn't allow it.
	v = &leaseVault{mount: "ssh", readErr: denied, writeErr: denied}
	ctx, set := inRun(t)
	_, err = (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:ssh/creds/otp#key")
	if !matches(err, "Vault denied access") || len(set.Made()) != 0 {
		t.Errorf("err = %v", err)
	}
}

// A write to a path that isn't a credentials engine's can replace what is
// stored there, so a refused read or a 405 is never followed by one.
func TestAPathThatIsNotAWriteStyleEngineIsNeverWrittenTo(t *testing.T) {
	denied := &shell.ExitError{Code: 2, Stderr: []byte("Code: 403. Errors:\n* permission denied")}
	notAllowed := &shell.ExitError{Code: 2, Stderr: []byte("Code: 405. Errors:\n* unsupported operation")}
	for _, tt := range []struct {
		name, mount string
		readErr     *shell.ExitError
		want        string
	}{
		{"a KV secret, read denied", "kv", denied, "Vault denied access"},
		{"a KV secret, 405", "kv", notAllowed, "Vault doesn't make credentials at secret/app/db"},
		{"a generic mount, denied", "generic", denied, "Vault denied access"},
		{"a cubbyhole, denied", "cubbyhole", denied, "Vault denied access"},
		{"the database engine, denied", "database", denied, "Vault denied access"},
		{"a mount Vault won't name, denied", "", denied, "Vault denied access"},
		{"a mount Vault won't name, 405", "", notAllowed, "Vault doesn't make credentials at secret/app/db"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := &leaseVault{mount: tt.mount, readErr: tt.readErr, doc: `{"lease_id":"x/1","data":{"password":"p"}}`}
			ctx, set := inRun(t)
			_, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:secret/app/db?ttl=10m#password")
			if !matches(err, tt.want) || len(set.Made()) != 0 {
				t.Fatalf("err = %v", err)
			}
			for _, c := range v.calls {
				if c[1] == "write" {
					t.Errorf("wrote to the path: %v", c)
				}
			}
		})
	}
}

// On an SSH or PKI mount only the credentials endpoint is written to: the rest
// of the mount (pki/root/generate/internal, pki/tidy, ssh/sign/...) changes the engine.
func TestOnlyTheCredentialsEndpointOfAnSSHOrPKIMountIsWrittenTo(t *testing.T) {
	notAllowed := &shell.ExitError{Code: 2, Stderr: []byte("Code: 405. Errors:\n* unsupported operation")}
	doc := `{"lease_id":"x/1","lease_duration":60,"data":{"key":"k"}}`
	for _, tt := range []struct {
		mount, path string
		writes      bool
	}{
		{"pki", "pki/issue/web", true},
		{"ssh", "ssh/creds/otp", true},
		{"pki", "pki/root/generate/internal", false},
		{"pki", "pki/tidy", false},
		{"pki", "pki/root/rotate/exported", false},
		{"pki", "pki/intermediate/generate/internal", false},
		{"pki", "pki/revoke", false},
		{"pki", "pki/sign/web", false},
		{"pki", "pki/issue/web/extra", false},
		{"ssh", "ssh/sign/role", false},
		{"ssh", "ssh/creds/otp/extra", false},
		{"ssh", "ssh/issue/otp", false},
		{"pki", "pki/creds/web", false},
	} {
		t.Run(tt.path, func(t *testing.T) {
			v := &leaseVault{mount: tt.mount, readErr: notAllowed, doc: doc, caps: "update"}
			ctx, _ := inRun(t)
			_, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:"+tt.path+"#key")
			wrote := false
			for _, c := range v.calls {
				wrote = wrote || c[1] == "write"
			}
			if wrote != tt.writes {
				t.Fatalf("wrote = %v, want %v (%v)", wrote, tt.writes, err)
			}
			if tt.writes != (err == nil) {
				t.Errorf("err = %v", err)
			}
			if !tt.writes && !matches(err, "isn't a credentials path") {
				t.Errorf("the refusal should say why: %v", err)
			}
		})
	}
}

func TestAPathOutsideTheMountVaultNamedIsNotWrittenTo(t *testing.T) {
	v := &leaseVault{mount: "ssh", mountPath: "other/", readErr: &shell.ExitError{Code: 2, Stderr: []byte("Code: 405. Errors:\n* unsupported operation")}, doc: `{"lease_id":"x/1","data":{"key":"k"}}`}
	ctx, _ := inRun(t)
	_, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:creds/otp#key")
	if !matches(err, "isn't a credentials path") {
		t.Errorf("err = %v", err)
	}
}

func TestAParameterThatTheCLIWouldReadAFileOrStdinFor(t *testing.T) {
	for _, ref := range []string{"ssh/creds/otp?note=@/etc/passwd#key", "ssh/creds/otp?note=@x#key", "ssh/creds/otp?note=-#key", "ssh/creds/otp?ip=1.2.3.4&note=@x#key"} {
		if _, _, _, err := parseLease(ref); !matches(err, "can't start with @ or be -") {
			t.Errorf("%s: err = %v", ref, err)
		}
	}
	for _, ref := range []string{"ssh/creds/otp?note=a@b#key", "ssh/creds/otp?ttl=-1#key", "ssh/creds/otp?note=a-#key"} {
		if _, _, _, err := parseLease(ref); err != nil {
			t.Errorf("%s: err = %v", ref, err)
		}
	}
}

func TestVaultErrorsAreInPlainWordsAndNeverHoldAValue(t *testing.T) {
	for _, tt := range []struct {
		name, stderr, want string
	}{
		{"not logged in", "Error making API request.\nCode: 403. Errors:\n* missing client token", "Vault doesn't accept your login"},
		{"denied", "Code: 403. Errors:\n* 1 error occurred:\n\t* permission denied", "Vault denied access"},
		{"no role", "Error reading database/creds/nope: Error making API request.\nCode: 400. Errors:\n* unknown role: nope", "Vault has no credentials at database/creds/nope"},
		{"no mount", "Code: 404. Errors:\n* no handler for route 'nope/creds/x'", "Vault has no credentials at database/creds/nope"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// A path that refuses the read refuses the write too, as a read-style engine does.
			refused := &shell.ExitError{Code: 2, Stderr: []byte(tt.stderr)}
			v := &leaseVault{readErr: refused, writeErr: refused}
			ctx, set := inRun(t)
			_, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:database/creds/nope#username")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if len(set.Made()) != 0 {
				t.Error("a credential was recorded for a failed read")
			}
		})
	}
	// Vault not installed.
	fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) {
		return nil, nil, &exec.Error{Name: "vault", Err: exec.ErrNotFound}
	}}
	ctx, _ := inRun(t)
	if _, err := (&Local{Exec: fake}).Resolve(ctx, "vault-lease:a/b#c"); !matches(err, "the Vault CLI (vault) is not installed") {
		t.Errorf("err = %v", err)
	}
}

func TestADocumentWithNoLeaseOrNoFieldIsRefusedWithoutItsValue(t *testing.T) {
	for _, tt := range []struct{ name, doc, ref, want string }{
		{"no lease", `{"data":{"password":"standing-secret"}}`, "vault-lease:secret/app#password", "Vault made no lease at secret/app"},
		{"not json", `standing-secret`, "vault-lease:a/b#c", "can't read the output of vault for a/b"},
		{"no data", `{"lease_id":"a/b/1"}`, "vault-lease:a/b#c", "can't read the output of vault for a/b"},
		{"missing field", dbDoc, "vault-lease:database/creds/app#nope", `the secret has no field "nope"`},
		{"an object", `{"lease_id":"a/b/1","data":{"o":{"password":"hunter2-secret"}}}`, "vault-lease:a/b#o", "isn't a string or a number"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := &leaseVault{doc: tt.doc, caps: "update"}
			ctx, _ := inRun(t)
			got, err := (&Local{Exec: v.fake()}).Resolve(ctx, tt.ref)
			if got != "" || !matches(err, tt.want) {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
			if strings.Contains(err.Error(), "standing-secret") || strings.Contains(err.Error(), "hunter2-secret") {
				t.Errorf("the error shows a value: %v", err)
			}
		})
	}
}

func TestAReferenceOutsideARunIsRefused(t *testing.T) {
	v := &leaseVault{doc: dbDoc}
	_, err := (&Local{Exec: v.fake()}).Resolve(t.Context(), "vault-lease:database/creds/app#username")
	if !matches(err, "can only be resolved in a run") || len(v.calls) != 0 {
		t.Errorf("err = %v, calls %v", err, v.calls)
	}
	if _, err := (&Local{Exec: v.fake()}).Resolve(t.Context(), "vault-lease:nonsense"); !matches(err, "use vault-lease:mount/path#field") {
		t.Errorf("err = %v", err)
	}
}

func TestATokenThatCantRevokeIsToldSoBeforeTheCredentialIsUsed(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	t.Cleanup(func() { now = time.Now })
	for _, tt := range []struct {
		caps    string
		capsErr error
		warn    bool
	}{
		{"update", nil, false}, {"create, update", nil, false}, {"root", nil, false}, {"sudo", nil, false},
		{"deny", nil, true}, {"read", nil, true}, {"create", nil, true}, {"", nil, true},
		// If the token can't be asked, nothing is said.
		{"", &shell.ExitError{Code: 2}, false},
	} {
		v := &leaseVault{doc: dbDoc, caps: tt.caps, capsErr: tt.capsErr}
		ctx, set := inRun(t)
		if _, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:database/creds/app#username"); err != nil {
			t.Fatal(err)
		}
		w := set.Made()[0].Warning
		if (w != "") != tt.warn {
			t.Errorf("capabilities %q, %v: warning %q", tt.caps, tt.capsErr, w)
		}
		if tt.warn {
			for _, want := range []string{"database/creds/app", "stays valid until 2026-12-02", `path "sys/leases/revoke/database/creds/app/*" { capabilities = ["update"] }`} {
				if !strings.Contains(w, want) {
					t.Errorf("the warning lacks %q: %s", want, w)
				}
			}
		}
		if got := v.calls[1]; !slices.Equal(got, []string{"vault", "token", "capabilities", "sys/leases/revoke/database/creds/app/x"}) {
			t.Errorf("capabilities call %v", got)
		}
	}
}

func TestRevokeLease(t *testing.T) {
	const id = "database/creds/app/AbC123"
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"revoked", nil, ""},
		{"denied", &shell.ExitError{Code: 2, Stderr: []byte("Error revoking lease: Code: 403. Errors:\n* permission denied")}, `Vault denied the revoke: the token's policy needs path "sys/leases/revoke/database/creds/app/*" { capabilities = ["update"] }`},
		{"expired login", &shell.ExitError{Code: 2, Stderr: []byte("* permission denied\n* invalid token")}, "Vault doesn't accept your login"},
		{"not installed", &exec.Error{Name: "vault", Err: exec.ErrNotFound}, "the Vault CLI (vault) is not installed"},
		{"other", &shell.ExitError{Code: 2, Stderr: []byte("revoke failed: role cannot be dropped because some objects depend on it")}, "exit status 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, tt.err }}
			err := (&Local{Exec: fake}).RevokeLease(t.Context(), id)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !matches(err, tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if got := fake.Calls(); len(got) != 1 || !slices.Equal(got[0], []string{"vault", "lease", "revoke", "-sync", id}) {
				t.Errorf("ran %v", got)
			}
		})
	}
	for _, bad := range []string{"", "-force", "a b", "a\nb"} {
		fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return nil, nil, nil }}
		if err := (&Local{Exec: fake}).RevokeLease(t.Context(), bad); !matches(err, "not a lease ID") || len(fake.Calls()) != 0 {
			t.Errorf("%q: err = %v, ran %v", bad, err, fake.Calls())
		}
	}
}

func TestRevokePolicy(t *testing.T) {
	for id, want := range map[string]string{
		"database/creds/app/AbC": "sys/leases/revoke/database/creds/app",
		"aws/creds/deploy/xyz":   "sys/leases/revoke/aws/creds/deploy",
		"lease-without-a-mount":  "sys/leases/revoke/lease-without-a-mount",
	} {
		if got := RevokePath(id); got != want {
			t.Errorf("RevokePath(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestAWriteStylePathWhoseWriteFailsSaysWhyTheWriteFailed(t *testing.T) {
	v := &leaseVault{
		mount:    "ssh",
		readErr:  &shell.ExitError{Code: 2, Stderr: []byte("Code: 405. Errors:\n* unsupported operation")},
		writeErr: &shell.ExitError{Code: 2, Stderr: []byte("Code: 400. Errors:\n* unknown role: nope")},
	}
	ctx, _ := inRun(t)
	_, err := (&Local{Exec: v.fake()}).Resolve(ctx, "vault-lease:ssh/creds/nope?ip=127.0.0.1#key")
	if !matches(err, "Vault has no credentials at ssh/creds/nope: check the path and the name of the role") {
		t.Errorf("err = %v", err)
	}
}
