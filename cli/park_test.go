package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	whoami "github.com/TheLoomLabs/zoidberg/internal/who"
)

// parkTool is `s r soak`: before, a wait of a day, after.
type parkTool struct{ before, after *fakeStep }

func newParkTool() *parkTool {
	return &parkTool{before: &fakeStep{name: "lower"}, after: &fakeStep{name: "cut-over"}}
}

func (p *parkTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "soak",
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{p.before, engine.WaitFor("soak", 24*time.Hour), p.after}, nil
		},
	}}}}}}
}

const parkConfig = `{"targets": {
  "prod": {},
  "night": {"windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "UTC"}]}
}}`

// A run parks, a resume before it is due says so, one after goes on: the
// exit codes and the words are for a cron line to read.
func TestParkAndResume(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg, tool := t.TempDir(), writeConfig(t, parkConfig), newParkTool()
	run := func(who string, args ...string) (string, string, error) {
		t.Helper()
		as(t, who)
		asUser(t, who)
		return execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	out, _, err := run("alice", "s", "r", "soak")
	if ExitCode(err) != ExitParked || !strings.Contains(err.Error(), `parked at step "soak" until Tue 2026-03-03 09:00 UTC`) || tool.after.applies != 0 {
		t.Fatalf("park: %v (exit %d)\n%s", err, ExitCode(err), out)
	}
	// Someone else resumes it too early: the same code, nothing runs.
	setClock(t, utcTime("2026-03-03 08:59"), "UTC")
	_, _, err = run("bob", "s", "r", "soak", "--resume")
	if ExitCode(err) != ExitParked || !strings.Contains(err.Error(), "nothing to do yet") || tool.after.applies != 0 {
		t.Fatalf("early: %v (exit %d)", err, ExitCode(err))
	}
	// A new run over it is refused, with the ways out.
	_, _, err = run("alice", "s", "r", "soak")
	if ExitCode(err) != ExitLocked || !strings.Contains(err.Error(), "--resume") || !strings.Contains(err.Error(), "--abandon") || !strings.Contains(err.Error(), "--revert ") {
		t.Fatalf("fresh: %v (exit %d)", err, ExitCode(err))
	}
	// Due: bob resumes it, and it goes on.
	setClock(t, utcTime("2026-03-03 09:00"), "UTC")
	if _, _, err = run("bob", "s", "r", "soak", "--resume"); err != nil {
		t.Fatal(err)
	}
	if tool.before.applies != 1 || tool.after.applies != 1 {
		t.Errorf("before ran %d times, after %d", tool.before.applies, tool.after.applies)
	}
	// The history says who parked it and who resumed it.
	out, _, err = run("alice", "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "parked_until") {
		t.Errorf("a finished run is not parked:\n%s", out)
	}
	id := runIDFromRuns(t, out)
	out, _, err = run("alice", "runs", "show", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"by alice", "by bob", "parked      soak until 2026-03-03 09:00:00 UTC", "resumed"} {
		if !strings.Contains(out, want) {
			t.Errorf("runs show lacks %q:\n%s", want, out)
		}
	}
}

func runIDFromRuns(t *testing.T, out string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, `"run_id":"`)
	id, _, ok2 := strings.Cut(rest, `"`)
	if !ok || !ok2 {
		t.Fatalf("no run in %s", out)
	}
	return id
}

// A resume is a start: a closed window refuses it (7), and the run stays parked.
func TestAResumeIsHeldToTheWindowAndStaysParked(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg, tool := t.TempDir(), writeConfig(t, parkConfig), newParkTool()
	run := func(args ...string) error {
		t.Helper()
		as(t, "alice")
		_, _, err := execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "night"}, args...)...)
		return err
	}
	setClock(t, utcTime("2026-03-02 23:00"), "UTC")
	if err := run("s", "r", "soak"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	// A day on at 11:00 the window is closed: refused as any resume is.
	setClock(t, utcTime("2026-03-03 11:00"), "UTC")
	if err := run("s", "r", "soak", "--resume"); ExitCode(err) != ExitOutsideWindow {
		t.Fatalf("outside the window: %v (exit %d)", err, ExitCode(err))
	}
	if tool.after.applies != 0 {
		t.Error("the step after the park ran")
	}
	// Still parked: in the window it goes on.
	setClock(t, utcTime("2026-03-03 23:30"), "UTC")
	if err := run("s", "r", "soak", "--resume"); err != nil {
		t.Fatalf("in the window: %v", err)
	}
}

