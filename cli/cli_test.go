package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

type fakeStep struct {
	name            string
	done            bool
	applyErr        error
	checks, applies int
	onApply         func() // called at the start of Apply
}

func (f *fakeStep) Name() string { return f.name }
func (f *fakeStep) Check(context.Context, *engine.Env) (bool, error) {
	f.checks++
	return f.done, nil
}
func (f *fakeStep) Apply(context.Context, *engine.Env) error {
	f.applies++
	if f.onApply != nil {
		f.onApply()
	}
	if f.applyErr != nil {
		return f.applyErr
	}
	f.done = true
	return nil
}

// tree is db {users {create, drop}, roles {create}} plus web {site {deploy}}.
type tree struct {
	usersCreate, usersDrop, rolesCreate, siteDeploy *fakeStep
	systems                                         []System
}

func newTree() *tree {
	t := &tree{
		usersCreate: &fakeStep{name: "users-create"},
		usersDrop:   &fakeStep{name: "users-drop"},
		rolesCreate: &fakeStep{name: "roles-create"},
		siteDeploy:  &fakeStep{name: "site-deploy"},
	}
	t.systems = []System{
		{Name: "db", Config: map[string]string{"host": "localhost", "admin": "postgres"}, Resources: []Resource{
			{Name: "users", Actions: []Action{
				{Name: "create", Steps: []engine.Step{t.usersCreate}},
				{Name: "drop", Steps: []engine.Step{t.usersDrop}},
			}},
			{Name: "roles", Actions: []Action{{Name: "create", Steps: []engine.Step{t.rolesCreate}}}},
		}},
		{Name: "web", Resources: []Resource{
			{Name: "site", Actions: []Action{{Name: "deploy", Steps: []engine.Step{t.siteDeploy}}}},
		}},
	}
	return t
}

