package cli

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"

	"encoding/json/v2"
)

// users is a `pg user create --name N [--role R]` action whose steps are
// prep-<name> and create-<name>. failCreate makes create fail for a name;
// block makes create block for a name.
type users struct {
	mu         sync.Mutex
	built      []Values
	failCreate map[string]error
	block      map[string]*blockingStep
}

func (u *users) systems() []System {
	return []System{{Name: "pg", Resources: []Resource{{Name: "user", Actions: []Action{{
		Name: "create",
		Params: []Param{
			{Name: "name", Usage: "user name", Required: true},
			{Name: "role", Usage: "role to grant", Default: "app"},
		},
		Build: func(v Values) ([]engine.Step, error) {
			u.mu.Lock()
			defer u.mu.Unlock()
			u.built = append(u.built, v)
			if v["name"] == "bad" {
				return nil, errors.New("invalid user name")
			}
			var create engine.Step = &fakeStep{name: "create-" + v["name"], applyErr: u.failCreate[v["name"]]}
			if b := u.block[v["name"]]; b != nil {
				create = b
			}
			return []engine.Step{&fakeStep{name: "prep-" + v["name"]}, create}, nil
		},
	}}}}}}
}

func TestParamsReachSteps(t *testing.T) {
	tests := []struct {
		args       []string
		wantValues Values
		wantOut    string
	}{
		{[]string{"--name", "alice", "--role", "admin"}, Values{"name": "alice", "role": "admin"},
			"with name=alice role=admin\napplied     prep-alice\napplied     create-alice\n"},
		{[]string{"--name=bob"}, Values{"name": "bob", "role": "app"},
			"with name=bob role=app\napplied     prep-bob\napplied     create-bob\n"},
		{[]string{"--name", "carol smith"}, Values{"name": "carol smith", "role": "app"},
			"with name=\"carol smith\" role=app\napplied     prep-carol smith\napplied     create-carol smith\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			u := &users{}
			out, err := run(t, t.TempDir(), u.systems(), append([]string{"pg", "user", "create"}, tt.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			if len(u.built) != 1 || !maps.Equal(u.built[0], tt.wantValues) {
				t.Errorf("Build got %v, want %v", u.built, tt.wantValues)
			}
			if out != tt.wantOut {
				t.Errorf("output = %q, want %q", out, tt.wantOut)
			}
		})
	}
}

func TestRequiredParamMissing(t *testing.T) {
	for _, args := range [][]string{nil, {"--name", ""}, {"--role", "admin"}} {
		u := &users{}
		dir := t.TempDir()
		_, err := run(t, dir, u.systems(), append([]string{"pg", "user", "create"}, args...)...)
		if err == nil || err.Error() != "pg user create needs --name" {
			t.Errorf("%v: err = %v", args, err)
		}
		if len(u.built) != 0 {
			t.Errorf("%v: Build ran", args)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%v: wrote %v", args, entries)
		}
	}
}

func TestBuildErrorStopsRun(t *testing.T) {
	dir := t.TempDir()
	_, err := run(t, dir, (&users{}).systems(), "pg", "user", "create", "--name", "bad")
	if err == nil || err.Error() != "invalid user name" {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}

// actionDirs lists the per-value state directories of pg user create.
func actionDirs(t *testing.T, stateDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stateDir, "pg", "user", "create"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		dirs = append(dirs, e.Name())
	}
	return dirs
}

func TestParamSetsHaveSeparateStateAndResume(t *testing.T) {
	dir := t.TempDir()
	u := &users{failCreate: map[string]error{"alice": errors.New("boom")}}

	if _, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "alice"); err == nil {
		t.Fatal("alice: want failure")
	}
	if _, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "bob"); err != nil {
		t.Fatal(err)
	}
	if got := actionDirs(t, dir); len(got) != 2 {
		t.Fatalf("state dirs = %v, want one per parameter set", got)
	}

	// Resuming alice continues alice's run only.
	delete(u.failCreate, "alice")
	out, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "alice", "--resume")
	if err != nil {
		t.Fatal(err)
	}
	if want := "with name=alice role=app\nresumed     prep-alice\napplied     create-alice\n"; out != want {
		t.Errorf("resume alice = %q, want %q", out, want)
	}
	// bob's run finished, so resuming it applies nothing.
	out, err = run(t, dir, u.systems(), "pg", "user", "create", "--name", "bob", "--resume")
	if err != nil {
		t.Fatal(err)
	}
	if want := "with name=bob role=app\nresumed     prep-bob\nresumed     create-bob\n"; out != want {
		t.Errorf("resume bob = %q, want %q", out, want)
	}
	// A different role is a different parameter set, with no run to resume.
	_, err = run(t, dir, u.systems(), "pg", "user", "create", "--name", "alice", "--role", "admin", "--resume")
	want := "no previous run to resume for pg user create (name=alice role=admin); run without --resume"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestParamSetsLockSeparately(t *testing.T) {
	dir := t.TempDir()
	b := &blockingStep{started: make(chan struct{}), release: make(chan struct{})}
	u := &users{block: map[string]*blockingStep{"alice": b}}

	first := make(chan error, 1)
	go func() {
		_, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "alice")
		first <- err
	}()
	<-b.started

	if _, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "bob"); err != nil {
		t.Errorf("bob while alice runs: %v", err)
	}
	_, err := run(t, dir, u.systems(), "pg", "user", "create", "--name", "alice")
	want := "another run of pg user create (name=alice role=app) is in progress; try again when it finishes"
	if err == nil || err.Error() != want {
		t.Errorf("second alice: err = %v, want %q", err, want)
	}
	close(b.release)
	if err := <-first; err != nil {
		t.Fatalf("first alice: %v", err)
	}
}

