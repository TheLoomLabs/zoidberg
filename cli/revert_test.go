package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// revTool is the action s r ship with steps a, b and c, each with an undo.
type revTool struct {
	a, b, c    *fakeStep
	ua, ub, uc *fakeStep
	noUndoC    bool           // c has no undo
	noUndoA    bool           // a has no undo
	manualUndo *engine.Manual // a's undo, when set, is a manual instruction
	askBeforeC bool           // a manual step before c
}

func newRevTool() *revTool {
	n := func(name string) *fakeStep { return &fakeStep{name: name} }
	return &revTool{a: n("a"), b: n("b"), c: n("c"), ua: n("un-a"), ub: n("un-b"), uc: n("un-c")}
}

func (rt *revTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "ship",
		Params: []Param{{Name: "host"}},
		Build: func(Values) ([]engine.Step, error) {
			var undoA engine.Step = rt.ua
			if rt.manualUndo != nil {
				undoA = rt.manualUndo
			}
			a := engine.Step(engine.Undo(rt.a, undoA))
			if rt.noUndoA {
				a = rt.a
			}
			c := engine.Step(rt.c)
			if !rt.noUndoC {
				c = engine.Undo(rt.c, rt.uc)
			}
			steps := []engine.Step{a, engine.Undo(rt.b, rt.ub)}
			if rt.askBeforeC {
				steps = append(steps, &engine.Manual{StepName: "tell", Instruction: "tell them"})
			}
			return append(steps, c), nil
		},
	}}}}}}
}

const revConfig = `{"targets": {
  "prod": {"settings": {"host": "db.prod"}, "require_reason": true},
  "gated": {"settings": {"host": "db.gated"}, "require_plan": true},
  "hooked": {"settings": {"host": "db.hooked"}, "webhook": "env:TEST_RUN_WEBHOOK"},
  "night": {"settings": {"host": "db.night"}, "windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "UTC"}]}
}}`

type revCtx struct {
	t     *testing.T
	state string
	cfg   string
	tool  *revTool
	in    string
}

func newRevCtx(t *testing.T) *revCtx {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &revCtx{t: t, state: t.TempDir(), cfg: writeConfig(t, revConfig), tool: newRevTool()}
}

func (c *revCtx) run(args ...string) (string, string, error) {
	c.t.Helper()
	return execute(c.t.Context(), c.state, c.tool.systems(), strings.NewReader(c.in), append([]string{"--config", c.cfg}, args...)...)
}

func (c *revCtx) mustRun(args ...string) string {
	c.t.Helper()
	out, errOut, err := c.run(args...)
	if err != nil {
		c.t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
	}
	return out + errOut
}

