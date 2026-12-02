package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// rehTool is a small system the rehearsal acts on. Each flag is a thing in it,
// which a step sets and an undo clears, so a test can see what a rehearsal left.
type rehTool struct {
	on                   map[string]bool
	applies              map[string]int
	failB                bool
	extra                []Action
	alpha, undoable, brk *fakeStep
}

func newRehTool() *rehTool {
	return &rehTool{on: map[string]bool{}, applies: map[string]int{}, failB: true}
}

// simStep sets on[name], and finds it in place when it is set already.
type simStep struct {
	rt   *rehTool
	name string
	undo bool // clears it instead
	fail error
}

func (s *simStep) Name() string { return s.name }
func (s *simStep) Check(context.Context, *engine.Env) (bool, error) {
	return !s.undo && s.rt.on[s.name], nil
}
func (s *simStep) Apply(context.Context, *engine.Env) error {
	if s.fail != nil {
		return s.fail
	}
	if s.undo {
		s.rt.on[strings.TrimPrefix(s.name, "un-")] = false
		return nil
	}
	s.rt.on[s.name] = true
	s.rt.applies[s.name]++
	return nil
}

// thing is a step that sets on[name], and the step that clears it.
func (rt *rehTool) thing(name string) (do, undo *simStep) {
	return &simStep{rt: rt, name: name}, &simStep{rt: rt, name: "un-" + name, undo: true}
}

func (rt *rehTool) systems() []System {
	step := func(name string) engine.Step { do, _ := rt.thing(name); return do }
	undoable := func(name string) engine.Step { do, undo := rt.thing(name); return engine.Undo(do, undo) }
	asks := func(name string) []engine.Step {
		return []engine.Step{undoable(name), &engine.Manual{StepName: "tell", Instruction: "tell them"}, undoable(name + "-after")}
	}
	brk := func() ([]engine.Step, error) {
		b := &fakeStep{name: "b"}
		if rt.failB {
			b.applyErr = errors.New("the system said no")
		}
		return []engine.Step{undoable("a-of-break"), engine.Undo(b, &fakeStep{name: "un-b"})}, nil
	}
	inner := Use{Path: "s r inner", Action: func() Action { return inner0(rt) }}
	actions := []Action{
		{Name: "alpha", Rehearse: &Rehearsal{}, Build: func(Values) ([]engine.Step, error) { return []engine.Step{step("alpha")}, nil }},
		{Name: "undoable", Rehearse: &Rehearsal{Undo: true}, Build: func(Values) ([]engine.Step, error) { return []engine.Step{undoable("undoable")}, nil }},
		{Name: "breaks", Rehearse: &Rehearsal{Undo: true}, Build: func(Values) ([]engine.Step, error) { return brk() }},
		{Name: "asks", Rehearse: &Rehearsal{Undo: true}, Build: func(Values) ([]engine.Step, error) { return asks("asks"), nil }},
		{Name: "asks-left", Rehearse: &Rehearsal{}, Build: func(Values) ([]engine.Step, error) { return asks("asks-left"), nil }},
		{Name: "never", Build: func(Values) ([]engine.Step, error) { return []engine.Step{step("never")}, nil }},
		{Name: "needs", Rehearse: &Rehearsal{}, Params: []Param{{Name: "host", Required: true}}, Build: func(Values) ([]engine.Step, error) { return []engine.Step{step("needs")}, nil }},
		inner0(rt),
		{Name: "outer", Rehearse: &Rehearsal{}, Uses: []Use{inner}, Build: func(v Values) ([]engine.Step, error) { return inner.Steps(v, "in", Values{}) }},
	}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: append(actions, rt.extra...)}}}}
}

func inner0(rt *rehTool) Action {
	return Action{Name: "inner", Steps: []engine.Step{&simStep{rt: rt, name: "inner"}}}
}

const rehConfig = `{"targets": {
  "prod": {"production": true, "settings": {"host": "db.prod"}},
  "stg": {"settings": {"host": "db.stg"}},
  "bare": {},
  "night": {"settings": {"host": "db.night"}, "windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "UTC"}]},
  "gated": {"settings": {"host": "db.gated"}, "require_plan": true}
}}`

