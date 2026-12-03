package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// typedAction records the values Build gets and the values Validate sees.
type typedAction struct {
	built     Values
	validated []string
}

func (a *typedAction) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a",
		Params: []Param{
			{Name: "count", Type: Int, Default: "1", Usage: "how many"},
			{Name: "force", Type: Bool, Usage: "go on anyway"},
			{Name: "env", Choices: []string{"dev", "staging", "prod"}, Required: true, Usage: "where"},
			{Name: "ticket", Usage: "change ticket", Validate: func(v string) error {
				a.validated = append(a.validated, v)
				if !strings.HasPrefix(v, "CHG-") {
					return errors.New("use a ticket such as CHG-123")
				}
				return nil
			}},
			{Name: "note", Usage: "untyped, as before"},
			{Name: "size", Choices: []string{"s", "m"}, Usage: "optional choice"},
			{Name: "tier", Choices: []string{"", "pro"}, Usage: "empty is a choice"},
		},
		Build: func(v Values) ([]engine.Step, error) {
			a.built = v
			return []engine.Step{&fakeStep{name: "x"}}, nil
		},
	}}}}}}
}

func TestTypedParams(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string // error text; "" for success
	}{
		{"defaults", []string{"--env", "dev"}, ""},
		{"all set", []string{"--env", "prod", "--count", "-3", "--force", "--ticket", "CHG-1", "--note", "x y"}, ""},
		{"bool false", []string{"--env", "dev", "--force=false"}, ""},
		{"int", []string{"--env", "dev", "--count", "three"}, `--count: "three" is not a whole number`},
		{"int float", []string{"--env", "dev", "--count", "1.5"}, `--count: "1.5" is not a whole number`},
		{"bool", []string{"--env", "dev", "--force=maybe"}, `--force: "maybe" is not true or false`},
		{"choice", []string{"--env", "qa"}, `--env: "qa" is not one of dev, staging, prod`},
		{"empty required choice", []string{"--env="}, "s r a needs --env"},
		{"empty optional choice", []string{"--env", "dev", "--size="}, `--size: "" is not one of s, m`},
		{"empty choice allowed", []string{"--env", "dev", "--tier="}, ""},
		{"empty int", []string{"--env", "dev", "--count="}, `--count: "" is not a whole number`},
		{"empty bool", []string{"--env", "dev", "--force="}, `--force: "" is not true or false`},
		{"empty string", []string{"--env", "dev", "--note=", "--ticket="}, ""},
		{"required", nil, "s r a needs --env"},
		{"validate", []string{"--env", "dev", "--ticket", "123"}, "--ticket: use a ticket such as CHG-123"},
	}
	for _, tt := range tests {
		for _, mode := range []string{"text", "json"} {
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				a := &typedAction{}
				args := append([]string{"s", "r", "a", "--dry-run"}, tt.args...)
				if mode == "json" {
					args = append(args, "--output", "json")
				}
				stdout, _, err := execute(t.Context(), t.TempDir(), a.systems(), strings.NewReader(""), args...)
				if tt.want == "" {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					if err == nil || err.Error() != tt.want {
						t.Fatalf("err = %v, want %q", err, tt.want)
					}
					if code := ExitCode(err); code != ExitUsage {
						t.Errorf("exit code %d, want %d", code, ExitUsage)
					}
					if a.built != nil {
						t.Errorf("Build ran with a bad value: %v", a.built)
					}
				}
				if mode == "json" {
					wantEnd(t, stdout, ExitCode(err), err)
				}
			})
		}
	}
}

