package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const recoveryTargets = `{"targets": {
  "t":  {"recovery_time": {"s r deploy": "30m"}},
  "t2": {"recovery_time": {"s r deploy": "10m"}},
  "u":  {}
}}`

// clock makes the time of the run's lines a time the test moves: a step that takes
// d moves it by d.
type recClock struct{ at time.Time }

func newRecClock(t *testing.T) *recClock {
	c := &recClock{at: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
	old := now
	now = func() time.Time { return c.at }
	t.Cleanup(func() { now = old })
	return c
}

func (c *recClock) take(d time.Duration) func() { return func() { c.at = c.at.Add(d) } }

func recoveryRuns(t *testing.T, dir, cfg string, rt *reasonTool, args ...string) []runInfo {
	t.Helper()
	out, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "runs", "--output", "json"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	var runs []runInfo
	for line := range strings.Lines(out) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	return runs
}

// A run of an action the target gives a recovery time is measured from its first start to
// its final end and judged within or over; its result stays ok.
func TestRecoveryWithinAndOver(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	for _, tc := range []struct {
		took time.Duration
		want string
		text string
	}{
		{22 * time.Minute, "within", "ok in 22m0s (target 30m)"},
		{30 * time.Minute, "within", "ok in 30m0s (target 30m)"}, // exactly the time is within
		{41 * time.Minute, "over", "ok in 41m0s (over target 30m)"},
	} {
		clock, dir, rt := newRecClock(t), t.TempDir(), newReasonTool()
		rt.second.onApply = clock.take(tc.took)
		if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy"); err != nil {
			t.Fatal(err)
		}
		runs := recoveryRuns(t, dir, cfg, rt, "--result", "ok") // the result is still exactly ok
		if len(runs) != 1 || runs[0].Recovery != tc.want || runs[0].RecoveryTime != "30m" || runs[0].ElapsedSeconds != tc.took.Seconds() || runs[0].Result != "ok" {
			t.Fatalf("%v: %+v", tc.took, runs)
		}
		list, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs")
		if !strings.Contains(list, tc.text) {
			t.Errorf("%v: runs lacks %q:\n%s", tc.took, tc.text, list)
		}
		id := runs[0].ID
		show, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", id)
		if want := tc.took.String() + ", " + tc.want + " the recovery time of 30m\n"; !strings.Contains(show, want) {
			t.Errorf("runs show lacks %q:\n%s", want, show)
		}
		md, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", id, "--output", "markdown")
		if want := "| Recovery | " + tc.took.String() + ", " + tc.want + " the recovery time of 30m |"; !strings.Contains(md, want) {
			t.Errorf("the change record lacks %q:\n%s", want, md)
		}
	}
}

// A target with no recovery time for the action, an action not listed, and a run that didn't end ok
// are as they were, or not judged.
func TestRecoveryNotJudged(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	clock, dir, rt := newRecClock(t), t.TempDir(), newReasonTool()
	rt.second.onApply = clock.take(5 * time.Minute)
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "u", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	runs := recoveryRuns(t, dir, cfg, rt)
	if len(runs) != 1 || runs[0].RecoveryTime != "" || runs[0].Recovery != "" || runs[0].ElapsedSeconds != 0 {
		t.Errorf("a target with none: %+v", runs)
	}
	list, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs")
	show, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", runs[0].ID)
	if strings.Contains(list, "target") || strings.Contains(show, "recovery") {
		t.Errorf("a run with no recovery time shows one:\n%s\n%s", list, show)
	}

	// A run that failed shows its time so far and is not judged.
	clock2, dir2, rt2 := newRecClock(t), t.TempDir(), newReasonTool()
	rt2.second.onApply = clock2.take(5 * time.Minute)
	rt2.second.applyErr = errors.New("boom")
	if _, _, err := execute(t.Context(), dir2, rt2.systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy"); ExitCode(err) != ExitFailed {
		t.Fatal(err)
	}
	runs = recoveryRuns(t, dir2, cfg, rt2)
	if len(runs) != 1 || runs[0].Recovery != "" || runs[0].RecoveryTime != "30m" || runs[0].ElapsedSeconds != 300 {
		t.Fatalf("a failed run: %+v", runs)
	}
	show, _, _ = execute(t.Context(), dir2, rt2.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", runs[0].ID)
	if !strings.Contains(show, "5m0s so far, not judged against the recovery time of 30m") {
		t.Errorf("runs show:\n%s", show)
	}
	if list, _, _ := execute(t.Context(), dir2, rt2.systems(), strings.NewReader(""), "--config", cfg, "runs"); strings.Contains(list, "in 5m") {
		t.Errorf("a failed run is judged in the list:\n%s", list)
	}

	// A dry run is not recorded or measured.
	if _, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy", "--dry-run", "--output", "json"); err != nil {
		t.Fatal(err)
	}
	if got := recoveryTime(&target{RecoveryTime: map[string]string{"s r deploy": "30m"}}, []string{"s", "r", "deploy"}, true); got != "" {
		t.Errorf("a dry run has %q", got)
	}
}