type rehOut struct {
	rows   map[string]RehearseResult
	sum    rehearseSummary
	text   string
	stderr string
	err    error
}

type rehCtx struct {
	t     *testing.T
	state string
	cfg   string
	tool  *rehTool
}

func newRehCtx(t *testing.T) *rehCtx {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &rehCtx{t: t, state: t.TempDir(), cfg: writeConfig(t, rehConfig), tool: newRehTool()}
}

func (c *rehCtx) run(args ...string) (string, string, error) {
	c.t.Helper()
	return execute(c.t.Context(), c.state, c.tool.systems(), strings.NewReader(""), append([]string{"--config", c.cfg}, args...)...)
}

// rehearse runs `rehearse --target target` and reads its JSON.
func (c *rehCtx) rehearse(target string, args ...string) rehOut {
	c.t.Helper()
	out, errOut, err := c.run(append([]string{"--target", target, "rehearse", "--output", "json"}, args...)...)
	res := rehOut{rows: map[string]RehearseResult{}, stderr: errOut, err: err}
	for line := range strings.Lines(out) {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &head) != nil {
			c.t.Fatalf("not JSON: %q", line)
		}
		switch head.Type {
		case "rehearsal":
			var r RehearseResult
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				c.t.Fatal(err)
			}
			res.rows[r.Action] = r
		case "summary":
			if err := json.Unmarshal([]byte(line), &res.sum); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	return res
}

func (o rehOut) status(action string) string { return o.rows["s r "+action].Status }

func TestRehearseRefusesWhereItMustNot(t *testing.T) {
	c := newRehCtx(t)
	for _, tc := range []struct {
		name, cfg string
		args      []string
		want      string
	}{
		{"production", rehConfig, []string{"--target", "prod", "rehearse"}, "marked production"},
		{"a target the file doesn't have", rehConfig, []string{"--target", "ghost", "rehearse"}, "no target"},
		{"no target at all", rehConfig, []string{"rehearse"}, "needs a target"},
		{"no target marked production", `{"targets": {"stg": {"settings": {"host": "h"}}}}`, []string{"--target", "stg", "rehearse"}, `"production": true`},
		{"a bad --output", rehConfig, []string{"--target", "stg", "rehearse", "--output", "xml"}, "--output"},
		{"an action that matches nothing", rehConfig, []string{"--target", "stg", "rehearse", "--action", "nothing"}, "matches no action"},
		{"an action that doesn't opt in", rehConfig, []string{"--target", "stg", "rehearse", "--action", "s r never"}, "sets Rehearse"},
	} {
		cfg := writeConfig(t, tc.cfg)
		_, errOut, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), append([]string{"--config", cfg}, tc.args...)...)
		if ExitCode(err) != ExitUsage || !strings.Contains(err.Error()+errOut, tc.want) {
			t.Errorf("%s: exit %d, %v %s; want usage error with %q", tc.name, ExitCode(err), err, errOut, tc.want)
		}
	}
	if len(c.tool.applies) != 0 {
		t.Errorf("a refused rehearsal ran steps: %v", c.tool.applies)
	}
	// The default target is held to it too.
	cfg := writeConfig(t, `{"default": "prod", "targets": {"prod": {"production": true, "settings": {"host": "h"}}, "stg": {}}}`)
	if _, _, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), "--config", cfg, "rehearse"); ExitCode(err) != ExitUsage {
		t.Errorf("a production default: exit %d", ExitCode(err))
	}
	if len(c.tool.applies) != 0 {
		t.Errorf("ran %v", c.tool.applies)
	}
}