func TestTypedValuesReachBuild(t *testing.T) {
	a := &typedAction{}
	if _, _, err := execute(t.Context(), t.TempDir(), a.systems(), strings.NewReader(""), "s", "r", "a", "--env", "dev", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	want := Values{"count": "1", "force": "false", "env": "dev", "ticket": "", "note": "", "size": "", "tier": ""}
	if a.built.String() != want.String() {
		t.Errorf("Build got %v, want %v", a.built, want)
	}
	if len(a.validated) != 0 {
		t.Errorf("Validate ran on an optional parameter left empty: %q", a.validated)
	}

	a = &typedAction{}
	if _, _, err := execute(t.Context(), t.TempDir(), a.systems(), strings.NewReader(""), "s", "r", "a", "--env", "dev", "--force", "--count", "7", "--ticket", "CHG-9", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if !a.built.Bool("force") || a.built.Int("count") != 7 || a.built["force"] != "true" {
		t.Errorf("Build got %v", a.built)
	}
	if strings.Join(a.validated, ",") != "CHG-9" {
		t.Errorf("Validate saw %q", a.validated)
	}
}

func TestIntSpellingsShareState(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"5", "05", "+5"} {
		a := &typedAction{}
		if _, _, err := execute(t.Context(), dir, a.systems(), strings.NewReader(""), "s", "r", "a", "--env", "dev", "--count", n); err != nil {
			t.Fatal(err)
		}
		if a.built["count"] != "5" {
			t.Errorf("--count %s: Build got %q, want 5", n, a.built["count"])
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "s", "r", "a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("%d state directories, want 1", len(entries))
	}
}

func TestValuesIntBool(t *testing.T) {
	v := Values{"n": "42", "bad": "<n>", "on": "true", "off": "false"}
	if v.Int("n") != 42 || v.Int("bad") != 0 || v.Int("missing") != 0 {
		t.Errorf("Int: %d %d %d", v.Int("n"), v.Int("bad"), v.Int("missing"))
	}
	if !v.Bool("on") || v.Bool("off") || v.Bool("bad") {
		t.Error("Bool")
	}
}

func TestTypedHelp(t *testing.T) {
	a := &typedAction{}
	stdout, _, err := execute(t.Context(), t.TempDir(), a.systems(), strings.NewReader(""), "s", "r", "a", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--count int ",
		`how many (default 1)`,
		"--env dev|staging|prod ",
		"where (one of dev, staging, prod) (required)",
		"--force ",
		"--note string ",
		"--ticket string ",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("help lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "--force bool") || strings.Contains(stdout, "go on anyway (default false)") {
		t.Errorf("help shows a bool's type or false default:\n%s", stdout)
	}
}

func TestTypedDocs(t *testing.T) {
	a := &typedAction{}
	var out bytes.Buffer
	root := New("tool", a.systems()...)
	root.SetOut(&out)
	root.SetArgs([]string{"docs"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"tool s r a --env <env>",
		"| `--count` | int | no | `1` | how many |",
		"| `--force` | bool | no |  | go on anyway |",
		"| `--env` | one of `dev`, `staging`, `prod` | yes |  | where |",
		"| `--ticket` | string | no |  | change ticket |",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("docs lack %q:\n%s", want, out.String())
		}
	}
	// docs builds with placeholders, as a run would get them, and never
	// validates them.
	if a.built["env"] != "<env>" || a.built["force"] != "false" || a.built["count"] != "1" {
		t.Errorf("docs built with %v", a.built)
	}
	if len(a.validated) != 0 {
		t.Errorf("docs ran Validate on %q", a.validated)
	}
}

func TestBadTypedParamPanics(t *testing.T) {
	build := func(Values) ([]engine.Step, error) { return nil, nil }
	tests := []struct {
		name  string
		param Param
		want  string
	}{
		{"required bool", Param{Name: "f", Type: Bool, Required: true}, "a Bool parameter can't be Required"},
		{"int choices", Param{Name: "n", Type: Int, Choices: []string{"1"}}, "Choices need Type String"},
		{"bad int default", Param{Name: "n", Type: Int, Default: "x"}, `Default "x" is not a whole number`},
		{"bad bool default", Param{Name: "f", Type: Bool, Default: "yes"}, `Default "yes": want true or false`},
		{"default not a choice", Param{Name: "e", Choices: []string{"a"}, Default: "b"}, `Default "b" is not one of the Choices`},
		{"unknown type", Param{Name: "x", Type: Type(9)}, "unknown Type 9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), tt.want) {
					t.Errorf("panic %v, want %q", r, tt.want)
				}
			}()
			New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Params: []Param{tt.param}, Build: build}}}}})
		})
	}
}

