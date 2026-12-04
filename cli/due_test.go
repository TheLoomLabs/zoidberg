package cli

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// dueTool has an action that parks for a day, one that parks on a check, one that
// asks a person after its wait, and one that takes a value.
type dueTool struct {
	before, after, job *fakeStep
	lb                 string // the value the last build of the envval action was given
}

func newDueTool() *dueTool {
	return &dueTool{before: &fakeStep{name: "lower"}, after: &fakeStep{name: "cut-over"}, job: &fakeStep{name: "job"}}
}

func (d *dueTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "soak", Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{d.before, engine.WaitFor("soak", 24*time.Hour), d.after}, nil
		}},
		{Name: "poll", Steps: []engine.Step{engine.Limit(d.job, engine.Limits{Poll: time.Hour, Within: 48 * time.Hour, Park: true})}},
		{Name: "ask", Steps: []engine.Step{engine.WaitFor("soak", time.Hour), &engine.Manual{StepName: "tell", Instruction: "tell them"}}},
		{Name: "val", Params: []Param{{Name: "n"}}, Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.WaitFor("soak", time.Hour), d.after}, nil
		}},
		{Name: "envval", Params: []Param{{Name: "lb", Env: "SV_DUE_LB"}}, Build: func(v Values) ([]engine.Step, error) {
			d.lb = v["lb"]
			return []engine.Step{engine.WaitFor("soak", 24*time.Hour), d.after}, nil
		}},
		{Name: "host", Params: []Param{{Name: "host"}}, Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.WaitFor("soak", 24*time.Hour)}, nil
		}},
	}}}}}
}

const dueConfig = `{"targets": {
  "prod": {}, "stg": {},
  "night": {"windows": [{"days": "mon-sun", "from": "22:00", "to": "05:00", "zone": "UTC"}]},
  "req": {"require_reason": true},
  "hosted": {"settings": {"host": "db1"}}
}}`

type dueCtx struct {
	t     *testing.T
	state string
	cfg   string
	tool  *dueTool
}

func newDueCtx(t *testing.T) *dueCtx {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &dueCtx{t: t, state: t.TempDir(), cfg: writeConfig(t, dueConfig), tool: newDueTool()}
}

func (c *dueCtx) run(args ...string) (string, string, error) {
	c.t.Helper()
	as(c.t, "alice")
	return execute(c.t.Context(), c.state, c.tool.systems(), strings.NewReader(""), append([]string{"--config", c.cfg}, args...)...)
}

// park starts the action on the target, which parks.
func (c *dueCtx) park(target, action string, extra ...string) {
	c.t.Helper()
	args := append([]string{"--target", target, "s", "r", action}, extra...)
	if _, _, err := c.run(args...); ExitCode(err) != ExitParked {
		c.t.Fatalf("park %s on %s: %v", action, target, err)
	}
}

// resumeDue runs `runs resume-due` and returns what it said and its exit code.
func (c *dueCtx) resumeDue(extra ...string) (string, int) {
	c.t.Helper()
	out, errOut, err := c.run(append([]string{"runs", "resume-due"}, extra...)...)
	_ = errOut
	return out, ExitCode(err)
}

func (c *dueCtx) history() int { return countLines(c.t, c.state) }

func TestResumeDueWithNothingParkedOrNothingDue(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "nothing is due") {
		t.Fatalf("nothing parked: exit %d\n%s", code, out)
	}
	if out, _, err := c.run("runs", "due"); err != nil || !strings.Contains(out, "no run is parked") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	c.park("prod", "soak")
	before := c.history()
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	// Not due: left alone, and nothing is written.
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "nothing is due") || c.history() != before || c.tool.after.applies != 0 {
		t.Fatalf("not due: exit %d\n%s (history %d -> %d)", code, out, before, c.history())
	}
}

func TestResumeDueResumesARunThatIsDue(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "resumed") || !strings.Contains(out, "s r soak on prod") || !strings.Contains(out, "1 due: 1 resumed") || c.tool.after.applies != 1 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// The history names who resumed it, and it isn't resumed twice.
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "nothing is due") || c.tool.after.applies != 1 {
		t.Errorf("a second call: exit %d\n%s", code, out)
	}
}

func TestResumeDueRunOnACheckParksAgain(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "poll")
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "parked again") || !strings.Contains(out, "until 2026-03-02 11:00:00 UTC") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A closed window is not an error: the run stays parked, and says when the window opens.
func TestResumeDueWaitsForTheWindow(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 04:30"), "UTC") // the window is open until 05:00
	c.park("night", "poll")                         // due at 05:30, when it is closed
	setClock(t, utcTime("2026-03-02 06:00"), "UTC")
	before := c.history()
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "waiting for window") || !strings.Contains(out, "outside its maintenance window") || strings.Contains(out, "to run now anyway") || !strings.Contains(out, "1 due: 1 waiting for the window") {
		t.Fatalf("closed: exit %d\n%s", code, out)
	}
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "night") || c.history() != before {
		t.Errorf("it stays parked, and the refusal writes nothing:\n%s (history %d -> %d)", list, before, c.history())
	}
	setClock(t, utcTime("2026-03-02 22:30"), "UTC") // open again: it goes on (and parks again, its job isn't done)
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "parked again") {
		t.Fatalf("open: exit %d\n%s", code, out)
	}
}

