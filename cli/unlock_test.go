package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/store"
)

// unlockStore is the local store whose Dirs can be unlocked, as a shared
// store's are: the lock is said to be held by held, and each Unlock is counted.
type unlockStore struct {
	store.Store
	mu      sync.Mutex
	held    string
	unlocks int
}

func (s *unlockStore) Dir(key string) store.Dir { return unlockDir{s.Store.Dir(key), s} }

type unlockDir struct {
	store.Dir
	s *unlockStore
}

func (d unlockDir) Unlock(context.Context) (string, error) {
	d.s.mu.Lock()
	defer d.s.mu.Unlock()
	d.s.unlocks++
	return d.s.held, nil
}

func withUnlockStore(t *testing.T, held string) *unlockStore {
	t.Helper()
	us := &unlockStore{held: held}
	old := newStore
	newStore = func(base string) store.Store { us.Store = store.Local(base); return us }
	t.Cleanup(func() { newStore = old })
	return us
}

func unlockLog(t *testing.T, state string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "s", "r", "ship", "target-prod", "audit.jsonl"))
	if err != nil {
		return ""
	}
	return string(data)
}

// --unlock breaks a lock in a store that has them to break, says whose it was,
// and the history records who did it and why.
func TestUnlock(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	us := withUnlockStore(t, "bob@laptop (process 41), since 2026-01-02 03:04:05")
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, `{"targets": {"prod": {}}}`)
	out, errOut, err := rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship", "--unlock", "--reason", "CHG-9 the laptop is gone")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if !strings.Contains(out, "unlocked s r ship on prod: it was held by bob@laptop") || us.unlocks != 1 {
		t.Errorf("out = %q, %d unlocks", out, us.unlocks)
	}
	if rt.applies() != 0 {
		t.Error("a step ran")
	}
	log := unlockLog(t, state)
	for _, want := range []string{`"run":"unlocked"`, `"user":"alice"`, `"reason":"CHG-9 the laptop is gone"`, `alice broke the lock held by bob@laptop`, `"target":"prod"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the history lacks %s:\n%s", want, log)
		}
	}
	// runs lists it, as what it is.
	list, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", cfg, "runs")
	if err != nil || !strings.Contains(list, "unlocked") || !strings.Contains(list, "alice") || !strings.Contains(list, "CHG-9") {
		t.Errorf("runs: %v\n%s", err, list)
	}
	// Nothing locked: said, and no line is written.
	us.held = ""
	out, _, err = rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship", "--unlock", "--reason", "again")
	if err != nil || !strings.Contains(out, "isn't locked") || strings.Count(unlockLog(t, state), `"run":"unlocked"`) != 1 {
		t.Errorf("nothing locked: %v, %q", err, out)
	}
}

func TestUnlockNeedsAReasonAndStandsAlone(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	us := withUnlockStore(t, "bob")
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, `{"targets": {"prod": {}}}`)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--unlock"}, "needs --reason"},
		{[]string{"--unlock", "--reason", " "}, "needs --reason"},
		{[]string{"--unlock", "--reason", "x", "--dry-run"}, "stands alone"},
		{[]string{"--unlock", "--reason", "x", "--resume"}, "stands alone"},
		{[]string{"--unlock", "--reason", "x", "--revert", "abc"}, "stands alone"},
		{[]string{"--unlock", "--reason", "x", "--undo-on-failure"}, "stands alone"},
		{[]string{"--unlock", "--reason", "x", "--outside-window"}, "stands alone"},
	} {
		_, _, err := rulesRun(t, rt, state, cfg, "alice", append([]string{"s", "r", "ship"}, tt.args...)...)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%v: exit %d, %v", tt.args, ExitCode(err), err)
		}
	}
	if us.unlocks != 0 {
		t.Errorf("%d locks were broken by a refused command", us.unlocks)
	}
}

// The target's rules say who may unlock, as they say who may run: someone who
// may not is refused, and the attempt is recorded.
func TestUnlockIsCoveredByTheRules(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	us := withUnlockStore(t, "bob")
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	_, _, err := rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship", "--unlock", "--reason", "x")
	wantCode(t, err, ExitNotAllowed, "carol")
	if us.unlocks != 0 {
		t.Errorf("err = %v, %d unlocks", err, us.unlocks)
	}
	if log := unlockLog(t, state); !strings.Contains(log, `"run":"refused"`) || !strings.Contains(log, "tried to unlock s r ship") {
		t.Errorf("the attempt isn't recorded:\n%s", log)
	}
	if _, _, err := rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship", "--unlock", "--reason", "x"); err != nil || us.unlocks != 1 {
		t.Errorf("alice may run it, so may unlock it: %v, %d", err, us.unlocks)
	}
}

// A local state directory has no locks to break.
func TestUnlockOfALocalStore(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, `{"targets": {"prod": {}}}`)
	_, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship", "--unlock", "--reason", "x")
	wantCode(t, err, ExitUsage, "nothing to unlock")
}

var (
	registerTestStore sync.Once
	testStoreOpen     store.Opener
)

// The targets file names the store, and --state-dir still means a directory.
func TestStateStoreFromTheTargetsFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var gotSettings, gotWho string
	shared := t.TempDir()
	// A kind can be registered once per process, so under -count the test
	// registers it the first time and points it at this run's variables.
	registerTestStore.Do(func() {
		store.Register("zoidbergtest", func(ctx context.Context, settings []byte, who string) (store.Store, error) {
			return testStoreOpen(ctx, settings, who)
		})
	})
	testStoreOpen = func(_ context.Context, settings []byte, who string) (store.Store, error) {
		gotSettings, gotWho = string(settings), who
		return store.Local(shared), nil
	}
	as(t, "alice")
	rt := newRuleTool()
	cfg := writeConfig(t, `{"state": {"zoidbergtest": {"bucket": "b"}}, "targets": {"prod": {}}}`)
	local := t.TempDir()
	// With no --state-dir the named store is used, and told who we are.
	if _, errOut, err := executeNoState(t, rt, cfg, "--target", "prod", "s", "r", "ship"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if gotSettings != `{"bucket": "b"}` || !strings.HasPrefix(gotWho, "alice@") || !strings.Contains(gotWho, "(process ") {
		t.Errorf("settings %q, who %q", gotSettings, gotWho)
	}
	if _, err := os.Stat(filepath.Join(shared, "s", "r", "ship", "target-prod", "audit.jsonl")); err != nil {
		t.Errorf("the run isn't in the named store: %v", err)
	}
	// --state-dir is a directory, whatever the file says, and the tool says so.
	_, errOut, err := execute(t.Context(), local, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, "warning: --state-dir is given") || !strings.Contains(errOut, "zoidbergtest") || strings.Count(errOut, "warning: --state-dir") != 1 {
		t.Errorf("no warning, or too many:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(local, "s", "r", "ship", "target-prod", "audit.jsonl")); err != nil {
		t.Errorf("--state-dir was not used: %v", err)
	}
	// A kind this tool wasn't built with, two stores, and a file that isn't JSON
	// are all said, not guessed around.
	for _, tt := range []struct{ file, want string }{
		{`{"state": {"nosuchstore": {}}, "targets": {}}`, "wasn't built with"},
		{`{"state": {"zoidbergtest": {}, "other": {}}, "targets": {}}`, "name one store"},
		{`{"state": {"zoidbergtest": {}`, "targets"},
	} {
		_, _, err := executeNoState(t, rt, writeConfig(t, tt.file), "runs")
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.file, err, tt.want)
		}
	}
}

// executeNoState runs the tool with no --state-dir, which executeNoState's
// sibling always passes.
func executeNoState(t *testing.T, rt *ruleTool, cfg string, args ...string) (string, string, error) {
	t.Helper()
	root := New("tool", rt.systems()...)
	var out, errOut strings.Builder
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{"--config", cfg}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}