// sameRunAction has an identifying --version and a SameRun --notice. Its
// first step blocks when block is set; its second fails while fail is set.
type sameRunAction struct {
	block   *blockingStep
	fail    error
	notices []string
}

func (a *sameRunAction) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "deploy",
		Params: []Param{
			{Name: "version", Required: true},
			{Name: "notice", Type: Int, Default: "5", SameRun: true},
		},
		Build: func(v Values) ([]engine.Step, error) {
			a.notices = append(a.notices, v["notice"])
			var first engine.Step = &fakeStep{name: "prepare"}
			if a.block != nil {
				first = a.block
			}
			return []engine.Step{first, &fakeStep{name: "switch", applyErr: a.fail}}, nil
		},
	}}}}}}
}

func TestSameRunSharesLock(t *testing.T) {
	dir := t.TempDir()
	held := &sameRunAction{block: &blockingStep{started: make(chan struct{}), release: make(chan struct{})}}
	first := make(chan error, 1)
	go func() {
		_, err := run(t, dir, held.systems(), "s", "r", "deploy", "--version", "1.4.0", "--notice", "5")
		first <- err
	}()
	<-held.block.started

	_, err := run(t, dir, (&sameRunAction{}).systems(), "s", "r", "deploy", "--version", "1.4.0", "--notice", "10")
	want := "another run of s r deploy (version=1.4.0) is in progress; try again when it finishes"
	if err == nil || err.Error() != want || ExitCode(err) != ExitLocked {
		t.Errorf("same version, other notice: err = %v, want %q", err, want)
	}
	if _, err := run(t, dir, (&sameRunAction{}).systems(), "s", "r", "deploy", "--version", "1.5.0", "--notice", "5"); err != nil {
		t.Errorf("other version, same notice: %v", err)
	}
	close(held.block.release)
	if err := <-first; err != nil {
		t.Fatalf("first run: %v", err)
	}
}

func TestSameRunSharesResume(t *testing.T) {
	dir := t.TempDir()
	a := &sameRunAction{fail: errors.New("boom")}
	if _, err := run(t, dir, a.systems(), "s", "r", "deploy", "--version", "1.4.0", "--notice", "5"); err == nil {
		t.Fatal("want the first run to fail")
	}

	_, err := run(t, dir, a.systems(), "s", "r", "deploy", "--version", "1.5.0", "--resume")
	// Not the run with these values; and the failed run with the other version is named, as the hint does.
	if want := "no previous run to resume for s r deploy (version=1.5.0); run without --resume"; err == nil || !strings.HasPrefix(err.Error(), want) ||
		!strings.Contains(err.Error(), `has other values (version was "1.4.0", now "1.5.0")`) {
		t.Errorf("other version: err = %v, want %q and the other run's values", err, want)
	}

	a.fail = nil
	out, err := run(t, dir, a.systems(), "s", "r", "deploy", "--version", "1.4.0", "--notice", "10", "--resume")
	if err != nil {
		t.Fatalf("resume with another notice: %v", err)
	}
	if !strings.Contains(out, "resumed     prepare") || !strings.Contains(out, "with notice=10 version=1.4.0") {
		t.Errorf("resume output:\n%s", out)
	}
	if a.notices[len(a.notices)-1] != "10" {
		t.Errorf("Build got notices %q, want the resume's 10 last", a.notices)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "s", "r", "deploy"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("%d state directories, want 1", len(entries))
	}
}