func TestParamsDryRun(t *testing.T) {
	dir := t.TempDir()
	out, err := run(t, dir, (&users{}).systems(), "pg", "user", "create", "--name", "alice", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if want := "with name=alice role=app\nwould-apply prep-alice\nwould-apply create-alice\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("dry run wrote %v", entries)
	}
}

func TestParamsInAudit(t *testing.T) {
	dir := t.TempDir()
	if _, err := run(t, dir, (&users{}).systems(), "pg", "user", "create", "--name", "alice"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pg", "user", "create", actionDirs(t, dir)[0], "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var rec struct {
			Params Values `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(rec.Params, Values{"name": "alice", "role": "app"}) {
			t.Errorf("audit params = %v in %s", rec.Params, line)
		}
	}
}

func TestValuesString(t *testing.T) {
	v := Values{"b": "", "a": "x y", "c": "k=v", "d": "plain"}
	if got, want := v.String(), `a="x y" b="" c="k=v" d=plain`; got != want {
		t.Errorf("String() = %s, want %s", got, want)
	}
	if (Values{"a": "b"}).key() == (Values{"a": "c"}).key() {
		t.Error("different values share a key")
	}
	if (Values{"a": "b\x00c"}).key() == (Values{"a": "b", "c": ""}).key() {
		t.Error("key is ambiguous")
	}
}

func TestBadParamRegistrationPanics(t *testing.T) {
	build := func(Values) ([]engine.Step, error) { return nil, nil }
	tests := []struct {
		name string
		act  Action
	}{
		{"steps and build", Action{Name: "a", Steps: []engine.Step{&fakeStep{name: "s"}}, Build: build}},
		{"params without build", Action{Name: "a", Params: []Param{{Name: "p"}}}},
		{"reserved param", Action{Name: "a", Params: []Param{{Name: "resume"}}, Build: build}},
		{"duplicate param", Action{Name: "a", Params: []Param{{Name: "p"}, {Name: "p"}}, Build: build}},
		{"empty param name", Action{Name: "a", Params: []Param{{}}, Build: build}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("want panic")
				}
			}()
			New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{tt.act}}}})
		})
	}
}

func TestBuildGetsACopy(t *testing.T) {
	dir := t.TempDir()
	act := Action{
		Name:   "create",
		Params: []Param{{Name: "name", Required: true}},
		Build: func(v Values) ([]engine.Step, error) {
			v["name"] = strings.ToLower(v["name"]) // must not change the run's identity
			v["extra"] = "x"
			return []engine.Step{&fakeStep{name: "s"}}, nil
		},
	}
	systems := []System{{Name: "pg", Resources: []Resource{{Name: "user", Actions: []Action{act}}}}}
	out, err := run(t, dir, systems, "pg", "user", "create", "--name", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "with name=Alice\n") {
		t.Errorf("output = %q, want the values as given", out)
	}
	if got, want := actionDirs(t, dir), []string{(Values{"name": "Alice"}).key()}; !slices.Equal(got, want) {
		t.Errorf("state dirs = %v, want %v (key of the values as given)", got, want)
	}
	// Alice and alice are different value sets.
	if _, err := run(t, dir, systems, "pg", "user", "create", "--name", "alice"); err != nil {
		t.Fatal(err)
	}
	if got := actionDirs(t, dir); len(got) != 2 {
		t.Errorf("state dirs = %v, want separate Alice and alice", got)
	}
}

func TestStateRecordsParams(t *testing.T) {
	dir := t.TempDir()
	if _, err := run(t, dir, (&users{}).systems(), "pg", "user", "create", "--name", "alice"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pg", "user", "create", actionDirs(t, dir)[0], "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"params":{"name":"alice","role":"app"}`) {
		t.Errorf("state.json = %s, want the params", data)
	}
}
