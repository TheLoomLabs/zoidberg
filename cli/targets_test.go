package cli

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const targetsJSON = `{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"host": "db.staging", "count": "2"}, "secrets": {"dsn": "env:STAGING_DSN"}},
    "prod": {"confirm": true, "settings": {"host": "db.prod"}, "secrets": {"dsn": "keychain:tool/prod"}},
    "bad": {"settings": {"count": "two"}},
    "nohost": {}
  }
}`

// writeConfig writes a targets file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// targetAction takes --host (required), --dsn and --count, and records
// the values Build gets. Its step blocks when block is set.
type targetAction struct {
	built Values
	block *blockingStep
}

func (a *targetAction) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a",
		Params: []Param{
			{Name: "host", Required: true},
			{Name: "dsn"},
			{Name: "count", Type: Int, Default: "1"},
		},
		Build: func(v Values) ([]engine.Step, error) {
			a.built = v
			if a.block != nil {
				return []engine.Step{a.block}, nil
			}
			return []engine.Step{&fakeStep{name: "x"}}, nil
		},
	}}}}}}
}

// runTarget runs the tool with the state in dir, the targets file at cfg
// and in as stdin, and returns stdout and stderr together.
func runTarget(t *testing.T, dir, cfg string, a *targetAction, in string, args ...string) (string, error) {
	t.Helper()
	return runIn(t, dir, strings.NewReader(in), a.systems(), append([]string{"--config", cfg}, args...)...)
}

func TestTargetSelection(t *testing.T) {
	cfg := writeConfig(t, targetsJSON)
	tests := []struct {
		name string
		args []string
		want Values
	}{
		{"default target", nil, Values{"host": "db.staging", "dsn": "env:STAGING_DSN", "count": "2"}},
		{"--target", []string{"--target", "prod", "--yes"}, Values{"host": "db.prod", "dsn": "keychain:tool/prod", "count": "1"}},
		{"flags fill the rest", []string{"--target", "prod", "--yes", "--count", "3"}, Values{"host": "db.prod", "dsn": "keychain:tool/prod", "count": "3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &targetAction{}
			out, err := runTarget(t, t.TempDir(), cfg, a, "", append([]string{"s", "r", "a"}, tt.args...)...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if a.built.String() != tt.want.String() {
				t.Errorf("Build got %v, want %v", a.built, tt.want)
			}
		})
	}
}

func TestNoTarget(t *testing.T) {
	// No file at the default path and no --target: today's behaviour,
	// with today's state directory.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	a := &targetAction{}
	out, err := runIn(t, dir, strings.NewReader(""), a.systems(), "s", "r", "a", "--host", "h")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "target") {
		t.Errorf("output mentions a target:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "s", "r", "a")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "s", "r", "a"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "target-") {
			t.Errorf("state under %s", e.Name())
		}
	}

	// A file without a default target: the same.
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
	if _, err := runTarget(t, t.TempDir(), cfg, a, "", "s", "r", "a", "--host", "h"); err != nil {
		t.Fatal(err)
	}
	if a.built["host"] != "h" {
		t.Errorf("Build got %v", a.built)
	}
}

func TestTargetErrors(t *testing.T) {
	cfg := writeConfig(t, targetsJSON)
	missing := filepath.Join(t.TempDir(), "none.json")
	empty := t.TempDir()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown target", []string{"--config", cfg, "--target", "qa"}, `no target "qa" in ` + cfg + "; it has bad, nohost, prod, staging"},
		{"missing key", []string{"--config", cfg, "--target", "nohost"}, "s r a needs --host, or host in target nohost"},
		{"bad value", []string{"--config", cfg, "--target", "bad", "--host", "h"}, `target bad: --count: "two" is not a whole number`},
		{"flag over target", []string{"--config", cfg, "--target", "staging", "--host", "db.prod"}, "--host: target staging sets host; leave the flag out, or use another target"},
		{"flag over target secret", []string{"--config", cfg, "--dsn", "env:OTHER"}, "--dsn: target staging sets dsn; leave the flag out, or use another target"},
		{"missing --config file", []string{"--config", missing}, "open " + missing + ": no such file or directory"},
		{"no file for --target", []string{"--target", "prod"}, `no target "prod": there is no ` + filepath.Join(empty, "tool", "targets.json") + " (set --config to use another file)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", empty)
			a := &targetAction{}
			_, err := runIn(t, t.TempDir(), strings.NewReader(""), a.systems(), append([]string{"s", "r", "a"}, tt.args...)...)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if code := ExitCode(err); code != ExitUsage {
				t.Errorf("exit code %d, want %d", code, ExitUsage)
			}
			if a.built != nil {
				t.Error("Build ran")
			}
		})
	}
}

