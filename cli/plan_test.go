package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// as makes the operating system say the user is name.
func as(t *testing.T, name string) {
	t.Helper()
	old := operator
	operator = func() string { return name }
	t.Cleanup(func() { operator = old })
}

// planTool is the action s r ship, with steps a, b and c and a host taken
// from the target. Its version is part of its fingerprint.
type planTool struct {
	a, b, c *fakeStep
	version string
	manual  bool
}

func newPlanTool() *planTool {
	return &planTool{a: &fakeStep{name: "a", done: true}, b: &fakeStep{name: "b"}, c: &fakeStep{name: "c"}, version: "1"}
}

func (pt *planTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:    "ship",
		Version: pt.version,
		Params:  []Param{{Name: "host"}},
		Build: func(Values) ([]engine.Step, error) {
			steps := []engine.Step{pt.a, pt.b}
			if pt.manual {
				steps = append(steps, &engine.Manual{StepName: "tell", Instruction: "tell the readers"})
			}
			return append(steps, pt.c), nil
		},
	}}}}}}
}

const planConfig = `{"targets": {
  "prod": {"settings": {"host": "db.prod"}, "require_reason": true},
  "other": {"settings": {"host": "db.other"}}
}}`

// pctx is one directory of state, one plan file and one targets file.
type pctx struct {
	t         *testing.T
	state     string
	plan, cfg string
	tool      *planTool
	in        string
}

func newPctx(t *testing.T, config string) *pctx {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &pctx{t: t, state: t.TempDir(), plan: filepath.Join(t.TempDir(), "change.plan"), cfg: writeConfig(t, config), tool: newPlanTool()}
}

func (p *pctx) run(args ...string) (string, string, error) {
	p.t.Helper()
	return execute(p.t.Context(), p.state, p.tool.systems(), strings.NewReader(p.in), append([]string{"--config", p.cfg}, args...)...)
}

func (p *pctx) mustRun(args ...string) string {
	p.t.Helper()
	out, errOut, err := p.run(args...)
	if err != nil {
		p.t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
	}
	return out + errOut
}

func (p *pctx) makePlan(extra ...string) string {
	p.t.Helper()
	return p.mustRun(append([]string{"--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-1234 ship it"}, extra...)...)
}

func (p *pctx) read() *planFile {
	p.t.Helper()
	data, err := os.ReadFile(p.plan)
	if err != nil {
		p.t.Fatal(err)
	}
	pf := &planFile{}
	if err := json.Unmarshal(data, pf); err != nil {
		p.t.Fatal(err)
	}
	return pf
}

// edit changes the plan file's JSON text, without fixing its digest.
func (p *pctx) edit(from, to string) {
	p.t.Helper()
	data, err := os.ReadFile(p.plan)
	if err != nil {
		p.t.Fatal(err)
	}
	if !strings.Contains(string(data), from) {
		p.t.Fatalf("the plan lacks %q:\n%s", from, data)
	}
	if err := os.WriteFile(p.plan, []byte(strings.Replace(string(data), from, to, 1)), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func wantCode(t *testing.T, err error, code int, text string) {
	t.Helper()
	if ExitCode(err) != code || err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("err = %v (exit %d), want exit %d with %q", err, ExitCode(err), code, text)
	}
}

func TestPlanHappyPath(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")

	// 1. A plan is a dry run that is saved: nothing changes.
	out := p.makePlan()
	for _, want := range []string{"would-skip  a", "would-apply b", "would-apply c", "saved plan ", "good until 2026-03-03 10:00:00 UTC", "someone other than alice approves it with: tool plan approve "} {
		if !strings.Contains(out, want) {
			t.Errorf("planning lacks %q:\n%s", want, out)
		}
	}
	if p.tool.b.applies+p.tool.c.applies != 0 {
		t.Error("planning changed something")
	}
	if entries, _ := os.ReadDir(p.state); len(entries) != 0 {
		t.Errorf("planning wrote state: %v", entries)
	}
	pf := p.read()
	if pf.PlannedBy != "alice" || pf.Target != "prod" || pf.Reason != "CHG-1234 ship it" || pf.Values["host"] != "db.prod" || pf.Process == "" || pf.Approved != nil {
		t.Errorf("plan = %+v", pf)
	}
	if info, err := os.Stat(p.plan); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("plan file: %v %v", info, err)
	}

	// 2. Someone reads it and approves it.
	shown := p.mustRun("plan", "show", p.plan)
	for _, want := range []string{"s r ship on target prod", "with host=db.prod", "planned by alice at 2026-03-02 10:00:00 UTC: CHG-1234 ship it", "not approved yet", "would-skip  a", "would-apply b"} {
		if !strings.Contains(shown, want) {
			t.Errorf("plan show lacks %q:\n%s", want, shown)
		}
	}
	as(t, "bob")
	if out := p.mustRun("plan", "approve", p.plan); !strings.Contains(out, "approved plan "+pf.id()+" as bob; apply it with: tool apply ") {
		t.Errorf("approve:\n%s", out)
	}
	if ap := p.read().Approved; ap == nil || ap.By != "bob" || !ap.At.Equal(utcTime("2026-03-02 10:00")) {
		t.Errorf("approval = %+v", ap)
	}
	if shown := p.mustRun("plan", "show", p.plan); !strings.Contains(shown, "approved by bob at 2026-03-02 10:00:00 UTC") {
		t.Errorf("plan show:\n%s", shown)
	}

	// 3. It is applied: that action, those values, and nothing else.
	as(t, "carol")
	setClock(t, utcTime("2026-03-02 12:00"), "UTC")
	out = p.mustRun("apply", p.plan)
	if !strings.Contains(out, "applied     b") || !strings.Contains(out, "applied     c") || !strings.Contains(out, "skipped     a") {
		t.Errorf("apply:\n%s", out)
	}
	if p.tool.b.applies != 1 || p.tool.c.applies != 1 || p.tool.a.applies != 0 {
		t.Errorf("applies: a %d, b %d, c %d", p.tool.a.applies, p.tool.b.applies, p.tool.c.applies)
	}
	if ap := p.read().Applied; ap == nil || ap.By != "carol" || ap.RunID == "" {
		t.Errorf("applied = %+v", ap)
	}

	// 4. The record says who planned, approved and applied it.
	audit := readAudits(t, p.state)
	for _, want := range []string{`"plan":{"id":"` + pf.id() + `","planned_by":"alice"`, `"approved_by":"bob"`, `"reason":"CHG-1234 ship it"`} {
		if !strings.Contains(audit, want) {
			t.Errorf("audit lacks %s:\n%s", want, audit)
		}
	}
	list, _, _ := p.run("runs", "--output", "json")
	id := list[strings.Index(list, `"run_id":"`)+len(`"run_id":"`):][:8]
	show := p.mustRun("runs", "show", id)
	if !strings.Contains(show, "plan  ") || !strings.Contains(show, "planned by alice at 2026-03-02 10:00:00 UTC, approved by bob at 2026-03-02 10:00:00 UTC") {
		t.Errorf("runs show:\n%s", show)
	}
	md := p.mustRun("runs", "show", id, "--output", "markdown")
	if !strings.Contains(md, "| Plan | `"+pf.id()+"`, planned by `alice` at 2026-03-02 10:00:00 UTC, approved by `bob` at 2026-03-02 10:00:00 UTC |") {
		t.Errorf("change record:\n%s", md)
	}
}