// ship runs the action on prod and returns the run's ID.
func (c *revCtx) ship(extra ...string) string {
	c.t.Helper()
	out, _, err := c.run(append([]string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--output", "json"}, extra...)...)
	id := runIDOf(c.t, out)
	if err != nil && ExitCode(err) != ExitFailed {
		c.t.Fatalf("ship: %v", err)
	}
	return id
}

// undo runs a revert of run on prod.
func (c *revCtx) undo(run string, extra ...string) (string, string, error) {
	c.t.Helper()
	return c.run(append([]string{"--target", "prod", "s", "r", "ship", "--revert", run, "--reason", "CHG-2 undo"}, extra...)...)
}

// runIDOf is the run ID in the start event of --output json.
func runIDOf(t *testing.T, out string) string {
	t.Helper()
	for line := range strings.Lines(out) {
		var e engine.Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Event == "start" {
			return e.RunID
		}
	}
	t.Fatalf("no start event in:\n%s", out)
	return ""
}

func TestRevertSuccessfulRun(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	out, errOut, err := c.undo(id)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	// In reverse order: c, b, a.
	want := "applied     undo c\napplied     undo b\napplied     undo a\n"
	if !strings.Contains(out, "undoing run "+id) || !strings.Contains(out, want) {
		t.Errorf("revert:\n%s", out)
	}
	if c.tool.uc.applies != 1 || c.tool.ub.applies != 1 || c.tool.ua.applies != 1 {
		t.Error("an undo didn't run once")
	}
	// A prefix of the ID is enough.
	c.tool.ua.done, c.tool.ub.done, c.tool.uc.done = false, false, false
	if _, _, err := c.undo(id[:8]); err != nil {
		t.Errorf("by prefix: %v", err)
	}
}

func TestRevertLeavesFoundDoneStepsAlone(t *testing.T) {
	c := newRevCtx(t)
	c.tool.a.done = true // a was in place before the run: not its change
	id := c.ship()
	out, _, err := c.undo(id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "undo a") || c.tool.ua.checks != 0 || c.tool.ua.applies != 0 {
		t.Errorf("a was found done, so it isn't undone:\n%s", out)
	}
	if !strings.Contains(out, "undo c") || !strings.Contains(out, "undo b") {
		t.Errorf("the others are:\n%s", out)
	}
}

func TestRevertFailedRun(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	id := c.ship()
	out, errOut, err := c.undo(id)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	// a and b are undone. c failed: the engine can't know what its apply did,
	// so it isn't undone, and the revert says so.
	if !strings.Contains(out, "applied     undo b\napplied     undo a\n") || strings.Contains(out, "undo c") || c.tool.uc.applies+c.tool.uc.checks != 0 {
		t.Errorf("revert of a failed run:\n%s", out)
	}
	if !strings.Contains(errOut, "c failed in that run and may have changed something") {
		t.Errorf("no note about the failed step:\n%s", errOut)
	}
	if !strings.Contains(errOut, "didn't finish, and this revert replaces its state, so it can't be resumed afterwards") {
		t.Errorf("no note that the run can't be resumed:\n%s", errOut)
	}
	// A run that finished says nothing of the kind.
	c2 := newRevCtx(t)
	_, errOut2, _ := c2.undo(c2.ship())
	if strings.Contains(errOut2, "resumed afterwards") {
		t.Errorf("a finished run:\n%s", errOut2)
	}
}

func TestRevertDryRun(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	before := auditFiles(t, c.state)
	out, _, err := c.undo(id, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "would-apply undo c\nwould-apply undo b\nwould-apply undo a\n") {
		t.Errorf("dry run:\n%s", out)
	}
	if c.tool.uc.applies+c.tool.ub.applies+c.tool.ua.applies != 0 {
		t.Error("a dry run undid something")
	}
	if after := auditFiles(t, c.state); after != before {
		t.Errorf("a dry run wrote to the history:\n%s", after)
	}
	// With the undo already done it says so.
	c.undo(id)
	out, _, _ = c.undo(id, "--dry-run")
	if !strings.Contains(out, "would-skip  undo c") {
		t.Errorf("dry run after the revert:\n%s", out)
	}
}

// auditFiles is every audit log under dir, as one string.
func auditFiles(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" {
			data, _ := os.ReadFile(path)
			all.Write(data)
		}
		return nil
	})
	return all.String()
}

func TestRevertStepWithoutUndo(t *testing.T) {
	c := newRevCtx(t)
	c.tool.noUndoC = true
	id := c.ship()
	out, errOut, err := c.undo(id)
	// The others are undone, c is reported, and the revert isn't a success.
	wantCode(t, err, ExitFailed, "1 step changed by run "+id+" can't be undone: no undo is declared for c")
	if !strings.Contains(out, "not-undone  undo c (it has no undo)\napplied     undo b\napplied     undo a\n") {
		t.Errorf("revert:\n%s\n%s", out, errOut)
	}
	if c.tool.ub.applies != 1 || c.tool.ua.applies != 1 {
		t.Error("the steps with an undo weren't undone")
	}
	// A dry run says it too, and exits 0.
	_, errOut, err = c.undo(id, "--dry-run")
	if err != nil || !strings.Contains(errOut, "note: 1 step changed by run") {
		t.Errorf("dry run: %v\n%s", err, errOut)
	}
}

func TestRevertManualUndo(t *testing.T) {
	c := newRevCtx(t)
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell the readers it is off"}
	id := c.ship()
	// Refused: the run stops there, and a resume asks again.
	c.in = "no\n"
	out, errOut, err := c.undo(id)
	wantCode(t, err, ExitFailed, `step "undo a": ask: not confirmed`)
	if !strings.Contains(out, "applied     undo c\napplied     undo b\nrefused     undo a\n") || !strings.Contains(errOut, "asking") {
		t.Errorf("revert:\n%s\n%s", out, errOut)
	}
	c.in = "yes\n"
	out = c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--resume", "--reason", "CHG-2 undo")
	if !strings.Contains(out, "confirmed   undo a") {
		t.Errorf("the manual undo was not asked again:\n%s", out)
	}
	// Nobody to ask: it stops, with the exit code of a job.
	c2 := newRevCtx(t)
	c2.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell the readers it is off"}
	id2 := c2.ship()
	_, _, err = c2.undo(id2, "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
}

func TestRevertFailsAndResumes(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	c.tool.ub.applyErr = errors.New("locked")
	_, _, err := c.undo(id)
	wantCode(t, err, ExitFailed, "locked")
	if c.tool.uc.applies != 1 || c.tool.ua.applies != 0 {
		t.Fatalf("undo c %d, undo a %d", c.tool.uc.applies, c.tool.ua.applies)
	}
	// Continued: c isn't undone again, and the rest is.
	c.tool.ub.applyErr = nil
	out := c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--resume", "--reason", "CHG-2 undo")
	if !strings.Contains(out, "resumed     undo c") || !strings.Contains(out, "applied     undo b") || !strings.Contains(out, "applied     undo a") || c.tool.uc.applies != 1 {
		t.Errorf("resume:\n%s", out)
	}
	// A plain --resume doesn't continue a revert, and another run's revert isn't this one's.
	c2 := newRevCtx(t)
	id2 := c2.ship()
	c2.tool.ub.applyErr = errors.New("locked")
	c2.undo(id2)
	c2.tool.ub.applyErr = nil
	_, _, err = c2.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-9")
	wantCode(t, err, ExitUsage, "the last run was a revert of run "+id2+", so it is continued with --revert")
	_, _, err = c2.undo("nope", "--resume")
	wantCode(t, err, ExitUsage, `no run "nope"`)
}

func TestRevertTwice(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-2 undo")
	out := c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "CHG-3 again")
	// Nothing left to undo: every undo finds its change undone.
	if !strings.Contains(out, "skipped     undo c\nskipped     undo b\nskipped     undo a\n") || c.tool.uc.applies != 1 {
		t.Errorf("second revert:\n%s", out)
	}
}