func TestBadConfig(t *testing.T) {
	tests := []struct {
		name, content, want string
	}{
		{"misspelled setting", `{"targets": {"staging": {"settings": {"hots": "db"}}}}`,
			"target staging: hots is not a parameter of any action (did you mean host?)"},
		{"misspelled secret", `{"targets": {"staging": {"secrets": {"dns": "env:X"}}}}`,
			"target staging: dns is not a parameter of any action (did you mean dsn?)"},
		{"unknown key", `{"targets": {"staging": {"settings": {"region": "eu"}}}}`,
			"target staging: region is not a parameter of any action"},
		{"password in a setting", `{"targets": {"prod": {"settings": {"dsn": "postgres://u:hunter2@db/x"}}}}`,
			"target prod: setting dsn holds a password; put it in a secret store and give a reference to it in secrets instead"},
		{"libpq password", `{"targets": {"prod": {"settings": {"dsn": "host=db password=hunter2"}}}}`,
			"target prod: setting dsn holds a password"},
		{"no-scheme password", `{"targets": {"prod": {"settings": {"host": "u:hunter2@db"}}}}`,
			"target prod: setting host holds a password"},
		{"passphrase", `{"targets": {"prod": {"settings": {"dsn": "host=db passphrase=correct-horse"}}}}`,
			"target prod: setting dsn holds a password"},
		{"api-key", `{"targets": {"prod": {"settings": {"dsn": "https://api.example/x?api-key=abc123"}}}}`,
			"target prod: setting dsn holds a password"},
		{"authorization header", `{"targets": {"prod": {"settings": {"dsn": "Authorization: Bearer abc123"}}}}`,
			"target prod: setting dsn holds a password"},
		{"secret value", `{"targets": {"prod": {"secrets": {"dsn": "postgres://u:hunter2@db/x"}}}}`,
			"target prod: secret dsn is not a reference such as env:NAME, keychain:item, op://vault/item/field or vault:mount/path#field; put the secret there, not in this file"},
		{"both", `{"targets": {"prod": {"settings": {"dsn": "x"}, "secrets": {"dsn": "env:X"}}}}`, "target prod: dsn is both a setting and a secret"},
		{"bad name", `{"targets": {"../prod": {}}}`, `target "../prod": use lowercase letters, digits and '-', starting with a letter or digit`},
		{"uppercase name", `{"targets": {"Prod": {}}}`, `target "Prod": use lowercase letters, digits and '-', starting with a letter or digit`},
		{"underscore name", `{"targets": {"eu_prod": {}}}`, `target "eu_prod": use lowercase letters`},
		{"bad default", `{"default": "qa", "targets": {"prod": {}}}`, `the default target "qa" is not among the targets`},
		{"unknown field", `{"targets": {"prod": {"setings": {}}}}`, "setings"},
		{"not JSON", `default = prod`, "invalid character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := writeConfig(t, tt.content)
			for _, args := range [][]string{{"s", "r", "a", "--host", "h"}, {"s", "config", "show"}} {
				out, err := runTarget(t, t.TempDir(), cfg, &targetAction{}, "", args...)
				if err == nil || !strings.HasPrefix(err.Error(), cfg+": ") || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("%s: err = %v, want %q", args, err, tt.want)
				}
				if ExitCode(err) != ExitUsage {
					t.Errorf("%s: exit code %d", args, ExitCode(err))
				}
				if strings.Contains(out+err.Error(), "hunter2") {
					t.Errorf("%s: shows the secret", args)
				}
			}
		})
	}
}