func TestRehearseRunsOnlyTheActionsThatOptIn(t *testing.T) {
	c := newRehCtx(t)
	o := c.rehearse("stg", "--action", "s r alpha")
	if o.err != nil || o.status("alpha") != rehearsedOK || len(o.rows) != 1 {
		t.Fatalf("%v %+v", o.err, o.rows)
	}
	// Without --action every opted-in action is a row, and `never` is not.
	c = newRehCtx(t)
	o = c.rehearse("stg")
	if _, ok := o.rows["s r never"]; ok || c.tool.applies["never"] != 0 {
		t.Error("an action that doesn't opt in was rehearsed")
	}
	for _, a := range []string{"alpha", "undoable", "breaks", "asks", "asks-left", "needs", "inner", "outer"} {
		if a == "inner" {
			continue // inner doesn't opt in
		}
		if _, ok := o.rows["s r "+a]; !ok {
			t.Errorf("no row for %s: %v", a, o.rows)
		}
	}
}

func TestRehearseABreakIsReportedWithItsStepAndLeftAlone(t *testing.T) {
	c := newRehCtx(t)
	o := c.rehearse("stg", "--action", "s r breaks")
	r := o.rows["s r breaks"]
	if r.Status != rehearsedBroke || r.Step != "b" || !strings.Contains(r.Error, "the system said no") || r.RunID == "" || r.Reverted || ExitCode(o.err) != ExitFailed {
		t.Fatalf("%+v exit %d", r, ExitCode(o.err))
	}
	if !c.tool.on["a-of-break"] {
		t.Error("a broken rehearsal was undone: what it left is the evidence")
	}
	// The next night skips it, and its state is the same run.
	before := c.tool.applies["a-of-break"]
	o = c.rehearse("stg", "--action", "s r breaks")
	r2 := o.rows["s r breaks"]
	if r2.Status != rehearsedBroke || !strings.Contains(r2.Error, "still broken since ") || !strings.Contains(r2.Error, "run "+short(r.RunID)) || r2.RunID != r.RunID || r2.Step != "b" || c.tool.applies["a-of-break"] != before {
		t.Errorf("%+v", r2)
	}
	if ExitCode(o.err) != ExitFailed {
		t.Errorf("a rehearsal still broken every night is exit 1: exit %d", ExitCode(o.err))
	}
	// The person resumes it: it is the same run, and the system is mended.
	c.tool.failB = false
	if out, errOut, err := c.run("--target", "stg", "s", "r", "breaks", "--resume"); err != nil {
		t.Fatalf("%v\n%s%s", err, out, errOut)
	}
	o = c.rehearse("stg", "--action", "s r breaks")
	if o.status("breaks") != rehearsedOK {
		t.Errorf("after the resume: %+v", o.rows)
	}
}

func TestRehearseAPersonsUnfinishedRunIsNotReplaced(t *testing.T) {
	c := newRehCtx(t)
	// A person's run stops at the manual step.
	_, _, err := c.run("--target", "stg", "s", "r", "asks-left", "--non-interactive", "--yes")
	if ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("exit %d", ExitCode(err))
	}
	runs, _, _ := c.run("--target", "stg", "runs", "--output", "json")
	id := ""
	var line struct {
		ID string `json:"run_id"`
	}
	for l := range strings.Lines(runs) {
		if json.Unmarshal([]byte(l), &line) == nil && line.ID != "" {
			id = line.ID
		}
	}
	applies := c.tool.applies["asks-left"]
	o := c.rehearse("stg", "--action", "s r asks-left")
	r := o.rows["s r asks-left"]
	if r.Status != rehearsedSkipped || !strings.Contains(r.Error, "unfinished run "+short(id)) || c.tool.applies["asks-left"] != applies {
		t.Errorf("%+v", r)
	}
	// A person's unfinished run is skipped, and doesn't change the exit code of a
	// night in which something else ran.
	if o := c.rehearse("stg", "--action", "s r alpha"); o.err != nil {
		t.Errorf("%v", o.err)
	}
	// The person's run is still the one --resume continues.
	if out, errOut, err := c.run("--target", "stg", "s", "r", "asks-left", "--resume", "--yes", "--non-interactive"); ExitCode(err) != ExitNeedsPerson {
		t.Errorf("resume: %v\n%s%s", err, out, errOut)
	}
}

