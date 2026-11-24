package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// brokenStep's check fails, as a host that is down does.
type brokenStep struct{ name string }

func (b *brokenStep) Name() string { return b.name }
func (b *brokenStep) Check(context.Context, *engine.Env) (bool, error) {
	return false, errors.New("host is down")
}
func (b *brokenStep) Apply(context.Context, *engine.Env) error { return errors.New("not reached") }

// check runs the tool's check command with the state in dir, and returns
// stdout and stderr apart.
func check(t *testing.T, dir string, systems []System, args ...string) (out, errOut string, err error) {
	t.Helper()
	root := New("tool", systems...)
	var o, e bytes.Buffer
	root.SetOut(&o)
	root.SetErr(&e)
	root.SetArgs(append([]string{"--state-dir", dir, "check"}, args...))
	err = root.ExecuteContext(t.Context())
	return o.String(), e.String(), err
}

// checkTree has an action that is in place, one that would change, and
// one whose check fails, in different resources.
func checkTree(drifted, broken bool) []System {
	steps := func(s ...engine.Step) []engine.Step { return s }
	var acts []Action
	acts = append(acts, Action{Name: "ok", Steps: steps(&fakeStep{name: "a", done: true}, &fakeStep{name: "b", done: true})})
	if drifted {
		acts = append(acts, Action{Name: "drift", Steps: steps(&fakeStep{name: "c", done: true}, &fakeStep{name: "d"}, &fakeStep{name: "e"})})
	}
	if broken {
		acts = append(acts, Action{Name: "down", Steps: steps(&brokenStep{name: "f"})})
	}
	return []System{
		{Name: "s", Resources: []Resource{{Name: "r", Actions: acts}}},
		{Name: "t", Resources: []Resource{{Name: "u", Actions: []Action{{Name: "ok", Steps: steps(&fakeStep{name: "g", done: true})}}}}},
	}
}

func wantExit(t *testing.T, err error, want int) {
	t.Helper()
	if got := ExitCode(err); got != want {
		t.Errorf("exit code %d (%v), want %d", got, err, want)
	}
}

func TestCheckAllInPlace(t *testing.T) {
	dir := t.TempDir()
	out, _, err := check(t, dir, checkTree(false, false))
	wantExit(t, err, 0)
	for _, want := range []string{"s r ok", "in place", "t u ok", "2 actions: 2 in place, 0 would change, 0 couldn't be checked, 0 not checked"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCheckDrift(t *testing.T) {
	out, errOut, err := check(t, t.TempDir(), checkTree(true, false))
	wantExit(t, err, ExitWouldChange)
	if !strings.Contains(out, "s r drift  would change: d, e") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(out, "3 actions: 2 in place, 1 would change") || !strings.Contains(errOut, "1 action would change something") {
		t.Errorf("output:\n%s\nstderr:\n%s", out, errOut)
	}
}

func TestCheckCouldNot(t *testing.T) {
	// One action's failure doesn't stop the others, and is not drift.
	out, errOut, err := check(t, t.TempDir(), checkTree(false, true))
	wantExit(t, err, ExitCouldntCheck)
	if !strings.Contains(out, "s r down  could not check: step \"f\": check: host is down") || !strings.Contains(out, "t u ok") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.Contains(errOut, "1 action couldn't be checked") {
		t.Errorf("stderr:\n%s", errOut)
	}
	// With drift too, the code is the one for an incomplete report, and
	// the drift is still printed.
	out, _, err = check(t, t.TempDir(), checkTree(true, true))
	wantExit(t, err, ExitCouldntCheck)
	if !strings.Contains(out, "would change: d, e") || !strings.Contains(out, "could not check") {
		t.Errorf("output:\n%s", out)
	}
}

func TestCheckWritesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	for _, tree := range [][]System{checkTree(true, true), checkTree(false, false)} {
		check(t, dir, tree)
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			entries, _ := os.ReadDir(dir)
			t.Errorf("check left %v in the state directory (err %v)", entries, err)
		}
	}
}

func TestCheckSteps(t *testing.T) {
	// Manual steps and gates that would ask are reported, not counted.
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: []engine.Step{
		&fakeStep{name: "x", done: true},
		&engine.Manual{StepName: "rack", Instruction: "plug it in"},
		&engine.Gate{StepName: "go", Summary: "really?"},
	}}}}}}}
	out, _, err := check(t, t.TempDir(), systems)
	wantExit(t, err, 0)
	if !strings.Contains(out, "in place (a person would do rack, go)") {
		t.Errorf("output:\n%s", out)
	}
}