func TestRevertRefusals(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	_, _, err := c.undo("nope")
	wantCode(t, err, ExitUsage, `no run "nope" in this action's history for this target and these values`)
	// Another target's history doesn't hold the run.
	_, _, err = c.run("--target", "night", "s", "r", "ship", "--revert", id, "--dry-run")
	wantCode(t, err, ExitUsage, "no run")
	// A revert can't be reverted: run the action again.
	c.undo(id)
	revertID := ""
	out := c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--reason", "again", "--output", "json")
	revertID = runIDOf(t, out)
	_, _, err = c.undo(revertID)
	wantCode(t, err, ExitUsage, "was itself a revert of run "+id)
	// A run that changed nothing has nothing to undo.
	c2 := newRevCtx(t)
	c2.tool.a.done, c2.tool.b.done, c2.tool.c.done = true, true, true
	id2 := c2.ship()
	out, _, err = c2.undo(id2)
	if err != nil || !strings.Contains(out, "changed nothing, so there is nothing to undo") {
		t.Errorf("a run that changed nothing: %v\n%s", err, out)
	}
	// An ambiguous start of an ID.
	c3 := newRevCtx(t)
	id3 := c3.ship()
	c3.ship()
	_, _, err = c3.undo(id3[:1])
	if err != nil && !strings.Contains(err.Error(), "start of 2 runs") {
		t.Errorf("a one-character prefix: %v", err)
	}
}