func TestRehearseAManualStepIsNotABreak(t *testing.T) {
	c := newRehCtx(t)
	o := c.rehearse("stg", "--action", "s r asks")
	r := o.rows["s r asks"]
	if o.err != nil || r.Status != rehearsedNeeds || r.Step != "tell" || !r.Reverted || c.tool.on["asks"] {
		t.Errorf("%v %+v on=%v", o.err, r, c.tool.on)
	}
	if c.tool.applies["asks-after"] != 0 {
		t.Error("a step after the manual step ran")
	}
	// Without Undo it is left where it stopped, and the report says so.
	c = newRehCtx(t)
	o = c.rehearse("stg", "--action", "s r asks-left")
	r = o.rows["s r asks-left"]
	if o.err != nil || r.Status != rehearsedNeeds || r.Reverted || !c.tool.on["asks-left"] {
		t.Errorf("%v %+v", o.err, r)
	}
	out, _, err := c.run("--target", "stg", "rehearse", "--action", "s r asks")
	if err != nil || !strings.Contains(out, "needs a person at step tell, undone") {
		t.Errorf("%v\n%s", err, out)
	}
	c = newRehCtx(t)
	out, _, _ = c.run("--target", "stg", "rehearse", "--action", "s r asks-left")
	if !strings.Contains(out, "needs a person at step tell; the target is left as the run stopped") {
		t.Errorf("text:\n%s", out)
	}
}

func TestRehearseUndoPutsTheTargetBack(t *testing.T) {
	c := newRehCtx(t)
	o := c.rehearse("stg", "--action", "s r undoable")
	r := o.rows["s r undoable"]
	if r.Status != rehearsedOK || !r.Reverted || c.tool.on["undoable"] || c.tool.applies["undoable"] != 1 {
		t.Fatalf("%+v on=%v", r, c.tool.on)
	}
	// Tomorrow starts from the same place.
	o = c.rehearse("stg", "--action", "s r undoable")
	if o.status("undoable") != rehearsedOK || c.tool.applies["undoable"] != 2 {
		t.Errorf("%+v applies %d", o.rows, c.tool.applies["undoable"])
	}
	// Without Undo it is left done.
	o = c.rehearse("stg", "--action", "s r alpha")
	if o.rows["s r alpha"].Reverted || !c.tool.on["alpha"] {
		t.Errorf("%+v", o.rows)
	}
}