func run(t *testing.T, stateDir string, systems []System, args ...string) (string, error) {
	t.Helper()
	root := New("tool", systems...)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", stateDir}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestRouting(t *testing.T) {
	tests := []struct {
		args []string
		want func(*tree) *fakeStep
	}{
		{[]string{"db", "users", "create"}, func(t *tree) *fakeStep { return t.usersCreate }},
		{[]string{"db", "users", "drop"}, func(t *tree) *fakeStep { return t.usersDrop }},
		{[]string{"db", "roles", "create"}, func(t *tree) *fakeStep { return t.rolesCreate }},
		{[]string{"web", "site", "deploy"}, func(t *tree) *fakeStep { return t.siteDeploy }},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			tr := newTree()
			dir := t.TempDir()
			out, err := run(t, dir, tr.systems, tt.args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			want := tt.want(tr)
			for _, s := range []*fakeStep{tr.usersCreate, tr.usersDrop, tr.rolesCreate, tr.siteDeploy} {
				if wantApplies := map[bool]int{true: 1}[s == want]; s.applies != wantApplies {
					t.Errorf("%s applies = %d, want %d", s.name, s.applies, wantApplies)
				}
			}
			if want := "applied     " + want.name + "\n"; out != want {
				t.Errorf("output = %q, want %q", out, want)
			}
			// State and audit land in <state-dir>/<system>/<resource>/<action>/.
			for _, f := range []string{"state.json", "audit.jsonl"} {
				if _, err := os.Stat(filepath.Join(append([]string{dir}, append(tt.args, f)...)...)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestUnknownCommand(t *testing.T) {
	if _, err := run(t, t.TempDir(), newTree().systems, "db", "users", "frobnicate"); err == nil {
		t.Fatal("want error for unknown action")
	}
}

func TestDryRunNeverApplies(t *testing.T) {
	for _, flag := range []string{"--dry-run", "--explain"} {
		t.Run(flag, func(t *testing.T) {
			tr := newTree()
			dir := t.TempDir()
			out, err := run(t, dir, tr.systems, "db", "users", "create", flag)
			if err != nil {
				t.Fatal(err)
			}
			if tr.usersCreate.applies != 0 || tr.usersCreate.checks != 1 {
				t.Errorf("checks=%d applies=%d, want 1/0", tr.usersCreate.checks, tr.usersCreate.applies)
			}
			if out != "would-apply users-create\n" {
				t.Errorf("output = %q", out)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("dry run wrote to the state dir: %v", entries)
			}
		})
	}
}

func TestResume(t *testing.T) {
	tr := newTree()
	dir := t.TempDir()
	tr.usersCreate.applyErr = errors.New("boom")

	if _, err := run(t, dir, tr.systems, "db", "users", "create"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("first run err = %v, want boom", err)
	}
	tr.usersCreate.applyErr = nil
	out, err := run(t, dir, tr.systems, "db", "users", "create", "--resume")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if out != "applied     users-create\n" || tr.usersCreate.applies != 2 {
		t.Errorf("resume output = %q, applies = %d", out, tr.usersCreate.applies)
	}
}

func TestResumeWithoutPreviousRun(t *testing.T) {
	for _, extra := range [][]string{nil, {"--dry-run"}} {
		tr := newTree()
		args := append([]string{"db", "users", "create", "--resume"}, extra...)
		dir := t.TempDir()
		out, err := run(t, dir, tr.systems, args...)
		want := "no previous run to resume for db users create; run without --resume"
		if err == nil || err.Error() != want {
			t.Fatalf("%v: err = %v, want %q", extra, err, want)
		}
		if !strings.Contains(out, "Error: "+want) {
			t.Errorf("printed %q", out)
		}
		if tr.usersCreate.checks != 0 {
			t.Error("a step ran")
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%v: failed resume left %v in the state dir", extra, entries)
		}
	}
}

// blockingStep signals started from Apply and waits for release.
type blockingStep struct{ started, release chan struct{} }

func (*blockingStep) Name() string                                     { return "block" }
func (*blockingStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (b *blockingStep) Apply(context.Context, *engine.Env) error {
	close(b.started)
	<-b.release
	return nil
}

func TestConcurrentRunFailsFast(t *testing.T) {
	dir := t.TempDir()
	b := &blockingStep{started: make(chan struct{}), release: make(chan struct{})}
	systems := []System{{Name: "db", Resources: []Resource{{Name: "users", Actions: []Action{
		{Name: "create", Steps: []engine.Step{b}},
	}}}}}

	first := make(chan error, 1)
	go func() {
		_, err := run(t, dir, systems, "db", "users", "create")
		first <- err
	}()
	<-b.started

	_, err := run(t, dir, systems, "db", "users", "create")
	want := "another run of db users create is in progress; try again when it finishes"
	if err == nil || err.Error() != want {
		t.Fatalf("second run err = %v, want %q", err, want)
	}
	close(b.release)
	if err := <-first; err != nil {
		t.Fatalf("first run: %v", err)
	}
}

func TestConfigShow(t *testing.T) {
	out, err := run(t, t.TempDir(), newTree().systems, "db", "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	if want := "admin=postgres\nhost=localhost\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

func TestDefaultStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg")
	tests := []struct{ flag, want string }{
		{"/override", "/override"},
		{"", "/xdg/tool"},
	}
	for _, tt := range tests {
		if got, err := defaultStateDir("tool", tt.flag); err != nil || got != tt.want {
			t.Errorf("defaultStateDir(%q) = %q, %v; want %q", tt.flag, got, err, tt.want)
		}
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/home/u")
	if got, _ := defaultStateDir("tool", ""); got != "/home/u/.local/state/tool" {
		t.Errorf("no XDG: got %q", got)
	}
}

func TestBadRegistrationPanics(t *testing.T) {
	act := []Action{{Name: "a"}}
	tests := []struct {
		name    string
		systems []System
	}{
		{"reserved config resource", []System{{Name: "s", Resources: []Resource{{Name: "config", Actions: act}}}}},
		{"duplicate system", []System{{Name: "s"}, {Name: "s"}}},
		{"system named help", []System{{Name: "help"}}},
		{"system named docs", []System{{Name: "docs"}}},
		{"system named runs", []System{{Name: "runs"}}},
		{"system named check", []System{{Name: "check"}}},
		{"system named plan", []System{{Name: "plan"}}},
		{"system named apply", []System{{Name: "apply"}}},
		{"duplicate action", []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a"}, {Name: "a"}}}}}}},
		{"empty resource name", []System{{Name: "s", Resources: []Resource{{Actions: act}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("want panic")
				}
			}()
			New("tool", tt.systems...)
		})
	}
}

// A release build's Version is what --version prints, and an action can
// still have a parameter named version.
func TestToolVersion(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "v1.2.0"
	dir := t.TempDir()
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "version", Required: true}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "one"}}, nil },
	}}}}}}
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--version")
	if err != nil || out != "tool version v1.2.0\n" {
		t.Errorf("--version: %q, %v", out, err)
	}
	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "deploy", "--version", "1.4.0")
	if err != nil || !strings.Contains(out, "version=1.4.0") {
		t.Errorf("deploy --version 1.4.0: %v\n%s", err, out)
	}
}