func TestPlanApproval(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	// The person who planned can't approve, and can't apply it unapproved.
	_, _, err := p.run("plan", "approve", p.plan)
	wantCode(t, err, ExitPlanRefused, "was made by alice: a plan is approved by someone else")
	_, _, err = p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "is not approved yet: someone other than alice approves it with: tool plan approve ")
	if p.read().Approved != nil || p.tool.b.applies != 0 {
		t.Error("a refused approval or apply changed something")
	}
	// Someone else approves once.
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	as(t, "carol")
	_, _, err = p.run("plan", "approve", p.plan)
	wantCode(t, err, ExitPlanRefused, "is already approved by bob")
	// The planner may apply what someone else approved.
	as(t, "alice")
	p.mustRun("apply", p.plan)
}

func TestPlanApplyOnce(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.mustRun("apply", p.plan)
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "is applied by bob at 2026-03-02 10:00:00 UTC; make a new plan")
	_, _, err = p.run("plan", "approve", p.plan)
	wantCode(t, err, ExitPlanRefused, "applied")
	if p.tool.b.applies != 1 {
		t.Errorf("b applied %d times", p.tool.b.applies)
	}
	// An apply that failed can be tried again: the plan stays approved.
	q := newPctx(t, planConfig)
	as(t, "alice")
	q.makePlan()
	as(t, "bob")
	q.mustRun("plan", "approve", q.plan)
	q.tool.c.applyErr = errors.New("boom")
	if _, _, err := q.run("apply", q.plan); ExitCode(err) != ExitFailed {
		t.Fatalf("failed apply: %v", err)
	}
	if q.read().Applied != nil {
		t.Error("a failed apply marked the plan applied")
	}
	q.tool.c.applyErr = nil
	// The plan stays approved and started: --resume continues its own run.
	if pf := q.read(); pf.Applied != nil || pf.Started == nil || pf.Started.RunID == "" || pf.Started.By != "bob" {
		t.Errorf("plan after a failed apply = %+v", pf)
	}
	_, _, err = q.run("apply", q.plan)
	wantCode(t, err, ExitPlanRefused, "was started by bob at 2026-03-02 10:00:00 UTC, and didn't finish; continue that run with: tool apply ")
	out := q.mustRun("apply", q.plan, "--resume")
	if !strings.Contains(out, "resumed     b") || !strings.Contains(out, "applied     c") {
		t.Errorf("resumed apply:\n%s", out)
	}
	if q.read().Applied == nil || q.tool.b.applies != 1 {
		t.Error("the plan wasn't marked applied, or b ran again")
	}
	// A plan whose apply finished is used up.
	_, _, err = q.run("apply", q.plan, "--resume")
	wantCode(t, err, ExitPlanRefused, "is applied by bob")
}