func TestRehearsalsAreOrdinaryRunsWithTheReasonRehearsal(t *testing.T) {
	c := newRehCtx(t)
	c.rehearse("stg", "--action", "s r undoable")
	out, _, err := c.run("--target", "stg", "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var forward, revert int
	for l := range strings.Lines(out) {
		var r runInfo
		if json.Unmarshal([]byte(l), &r) != nil {
			continue
		}
		if r.Reason != "rehearsal" {
			t.Errorf("run %s has reason %q", r.ID, r.Reason)
		}
		if r.Reverts != "" {
			revert++
		} else {
			forward++
		}
	}
	if forward != 1 || revert != 1 {
		t.Errorf("%d runs and %d reverts:\n%s", forward, revert, out)
	}
}

func TestRehearseSkipsWhatItMayNotRunAndSaysWhy(t *testing.T) {
	c := newRehCtx(t)
	setClock(t, time.Date(2026, 6, 3, 12, 0, 0, 0, time.UTC), "UTC") // Wednesday noon: the window of night is closed
	for _, tc := range []struct{ target, action, want string }{
		{"night", "alpha", "maintenance window is closed"},
		{"gated", "alpha", "needs an approved plan"},
		{"bare", "needs", "needs --host"},
	} {
		o := c.rehearse(tc.target, "--action", "s r "+tc.action)
		r := o.rows["s r "+tc.action]
		if r.Status != rehearsedSkipped || !strings.Contains(r.Error, tc.want) || r.RunID != "" {
			t.Errorf("%s: %+v", tc.target, r)
		}
		if ExitCode(o.err) != ExitCouldntCheck {
			t.Errorf("%s: a night with nothing rehearsed exits %d", tc.target, ExitCode(o.err))
		}
	}
	if len(c.tool.applies) != 0 {
		t.Errorf("a skipped action ran: %v", c.tool.applies)
	}
}

func TestRehearseLeavesAnActionAPersonIsRunning(t *testing.T) {
	c := newRehCtx(t)
	tgt := &target{name: "stg"}
	lease, err := store.Local(c.state).Dir(actionKey([]string{"s", "r", "alpha"}, tgt, Values{})).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	o := c.rehearse("stg", "--action", "s r alpha")
	if r := o.rows["s r alpha"]; r.Status != rehearsedSkipped || !strings.HasPrefix(r.Error, "busy") || c.tool.applies["alpha"] != 0 {
		t.Errorf("%+v", r)
	}
	// An action another action uses: its lock is the used action's own.
	lease2, err := store.Local(c.state).Dir(actionKey([]string{"s", "r", "inner"}, tgt, Values{})).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease2.Close()
	o = c.rehearse("stg", "--action", "s r outer")
	if r := o.rows["s r outer"]; r.Status != rehearsedSkipped || !strings.HasPrefix(r.Error, "busy") {
		t.Errorf("%+v", r)
	}
}

func TestRehearseExitCodesAndSummary(t *testing.T) {
	c := newRehCtx(t)
	o := c.rehearse("stg", "--action", "s r alpha")
	if o.err != nil || o.sum.Actions != 1 || o.sum.OK != 1 || o.sum.Target != "stg" {
		t.Errorf("%v %+v", o.err, o.sum)
	}
	// A break anywhere is exit 1, whatever else worked.
	c = newRehCtx(t)
	o = c.rehearse("stg")
	if ExitCode(o.err) != ExitFailed || o.sum.Broke != 1 || o.sum.NeedsPerson != 2 || o.sum.OK < 3 {
		t.Errorf("exit %d, %+v", ExitCode(o.err), o.sum)
	}
	// The text.
	c = newRehCtx(t)
	out, _, err := c.run("--target", "stg", "rehearse", "--action", "s r breaks")
	if ExitCode(err) != ExitFailed || !strings.Contains(out, "BROKE at step b: ") || !strings.Contains(out, "rehearsed on target stg") || !strings.Contains(out, "1 action: 0 ok, 1 broke, 0 needed a person, 0 skipped") {
		t.Errorf("%v\n%s", err, out)
	}
}

// rot sees a rehearsal: a process rehearsed on staging is not stale, and still
// staging-only.
func TestRotSeesARehearsal(t *testing.T) {
	c := newRehCtx(t)
	c.rehearse("stg", "--action", "s r alpha")
	out, _, err := c.run("rot", "--all", "--action", "s r alpha", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var row RotRow
	for l := range strings.Lines(out) {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(l), &head) == nil && head.Type == "process" {
			if err := json.Unmarshal([]byte(l), &row); err != nil {
				t.Fatal(err)
			}
		}
	}
	var codes []string
	for _, r := range row.Reasons {
		codes = append(codes, r.Code)
	}
	if fmt.Sprint(codes) != "[staging-only]" || len(row.LastOK) != 1 || row.LastOK[0].Target != "stg" {
		t.Errorf("rot says %v, last ok %+v", codes, row.LastOK)
	}
}

// A target from an inventory can't be shown not to be production.
func TestRehearseRefusesAnInventoryTarget(t *testing.T) {
	c := newRehCtx(t)
	cfg := inventoryDir(t, `{"prod": {"production": true, "settings": {"host": "p"}}}`,
		`{"output_settings": ["host"], "command": ["./hosts.sh"]}`, threeWeb)
	_, _, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), "--config", cfg, "--target", "web-1", "rehearse")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "isn't one the targets file names") {
		t.Errorf("exit %d: %v", ExitCode(err), err)
	}
	if len(c.tool.applies) != 0 {
		t.Errorf("ran %v", c.tool.applies)
	}
}