const checkTargets = `{
  "targets": {
    "prod": {"settings": {"host": "db.prod"}},
    "other": {"settings": {"host": "db.other"}},
    "bad": {"settings": {"host": "h", "count": "two"}},
    "empty": {}
  }
}`

// paramAction needs --host, and its step is in place only for db.prod.
func paramAction(built *[]Values) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "a",
		Params: []Param{{Name: "host", Required: true}, {Name: "count", Type: Int, Default: "1"}},
		Build: func(v Values) ([]engine.Step, error) {
			*built = append(*built, v)
			return []engine.Step{&fakeStep{name: "x", done: v["host"] == "db.prod"}}, nil
		},
	}}}}}}
}

func TestCheckParamsFromTarget(t *testing.T) {
	cfg := writeConfig(t, checkTargets)
	var built []Values
	out, _, err := check(t, t.TempDir(), paramAction(&built), "--config", cfg, "--target", "prod")
	wantExit(t, err, 0)
	if len(built) != 1 || built[0].String() != (Values{"host": "db.prod", "count": "1"}).String() {
		t.Errorf("Build got %v", built)
	}
	if !strings.Contains(out, "on target prod") || !strings.Contains(out, "s r a  in place") {
		t.Errorf("output:\n%s", out)
	}
	// Another target's value gives another answer.
	out, _, err = check(t, t.TempDir(), paramAction(&built), "--config", cfg, "--target", "other")
	wantExit(t, err, ExitWouldChange)
	if !strings.Contains(out, "would change: x") {
		t.Errorf("output:\n%s", out)
	}
}

func TestCheckNeedsValue(t *testing.T) {
	cfg := writeConfig(t, checkTargets)
	var built []Values
	for _, args := range [][]string{nil, {"--config", cfg, "--target", "empty"}} {
		// Not being able to fill a value isn't a failure of the action,
		// so next to an action that was checked it leaves the code alone.
		systems := append(paramAction(&built), checkTree(false, false)[1])
		out, _, err := check(t, t.TempDir(), systems, args...)
		wantExit(t, err, 0)
		if !strings.Contains(out, "not checked: needs --host") || !strings.Contains(out, "1 in place, 0 would change, 0 couldn't be checked, 1 not checked") {
			t.Errorf("%v output:\n%s", args, out)
		}
		// With nothing checked at all, a script mustn't pass.
		out, errOut, err := check(t, t.TempDir(), paramAction(&built), args...)
		wantExit(t, err, ExitCouldntCheck)
		hint := "give --target"
		if len(args) > 0 {
			hint = "set them in target empty"
		}
		if !strings.Contains(out, "1 not checked") || !strings.Contains(errOut, "nothing was checked") || !strings.Contains(errOut, hint) {
			t.Errorf("%v output:\n%s\n%s", args, out, errOut)
		}
	}
	if len(built) != 0 {
		t.Errorf("Build ran for an action that couldn't be checked: %v", built)
	}
	// A value the target gives that is wrong can't be checked: a failure.
	out, _, err := check(t, t.TempDir(), paramAction(&built), "--config", cfg, "--target", "bad")
	wantExit(t, err, ExitCouldntCheck)
	if !strings.Contains(out, "could not check: target bad:") {
		t.Errorf("output:\n%s", out)
	}
}

func TestCheckBuildError(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "a", Build: func(Values) ([]engine.Step, error) { return nil, errors.New("no such release") }},
		{Name: "b", Steps: []engine.Step{&fakeStep{name: "x", done: true}}},
	}}}}}
	out, _, err := check(t, t.TempDir(), systems)
	wantExit(t, err, ExitCouldntCheck)
	if !strings.Contains(out, "could not check: no such release") || !strings.Contains(out, "s r b  in place") {
		t.Errorf("output:\n%s", out)
	}
}

func TestCheckJSON(t *testing.T) {
	out, _, err := check(t, t.TempDir(), checkTree(true, true), "--output", "json")
	wantExit(t, err, ExitCouldntCheck)
	var got []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		got = append(got, m)
	}
	if len(got) != 4 {
		t.Fatalf("%d objects, want one per action:\n%s", len(got), out)
	}
	want := []struct{ action, status string }{{"s r ok", "in-place"}, {"s r drift", "would-change"}, {"s r down", "could-not-check"}, {"t u ok", "in-place"}}
	for i, w := range want {
		if got[i]["action"] != w.action || got[i]["status"] != w.status {
			t.Errorf("object %d = %v, want %v", i, got[i], w)
		}
	}
	steps, _ := got[1]["steps"].([]any)
	first, _ := steps[0].(map[string]any)
	if len(steps) != 2 || first["step"] != "d" || first["result"] != "would-apply" {
		t.Errorf("drift steps = %v", got[1]["steps"])
	}
	if !strings.Contains(got[2]["error"].(string), "host is down") {
		t.Errorf("down error = %v", got[2]["error"])
	}
	if _, ok := got[0]["steps"]; ok {
		t.Errorf("an action in place has steps: %v", got[0])
	}
}