// A resume belongs to the run it continues: the time runs from the first start, and the
// objective is the first start line's, not the file's of the day of the resume.
func TestRecoveryOfAResumedRun(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	clock, dir, rt := newRecClock(t), t.TempDir(), newReasonTool()
	rt.second.onApply = clock.take(10 * time.Minute)
	rt.second.applyErr = errors.New("boom")
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy"); ExitCode(err) != ExitFailed {
		t.Fatal(err)
	}
	// The file is edited before the resume: a longer objective doesn't move the goalposts.
	if err := os.WriteFile(cfg, []byte(strings.Replace(recoveryTargets, `"s r deploy": "30m"`, `"s r deploy": "2h"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	clock.take(40 * time.Minute)() // the night between the attempts
	rt.second.applyErr = nil
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy", "--resume"); err != nil {
		t.Fatal(err)
	}
	runs := recoveryRuns(t, dir, cfg, rt)
	if len(runs) != 1 || runs[0].RecoveryTime != "30m" || runs[0].Recovery != "over" || runs[0].ElapsedSeconds != (60*time.Minute).Seconds() {
		t.Errorf("a resumed run: %+v", runs)
	}
}

// A fleet judges each target's run by its own entry; the file refuses what can't mean a recovery time.
func TestRecoveryFleetAndFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	clock, dir, rt := newRecClock(t), t.TempDir(), newReasonTool()
	rt.second.onApply = clock.take(22 * time.Minute)
	// Each target's run builds its own steps, so each one takes the time.
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "host"}, {Name: "dsn"}, {Name: "name"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{&fakeStep{name: "first", onApply: clock.take(22 * time.Minute)}}, nil
		},
	}}}}}}
	if _, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--config", cfg, "--targets", "t,t2", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range recoveryRuns(t, dir, cfg, rt) {
		got[r.Target] = r.Recovery
	}
	if got["t"] != "within" || got["t2"] != "over" {
		t.Errorf("a fleet: %v", got)
	}
	for body, want := range map[string]string{
		`{"s r deplo": "30m"}`:   `recovery_time: no action is called "s r deplo"`,
		`{"s r": "30m"}`:         `no action is called "s r"`,
		`{"s r deploy": "soon"}`: `not a length of time between a second and 90 days`,
		`{"s r deploy": "0s"}`:   `not a length of time between a second and 90 days`,
		`{"s r deploy": "91d"}`:  `not a length of time between a second and 90 days`,
		`{"s r deploy": ""}`:     `not a length of time between a second and 90 days`,
	} {
		bad := writeConfig(t, `{"targets": {"t": {"recovery_time": `+body+`}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", bad, "--target", "t", "s", "r", "deploy")
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "target t: recovery_time") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: exit %d, %v", body, ExitCode(err), err)
		}
	}
}

// A revert of a listed action is not a recovery: it is recorded with no recovery time and
// not judged, while the run it undoes is.
func TestRecoveryOfARevertIsNone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	clock, dir := newRecClock(t), t.TempDir()
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "host"}, {Name: "dsn"}, {Name: "name"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.Undo(&fakeStep{name: "first", onApply: clock.take(5 * time.Minute)}, &fakeStep{name: "unfirst", onApply: clock.take(time.Minute)})}, nil
		},
	}}}}}}
	run := func(args ...string) string {
		t.Helper()
		out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), append([]string{"--config", cfg, "--target", "t"}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s%s", args, err, out, errOut)
		}
		return out
	}
	run("s", "r", "deploy")
	var id string
	for line := range strings.Lines(run("runs", "--output", "json")) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		id = r.ID
	}
	clock.take(time.Minute)()
	run("s", "r", "deploy", "--revert", id)
	var judged, undone int
	for line := range strings.Lines(run("runs", "--output", "json")) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Reverts != "" {
			undone++
			if r.RecoveryTime != "" || r.Recovery != "" || r.ElapsedSeconds != 0 || r.Result != "ok" {
				t.Errorf("a revert: %+v", r)
			}
		} else if r.Recovery == "within" {
			judged++
		}
	}
	if undone != 1 || judged != 1 {
		t.Errorf("%d reverts, %d judged runs", undone, judged)
	}
	if list := run("runs"); strings.Count(list, "(target 30m)") != 1 {
		t.Errorf("runs:\n%s", list)
	}
}