// A run that is going has an unfinished state too: it is busy, not waiting.
func TestRehearseAnActionBeingRunIsBusyNotUnfinished(t *testing.T) {
	c := newRehCtx(t)
	if _, _, err := c.run("--target", "stg", "s", "r", "asks-left", "--non-interactive", "--yes"); ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("exit %d", ExitCode(err))
	}
	lease, err := store.Local(c.state).Dir(actionKey([]string{"s", "r", "asks-left"}, &target{name: "stg"}, Values{})).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	r := c.rehearse("stg", "--action", "s r asks-left").rows["s r asks-left"]
	if r.Status != rehearsedSkipped || !strings.HasPrefix(r.Error, "busy") {
		t.Errorf("%+v", r)
	}
}

func TestDocsSayWhichActionsAreRehearsed(t *testing.T) {
	c := newRehCtx(t)
	out, _, err := c.run("docs")
	if err != nil {
		t.Fatal(err)
	}
	section := func(action string) string {
		_, rest, _ := strings.Cut(out, "#### s r "+action+"\n")
		sec, _, _ := strings.Cut(rest, "\n#### ")
		return sec
	}
	if got := section("undoable"); !strings.Contains(got, "Rehearsed: the `rehearse` command runs it on a target that isn't production, and undoes it afterwards.") {
		t.Errorf("undoable:\n%s", got)
	}
	if got := section("alpha"); !strings.Contains(got, "runs it on a target that isn't production.") || strings.Contains(got, "undoes") {
		t.Errorf("alpha:\n%s", got)
	}
	if got := section("never"); strings.Contains(got, "Rehearsed") {
		t.Errorf("never:\n%s", got)
	}
}

func TestRehearseAFailedUndoIsABreak(t *testing.T) {
	c := newRehCtx(t)
	failing := &fakeStep{name: "un-uf", applyErr: errors.New("undo said no")}
	do := &fakeStep{name: "uf", onApply: func() { c.tool.on["uf"] = true }}
	c.tool.extra = []Action{{Name: "undo-fails", Rehearse: &Rehearsal{Undo: true}, Steps: []engine.Step{engine.Undo(do, failing)}}}
	o := c.rehearse("stg", "--action", "s r undo-fails")
	r := o.rows["s r undo-fails"]
	if r.Status != rehearsedBroke || r.Step != "undo uf" || !strings.Contains(r.Error, "the undo of run ") || !strings.Contains(r.Error, "undo said no") || r.Reverted || r.RunID == "" || ExitCode(o.err) != ExitFailed {
		t.Fatalf("%+v exit %d", r, ExitCode(o.err))
	}
	// The run it names is the undo's, which is the unfinished one.
	o = c.rehearse("stg", "--action", "s r undo-fails")
	if r2 := o.rows["s r undo-fails"]; r2.Status != rehearsedBroke || !strings.Contains(r2.Error, "still broken since ") || !strings.Contains(r2.Error, short(r.RunID)) {
		t.Errorf("%+v (undo run %s)", r2, r.RunID)
	}
}

func TestRehearseSaysNothingToDoWhenEverythingWasInPlace(t *testing.T) {
	c := newRehCtx(t)
	c.rehearse("stg", "--action", "s r alpha")
	o := c.rehearse("stg", "--action", "s r alpha")
	r := o.rows["s r alpha"]
	if r.Status != rehearsedOK || !r.NothingToDo || r.Reverted || c.tool.applies["alpha"] != 1 {
		t.Errorf("%+v applies %d", r, c.tool.applies["alpha"])
	}
	out, _, _ := c.run("--target", "stg", "rehearse", "--action", "s r alpha")
	if !strings.Contains(out, "ok, nothing to do") {
		t.Errorf("text:\n%s", out)
	}
	// An action that changes something and is undone isn't "nothing to do".
	if r := c.rehearse("stg", "--action", "s r undoable").rows["s r undoable"]; r.NothingToDo || !r.Reverted {
		t.Errorf("%+v", r)
	}
}