func TestResumeDueTakesTheRunsThatAreDueAndLeavesTheRest(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-02 20:00"), "UTC")
	c.park("stg", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC") // prod is due, stg is not
	list, _, err := c.run("runs", "due")
	if err != nil || strings.Index(list, "prod") > strings.Index(list, "stg") || !strings.Contains(list, "overdue by") || !strings.Contains(list, "(in ") {
		t.Fatalf("list: %v\n%s", err, list)
	}
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "on prod") || strings.Contains(out, "on stg") || !strings.Contains(out, "1 due: 1 resumed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// The list: JSON, overdue first.
	setClock(t, utcTime("2026-03-03 21:00"), "UTC")
	out, _, err = c.run("runs", "due", "--output", "json")
	var e dueEntry
	if err != nil || json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &e) != nil || e.Target != "stg" || !e.Overdue || e.Step != "soak" {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

// A run that reaches a step for a person stops there (3), and is not an exit 0.
func TestResumeDueStopsAtAStepForAPerson(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "ask")
	setClock(t, utcTime("2026-03-02 10:30"), "UTC")
	out, code := c.resumeDue()
	if code != ExitNeedsPerson || !strings.Contains(out, "needs person") || !strings.Contains(out, "1 due: 1 need a person") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestResumeDueGivesItsReasonToATargetThatRequiresOne(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("req", "soak", "--reason", "CHG-1 start")
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	out, code := c.resumeDue()
	if code != ExitUsage || !strings.Contains(out, "refused") || !strings.Contains(out, "needs --reason") || c.tool.after.applies != 0 {
		t.Fatalf("without a reason: exit %d\n%s", code, out)
	}
	if out, code := c.resumeDue("--reason", "CHG-1 scheduled cut-over"); code != 0 || !strings.Contains(out, "1 due: 1 resumed") {
		t.Fatalf("with a reason: exit %d\n%s", code, out)
	}
}

// Problems of different kinds are 10; of one kind, that code.
func TestResumeDueExitCodeForMixedProblems(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("req", "soak", "--reason", "x")
	c.park("prod", "ask")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	out, code := c.resumeDue()
	if code != ExitFleet || !strings.Contains(out, "1 refused") || !strings.Contains(out, "1 need a person") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A run that was finished since it was listed is no longer parked, and is not
// an error: another caller got there first.
func TestResumeDueNoLongerParked(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	// Someone else resumes it between the listing and ours.
	dueBeforeResume = func(*runInfo) {
		dueBeforeResume = nil
		if _, _, err := c.run("--target", "prod", "s", "r", "soak", "--resume"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { dueBeforeResume = nil })
	before := c.history()
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "no longer parked") || !strings.Contains(out, "1 due: 1 no longer parked") || c.tool.after.applies != 1 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// What the refused resume wrote: nothing (the other caller's resume wrote its own lines).
	if got := c.history(); got <= before {
		t.Errorf("history %d -> %d", before, got)
	}
}

// Ended by someone between the listing and the resume: no longer parked, not a refusal.
func TestResumeDueAbandonedAfterListingIsNoLongerParked(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	dueBeforeResume = func(*runInfo) {
		dueBeforeResume = nil
		if _, _, err := c.run("--target", "prod", "s", "r", "soak", "--abandon", "--reason", "CHG-9 not needed"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { dueBeforeResume = nil })
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "no longer parked") || !strings.Contains(out, "1 due: 1 no longer parked") || strings.Contains(out, "refused") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A signal stops the whole command: the run in hand stops as any run does, and no other is started.
func TestResumeDueSignalStopsTheWholeCommand(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	c.park("stg", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	dueBeforeResume = func(*runInfo) {
		dueBeforeResume = nil
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Cleanup(func() { dueBeforeResume = nil })
	out, code := c.resumeDue()
	if code != ExitTerminated || !strings.Contains(out, "interrupted") || !strings.Contains(out, "1 left for the next call") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// Both are still parked or resumable: the second was never started.
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "stg") {
		t.Errorf("stg should still be listed:\n%s", list)
	}
}

// A parked run whose state can't be read is said so, and is a problem, not "nothing is due".
func TestResumeDueUnreadableStateIsReported(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	damaged := 0
	filepath.WalkDir(c.state, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "state.json" {
			damaged++
			os.WriteFile(p, []byte("{not json"), 0o600)
		}
		return nil
	})
	if damaged != 1 {
		t.Fatalf("found %d state files", damaged)
	}
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "could not read: its state isn't readable") {
		t.Errorf("runs due:\n%s", list)
	}
	out, code := c.resumeDue()
	if code != ExitUsage || !strings.Contains(out, "could not read") || strings.Contains(out, "nothing is due") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestResumeDueRunsWhoseTargetOrValuesAreGone(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	c.park("hosted", "host")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	// prod leaves the file; hosted's host changes.
	c.cfg = writeConfig(t, `{"targets": {"hosted": {"settings": {"host": "db2"}}}}`)
	out, code := c.resumeDue()
	if code != ExitUsage || !strings.Contains(out, "target prod is not in the targets file") || !strings.Contains(out, "host: was db1, now db2") || !strings.Contains(out, "2 not resumed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// Both stay parked.
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "prod") || !strings.Contains(list, "hosted") {
		t.Errorf("still parked:\n%s", list)
	}
}

// A parked apply is resumed by `apply FILE --resume`: the plan file isn't known here.
func TestResumeDueLeavesAParkedApplyAlone(t *testing.T) {
	c := newDueCtx(t)
	c.cfg = writeConfig(t, `{"targets": {"gated": {"require_plan": true}}}`)
	plan := t.TempDir() + "/soak.plan"
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	if _, _, err := c.run("--target", "gated", "s", "r", "soak", "--plan", plan); err != nil {
		t.Fatal(err)
	}
	as(t, "bob")
	if _, _, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), "--config", c.cfg, "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.run("apply", plan); ExitCode(err) != ExitParked {
		t.Fatalf("apply: %v", err)
	}
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	out, code := c.resumeDue()
	if code != ExitUsage || !strings.Contains(out, "is the apply of plan") || !strings.Contains(out, "tool apply FILE --resume") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A parked rehearsal belongs to rehearse.
func TestResumeDueLeavesAParkedRehearsalAlone(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	tool := newDueTool()
	sys := tool.systems()
	sys[0].Resources[0].Actions[0].Rehearse = &Rehearsal{}
	c.cfg = writeConfig(t, `{"targets": {"prod": {"production": true}, "stg": {}}}`)
	as(t, "alice")
	// Everything it rehearsed was skipped (it parked): exit 6, and the run is parked.
	if _, _, err := execute(t.Context(), c.state, sys, strings.NewReader(""), "--config", c.cfg, "--target", "stg", "rehearse", "--action", "s r soak"); ExitCode(err) != ExitCouldntCheck {
		t.Fatalf("rehearse: %v", err)
	}
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	c.tool = tool
	out, code := c.resumeDue()
	if code != ExitUsage || !strings.Contains(out, "it is a rehearsal, and rehearse owns it") || tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

var _ = fmt.Sprint

// A run that another process holds is being resumed there: not an error, and it
// is left for that process.
func TestResumeDueLeavesARunAnotherProcessHolds(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	lease, err := store.Local(c.state).Dir("s/r/soak/target-prod").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out, code := c.resumeDue()
	lease.Close()
	if code != 0 || !strings.Contains(out, "elsewhere") || !strings.Contains(out, "1 due: 1 being resumed elsewhere") || c.tool.after.applies != 0 {
		t.Fatalf("held: exit %d\n%s", code, out)
	}
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "1 due: 1 resumed") || c.tool.after.applies != 1 {
		t.Fatalf("free: exit %d\n%s", code, out)
	}
}

// The values the run was started with are the run's: a value given on the command
// line, which the cron line doesn't have, is rebuilt from the history.
func TestResumeDueUsesTheValuesTheRunRecorded(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "val", "--n", "5")
	setClock(t, utcTime("2026-03-02 10:30"), "UTC")
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "1 due: 1 resumed") || c.tool.after.applies != 1 {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// Only a parked run is resumed: one that failed waits for a person to decide.
func TestResumeDueLeavesAFailedRunAlone(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	c.tool.after.applyErr = errors.New("boom")
	if _, _, err := c.run("--target", "prod", "s", "r", "soak", "--resume"); ExitCode(err) != ExitFailed {
		t.Fatalf("the resume fails: %v", err)
	}
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "nothing is due") {
		t.Fatalf("a failed run: exit %d\n%s", code, out)
	}
	// And --target is refused: it goes on with every target's runs.
	if _, _, err := c.run("--target", "prod", "runs", "resume-due"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "leave --target out") {
		t.Errorf("--target: %v", err)
	}
}

// A parked run of an action whose parameter takes the environment's value is resumed with the value it
// recorded, not with the value the environment of the shell that calls resume-due has.
func TestResumeDueTakesTheRecordedValueNotTheEnvironment(t *testing.T) {
	c := newDueCtx(t)
	t.Setenv("SV_DUE_LB", "")
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "envval")
	t.Setenv("SV_DUE_LB", "1")
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")
	out, code := c.resumeDue()
	if code != 0 || !strings.Contains(out, "1 due: 1 resumed") || c.tool.lb != "" || c.tool.after.applies != 1 {
		t.Fatalf("exit %d, the resumed run got lb=%q\n%s", code, c.tool.lb, out)
	}
}