func TestPlanExpiry(t *testing.T) {
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "h"}, "plan_expires_after": "90m"}}}`)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	if got := p.read().Expires; !got.Equal(utcTime("2026-03-02 11:30")) {
		t.Errorf("expires = %s, want 90 minutes on", got)
	}
	as(t, "bob")
	// One minute short, it works: approve, then it runs out before apply.
	setClock(t, utcTime("2026-03-02 11:29"), "UTC")
	p.mustRun("plan", "approve", p.plan)
	setClock(t, utcTime("2026-03-02 11:30"), "UTC")
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "is expired at 2026-03-02 11:30:00 UTC; make a new plan")
	if p.tool.b.applies != 0 {
		t.Error("an expired plan ran")
	}
	// An unapproved one can't be approved after it.
	q := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	q.makePlan()
	if got := q.read().Expires; !got.Equal(utcTime("2026-03-03 10:00")) {
		t.Errorf("default expiry = %s, want a day on", got)
	}
	as(t, "bob")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	_, _, err = q.run("plan", "approve", q.plan)
	wantCode(t, err, ExitPlanRefused, "expired")
	// A target's plan_expires_after is checked when the file is read.
	for _, bad := range []string{`"soon"`, `"30s"`, `"2400h"`, `"-1h"`} {
		cfg := writeConfig(t, `{"targets": {"prod": {"plan_expires_after": `+bad+`}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), q.tool.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship", "--dry-run")
		wantCode(t, err, ExitUsage, "plan_expires_after")
	}
}

// plan_expires_after takes the forms every duration people write takes: days
// and weeks as well as hours and minutes.
func TestPlanExpiresAfterInDaysAndWeeks(t *testing.T) {
	for _, tc := range []struct{ after, expires string }{
		{"2d", "2026-03-04 10:00"},
		{"1w", "2026-03-09 10:00"},
		{"36h", "2026-03-03 22:00"},
		{"90d", "2026-05-31 10:00"},
	} {
		p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "h"}, "plan_expires_after": "`+tc.after+`"}}}`)
		setClock(t, utcTime("2026-03-02 10:00"), "UTC")
		as(t, "alice")
		p.makePlan()
		if got := p.read().Expires; !got.Equal(utcTime(tc.expires)) {
			t.Errorf("plan_expires_after %q: expires = %s, want %s", tc.after, got, tc.expires)
		}
	}
	for _, bad := range []string{`"91d"`, `"13w"`, `"0d"`, `"-1d"`, `"1.5d"`, `"d"`, `"1d12h"`} {
		cfg := writeConfig(t, `{"targets": {"prod": {"plan_expires_after": `+bad+`}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), newPctx(t, planConfig).tool.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship", "--dry-run")
		wantCode(t, err, ExitUsage, "plan_expires_after")
	}
}