func TestRevertRecords(t *testing.T) {
	c := newRevCtx(t)
	id := c.ship()
	out, _, err := c.undo(id, "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	revertID := runIDOf(t, out)
	// The start event and the audit log's start line say what it undoes.
	if !strings.Contains(out, `"reverts":"`+id+`"`) || !strings.Contains(auditFiles(t, c.state), `"run":"start","reason":"CHG-2 undo"`) && !strings.Contains(auditFiles(t, c.state), `"reverts":"`+id+`"`) {
		t.Errorf("events:\n%s\naudit:\n%s", out, auditFiles(t, c.state))
	}
	list := c.mustRun("runs")
	if !strings.Contains(list, "ok (undoes "+id[:8]+")") {
		t.Errorf("runs:\n%s", list)
	}
	show := strings.Join(strings.Fields(c.mustRun("runs", "show", revertID)), " ")
	if !strings.Contains(show, "undoes run "+id) || !strings.Contains(show, "applied undo c") {
		t.Errorf("runs show of the revert:\n%s", show)
	}
	orig := strings.Join(strings.Fields(c.mustRun("runs", "show", id)), " ")
	if !strings.Contains(orig, "undone by run "+revertID) {
		t.Errorf("runs show of the run:\n%s", orig)
	}
	// JSON has both links.
	js := c.mustRun("runs", "show", id, "--output", "json")
	if !strings.Contains(js, `"reverted_by":["`+revertID+`"]`) {
		t.Errorf("json of the run:\n%s", js)
	}
	js = c.mustRun("runs", "show", revertID, "--output", "json")
	if !strings.Contains(js, `"reverts":"`+id+`"`) {
		t.Errorf("json of the revert:\n%s", js)
	}
	// The change records link both ways.
	rec := c.mustRun("runs", "show", revertID, "--output", "markdown")
	if !strings.Contains(rec, "| Undoes | run `"+id+"` |") {
		t.Errorf("record of the revert:\n%s", rec)
	}
	rec = c.mustRun("runs", "show", id, "--output", "markdown")
	if !strings.Contains(rec, "| Undone by | run `"+revertID+"` |") {
		t.Errorf("record of the run:\n%s", rec)
	}
	// A step without undo is in the record as such.
	c2 := newRevCtx(t)
	c2.tool.noUndoC = true
	id2 := c2.ship()
	out, _, _ = c2.undo(id2, "--output", "json")
	rec = c2.mustRun("runs", "show", runIDOf(t, out), "--output", "markdown")
	if !strings.Contains(rec, "not undone: it has no undo") {
		t.Errorf("record with a step that has no undo:\n%s", rec)
	}
}

func TestRevertWindowAndReason(t *testing.T) {
	c := newRevCtx(t)
	setClock(t, utcTime("2026-03-02 23:00"), "UTC") // a Monday night: inside the window
	out, _, err := c.run("--target", "night", "s", "r", "ship", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := runIDOf(t, out)
	// Outside the window the revert is held to it as any change is.
	setClock(t, utcTime("2026-03-03 15:00"), "UTC")
	_, _, err = c.run("--target", "night", "s", "r", "ship", "--revert", id)
	wantCode(t, err, ExitOutsideWindow, "outside its maintenance window")
	if c.tool.uc.applies != 0 {
		t.Error("a revert ran outside the window")
	}
	// A dry run is allowed, and the override takes a reason.
	if _, _, err = c.run("--target", "night", "s", "r", "ship", "--revert", id, "--dry-run"); err != nil {
		t.Errorf("dry run: %v", err)
	}
	if _, _, err = c.run("--target", "night", "s", "r", "ship", "--revert", id, "--outside-window", "--reason", "INC-7 undo it"); err != nil {
		t.Errorf("with the override: %v", err)
	}
	// The target that needs a reason needs one for a revert.
	c.tool.uc.done, c.tool.ub.done, c.tool.ua.done = false, false, false
	pid := c.ship()
	_, _, err = c.run("--target", "prod", "s", "r", "ship", "--revert", pid)
	wantCode(t, err, ExitUsage, "needs --reason")
}

func TestRevertPlan(t *testing.T) {
	c := newRevCtx(t)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	file := filepath.Join(t.TempDir(), "undo.plan")
	as(t, "alice")
	// The target needs a plan for the change.
	_, _, err := c.run("--target", "gated", "s", "r", "ship")
	wantCode(t, err, ExitPlanRefused, "needs an approved plan")
	fwd := filepath.Join(t.TempDir(), "ship.plan")
	c.mustRun("--target", "gated", "s", "r", "ship", "--plan", fwd)
	as(t, "bob")
	c.mustRun("plan", "approve", fwd)
	out := c.mustRun("apply", fwd, "--output", "json")
	id := runIDOf(t, out)

	// A revert needs a plan as well: a plain one is refused, a dry run isn't.
	as(t, "alice")
	_, _, err = c.run("--target", "gated", "s", "r", "ship", "--revert", id)
	wantCode(t, err, ExitPlanRefused, "needs an approved plan")
	if c.tool.uc.applies != 0 {
		t.Fatal("a refused revert ran")
	}
	c.mustRun("--target", "gated", "s", "r", "ship", "--revert", id, "--dry-run")
	saved := c.mustRun("--target", "gated", "s", "r", "ship", "--revert", id, "--plan", file)
	if !strings.Contains(saved, "would-apply undo c") || !strings.Contains(saved, "saved plan ") {
		t.Errorf("plan of the revert:\n%s", saved)
	}
	show := c.mustRun("plan", "show", file)
	if !strings.Contains(show, "undo run "+id+" of s r ship on target gated") || !strings.Contains(show, "would-apply undo a") {
		t.Errorf("plan show:\n%s", show)
	}
	_, _, err = c.run("apply", file)
	wantCode(t, err, ExitPlanRefused, "is not approved yet")
	as(t, "bob")
	c.mustRun("plan", "approve", file)
	// Apply undoes the run, and nothing else.
	applied := c.mustRun("apply", file)
	if !strings.Contains(applied, "applied     undo c\napplied     undo b\napplied     undo a\n") {
		t.Errorf("apply of the revert plan:\n%s", applied)
	}
	if c.tool.a.applies != 1 || c.tool.uc.applies != 1 {
		t.Errorf("a applied %d times, undo c %d", c.tool.a.applies, c.tool.uc.applies)
	}
	_, _, err = c.run("apply", file)
	wantCode(t, err, ExitPlanRefused, "applied")
	// The audit log carries the plan and the revert.
	log := auditFiles(t, c.state)
	if !strings.Contains(log, `"reverts":"`+id+`"`) || strings.Count(log, `"plan":{`) < 2 {
		t.Errorf("audit:\n%s", log)
	}
}

// fixAudit gives the runs in the audit logs under dir the IDs in ids, in the
// order they first appear, and the user and the times of a transcript, so the
// output of runs can be held by a test. at is the time of the first line of
// each run.
func fixAudit(t *testing.T, dir string, ids []string, user string, at map[int]string) {
	t.Helper()
	known := map[string]int{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || (d.Name() != "audit.jsonl" && d.Name() != "state.json") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var out strings.Builder
		n := map[int]int{}
		for line := range strings.Lines(string(data)) {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) != nil {
				out.WriteString(line)
				continue
			}
			id, _ := m["run_id"].(string)
			if id != "" {
				i, ok := known[id]
				if !ok {
					i = len(known)
					known[id] = i
				}
				m["run_id"] = ids[i]
				if _, ok := m["time"]; ok {
					m["time"] = utcTime(at[i]).Add(time.Duration(n[i]) * time.Second).Format(time.RFC3339)
					n[i]++
				}
			}
			if _, ok := m["user"]; ok {
				m["user"] = user
			}
			if r, ok := m["reverts"].(string); ok {
				for old, i := range known {
					if old == r {
						m["reverts"] = ids[i]
					}
				}
			}
			b, _ := json.Marshal(m, json.Deterministic(true))
			out.Write(b)
			out.WriteString("\n")
		}
		return os.WriteFile(path, []byte(out.String()), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// revertFlow is the transcript the automation page and the rollback guide show: a run, and the
// revert of it, with the IDs, users and times of its history fixed.
func revertFlow(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	oldLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = oldLocal })
	cfg := writeConfig(t, `{"targets": {"prod": {"require_reason": true}}}`)
	state := t.TempDir()
	steps := func() []System {
		undo := func(name string) engine.Step { return &fakeStep{name: name} }
		return []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{Name: "publish", Steps: []engine.Step{
			engine.Undo(&fakeStep{name: "create-dir", done: true}, undo("remove-dir")),
			engine.Undo(&fakeStep{name: "write-page"}, undo("remove-page")),
			engine.Undo(&fakeStep{name: "publish"}, undo("unpublish")),
		}}}}}}}
	}
	ids := []string{"3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7", "8b41e6a0-2c9d-4f37-b5a8-1e0d7c93a2f4"}
	at := map[int]string{0: "2026-11-24 19:00", 1: "2026-11-24 19:10"}
	var b strings.Builder
	step := func(command string, args ...string) {
		t.Helper()
		as(t, "alice")
		setClock(t, utcTime("2026-11-24 19:30"), "UTC")
		out, errOut, err := execute(t.Context(), state, steps(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
		b.WriteString("$ " + command + "\n" + out + errOut)
		if code := ExitCode(err); code != 0 {
			b.WriteString("exit " + string(rune('0'+code)) + "\n")
		}
		fixAudit(t, state, ids, "alice", at)
	}
	step(`tool --target prod notes site publish --reason "CHG-1235 publish the notes"`,
		"--target", "prod", "notes", "site", "publish", "--reason", "CHG-1235 publish the notes")
	step("tool runs --limit 1", "runs", "--limit", "1")
	step("tool --target prod notes site publish --revert 3f2a9c1d --dry-run",
		"--target", "prod", "notes", "site", "publish", "--revert", "3f2a9c1d", "--dry-run")
	step(`tool --target prod notes site publish --revert 3f2a9c1d --reason "CHG-1236 take the notes down again"`,
		"--target", "prod", "notes", "site", "publish", "--revert", "3f2a9c1d", "--reason", "CHG-1236 take the notes down again")
	step("tool runs --limit 2", "runs", "--limit", "2")
	return b.String()
}

func TestRevertDocsExample(t *testing.T) {
	flow := revertFlow(t)
	for _, file := range []string{"../docs/guides/automation.md", "../docs/guides/rollback.md"} {
		doc, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		indent := ""
		if strings.HasSuffix(file, "automation.md") {
			indent = "  "
		}
		var want strings.Builder
		for line := range strings.Lines(flow) {
			if strings.TrimSpace(line) == "" {
				want.WriteString("\n")
			} else {
				want.WriteString(indent + line)
			}
		}
		if !strings.Contains(string(doc), want.String()) {
			t.Errorf("%s lacks this revert transcript:\n%s", file, want.String())
		}
	}
}

func TestUndoOnFailure(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	// The run's failure is the result, and what it had changed is undone,
	// in reverse order; the step that failed isn't.
	wantCode(t, err, ExitFailed, `step "c": apply: boom`)
	if !strings.Contains(out, "failed      c") || !strings.Contains(out, "applied     undo b\napplied     undo a\n") || strings.Contains(out, "undo c") {
		t.Errorf("run:\n%s", out)
	}
	if !strings.Contains(errOut, "failed; undoing the steps it changed") || c.tool.ub.applies != 1 || c.tool.ua.applies != 1 || c.tool.uc.applies+c.tool.uc.checks != 0 {
		t.Errorf("undo: %d %d, c's undo %d/%d\n%s", c.tool.ua.applies, c.tool.ub.applies, c.tool.uc.checks, c.tool.uc.applies, errOut)
	}
	// Two runs in the history: the failed one, and the revert that undoes it.
	list := c.mustRun("runs")
	if !strings.Contains(list, "failed at c") || !strings.Contains(list, "ok (undoes ") {
		t.Errorf("runs:\n%s", list)
	}
	// The run was undone, so it can't be resumed; the revert says so.
	_, _, err = c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 ship")
	wantCode(t, err, ExitUsage, "the last run was a revert of run ")
}

func TestUndoOnFailureIsOptIn(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	c.ship()
	if c.tool.ua.applies+c.tool.ub.applies != 0 {
		t.Error("a failed run was undone without the flag")
	}
	// And fixed forward.
	c.tool.c.applyErr = nil
	c.mustRun("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 ship")
}

func TestUndoOnFailureCases(t *testing.T) {
	// Nothing was changed: nothing to undo, and no revert run.
	c := newRevCtx(t)
	c.tool.a.applyErr = errors.New("boom")
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "boom")
	if strings.Contains(out+errOut, "undo") {
		t.Errorf("nothing changed, but:\n%s\n%s", out, errOut)
	}
	// A refused manual step, and a run that can't ask, aren't failures to undo.
	c = newRevCtx(t)
	c.tool.askBeforeC = true
	c.in = "no\n"
	out, _, err = c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "not confirmed")
	if strings.Contains(out, "undo") || c.tool.ua.applies != 0 {
		t.Errorf("a refusal undid the run:\n%s", out)
	}
	c = newRevCtx(t)
	c.tool.askBeforeC = true
	_, _, err = c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure", "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
	if c.tool.ua.applies != 0 {
		t.Error("a run that couldn't ask was undone")
	}
	// A resumed run that fails again undoes everything the run changed, from
	// both invocations.
	c = newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	c.ship()
	c.tool.b.done = false // b is done by the first invocation: found done now it is
	_, _, err = c.run("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 again", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "boom")
	if c.tool.ub.applies != 1 || c.tool.ua.applies != 1 {
		t.Errorf("after a resume: undo b %d, undo a %d", c.tool.ub.applies, c.tool.ua.applies)
	}
	// It doesn't apply to a dry run, a plan or a revert.
	for _, extra := range [][]string{{"--dry-run"}, {"--plan", filepath.Join(t.TempDir(), "x.plan")}, {"--revert", "abc"}} {
		_, _, err := c.run(append([]string{"--target", "prod", "s", "r", "ship", "--undo-on-failure"}, extra...)...)
		wantCode(t, err, ExitUsage, "--undo-on-failure only applies")
	}
}