func TestCheckNarrowing(t *testing.T) {
	for _, tt := range []struct {
		action string
		want   int
	}{{"s", 2}, {"s r", 2}, {"s r drift", 1}, {"t", 1}, {"t u ok", 1}} {
		out, _, err := check(t, t.TempDir(), checkTree(true, false), "--action", tt.action)
		if got := strings.Count(out, "\n") - 1; got != tt.want {
			t.Errorf("--action %q checked %d actions, want %d:\n%s", tt.action, got, tt.want, out)
		}
		_ = err
	}
	// A prefix that isn't a whole word matches nothing, and says so.
	_, _, err := check(t, t.TempDir(), checkTree(true, false), "--action", "s r dri")
	wantExit(t, err, ExitUsage)
	if err == nil || !strings.Contains(err.Error(), "matches no action") {
		t.Errorf("err = %v", err)
	}
	_, _, err = check(t, t.TempDir(), checkTree(true, false), "--output", "yaml")
	wantExit(t, err, ExitUsage)
}

func TestCheckRunInProgress(t *testing.T) {
	dir := t.TempDir()
	tree := checkTree(false, false)
	// A run holds the action's lock while it works.
	lock, err := engine.LockState(filepath.Join(dir, "s", "r", "ok", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := check(t, dir, tree)
	wantExit(t, err, ExitCouldntCheck)
	if !strings.Contains(out, "s r ok  could not check: a run is in progress") || !strings.Contains(out, "t u ok  in place") {
		t.Errorf("output:\n%s", out)
	}
	// The check let the lock go, and took none that lasts.
	lock.Close()
	out, _, err = check(t, dir, tree)
	wantExit(t, err, 0)
	if !strings.Contains(out, "s r ok  in place") {
		t.Errorf("output:\n%s", out)
	}
	if l, err := engine.LockState(filepath.Join(dir, "s", "r", "ok", "state.json")); err != nil {
		t.Errorf("a check left the lock held: %v", err)
	} else {
		l.Close()
	}
}

func TestCheckLeavesNoRun(t *testing.T) {
	dir := t.TempDir()
	systems := checkTree(true, false)
	check(t, dir, systems)
	out, _, err := history(t, dir, new(bool), "runs", "--limit", "0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "s r") {
		t.Errorf("runs lists a check:\n%s", out)
	}
}

func TestCheckLockHeldBriefly(t *testing.T) {
	// Another check, or a clean, holds the lock for an instant: that is
	// not a run in progress.
	dir := t.TempDir()
	path := filepath.Join(dir, "s", "r", "ok", "state.json")
	lock, err := engine.LockState(path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		lock.Close()
	}()
	out, _, err := check(t, dir, checkTree(false, false), "--action", "s r ok")
	wantExit(t, err, 0)
	if !strings.Contains(out, "s r ok  in place") {
		t.Errorf("output:\n%s", out)
	}
}

// TestCheckNeverCollides runs checks side by side, and then beside runs. A
// check holds the lock for an instant; neither another check nor a run may
// take that for a run in progress. (A check that comes while a run really
// works is rightly told so.)
func TestCheckNeverCollides(t *testing.T) {
	n := 150
	if testing.Short() {
		n = 20
	}
	dir := t.TempDir()
	if _, err := run(t, dir, checkTree(false, false), "s", "r", "ok"); err != nil {
		t.Fatal(err)
	}
	checks := func(wg *sync.WaitGroup, allowRun bool) {
		for range 4 {
			wg.Go(func() {
				for range n {
					out, _, err := check(t, dir, checkTree(false, false), "--action", "s r ok")
					if err != nil && !(allowRun && strings.Contains(out, "a run is in progress")) {
						t.Errorf("check: %v\n%s", err, out)
						return
					}
				}
			})
		}
	}
	var wg sync.WaitGroup
	checks(&wg, false)
	wg.Wait()

	checks(&wg, true)
	wg.Go(func() {
		for range n {
			if out, err := run(t, dir, checkTree(false, false), "s", "r", "ok"); err != nil {
				t.Errorf("run: %v\n%s", err, out)
				return
			}
		}
	})
	wg.Wait()
}