func TestPlanTampering(t *testing.T) {
	for _, tt := range []struct {
		name     string
		approved bool
		from, to string
	}{
		{"values", false, `"host":"db.prod"`, `"host":"db.other"`},
		{"target", false, `"target":"prod"`, `"target":"other"`},
		{"a step's result", false, `"result":"would-skip"`, `"result":"would-apply"`},
		{"the planner", false, `"planned_by":"alice"`, `"planned_by":"bob"`},
		{"the expiry", false, `"expires":"2026-03-03T10:00:00Z"`, `"expires":"2027-03-03T10:00:00Z"`},
		{"who approved", true, `"by":"bob"`, `"by":"carol"`},
		{"when it was approved", true, `"at":"2026-03-02T10:00:00Z","sum"`, `"at":"2026-03-02T10:01:00Z","sum"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPctx(t, planConfig)
			setClock(t, utcTime("2026-03-02 10:00"), "UTC")
			as(t, "alice")
			p.makePlan()
			if tt.approved {
				as(t, "bob")
				p.mustRun("plan", "approve", p.plan)
			}
			p.edit(tt.from, tt.to)
			as(t, "carol")
			for _, args := range [][]string{{"plan", "show", p.plan}, {"plan", "approve", p.plan}, {"apply", p.plan}} {
				_, _, err := p.run(args...)
				wantCode(t, err, ExitPlanRefused, "was edited since it was made")
			}
			if p.tool.b.applies != 0 {
				t.Error("an edited plan ran")
			}
		})
	}
	// Approval removed, or added by hand, doesn't work either.
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	p.edit(`"digest":"`, `"approved":{"by":"bob","at":"2026-03-02T10:00:00Z","sum":"0000"},"digest":"`)
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "was edited since it was made")
	// Not a plan at all.
	bad := filepath.Join(t.TempDir(), "x.plan")
	os.WriteFile(bad, []byte("{}"), 0o600)
	_, _, err = p.run("apply", bad)
	wantCode(t, err, ExitUsage, "is not a plan")
	os.WriteFile(bad, []byte("nonsense"), 0o600)
	_, _, err = p.run("plan", "show", bad)
	wantCode(t, err, ExitUsage, "is not a plan")
	_, _, err = p.run("plan", "show", filepath.Join(t.TempDir(), "missing.plan"))
	wantCode(t, err, ExitUsage, "no such file")
}

func TestPlanMustMatch(t *testing.T) {
	setup := func(t *testing.T) *pctx {
		p := newPctx(t, planConfig)
		setClock(t, utcTime("2026-03-02 10:00"), "UTC")
		as(t, "alice")
		p.makePlan()
		as(t, "bob")
		p.mustRun("plan", "approve", p.plan)
		return p
	}
	apply := func(p *pctx, args ...string) error {
		_, _, err := p.run(append([]string{"apply", p.plan}, args...)...)
		return err
	}
	t.Run("the steps changed", func(t *testing.T) {
		p := setup(t)
		p.tool.version = "2" // the same steps by name, doing something else
		wantCode(t, apply(p), ExitPlanRefused, "the steps of s r ship changed since the plan was made (fingerprint ")
		if p.tool.b.applies != 0 {
			t.Error("it ran")
		}
	})
	t.Run("another step", func(t *testing.T) {
		p := setup(t)
		p.tool.manual = true
		wantCode(t, apply(p), ExitPlanRefused, "the steps of s r ship changed")
	})
	t.Run("the target's value changed", func(t *testing.T) {
		p := setup(t)
		p.cfg = writeConfig(t, strings.Replace(planConfig, `"host": "db.prod"`, `"host": "db.elsewhere"`, 1))
		wantCode(t, apply(p), ExitPlanRefused, `target prod sets host to "db.elsewhere" now, and the plan was made with "db.prod"`)
	})
	t.Run("the target is gone", func(t *testing.T) {
		p := setup(t)
		p.cfg = writeConfig(t, `{"targets": {"other": {}}}`)
		wantCode(t, apply(p), ExitUsage, "is for target prod, which ")
	})
	t.Run("another target is asked for", func(t *testing.T) {
		p := setup(t)
		_, _, err := p.run("--target", "other", "apply", p.plan)
		wantCode(t, err, ExitUsage, "is for target prod")
		// The same one is fine, and a default target doesn't replace it.
		p.cfg = writeConfig(t, `{"default": "other", "targets": {`+planConfig[len(`{"targets": {`):])
		p.mustRun("--target", "prod", "apply", p.plan)
		if p.tool.b.applies != 1 {
			t.Error("b didn't run")
		}
	})
	t.Run("a tool without the action", func(t *testing.T) {
		p := setup(t)
		_, _, err := execute(t.Context(), p.state, newReasonTool().systems(), strings.NewReader(""), "--config", p.cfg, "apply", p.plan)
		wantCode(t, err, ExitUsage, `is for "s r ship", which this tool has no action for`)
	})
}

// A step the plan found done must still be: the check runs again before
// anything changes, and again before each step.
func TestPlanSystemChanged(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)

	// Someone undid the planned-as-done step a since.
	p.tool.a.done = false
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "found 1 step already done, and a would change something now; the systems changed since the plan was made: make the plan again")
	if p.tool.a.applies+p.tool.b.applies+p.tool.c.applies != 0 {
		t.Error("a step ran before the refusal")
	}
	if entries, _ := os.ReadDir(p.state); len(entries) != 0 {
		t.Errorf("the refused apply left %v", entries)
	}
	if p.read().Applied != nil {
		t.Error("the plan was marked applied")
	}
	p.tool.a.done = true

	// A step planned to change that is done now is skipped, as in any run.
	p.tool.b.done = true
	out := p.mustRun("apply", p.plan)
	if !strings.Contains(out, "skipped     b") || p.tool.b.applies != 0 || p.tool.c.applies != 1 {
		t.Errorf("b was done since:\n%s", out)
	}
}

// Between the check before everything and a step's own, a step the plan found
// done can change too: the run stops at it, before it changes anything.
func TestPlanNoChangeStep(t *testing.T) {
	p := newPctx(t, planConfig)
	p.tool.a.done = false // to change when planned
	p.tool.b.done = true  // done when planned
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	// a's apply undoes b, as a change by someone else while the run goes on.
	p.tool.a.onApply = func() { p.tool.b.done = false }
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, `step "b": check: this step would change something the approved plan did not`)
	if p.tool.a.applies != 1 || p.tool.b.applies != 0 || p.tool.c.applies != 0 {
		t.Errorf("applies: a %d, b %d, c %d", p.tool.a.applies, p.tool.b.applies, p.tool.c.applies)
	}
	if p.read().Applied != nil {
		t.Error("the plan was marked applied")
	}
}

func TestPlanRequiredByTarget(t *testing.T) {
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_plan": true}}}`)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	_, _, err := p.run("--target", "prod", "s", "r", "ship")
	wantCode(t, err, ExitPlanRefused, "target prod needs an approved plan: make one with the same values and --plan FILE, have someone else approve it with tool plan approve FILE, then run tool apply FILE")
	if p.tool.b.applies != 0 {
		t.Error("a plain run went ahead")
	}
	// A dry run and a plan are allowed, as is applying one.
	p.mustRun("--target", "prod", "s", "r", "ship", "--dry-run")
	p.mustRun("--target", "prod", "s", "r", "ship", "--plan", p.plan)
	_, _, err = p.run("--target", "prod", "s", "r", "ship", "--resume")
	wantCode(t, err, ExitPlanRefused, "needs an approved plan")
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.mustRun("apply", p.plan)
	if p.tool.b.applies != 1 {
		t.Error("the plan didn't run")
	}
	// A target that doesn't ask for it runs plainly.
	q := newPctx(t, planConfig)
	q.mustRun("--target", "other", "s", "r", "ship")
}

func TestPlanManualStepsAndWindows(t *testing.T) {
	cfg := `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true,
	  "windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "UTC"}]}}}`
	p := newPctx(t, cfg)
	p.tool.manual = true
	setClock(t, utcTime("2026-03-02 15:00"), "UTC") // outside the window
	as(t, "alice")
	// Planning is a dry run: allowed at any time, and a manual step would ask.
	out := p.makePlan()
	if !strings.Contains(out, "would-ask   tell") {
		t.Errorf("plan:\n%s", out)
	}
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	// The window still applies at apply time.
	_, _, err := p.run("apply", p.plan)
	wantCode(t, err, ExitOutsideWindow, "outside its maintenance window")
	_, _, err = p.run("apply", p.plan, "--outside-window")
	wantCode(t, err, ExitUsage, "--outside-window needs --reason")
	// Inside it, a manual step asks as usual: with nobody to ask, it stops.
	setClock(t, utcTime("2026-03-02 23:00"), "UTC")
	_, _, err = p.run("apply", p.plan, "--non-interactive")
	wantCode(t, err, ExitNeedsPerson, "")
	if p.read().Applied != nil {
		t.Error("a run that needed a person marked the plan applied")
	}
	// The apply started, so it is continued, while the plan is good.
	_, _, err = p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "continue that run with")
	p.in = "yes\n"
	setClock(t, utcTime("2026-03-02 23:00"), "UTC") // inside the window
	out = p.mustRun("apply", p.plan, "--resume")
	if !strings.Contains(out, "confirmed   tell") || p.read().Applied == nil {
		t.Errorf("apply with an answer:\n%s", out)
	}
	// The override outside the window, with a reason, is recorded with the plan.
	q := newPctx(t, cfg)
	setClock(t, utcTime("2026-03-02 15:00"), "UTC")
	as(t, "alice")
	q.makePlan()
	as(t, "bob")
	q.mustRun("plan", "approve", q.plan)
	q.mustRun("apply", q.plan, "--outside-window", "--reason", "INC-7 the outage")
	audit := readAudits(t, q.state)
	if !strings.Contains(audit, `"outside_window":true`) || !strings.Contains(audit, `"plan":{`) || !strings.Contains(audit, `"reason":"INC-7 the outage"`) {
		t.Errorf("audit:\n%s", audit)
	}
}

func TestPlanFileHandling(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	// An existing file isn't overwritten: it may be approved.
	_, _, err := p.run("--target", "prod", "s", "r", "ship", "--plan", p.plan)
	wantCode(t, err, ExitUsage, "exists; use another name, or remove it")
	// --plan is a dry run, so it can't resume.
	_, _, err = p.run("--target", "prod", "s", "r", "ship", "--plan", filepath.Join(t.TempDir(), "x.plan"), "--resume")
	wantCode(t, err, ExitUsage, "can't be used with --resume")
	// A plan of a check that fails isn't made.
	q := newPctx(t, planConfig)
	q.tool.systems()
	failing := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship", Steps: []engine.Step{&brokenStep{name: "f"}}}}}}}}
	_, _, err = execute(t.Context(), q.state, failing, strings.NewReader(""), "s", "r", "ship", "--plan", q.plan)
	if err == nil {
		t.Error("a plan was made from a failing check")
	}
	if _, serr := os.Stat(q.plan); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("a plan file was left: %v", serr)
	}
	// Json output: the events on stdout, the plan saved too.
	r := newPctx(t, planConfig)
	out, _, err := r.run("--target", "prod", "s", "r", "ship", "--plan", r.plan, "--output", "json")
	if err != nil || !strings.Contains(out, `"event":"end"`) || r.read().Process == "" {
		t.Errorf("json plan: %v\n%s", err, out)
	}
	// plan show --output json is the file's content.
	js := p.mustRun("plan", "show", p.plan, "--output", "json")
	if !strings.Contains(js, `"planned_by":"alice"`) || !strings.Contains(js, `"digest":"`) {
		t.Errorf("plan show json:\n%s", js)
	}
	_, _, err = p.run("plan", "show", p.plan, "--output", "yaml")
	wantCode(t, err, ExitUsage, "--output must be text or json")
}

func TestPlanHostileText(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "al\u202eice")
	p.tool.b.name = "b\x1b[31m\u200b"
	p.mustRun("--target", "prod", "s", "r", "ship", "--plan", p.plan, "--reason", "why now")
	shown := p.mustRun("plan", "show", p.plan)
	for _, bad := range []string{"\u202e", "\u200b", "\x1b"} {
		if strings.Contains(shown, bad) {
			t.Errorf("plan show prints %q:\n%s", bad, shown)
		}
	}
	// The file keeps the text exact.
	if pf := p.read(); pf.PlannedBy != "al\u202eice" {
		t.Errorf("planned_by = %q", pf.PlannedBy)
	}
}

// a started-and-ended window of steps: the engine's own guard.
func TestEngineNoChange(t *testing.T) {
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b", done: true}
	r := &engine.Runner{Steps: []engine.Step{b, a}, Options: engine.Options{NoChange: []string{"a"}}}
	err := r.Run(context.Background(), &engine.Env{Out: &strings.Builder{}})
	if !errors.Is(err, engine.ErrNotApproved) || a.applies != 0 {
		t.Errorf("err = %v, a applied %d times", err, a.applies)
	}
	if got := ExitCode(withCode(runCode(context.Background(), err), err)); got != ExitPlanRefused {
		t.Errorf("exit code %d", got)
	}
}

// planFlow is the transcript the README and the guide show: a target that
// needs a plan, planned by alice, approved by bob and applied.
func planFlow(t *testing.T) string {
	t.Helper()
	old := planNonce
	planNonce = func() string { return "docs-example" }
	t.Cleanup(func() { planNonce = old })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"require_plan": true, "require_reason": true}}}`)
	state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
	steps := func() []System {
		return []System{{Name: "notes", Resources: []Resource{{Name: "site", Actions: []Action{{Name: "publish", Steps: []engine.Step{
			&fakeStep{name: "create-dir", done: true}, &fakeStep{name: "write-page"}, &fakeStep{name: "publish"},
		}}}}}}}
	}
	var b strings.Builder
	step := func(user, at, command string, args ...string) {
		t.Helper()
		as(t, user)
		setClock(t, utcTime(at), "UTC")
		out, errOut, err := execute(t.Context(), state, steps(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
		b.WriteString("$ " + command + "\n" + out + errOut)
		if code := ExitCode(err); code != 0 {
			b.WriteString("exit " + string(rune('0'+code)) + "\n")
		}
	}
	step("alice", "2026-11-24 19:00", `tool --target prod notes site publish --reason "CHG-1234 publish the notes"`,
		"--target", "prod", "notes", "site", "publish", "--reason", "CHG-1234 publish the notes")
	step("alice", "2026-11-24 19:00", `tool --target prod notes site publish --reason "CHG-1234 publish the notes" --plan change.plan`,
		"--target", "prod", "notes", "site", "publish", "--reason", "CHG-1234 publish the notes", "--plan", file)
	step("alice", "2026-11-24 19:01", "tool plan approve change.plan", "plan", "approve", file)
	step("bob", "2026-11-24 19:20", "tool plan show change.plan", "plan", "show", file)
	step("bob", "2026-11-24 19:21", "tool plan approve change.plan", "plan", "approve", file)
	step("bob", "2026-11-24 19:22", "tool apply change.plan", "apply", file)
	step("bob", "2026-11-24 19:23", "tool apply change.plan", "apply", file)
	return strings.ReplaceAll(b.String(), file, "change.plan")
}

// The safe-production-changes guide shows what the tool says.
func TestPlanDocsExample(t *testing.T) {
	flow := planFlow(t)
	const file = "../docs/guides/safe-production-changes.md"
	doc, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), flow) {
		t.Errorf("%s lacks this plan transcript:\n%s", file, flow)
	}
}

func TestPlanJSONStartEvent(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	out, _, err := p.run("apply", p.plan, "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	pf := p.read()
	want := `"plan":{"id":"` + pf.id() + `","planned_by":"alice","planned_at":"2026-03-02T10:00:00Z","approved_by":"bob","approved_at":"2026-03-02T10:00:00Z"}`
	if !strings.Contains(out, `"event":"start"`) || !strings.Contains(out, want) || !strings.Contains(out, `"event":"end","result":"ok"`) {
		t.Errorf("events:\n%s\nwant %s", out, want)
	}
	// A refused apply, as JSON, ends with the plan-refused result.
	out, _, _ = p.run("apply", p.plan, "--output", "json")
	if !strings.Contains(out, `"event":"end","result":"plan-refused","exit_code":8`) {
		t.Errorf("refused apply:\n%s", out)
	}
}

// describedStep says what it would change, as a file step does with a diff.
type describedStep struct {
	name     string
	done     bool
	desc     string
	applies  int
	applyErr error
}

func (d *describedStep) Name() string { return d.name }
func (d *describedStep) Check(context.Context, *engine.Env) (bool, error) {
	return d.done, nil
}
func (d *describedStep) Apply(context.Context, *engine.Env) error {
	d.applies++
	if d.applyErr != nil {
		return d.applyErr
	}
	d.done = true
	return nil
}
func (d *describedStep) Describe(context.Context, *engine.Env) (string, error) {
	return d.desc, nil
}

// What was approved is the change the plan shows: when the step would now do
// something else, apply refuses before any change.
func TestPlanChangeDiffers(t *testing.T) {
	page := &describedStep{name: "write-page", desc: "create index.html (1 line)\n+<h1>notes</h1>"}
	other := &fakeStep{name: "other"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship", Steps: []engine.Step{page, other}}}}}}}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
	run := func(args ...string) (string, error) {
		out, errOut, err := execute(t.Context(), state, systems, strings.NewReader(""), args...)
		return out + errOut, err
	}
	as(t, "alice")
	if out, err := run("s", "r", "ship", "--plan", file); err != nil || !strings.Contains(out, "create index.html (1 line)") {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	as(t, "bob")
	if _, err := run("plan", "approve", file); err != nil {
		t.Fatal(err)
	}
	// Someone wrote the file since: the same step would now change another thing.
	page.desc = "change index.html\n-<h1>someone else wrote this</h1><p>keep me</p>\n+<h1>notes</h1>"
	_, err := run("apply", file)
	wantCode(t, err, ExitPlanRefused, "write-page would now change something else than plan ")
	if page.applies != 0 || other.applies != 0 {
		t.Error("a step ran")
	}
	if entries, _ := os.ReadDir(state); len(entries) != 0 {
		t.Errorf("the refused apply left %v", entries)
	}
	// The same change goes through.
	page.desc = "create index.html (1 line)\n+<h1>notes</h1>"
	if out, err := run("apply", file); err != nil || !strings.Contains(out, "applied     write-page") {
		t.Errorf("the planned change: %v\n%s", err, out)
	}
}

func TestPlanResume(t *testing.T) {
	setup := func(t *testing.T) *pctx {
		p := newPctx(t, planConfig)
		setClock(t, utcTime("2026-03-02 10:00"), "UTC")
		as(t, "alice")
		p.makePlan()
		as(t, "bob")
		p.mustRun("plan", "approve", p.plan)
		p.tool.c.applyErr = errors.New("boom")
		if _, _, err := p.run("apply", p.plan); ExitCode(err) != ExitFailed {
			t.Fatalf("the apply didn't fail: %v", err)
		}
		p.tool.c.applyErr = nil
		return p
	}
	t.Run("an expired plan can't be resumed", func(t *testing.T) {
		p := setup(t)
		setClock(t, utcTime("2026-03-09 10:00"), "UTC") // a week on
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "with its apply unfinished: the remaining steps need a new plan and a new approval")
		if p.tool.c.applies != 1 { // the failed attempt only
			t.Errorf("c applied %d times", p.tool.c.applies)
		}
		// Inside the expiry it finishes.
		setClock(t, utcTime("2026-03-02 12:00"), "UTC")
		out := p.mustRun("apply", p.plan, "--resume")
		if !strings.Contains(out, "resumed     b") || !strings.Contains(out, "applied     c") || p.tool.b.applies != 1 {
			t.Errorf("resume:\n%s", out)
		}
	})
	t.Run("nothing to resume", func(t *testing.T) {
		p := newPctx(t, planConfig)
		as(t, "alice")
		p.makePlan()
		as(t, "bob")
		p.mustRun("plan", "approve", p.plan)
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "was never applied, so there is nothing to resume")
		_, _, err = newPctx(t, planConfig).run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "")
	})
	t.Run("the same checks", func(t *testing.T) {
		p := setup(t)
		// Edited: refused.
		p.edit(`"by":"bob"`, `"by":"carol"`)
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "was edited since it was made")
		if p.tool.c.applies != 1 { // the failed attempt only
			t.Errorf("c applied %d times", p.tool.c.applies)
		}
	})
	t.Run("steps changed", func(t *testing.T) {
		p := setup(t)
		p.tool.version = "2"
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "the steps of s r ship changed since the plan was made")
	})
	t.Run("a step planned as done changed", func(t *testing.T) {
		p := setup(t)
		p.tool.a.done = false
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "already done")
	})
	t.Run("not the plan's own run", func(t *testing.T) {
		p := setup(t)
		// The state holds another run's: this one isn't the plan's.
		dir := filepath.Join(p.state, "s", "r", "ship", "target-prod")
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.IsDir() {
				path := filepath.Join(dir, e.Name(), "state.json")
				data, _ := os.ReadFile(path)
				os.WriteFile(path, []byte(strings.Replace(string(data), `"run_id":"`, `"run_id":"x-`, 1)), 0o600)
			}
		}
		_, _, err := p.run("apply", p.plan, "--resume")
		wantCode(t, err, ExitPlanRefused, "isn't plan ")
	})
}

// A failed apply, then someone changes what the failed step would do: the
// resume refuses before it changes anything, as a fresh apply does.
func TestPlanResumeChangeDiffers(t *testing.T) {
	page := &describedStep{name: "write-page", desc: "create index.html (1 line)\n+<h1>notes</h1>", applyErr: errors.New("permission denied")}
	other := &fakeStep{name: "other"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "ship", Steps: []engine.Step{page, other}}}}}}}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	state, file := t.TempDir(), filepath.Join(t.TempDir(), "change.plan")
	run := func(args ...string) (string, error) {
		out, errOut, err := execute(t.Context(), state, systems, strings.NewReader(""), args...)
		return out + errOut, err
	}
	as(t, "alice")
	if out, err := run("s", "r", "ship", "--plan", file); err != nil {
		t.Fatalf("plan: %v\n%s", err, out)
	}
	as(t, "bob")
	if _, err := run("plan", "approve", file); err != nil {
		t.Fatal(err)
	}
	if _, err := run("apply", file); ExitCode(err) != ExitFailed {
		t.Fatalf("the apply didn't fail: %v", err)
	}
	// The cause is fixed, and someone wrote the file meanwhile.
	page.applyErr = nil
	page.desc = "change index.html\n-<h1>someone else wrote this</h1><p>keep me</p>\n+<h1>notes</h1>"
	_, err := run("apply", file, "--resume")
	wantCode(t, err, ExitPlanRefused, "write-page would now change something else than plan ")
	if page.applies != 1 || other.applies != 0 {
		t.Errorf("a step ran: write-page %d, other %d", page.applies, other.applies)
	}
	// The change the plan shows goes through.
	page.desc = "create index.html (1 line)\n+<h1>notes</h1>"
	if out, err := run("apply", file, "--resume"); err != nil || !strings.Contains(out, "applied     write-page") {
		t.Errorf("the planned change: %v\n%s", err, out)
	}
}

// A copy of an approved plan has no mark of the first apply, and a plan file
// can have its marks deleted: this machine's audit log is what remembers.
func TestPlanAppliedOnceByHistory(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	data, err := os.ReadFile(p.plan)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "copy.plan")
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p.mustRun("apply", p.plan)
	if p.tool.b.applies != 1 {
		t.Fatalf("b applied %d times", p.tool.b.applies)
	}
	// The copy has no marks, but the history names the run.
	p.tool.b.done, p.tool.c.done = false, false
	_, _, err = p.run("apply", copyPath)
	wantCode(t, err, ExitPlanRefused, "was applied already, by run ")
	// So does the original with its marks deleted by hand.
	pf := p.read()
	pf.Started, pf.Applied = nil, nil
	if err := pf.write(p.plan, true); err != nil {
		t.Fatal(err)
	}
	_, _, err = p.run("apply", p.plan)
	wantCode(t, err, ExitPlanRefused, "was applied already")
	if p.tool.b.applies != 1 {
		t.Errorf("b applied %d times", p.tool.b.applies)
	}
}

// The plan names its run as the apply starts, so a process that is killed
// leaves a plan that --resume can continue.
func TestPlanKilledApply(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	var midRun []byte
	p.tool.c.onApply = func() { // the plan file as a kill here would leave it
		midRun, _ = os.ReadFile(p.plan)
	}
	p.tool.c.applyErr = errors.New("boom")
	if _, _, err := p.run("apply", p.plan); ExitCode(err) != ExitFailed {
		t.Fatalf("the apply didn't fail: %v", err)
	}
	if err := os.WriteFile(p.plan, midRun, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := p.read().Started; s == nil || s.RunID == "" {
		t.Fatalf("the plan doesn't name its run while it runs: %+v", s)
	}
	p.tool.c.applyErr, p.tool.c.onApply = nil, nil
	out := p.mustRun("apply", p.plan, "--resume")
	if !strings.Contains(out, "applied     c") || p.read().Applied == nil {
		t.Errorf("resume after a kill:\n%s", out)
	}
}

// The started and applied marks are held by their own sums.
func TestPlanMarksTampering(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.tool.c.applyErr = errors.New("boom")
	p.run("apply", p.plan)
	p.tool.c.applyErr = nil
	pf := p.read()
	pf.Started.By = "carol"
	if err := pf.write(p.plan, true); err != nil {
		t.Fatal(err)
	}
	_, _, err := p.run("apply", p.plan, "--resume")
	wantCode(t, err, ExitPlanRefused, "was edited since it was made")

	q := newPctx(t, planConfig)
	as(t, "alice")
	q.makePlan()
	as(t, "bob")
	q.mustRun("plan", "approve", q.plan)
	q.mustRun("apply", q.plan)
	pf = q.read()
	pf.Applied.By = "carol"
	if err := pf.write(q.plan, true); err != nil {
		t.Fatal(err)
	}
	_, _, err = q.run("plan", "show", q.plan)
	wantCode(t, err, ExitPlanRefused, "was edited since it was made")
}

// A step's huge error makes a long audit line, which doesn't stop later
// applies from reading the history.
func TestPlanHistoryLongLine(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	p.tool.c.applyErr = errors.New(strings.Repeat("x", 3<<20))
	if _, _, err := p.run("apply", p.plan); ExitCode(err) != ExitFailed {
		t.Fatalf("the apply didn't fail: %v", err)
	}
	p.tool.c.applyErr = nil
	// Another plan, a minute later, for the same action and target.
	setClock(t, utcTime("2026-03-02 10:01"), "UTC")
	q := &pctx{t: t, state: p.state, plan: filepath.Join(t.TempDir(), "again.plan"), cfg: p.cfg, tool: p.tool}
	as(t, "alice")
	q.makePlan()
	as(t, "bob")
	q.mustRun("plan", "approve", q.plan)
	out := q.mustRun("apply", q.plan)
	if !strings.Contains(out, "applied     c") {
		t.Errorf("apply after a long audit line:\n%s", out)
	}
}

// Two plans made in the same second are two plans: the applied-once check
// must not refuse the second one for the first one's apply.
func TestPlanSameSecond(t *testing.T) {
	p := newPctx(t, planConfig)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	other := filepath.Join(t.TempDir(), "two.plan")
	p.makePlan()
	p.mustRun("--target", "prod", "s", "r", "ship", "--plan", other, "--reason", "CHG-1234 ship it")
	if a, b := p.read().id(), (&pctx{t: t, plan: other}).read().id(); a == b {
		t.Fatalf("two plans have the id %s", a)
	}
}

// A start line holds the run's values, which have no size limit: a plan whose
// start line is long is still found.
func TestPlanHistoryLongStartLine(t *testing.T) {
	host := strings.Repeat("h", 70<<10)
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "`+host+`"}, "require_reason": true}}}`)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.makePlan()
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	data, err := os.ReadFile(p.plan)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "copy.plan")
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p.mustRun("apply", p.plan)
	p.tool.b.done = false
	_, _, err = p.run("apply", copyPath)
	wantCode(t, err, ExitPlanRefused, "was applied already")
	if p.tool.b.applies != 1 {
		t.Errorf("b applied %d times", p.tool.b.applies)
	}
}