// The undo that --undo-on-failure makes is no more a recovery than --revert is: it has no
// recovery time, and the run that failed is not judged.
func TestRecoveryOfAnUndoOnFailureIsNone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, recoveryTargets)
	clock, dir := newRecClock(t), t.TempDir()
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "host"}, {Name: "dsn"}, {Name: "name"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{
				engine.Undo(&fakeStep{name: "first", onApply: clock.take(5 * time.Minute)}, &fakeStep{name: "unfirst", onApply: clock.take(time.Minute)}),
				&fakeStep{name: "second", applyErr: errors.New("boom")},
			}, nil
		},
	}}}}}}
	if _, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "deploy", "--undo-on-failure"); ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d: %v", ExitCode(err), err)
	}
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--config", cfg, "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var undone, failed int
	for line := range strings.Lines(out) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		switch {
		case r.Reverts != "":
			undone++
			if r.RecoveryTime != "" || r.Recovery != "" || r.ElapsedSeconds != 0 {
				t.Errorf("the undo: %+v", r)
			}
		default:
			failed++
			if r.Result != "failed" || r.RecoveryTime != "30m" || r.Recovery != "" {
				t.Errorf("the failed run: %+v", r)
			}
		}
	}
	if undone != 1 || failed != 1 {
		t.Errorf("%d undos, %d failed runs:\n%s", undone, failed, out)
	}
}

// The undo a rehearsal makes after its run is no recovery either: the rehearsal's forward run
// is judged (it is the cheapest drill), its undo has no recovery time.
func TestRecoveryOfARehearsalsUndoIsNone(t *testing.T) {
	c := newRehCtx(t)
	c.cfg = writeConfig(t, `{"targets": {"prod": {"production": true, "settings": {"host": "db.prod"}}, "stg": {"settings": {"host": "db.stg"}, "recovery_time": {"s r undoable": "30m"}}}}`)
	if o := c.rehearse("stg", "--action", "s r undoable"); o.status("undoable") != rehearsedOK || !o.rows["s r undoable"].Reverted {
		t.Fatalf("%+v err %v stderr %s", o.rows, o.err, o.stderr)
	}
	out, _, err := c.run("--target", "stg", "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var forward, undone int
	for line := range strings.Lines(out) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Reverts != "" {
			undone++
			if r.RecoveryTime != "" || r.Recovery != "" {
				t.Errorf("the undo: %+v", r)
			}
		} else {
			forward++
			if r.RecoveryTime != "30m" || r.Recovery != "within" {
				t.Errorf("the rehearsal's run: %+v", r)
			}
		}
	}
	if forward != 1 || undone != 1 {
		t.Errorf("%d runs, %d undos", forward, undone)
	}
}