func TestRehearsePassesAGateAndShowsWhatABrokenRunPrinted(t *testing.T) {
	c := newRehCtx(t)
	do := &simStep{rt: c.tool, name: "after-gate"}
	c.tool.extra = []Action{{Name: "gated", Rehearse: &Rehearsal{}, Steps: []engine.Step{&engine.Gate{StepName: "confirm", Summary: "Do it."}, do}}}
	o := c.rehearse("stg", "--action", "s r gated")
	if o.err != nil || o.status("gated") != rehearsedOK || !c.tool.on["after-gate"] {
		t.Fatalf("a gate stopped it: %v %+v", o.err, o.rows)
	}
	out, _, err := c.run("--target", "stg", "rehearse", "--action", "s r breaks")
	if ExitCode(err) != ExitFailed || !strings.Contains(out, "output of s r breaks before it broke:") || !strings.Contains(out, "a-of-break") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestRehearseActionIsNotAWordPrefix(t *testing.T) {
	c := newRehCtx(t)
	_, _, err := c.run("--target", "stg", "rehearse", "--action", "s r alph")
	if ExitCode(err) != ExitUsage {
		t.Errorf("exit %d", ExitCode(err))
	}
}

// A signal stops the rehearsal after the action that is running, and the report
// of the ones already rehearsed is printed.
func TestRehearseAnInterruptReportsWhatWasDone(t *testing.T) {
	c := newRehCtx(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.tool.extra = []Action{{Name: "zz-stops", Rehearse: &Rehearsal{}, Steps: []engine.Step{&fakeStep{name: "stop", onApply: cancel}}}}
	out, _, err := execute(ctx, c.state, c.tool.systems(), strings.NewReader(""), "--config", c.cfg, "--target", "stg", "rehearse", "--action", "s r", "--output", "json")
	if err == nil || ExitCode(err) != ExitInterrupted {
		t.Fatalf("exit %d: %v", ExitCode(err), err)
	}
	if !strings.Contains(out, `"action":"s r alpha"`) || !strings.Contains(out, `"type":"summary"`) {
		t.Errorf("no report of what was done:\n%s", out)
	}
}

// A run that found everything in place has nothing to undo: the undo is not run.
func TestRehearseDoesNotUndoWhatItDidNotChange(t *testing.T) {
	c := newRehCtx(t)
	c.tool.on["undoable"] = true // already there
	r := c.rehearse("stg", "--action", "s r undoable").rows["s r undoable"]
	if r.Status != rehearsedOK || !r.NothingToDo || r.Reverted || !c.tool.on["undoable"] {
		t.Errorf("%+v on=%v", r, c.tool.on)
	}
}

// A rehearsal that asked for a person is waiting, not broken, every night.
func TestRehearseAManualStepIsStillNotABreakOnTheSecondNight(t *testing.T) {
	c := newRehCtx(t)
	c.rehearse("stg", "--action", "s r asks-left")
	for night := 2; night <= 3; night++ {
		o := c.rehearse("stg", "--action", "s r asks-left")
		r := o.rows["s r asks-left"]
		if o.err != nil || r.Status != rehearsedNeeds || r.Step != "tell" || !strings.Contains(r.Error, "still waiting for a person at step tell since ") || r.RunID == "" {
			t.Fatalf("night %d: %v %+v", night, o.err, r)
		}
	}
	out, _, err := c.run("--target", "stg", "rehearse", "--action", "s r asks-left")
	if err != nil || !strings.Contains(out, "still waiting for a person at step tell since") || strings.Contains(out, "BROKE") {
		t.Errorf("%v\n%s", err, out)
	}
	if c.tool.applies["asks-left"] != 1 {
		t.Errorf("it ran again: %d", c.tool.applies["asks-left"])
	}
}

// Undo on a process with a step that has no undo is a break every night, before anything runs.
func TestRehearseAStepWithNoUndoIsCaughtBeforeItRuns(t *testing.T) {
	c := newRehCtx(t)
	do := &simStep{rt: c.tool, name: "nu"}
	c.tool.extra = []Action{{Name: "no-undo", Rehearse: &Rehearsal{Undo: true}, Steps: []engine.Step{do}}}
	for night := 1; night <= 2; night++ {
		o := c.rehearse("stg", "--action", "s r no-undo")
		r := o.rows["s r no-undo"]
		if ExitCode(o.err) != ExitFailed || r.Status != rehearsedBroke || r.Step != "nu" || !strings.Contains(r.Error, "step nu has no undo") || r.RunID != "" {
			t.Fatalf("night %d: %v %+v", night, o.err, r)
		}
	}
	if c.tool.applies["nu"] != 0 {
		t.Error("it ran")
	}
}

// A gate, a manual step and a used action's undoable steps need no undo of their own.
func TestRehearseUndoCheckLeavesGatesManualStepsAndUsedActionsAlone(t *testing.T) {
	c := newRehCtx(t)
	do, undo := c.tool.thing("u1")
	inner := Use{Path: "s r inner-u", Action: func() Action {
		return Action{Name: "inner-u", Steps: []engine.Step{engine.Undo(&simStep{rt: c.tool, name: "iu"}, &simStep{rt: c.tool, name: "un-iu", undo: true})}}
	}}
	c.tool.extra = []Action{
		{Name: "inner-u", Steps: []engine.Step{engine.Undo(&simStep{rt: c.tool, name: "iu"}, &simStep{rt: c.tool, name: "un-iu", undo: true})}},
		{Name: "mixed", Rehearse: &Rehearsal{Undo: true}, Steps: []engine.Step{&engine.Gate{StepName: "ok?", Summary: "go"}, engine.Undo(do, undo), &engine.Manual{StepName: "m", Instruction: "tell"}}},
		{Name: "composed", Rehearse: &Rehearsal{Undo: true}, Uses: []Use{inner}, Build: func(v Values) ([]engine.Step, error) { return inner.Steps(v, "in", Values{}) }},
	}
	o := c.rehearse("stg", "--action", "s r mixed")
	if r := o.rows["s r mixed"]; r.Status != rehearsedNeeds || strings.Contains(r.Error, "no undo") {
		t.Errorf("mixed: %+v", r)
	}
	o = c.rehearse("stg", "--action", "s r composed")
	if r := o.rows["s r composed"]; r.Status != rehearsedOK || !r.Reverted {
		t.Errorf("composed: %+v", r)
	}
}

// A line says a run once.
func TestRehearseTextNamesAStillBrokenRunOnce(t *testing.T) {
	c := newRehCtx(t)
	id := c.rehearse("stg", "--action", "s r breaks").rows["s r breaks"].RunID
	out, _, _ := c.run("--target", "stg", "rehearse", "--action", "s r breaks")
	line, _, _ := strings.Cut(strings.SplitN(out, "BROKE", 2)[1], "\n")
	if !strings.Contains(line, "still broken since") || strings.Count(line, short(id)) != 2 { // "run <id>" and "(runs show <id>)"
		t.Errorf("%q", line)
	}
	if strings.Contains(line, "left as it stopped") {
		t.Errorf("the run is named again: %q", line)
	}
}

// A rehearsal doesn't wait for a time: an action that parks stops at the park,
// is skipped (neither passed nor broken), and a later rehearsal leaves the parked run alone.
func TestRehearseAParkingAction(t *testing.T) {
	c := newRehCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.tool.extra = []Action{{Name: "soak", Rehearse: &Rehearsal{}, Steps: []engine.Step{&fakeStep{name: "lower"}, engine.WaitFor("soak", 24*time.Hour)}}}
	o := c.rehearse("stg", "--action", "s r soak")
	r := o.rows["s r soak"]
	if r.Status != rehearsedSkipped || !strings.Contains(r.Error, "parked") || !strings.Contains(r.Error, "neither passed nor broken") || o.sum.Broke != 0 {
		t.Fatalf("first: %+v %+v", r, o.sum)
	}
	o = c.rehearse("stg", "--action", "s r soak")
	if r := o.rows["s r soak"]; r.Status != rehearsedSkipped || !strings.Contains(r.Error, "parked at step soak until Tue 2026-03-03 09:00 UTC") || !strings.Contains(r.Error, "resume it or abandon it first") {
		t.Errorf("second: %+v", r)
	}
}