// asUser makes the audit log's user the named one, as the engine reads it.
func asUser(t *testing.T, name string) {
	t.Helper()
	old := whoami.As
	whoami.As = func() string { return name }
	t.Cleanup(func() { whoami.As = old })
}

// --abandon ends a parked run: the history says who and why, it can't be
// resumed, and a new run starts clean.
func TestAbandonAParkedRun(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg, tool := t.TempDir(), writeConfig(t, parkConfig), newParkTool()
	run := func(who string, args ...string) (string, string, error) {
		t.Helper()
		as(t, who)
		asUser(t, who)
		return execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if _, _, err := run("alice", "s", "r", "soak"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	// It stands alone and needs a reason.
	if _, _, err := run("bob", "s", "r", "soak", "--abandon"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs --reason") {
		t.Errorf("no reason: %v", err)
	}
	if _, _, err := run("bob", "s", "r", "soak", "--abandon", "--resume", "--reason", "x"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "stands alone") {
		t.Errorf("with --resume: %v", err)
	}
	out, _, err := run("bob", "s", "r", "soak", "--abandon", "--reason", "CHG-9 called off")
	if err != nil || !strings.Contains(out, "abandoned the run of s r soak on prod, parked at step soak until 2026-03-03 09:00:00 UTC") {
		t.Fatalf("abandon: %v\n%s", err, out)
	}
	// Who and why are on the run's own lines; it is not resumable.
	out, _, err = run("alice", "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := runIDFromRuns(t, out)
	if !strings.Contains(out, `"result":"abandoned"`) || strings.Contains(out, `"resumable"`) {
		t.Errorf("runs:\n%s", out)
	}
	out, _, err = run("alice", "runs", "show", id)
	if err != nil || !strings.Contains(out, "abandoned by bob: CHG-9 called off") {
		t.Errorf("runs show: %v\n%s", err, out)
	}
	setClock(t, utcTime("2026-03-03 09:00"), "UTC")
	if _, _, err := run("alice", "s", "r", "soak", "--resume"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "abandoned") {
		t.Errorf("resume of an abandoned run: %v (exit %d)", err, ExitCode(err))
	}
	// A new run starts clean, and parks again.
	if _, _, err := run("alice", "s", "r", "soak"); ExitCode(err) != ExitParked {
		t.Errorf("a new run: %v", err)
	}
	// Nothing parked, nothing to abandon.
	setClock(t, utcTime("2026-03-04 09:00"), "UTC")
	if _, _, err := run("alice", "s", "r", "soak", "--resume"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("bob", "s", "r", "soak", "--abandon", "--reason", "again"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "no parked run") {
		t.Errorf("nothing parked: %v", err)
	}
}

// A plan guards starting one that went stale. An apply that parked started in
// time, and its plan showed the park: it resumes after the plan's expiry, and
// the history says so. An apply that is not parked keeps the expiry.
func TestAParkedApplyResumesPastThePlansExpiry(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, tool := t.TempDir(), newParkTool()
	cfg := writeConfig(t, `{"targets": {"gated": {"require_plan": true}}}`)
	plan := t.TempDir() + "/soak.plan"
	run := func(who string, args ...string) (string, string, error) {
		t.Helper()
		as(t, who)
		asUser(t, who)
		return execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if out, _, err := run("alice", "--target", "gated", "s", "r", "soak", "--plan", plan); err != nil || !strings.Contains(out, "would-park") {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	if _, _, err := run("bob", "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("alice", "apply", plan); ExitCode(err) != ExitParked {
		t.Fatalf("apply: %v (exit %d)", err, ExitCode(err))
	}
	// 25 hours on, past the 24-hour expiry and past the park's due time.
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	if _, _, err := run("alice", "apply", plan, "--resume"); err != nil {
		t.Fatalf("resume past the expiry: %v", err)
	}
	out, _, err := run("alice", "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	out, _, err = run("alice", "runs", "show", runIDFromRuns(t, out))
	if err != nil || !strings.Contains(out, "resumed past the plan's expiry") || !strings.Contains(out, "the run started in time") {
		t.Errorf("runs show: %v\n%s", err, out)
	}

	// An apply that failed rather than parked keeps the expiry.
	tool = newParkTool()
	tool.after.applyErr = errors.New("boom")
	state = t.TempDir()
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	plan2 := t.TempDir() + "/soak2.plan"
	if _, _, err := run("alice", "--target", "gated", "s", "r", "soak", "--plan", plan2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("bob", "plan", "approve", plan2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("alice", "apply", plan2); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	setClock(t, utcTime("2026-03-03 09:30"), "UTC") // due, inside the expiry: the step after fails
	if _, _, err := run("alice", "apply", plan2, "--resume"); ExitCode(err) != ExitFailed {
		t.Fatalf("fails: %v", err)
	}
	setClock(t, utcTime("2026-03-03 11:00"), "UTC")
	if _, _, err := run("alice", "apply", plan2, "--resume"); ExitCode(err) != ExitPlanRefused || !strings.Contains(err.Error(), "expired") {
		t.Errorf("an apply that is not parked: %v (exit %d)", err, ExitCode(err))
	}
}

// The JSON events say a step parked the run, and when it is due; the end event's
// result is parked, with exit code 12. A dry run says it would park.
func TestParkInJSONEventsAndADryRun(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg, tool := t.TempDir(), writeConfig(t, parkConfig), newParkTool()
	run := func(args ...string) (string, string, error) {
		t.Helper()
		as(t, "alice")
		return execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	out, _, err := run("s", "r", "soak", "--dry-run")
	if err != nil || !strings.Contains(out, "would-park") || !strings.Contains(out, "would park until Tue 2026-03-03 09:00 UTC") || tool.before.applies != 0 {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	out, _, err = run("s", "r", "soak", "--output", "json")
	if ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	for _, want := range []string{`"event":"step","step":"soak","result":"parked","due":"2026-03-03T09:00:00Z"`, `"event":"end","result":"parked","exit_code":12`} {
		if !strings.Contains(out, want) {
			t.Errorf("events lack %s:\n%s", want, out)
		}
	}
	// The change record of a parked run says so.
	out, _, err = run("runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"result":"parked"`) || !strings.Contains(out, `"parked_until":"2026-03-03T09:00:00Z"`) || !strings.Contains(out, `"parked_at":"soak"`) {
		t.Errorf("runs:\n%s", out)
	}
	md, _, err := run("runs", "show", runIDFromRuns(t, out), "--output", "markdown")
	if err != nil || !strings.Contains(md, "parked") {
		t.Errorf("change record: %v\n%s", err, md)
	}
}

// A target's webhook hears the park as the end of the run, and when it is due.
func TestTheWebhookHearsThePark(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK"}}}`)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	as(t, "alice")
	_, _, err := execute(t.Context(), t.TempDir(), newParkTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "soak")
	if ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	msgs := hook.got()
	if len(msgs) != 2 || msgs[1].Event != "end" || msgs[1].Result != "parked" || !strings.Contains(msgs[1].Text, "parked at soak until Tue 2026-03-03 09:00 UTC") {
		t.Errorf("webhook: %+v", msgs)
	}
}

// A new run over a parked one is refused, and the refusal's own advice works:
// --revert of the parked run ends the park (on its lines) and undoes what it
// changed; the too-early resumes leave no trail.
func TestTheAdviceOfTheRefusalWorks(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg := t.TempDir(), writeConfig(t, parkConfig)
	undone := &fakeStep{name: "un-lower", done: false}
	tool := newParkTool()
	sys := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "soak",
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.Undo(tool.before, undone), engine.WaitFor("soak", 24*time.Hour), tool.after}, nil
		},
	}}}}}}
	run := func(who string, args ...string) (string, string, error) {
		t.Helper()
		as(t, who)
		asUser(t, who)
		return execute(t.Context(), state, sys, strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if _, _, err := run("alice", "s", "r", "soak"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	out, _, _ := run("alice", "runs", "--output", "json")
	id := runIDFromRuns(t, out)
	// Too early, three times: nothing is written.
	linesBefore := countLines(t, state)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	for range 3 {
		if _, _, err := run("bob", "s", "r", "soak", "--resume"); ExitCode(err) != ExitParked {
			t.Fatal(err)
		}
	}
	if got := countLines(t, state); got != linesBefore {
		t.Errorf("too-early resumes wrote %d lines", got-linesBefore)
	}
	// The refusal names a command; that command works.
	_, _, err := run("alice", "s", "r", "soak")
	if ExitCode(err) != ExitLocked || !strings.Contains(err.Error(), "--revert "+short(id)) {
		t.Fatalf("fresh: %v", err)
	}
	out, errOut, err := run("alice", "s", "r", "soak", "--revert", short(id), "--reason", "CHG-5 undo the soak")
	if err != nil || undone.applies != 1 || !strings.Contains(out+errOut, "this revert has ended the park") {
		t.Fatalf("revert: %v (undo ran %d times)\n%s%s", err, undone.applies, out, errOut)
	}
	show, _, err := run("alice", "runs", "show", id)
	if err != nil || !strings.Contains(show, "abandoned by alice (by --revert): CHG-5 undo the soak") {
		t.Errorf("runs show: %v\n%s", err, show)
	}
	// And a resume of what was parked is refused: it was ended.
	setClock(t, utcTime("2026-03-03 09:00"), "UTC")
	if _, _, err := run("alice", "s", "r", "soak", "--resume"); ExitCode(err) == 0 {
		t.Errorf("resume after the revert: %v", err)
	}
	// runs show of the parked run has one resume at most, and none of the too-early ones.
	if strings.Contains(show, "by bob") {
		t.Errorf("a too-early resume is in the history:\n%s", show)
	}
}

// countLines is how many lines the audit logs under dir hold.
func countLines(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, "audit.jsonl") {
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			n += strings.Count(string(b), "\n")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A composed process parks and resumes through the inner wait: an action that
// uses one with a wait keeps what it promises.
func TestAComposedProcessParksThroughTheInnerWait(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg := t.TempDir(), writeConfig(t, parkConfig)
	pre, innerPost, post := &fakeStep{name: "pre"}, &fakeStep{name: "inner-post"}, &fakeStep{name: "post"}
	inner := Use{Path: "w r inner", Action: func() Action {
		return Action{Name: "inner", Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.WaitFor("cool", 24*time.Hour), innerPost}, nil
		}}
	}}
	sys := []System{{Name: "w", Resources: []Resource{{Name: "r", Actions: []Action{
		inner.Action(),
		{Name: "outer", Uses: []Use{inner}, Build: func(v Values) ([]engine.Step, error) {
			in, err := inner.Steps(v, "x", Values{})
			if err != nil {
				return nil, err
			}
			return append(append([]engine.Step{pre}, in...), post), nil
		}},
	}}}}}
	run := func(args ...string) (string, string, error) {
		t.Helper()
		as(t, "alice")
		return execute(t.Context(), state, sys, strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	out, _, err := run("w", "r", "outer", "--dry-run")
	if err != nil || !strings.Contains(out, "would-park") {
		t.Errorf("dry run: %v\n%s", err, out)
	}
	if _, _, err := run("w", "r", "outer"); ExitCode(err) != ExitParked || !strings.Contains(err.Error(), `parked at step "x/cool"`) || innerPost.applies != 0 || post.applies != 0 {
		t.Fatalf("outer: %v (exit %d), inner-post ran %d, post %d", err, ExitCode(err), innerPost.applies, post.applies)
	}
	setClock(t, utcTime("2026-03-02 12:00"), "UTC")
	if _, _, err := run("w", "r", "outer", "--resume"); ExitCode(err) != ExitParked {
		t.Fatalf("early: %v", err)
	}
	setClock(t, utcTime("2026-03-03 09:00"), "UTC")
	if _, _, err := run("w", "r", "outer", "--resume"); err != nil || innerPost.applies != 1 || post.applies != 1 {
		t.Fatalf("due: %v, inner-post ran %d, post %d", err, innerPost.applies, post.applies)
	}
}

// Abandoned in the second the run parked, the history still reads in order and
// the run is no longer parked; the words of a resume after it name no path.
func TestAbandonInTheSameSecondAndWhatAResumeAfterSays(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg, tool := t.TempDir(), writeConfig(t, parkConfig), newParkTool()
	run := func(args ...string) (string, string, error) {
		t.Helper()
		as(t, "alice")
		return execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	// A clock with a fraction of a second: the park and the abandon are in one second.
	setClock(t, utcTime("2026-03-02 09:00").Add(100*time.Millisecond), "UTC")
	if _, _, err := run("s", "r", "soak"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	setClock(t, utcTime("2026-03-02 09:00").Add(600*time.Millisecond), "UTC")
	if _, _, err := run("s", "r", "soak", "--abandon", "--reason", "no"); err != nil {
		t.Fatal(err)
	}
	out, _, err := run("runs", "--output", "json")
	if err != nil || !strings.Contains(out, `"result":"abandoned"`) || strings.Contains(out, "parked_until") {
		t.Errorf("runs: %v\n%s", err, out)
	}
	_, _, err = run("s", "r", "soak", "--resume")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "was abandoned, so there is nothing to resume; run without --resume to start over") || strings.Contains(err.Error(), state) || strings.Contains(err.Error(), "/") {
		t.Errorf("a resume after it: %v", err)
	}
}

// A fleet whose targets all park is not a fleet that failed: it says parked, and
// how to go on.
func TestAFleetOfParkedTargetsSaysParked(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, tool := t.TempDir(), newParkTool()
	cfg := writeConfig(t, `{"targets": {"web-1": {}, "web-2": {}, "web-3": {}}}`)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	as(t, "alice")
	out, _, err := execute(t.Context(), state, tool.systems(), strings.NewReader(""), "--config", cfg, "s", "r", "soak", "--targets", "web-*")
	if ExitCode(err) != ExitParked || !strings.Contains(err.Error(), "3 of 3 targets are parked") || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("%v (exit %d)", err, ExitCode(err))
	}
	if !strings.Contains(out, "0 of 3 targets succeeded (3 parked)") || strings.Contains(out, "failed") {
		t.Errorf("the summary:\n%s", out)
	}
	out, _, err = execute(t.Context(), t.TempDir(), tool.systems(), strings.NewReader(""), "--config", cfg, "s", "r", "soak", "--targets", "web-*", "--output", "json")
	if ExitCode(err) != ExitParked || !strings.Contains(out, `"parked":3`) || !strings.Contains(out, `"failed":0`) {
		t.Errorf("the fleet event: %v\n%s", err, out)
	}
}

// A revert that the target's gate declines leaves the run parked and resumable:
// the park ends only when the revert goes on past the gate.
func TestARevertDeclinedAtTheGateLeavesTheRunParked(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, cfg := t.TempDir(), writeConfig(t, `{"targets": {"prod": {"confirm": true}}}`)
	undone, tool := &fakeStep{name: "un-lower"}, newParkTool()
	sys := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "soak",
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.Undo(tool.before, undone), engine.WaitFor("soak", 24*time.Hour), tool.after}, nil
		},
	}}}}}}
	run := func(stdin string, args ...string) (string, string, error) {
		t.Helper()
		as(t, "alice")
		return execute(t.Context(), state, sys, strings.NewReader(stdin), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
	}
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if _, _, err := run("", "s", "r", "soak", "--yes"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	out, _, _ := run("", "runs", "--output", "json")
	id := runIDFromRuns(t, out)
	// Declined at the gate: nothing is undone, and the run is still parked.
	_, errOut, err := run("no\n", "s", "r", "soak", "--revert", id, "--reason", "CHG-5")
	if err == nil || undone.applies != 0 || strings.Contains(errOut, "has ended the park") {
		t.Fatalf("declined: %v (undo ran %d)\n%s", err, undone.applies, errOut)
	}
	setClock(t, utcTime("2026-03-03 09:00"), "UTC")
	if _, _, err := run("", "s", "r", "soak", "--resume", "--yes"); err != nil || tool.after.applies != 1 {
		t.Fatalf("the run is still resumable: %v (cut-over ran %d)", err, tool.after.applies)
	}
	// Confirmed, the revert goes on, ends the park on its lines, and undoes.
	state = t.TempDir()
	tool.before.done, tool.after.done = false, false // a world where it hasn't been done
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if _, _, err := run("", "s", "r", "soak", "--yes"); ExitCode(err) != ExitParked {
		t.Fatal(err)
	}
	out, _, _ = run("", "runs", "--output", "json")
	id = runIDFromRuns(t, out)
	// A dry run of the revert changes nothing: the run is still parked.
	if out, _, err := run("", "s", "r", "soak", "--revert", id, "--dry-run"); err != nil || undone.applies != 0 || strings.Contains(out, "ended the park") {
		t.Fatalf("dry run: %v (undo ran %d)\n%s", err, undone.applies, out)
	}
	if _, _, err := run("", "s", "r", "soak", "--resume", "--yes"); ExitCode(err) != ExitParked {
		t.Fatalf("a dry-run revert ended the park: %v", err)
	}
	_, errOut, err = run("yes\n", "s", "r", "soak", "--revert", id, "--reason", "CHG-5")
	if err != nil || undone.applies != 1 || !strings.Contains(errOut, "has ended the park") {
		out, _, _ := run("", "runs", "show", id)
		t.Fatalf("confirmed: %v (undo ran %d)\n%s\n%s", err, undone.applies, errOut, out)
	}
	show, _, err := run("", "runs", "show", id)
	if err != nil || !strings.Contains(show, "abandoned by alice (by --revert): CHG-5") {
		t.Errorf("runs show: %v\n%s", err, show)
	}
}