func TestConfirmTarget(t *testing.T) {
	cfg := writeConfig(t, targetsJSON)
	args := []string{"s", "r", "a", "--target", "prod"}

	// Interactive: the gate shows the plan and takes yes.
	dir := t.TempDir()
	out, err := runTarget(t, dir, cfg, &targetAction{}, "yes\n", args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"on target prod\n", "asking      target prod\n    Run against target prod: dsn=keychain:tool/prod host=db.prod\n\n    would-apply x\n", "confirmed   target prod\napplied     x\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// Refused.
	if _, err := runTarget(t, t.TempDir(), cfg, &targetAction{}, "no\n", args...); ExitCode(err) != ExitFailed {
		t.Errorf("refused: err = %v, exit %d", err, ExitCode(err))
	}

	// Nobody to ask: exit 3, nothing applied.
	out, err = runTarget(t, t.TempDir(), cfg, &targetAction{}, "", append(args, "--non-interactive")...)
	if ExitCode(err) != ExitNeedsPerson || strings.Contains(out, "applied") {
		t.Errorf("non-interactive: err = %v, exit %d\n%s", err, ExitCode(err), out)
	}

	// --yes passes it, and the audit says so.
	dir = t.TempDir()
	if out, err := runTarget(t, dir, cfg, &targetAction{}, "", append(args, "--yes")...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	recs := auditLines(t, dir)
	if recs[0].Step != "target prod" || recs[0].Result != engine.Confirmed || !recs[0].Yes {
		t.Errorf("first audit line: %+v", recs[0])
	}

	// A target without confirm doesn't ask.
	if out, err := runTarget(t, t.TempDir(), cfg, &targetAction{}, "", "s", "r", "a", "--target", "staging", "--non-interactive"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// auditRecord is the part of an audit line these tests read.
type auditRecord struct {
	Step   string        `json:"step"`
	Result engine.Result `json:"result"`
	Yes    bool          `json:"yes"`
	Target string        `json:"target"`
}

// auditLines reads the one audit log under dir.
func auditLines(t *testing.T, dir string) []auditRecord {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(dir, "s", "r", "a", "target-*", "*", "audit.jsonl"))
	if len(paths) != 1 {
		t.Fatalf("audit logs: %v", paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var recs []auditRecord
	for line := range strings.Lines(string(data)) {
		var rec auditRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Step != "" { // not a run's start or end line
			recs = append(recs, rec)
		}
	}
	return recs
}

func TestTargetsHaveSeparateStateAndLock(t *testing.T) {
	cfg := writeConfig(t, `{"targets": {
		"staging": {"settings": {"host": "db"}},
		"prod": {"settings": {"host": "db"}}}}`)
	dir := t.TempDir()
	held := &targetAction{block: &blockingStep{started: make(chan struct{}), release: make(chan struct{})}}
	first := make(chan error, 1)
	go func() {
		_, err := runTarget(t, dir, cfg, held, "", "s", "r", "a", "--target", "prod")
		first <- err
	}()
	<-held.block.started

	// The same values on another target: another run.
	if out, err := runTarget(t, dir, cfg, &targetAction{}, "", "s", "r", "a", "--target", "staging"); err != nil {
		t.Errorf("staging while prod runs: %v\n%s", err, out)
	}
	_, err := runTarget(t, dir, cfg, &targetAction{}, "", "s", "r", "a", "--target", "prod")
	want := "another run of s r a (count=1 dsn=\"\" host=db) on target prod is in progress; try again when it finishes"
	if err == nil || err.Error() != want || ExitCode(err) != ExitLocked {
		t.Errorf("prod while prod runs: err = %v, want %q", err, want)
	}
	close(held.block.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"staging", "prod"} {
		if entries, err := os.ReadDir(filepath.Join(dir, "s", "r", "a", "target-"+target)); err != nil || len(entries) != 1 {
			t.Errorf("%s: %v, %v", target, entries, err)
		}
	}
	// Each target resumes its own run.
	out, err := runTarget(t, dir, cfg, &targetAction{}, "", "s", "r", "a", "--target", "staging", "--resume")
	if err != nil || !strings.Contains(out, "resumed     x") {
		t.Errorf("staging resume: %v\n%s", err, out)
	}
}

func TestTargetInJSON(t *testing.T) {
	cfg := writeConfig(t, targetsJSON)
	dir := t.TempDir()
	out, err := runTarget(t, dir, cfg, &targetAction{}, "", "s", "r", "a", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, `"target":"staging"`) {
		t.Errorf("no target in the JSON events:\n%s", out)
	}
	for _, rec := range auditLines(t, dir) {
		if rec.Target != "staging" {
			t.Errorf("audit line %+v", rec)
		}
	}
}

func TestConfigShowTargets(t *testing.T) {
	cfg := writeConfig(t, targetsJSON)
	systems := (&targetAction{}).systems()
	systems[0].Config = map[string]string{"region": "eu"}
	root := New("tool", systems...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--config", cfg, "s", "config", "show"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := "region=eu\ntargets from " + cfg + ":\n" +
		"  bad: count=two\n" +
		"  nohost\n" +
		"  prod (asks before each run): dsn=keychain:tool/prod host=db.prod\n" +
		"  staging (default): count=2 dsn=env:STAGING_DSN host=db.staging\n"
	if out.String() != want {
		t.Errorf("config show:\n%s\nwant:\n%s", out.String(), want)
	}

	// Without a file, only the system's own configuration.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out.Reset()
	root = New("tool", systems...)
	root.SetOut(&out)
	root.SetArgs([]string{"s", "config", "show"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if out.String() != "region=eu\n" {
		t.Errorf("config show without targets: %q", out.String())
	}

	// The default file, under the home directory.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".config", "tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "tool", "targets.json"), []byte(`{"targets": {"prod": {}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	root = New("tool", systems...)
	root.SetOut(&out)
	root.SetArgs([]string{"s", "config", "show"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := "region=eu\ntargets from ~/.config/tool/targets.json:\n  prod\n"; out.String() != want {
		t.Errorf("config show:\n%s\nwant:\n%s", out.String(), want)
	}
	_, err := runIn(t, t.TempDir(), strings.NewReader(""), systems, "--target", "qa", "s", "r", "a")
	if want := `no target "qa" in ~/.config/tool/targets.json; it has prod`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestHoldsPassword(t *testing.T) {
	for _, v := range []string{
		"postgres://u:hunter2@db/x",
		"postgres://u:hunter2#x@db/x", // url.Parse fails on the '#'
		"postgres://u:hun@ter2@db/x",
		"u:hunter2@db",
		"host=db user=u password=hunter2",
		"host=db PASSWORD=hunter2",
		"host=db password = hunter2",
		"Server=db;Pwd=hunter2",
		"https://api.example/x?token=abc",
		"secret=abc",
		"apikey=abc",
		"api_key=abc",
		"passwd=abc",
		"user=u;Pass=abc",
		"PASS = abc",
		"access_token=abc",
		"sslpassword=x",
		"PGPASSWORD=x",
		"dbPassword=x",
		"mytoken=abc",
		"passphrase=abc",
		"ssl_passphrase=abc",
		"Passphrase = abc",
		"api-key=abc",
		"X-Api-Key=abc",
		"apiKey=abc",
		"authorization=Bearer abc",
		"Authorization = Basic dXNlcjpwdw==",
		"proxy-authorization=abc",
		"host=db;passphrase=abc;user=u",
		"API-KEY=abc",
		"header=Authorization: Bearer abc",
		"Authorization:Basic dXNlcjpwdw==",
		"authorization : Token abc",
		"X-Api-Key: abc",
		"Api-Key: abc",
		"X-API-KEY:abc",
		"header=api_key:abc",
	} {
		if !holdsPassword(v) {
			t.Errorf("holdsPassword(%q) = false", v)
		}
	}
	for _, v := range []string{
		"bypass=on",
		"bypasswd=on",
		"compass=north",
		"surpass=1",
		"tokens=3", // not followed by '='
		"authorizations=3",
		"authorization_required=true",
		"authorization needed",
		"passphrases=3",
		"api-keys=3",
		"api key=abc is no pair",
		"authorization: required",
		"api key: needed",
		"apikeys: 3",
		"postgres://app@db.example/x",
		"https://db.example:8443/x",
		"db.example:5432",
		"ops@example.com",
		"ssh://git@github.com:22/x",
		"host=db user=u",
		"",
	} {
		if holdsPassword(v) {
			t.Errorf("holdsPassword(%q) = true", v)
		}
	}
}

func TestSettingURLWithoutPassword(t *testing.T) {
	cfg := writeConfig(t, `{"default": "prod", "targets": {"prod": {"settings": {"host": "postgres://app@db.example/x"}}}}`)
	a := &targetAction{}
	if out, err := runTarget(t, t.TempDir(), cfg, a, "", "s", "r", "a"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if a.built["host"] != "postgres://app@db.example/x" {
		t.Errorf("Build got %v", a.built)
	}
}