func TestUndoOnFailureWhenUndoFails(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.ub.applyErr = errors.New("locked")
	out, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure", "--output", "json")
	id := runIDOf(t, out)
	wantCode(t, err, ExitFailed, "boom")
	if err == nil || !strings.Contains(err.Error(), "undoing it failed: step \"undo b\"") || !strings.Contains(err.Error(), "--revert "+id+" --resume") {
		t.Fatalf("err = %v", err)
	}
	// The undo is continued with what the message says.
	c.tool.ub.applyErr = nil
	rest := c.mustRun("--target", "prod", "s", "r", "ship", "--revert", id, "--resume", "--reason", "CHG-2 finish the undo")
	if !strings.Contains(rest, "applied     undo b") || !strings.Contains(rest, "applied     undo a") {
		t.Errorf("continuing the undo:\n%s", rest)
	}
}

func TestUndoOnFailureOfAnApply(t *testing.T) {
	c := newRevCtx(t)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	file := filepath.Join(t.TempDir(), "ship.plan")
	as(t, "alice")
	c.mustRun("--target", "gated", "s", "r", "ship", "--plan", file)
	as(t, "bob")
	c.mustRun("plan", "approve", file)
	c.tool.c.applyErr = errors.New("boom")
	out, _, err := c.run("apply", file, "--undo-on-failure")
	wantCode(t, err, ExitFailed, "boom")
	if !strings.Contains(out, "applied     undo b\napplied     undo a\n") {
		t.Errorf("apply:\n%s", out)
	}
	// The plan's run was undone: it is spent, and a new plan is the way on. The
	// message doesn't send the person to --resume.
	for _, args := range [][]string{{"apply", file, "--resume"}, {"apply", file}} {
		_, _, err = c.run(args...)
		wantCode(t, err, ExitPlanRefused, "was applied, failed, and was undone (by run ")
		if err != nil && (!strings.Contains(err.Error(), "make a new plan") || strings.Contains(err.Error(), "continue that run")) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// A revert undoes what its run changed. When a later run changed the same steps,
// what is there now is the later run's: the revert is refused, and names it.
func TestRevertRefusedAfterALaterChange(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.mustRun("--target", "prod", "s", "r", "ship", "--revert", r1, "--reason", "CHG-2 undo")
	// The change is made again, by another run.
	c.tool.a.done, c.tool.b.done, c.tool.c.done = false, false, false
	r3 := c.ship()
	undone := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies
	_, _, err := c.undo(r1)
	wantCode(t, err, ExitUsage, "run "+r3[:8]+" changed a, b, c after run "+r1[:8]+", so undoing run "+r1[:8]+" now would undo that change; revert run "+r3[:8]+" instead")
	if got := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies; got != undone {
		t.Error("a refused revert undid something")
	}
	// A dry run says it too.
	_, _, err = c.undo(r1, "--dry-run")
	wantCode(t, err, ExitUsage, "revert run "+r3[:8]+" instead")
	// The later run itself can be reverted, and then the first has nothing of
	// the later run's in the way: its own undos find their changes undone.
	c.tool.ua.done, c.tool.ub.done, c.tool.uc.done = false, false, false
	c.undo(r3)
	if _, _, err = c.undo(r1); err == nil {
		t.Error("run 1 can still be reverted, although run 3 changed the same steps")
	}

	// A later run that only found the steps done changed nothing of its own.
	c2 := newRevCtx(t)
	first := c2.ship()
	c2.ship()
	if _, _, err := c2.undo(first); err != nil {
		t.Errorf("a later run that changed nothing: %v", err)
	}
	// A later run that changed other steps doesn't matter either.
	c3 := newRevCtx(t)
	c3.tool.c.applyErr = errors.New("boom")
	f := c3.ship() // a and b are changed, c fails
	c3.tool.c.applyErr = nil
	c3.tool.c.done = false
	c3.ship() // changes c only: a and b are found done
	if _, _, err := c3.undo(f); err != nil {
		t.Errorf("a later run that changed another step: %v", err)
	}
}

func TestRevertResumeAfterALaterChange(t *testing.T) {
	c := newRevCtx(t)
	r1 := c.ship()
	c.tool.ub.applyErr = errors.New("locked")
	c.undo(r1) // stops at b
	// Someone changes the steps again meanwhile; the revert can't go on, and
	// says which run to revert first.
	c.tool.ub.applyErr = nil
	c.tool.a.done, c.tool.b.done, c.tool.c.done = false, false, false
	r3 := c.ship()
	_, _, err := c.undo(r1, "--resume")
	wantCode(t, err, ExitUsage, "run "+r3[:8]+" changed a, b, c after run "+r1[:8])
}

func TestUndoOnFailureStepWithoutUndo(t *testing.T) {
	c := newRevCtx(t)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.noUndoC = true
	c.tool.b.done = false
	// c failed, so it isn't a step to undo: a, b are. Give b no undo by
	// making a the step without one.
	c.tool.noUndoA = true
	out, _, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "1 step it changed can't be undone: no undo is declared for them")
	if !strings.Contains(out, "applied     undo b\nnot-undone  undo a (it has no undo)\n") {
		t.Errorf("run:\n%s", out)
	}
}

// A run stopped by a signal, whose step then fails because it was stopped,
// isn't undone: the person asked it to stop.
func TestUndoOnFailureNotAfterASignal(t *testing.T) {
	c := newRevCtx(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.tool.c.onApply = cancel
	c.tool.c.applyErr = errors.New("interrupted")
	_, errOut, err := execute(ctx, c.state, c.tool.systems(), strings.NewReader(""), "--config", c.cfg, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	if err == nil {
		t.Fatal("the run succeeded")
	}
	if strings.Contains(errOut, "undoing") || c.tool.ua.applies+c.tool.ub.applies != 0 {
		t.Errorf("a stopped run was undone:\n%s", errOut)
	}
}

func TestRevertWebhook(t *testing.T) {
	c := newRevCtx(t)
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	out, _, err := c.run("--target", "hooked", "s", "r", "ship", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := runIDOf(t, out)
	c.mustRun("--target", "hooked", "s", "r", "ship", "--revert", id)
	msgs := hook.got()
	if len(msgs) != 4 || msgs[0].Reverts != "" || msgs[2].Reverts != id || msgs[3].Reverts != id {
		t.Fatalf("messages: %+v", msgs)
	}
	if !strings.Contains(msgs[2].Text, ", undoing run "+id) || msgs[2].Event != "start" || msgs[3].Event != "end" || msgs[3].Result != "ok" {
		t.Errorf("the revert's messages: %+v %+v", msgs[2], msgs[3])
	}

	// With --undo-on-failure the undo run sends its own start and end.
	c2 := newRevCtx(t)
	hook2 := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook2.URL)
	c2.tool.c.applyErr = errors.New("boom")
	out, _, err = c2.run("--target", "hooked", "s", "r", "ship", "--undo-on-failure", "--output", "json")
	wantCode(t, err, ExitFailed, "boom")
	fid := runIDOf(t, out)
	msgs = hook2.got()
	if len(msgs) != 4 || msgs[0].Reverts != "" || msgs[1].Result != "failed" || msgs[2].Reverts != fid || msgs[3].Reverts != fid || msgs[3].Result != "ok" {
		t.Errorf("messages with --undo-on-failure: %+v", msgs)
	}
}

// A revert plan that a later run made stale is refused at apply, with exit 8.
func TestRevertPlanGoneStale(t *testing.T) {
	c := newRevCtx(t)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	dir := t.TempDir()
	planFile := func(name string) string { return filepath.Join(dir, name) }
	as(t, "alice")
	c.mustRun("--target", "gated", "s", "r", "ship", "--plan", planFile("first.plan"))
	as(t, "bob")
	c.mustRun("plan", "approve", planFile("first.plan"))
	r1 := runIDOf(t, c.mustRun("apply", planFile("first.plan"), "--output", "json"))

	// A plan to undo it is made, and approved.
	as(t, "alice")
	c.mustRun("--target", "gated", "s", "r", "ship", "--revert", r1, "--plan", planFile("undo.plan"))
	as(t, "bob")
	c.mustRun("plan", "approve", planFile("undo.plan"))

	// Meanwhile the steps are changed again, by another run.
	c.tool.a.done, c.tool.b.done, c.tool.c.done = false, false, false
	as(t, "alice")
	c.mustRun("--target", "gated", "s", "r", "ship", "--plan", planFile("second.plan"))
	as(t, "bob")
	c.mustRun("plan", "approve", planFile("second.plan"))
	c.mustRun("apply", planFile("second.plan"))

	before := c.tool.ua.applies + c.tool.ub.applies + c.tool.uc.applies
	_, _, err := c.run("apply", planFile("undo.plan"))
	wantCode(t, err, ExitPlanRefused, "changed a, b, c after run "+r1[:8])
	if err != nil && !strings.Contains(err.Error(), "make a new plan") {
		t.Errorf("no hint: %v", err)
	}
	if c.tool.ua.applies+c.tool.ub.applies+c.tool.uc.applies != before {
		t.Error("a stale revert plan undid something")
	}
}

func TestRevertNeedsAnID(t *testing.T) {
	c := newRevCtx(t)
	for _, arg := range []string{"--revert=", "--revert= "} {
		_, _, err := c.run("--target", "prod", "s", "r", "ship", arg, "--reason", "x")
		wantCode(t, err, ExitUsage, "--revert needs the ID of a run")
	}
	if c.tool.a.applies != 0 {
		t.Error("an empty --revert ran the action forward")
	}
}

// When the undo itself fails, its webhook end says failed, as a revert's does.
func TestUndoOnFailureWebhookWhenUndoFails(t *testing.T) {
	c := newRevCtx(t)
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	c.tool.c.applyErr = errors.New("boom")
	c.tool.ub.applyErr = errors.New("locked")
	_, _, err := c.run("--target", "hooked", "s", "r", "ship", "--undo-on-failure")
	wantCode(t, err, ExitFailed, "undoing it failed")
	msgs := hook.got()
	if len(msgs) != 4 || msgs[1].Result != "failed" || msgs[3].Result != "failed" || msgs[3].FailedStep != "undo b" || msgs[3].Reverts == "" {
		t.Errorf("messages: %+v", msgs)
	}
	// A plain revert that fails says the same.
	c2 := newRevCtx(t)
	hook2 := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook2.URL)
	out, _, _ := c2.run("--target", "hooked", "s", "r", "ship", "--output", "json")
	c2.tool.ub.applyErr = errors.New("locked")
	_, _, err = c2.run("--target", "hooked", "s", "r", "ship", "--revert", runIDOf(t, out))
	wantCode(t, err, ExitFailed, "locked")
	if m := hook2.got(); len(m) != 4 || m[3].Result != "failed" {
		t.Errorf("messages of a failed revert: %+v", m)
	}
}
