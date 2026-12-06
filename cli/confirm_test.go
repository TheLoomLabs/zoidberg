package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/engine"
	whopkg "github.com/TheLoomLabs/zoidberg/internal/who"
)

// confirmTool is the action s r promote (a manual step between two automated
// ones) and s r go (a gate), which a target's confirm rules hand to another
// person.
type confirmTool struct {
	pre, post *fakeStep
	version   string
	buildErr  error
}

func newConfirmTool() *confirmTool {
	return &confirmTool{pre: &fakeStep{name: "pre"}, post: &fakeStep{name: "post"}, version: "1"}
}

func (ct *confirmTool) systems() []System {
	build := func(middle engine.Step) func(Values) ([]engine.Step, error) {
		return func(Values) ([]engine.Step, error) {
			if ct.buildErr != nil {
				return nil, ct.buildErr
			}
			return []engine.Step{ct.pre, middle, ct.post}, nil
		}
	}
	params := []Param{{Name: "host"}}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "promote", Version: ct.version, Params: params, Build: build(&engine.Manual{StepName: "promote", Instruction: "Promote the replica in the console."})},
		{Name: "go", Version: ct.version, Params: params, Build: build(&engine.Gate{StepName: "go", Summary: "Go live."})},
	}}}}}
}

// confirmConfig: prod hands promote and go to the dba group, never to the
// person running it; team hands them to the dba group, and the runner may be
// one; staging has no rule.
const confirmConfig = `{"targets": {
  "prod": {"settings": {}, "rules": {"confirm": [{"actions": ["s r"], "steps": ["promote", "go"], "groups": ["dba"], "other": true}]}},
  "team": {"settings": {}, "rules": {"confirm": [{"actions": ["s r"], "groups": ["dba"]}]}},
  "staging": {"settings": {}}
}}`

// confirmWorld is one state directory and one targets file, shared by people
// who each run a command. The program has one identity at a time: a test says
// who it is with as, and a run keeps the one it started with.
type confirmWorld struct {
	t          *testing.T
	state, cfg string
	tool       *confirmTool
	mu         sync.Mutex
	cur        string
}

func newConfirmWorld(t *testing.T, config string) *confirmWorld {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	w := &confirmWorld{t: t, state: t.TempDir(), cfg: writeConfig(t, config), tool: newConfirmTool()}
	name := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.cur
	}
	oldOp, oldAs, oldPoll := operator, whopkg.As, confirmPoll
	operator, whopkg.As, confirmPoll = name, name, 5*time.Millisecond
	t.Cleanup(func() { operator, whopkg.As, confirmPoll = oldOp, oldAs, oldPoll })
	return w
}

func (w *confirmWorld) as(name string) {
	w.mu.Lock()
	w.cur = name
	w.mu.Unlock()
}

func (w *confirmWorld) exec(stdin string, args ...string) (string, string, error) {
	w.t.Helper()
	return execute(w.t.Context(), w.state, w.tool.systems(), strings.NewReader(stdin), append([]string{"--config", w.cfg}, args...)...)
}

// bgRun is a command that runs while the test goes on.
type bgRun struct {
	out, errOut string
	err         error
	done        chan struct{}
}

// start runs a command as the person, in the background.
func (w *confirmWorld) start(person string, args ...string) *bgRun {
	w.t.Helper()
	w.as(person)
	b := &bgRun{done: make(chan struct{})}
	systems := w.tool.systems()
	go func() {
		defer close(b.done)
		b.out, b.errOut, b.err = execute(w.t.Context(), w.state, systems, strings.NewReader(""), append([]string{"--config", w.cfg}, args...)...)
	}()
	return b
}

func (b *bgRun) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the run didn't end")
	}
}

// lines reads the audit log of the state directory.
func (w *confirmWorld) lines() []auditLine {
	w.t.Helper()
	var out []auditLine
	_ = filepath.WalkDir(w.state, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "audit.jsonl" {
			return nil
		}
		data, _ := os.ReadFile(path)
		for line := range strings.Lines(string(data)) {
			var l auditLine
			if json.Unmarshal([]byte(line), &l) == nil {
				out = append(out, l)
			}
		}
		return nil
	})
	return out
}

// awaiting waits for the run to await the step, and returns the run's ID.
func (w *confirmWorld) awaiting(step string) string {
	w.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range w.lines() {
			if l.Result == "awaiting" && l.Step == step {
				return l.RunID
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.t.Fatalf("no run awaited %q: %+v", step, w.lines())
	return ""
}

// ofStep are the lines of a step, in order, as "result/user[/via][/confirmed_by]".
func (w *confirmWorld) ofStep(step string) []string {
	var out []string
	for _, l := range w.lines() {
		if l.Step != step {
			continue
		}
		s := l.Result + "/" + l.User
		if l.Via != "" {
			s += "/via=" + l.Via
		}
		if l.ConfirmedBy != "" {
			s += "/by=" + l.ConfirmedBy
		}
		out = append(out, s)
	}
	return out
}

func (w *confirmWorld) mustExec(args ...string) string {
	w.t.Helper()
	out, errOut, err := w.exec("", args...)
	if err != nil {
		w.t.Fatalf("%v: %v\n%s\n%s", args, err, out, errOut)
	}
	return out + errOut
}

var promoteArgs = []string{"--target", "prod", "s", "r", "promote", "--confirm-wait", "20s"}

func TestConfirmByAnotherPersonGoesOn(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	bg := w.start("carol", promoteArgs...)
	run := w.awaiting("promote")
	w.as("alice")
	out, errOut, err := w.exec("", "runs", "confirm", run[:8], "promote", "--yes", "--reason", "CHG-1 checked")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	for _, want := range []string{"run         " + run, "action      s r promote on target prod", "run by      carol", "Promote the replica in the console."} {
		if !strings.Contains(errOut, want) {
			t.Errorf("confirm showed no %q:\n%s", want, errOut)
		}
	}
	if !strings.Contains(out, "confirmed step promote") {
		t.Errorf("confirm said:\n%s", out)
	}
	bg.wait(t)
	if bg.err != nil {
		t.Fatalf("%v\n%s\n%s", bg.err, bg.out, bg.errOut)
	}
	if w.tool.post.applies != 1 {
		t.Errorf("the step after it ran %d times", w.tool.post.applies)
	}
	want := []string{"awaiting/carol", "confirmed/alice/via=confirm", "confirmed/carol/by=alice"}
	if got := w.ofStep("promote"); !equalStrings(got, want) {
		t.Errorf("lines of the step\n got %v\nwant %v", got, want)
	}
	if !strings.Contains(bg.errOut, "confirmed by alice") {
		t.Errorf("the run said:\n%s", bg.errOut)
	}

	// Both people are in what the history shows, and the person running it is
	// still the one who ran it.
	for _, tc := range []struct {
		output string
		wants  []string
	}{
		{"text", []string{"confirmed by alice"}},
		{"markdown", []string{"| confirmed by `alice` |", "`carol`, confirmed by `alice`"}},
		{"json", []string{`"confirmed_by":"alice"`, `"user":"carol"`}},
	} {
		got := w.mustExec("runs", "show", run, "--output", tc.output)
		for _, want := range tc.wants {
			if !strings.Contains(got, want) {
				t.Errorf("runs show --output %s lacks %q:\n%s", tc.output, want, got)
			}
		}
	}
	if got := w.mustExec("runs", "--output", "json"); !strings.Contains(got, `"user":"carol"`) || strings.Contains(got, `"user":"alice"`) {
		t.Errorf("the run is carol's, not alice's:\n%s", got)
	}
}

func TestConfirmRefusesThePersonRunningItAndThoseOutsideTheGroup(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	bg := w.start("alice", promoteArgs...) // alice is a dba, but the rule wants another person
	run := w.awaiting("promote")
	for _, tc := range []struct{ who, want string }{
		{"alice", "that is the person running it"},
		{"carol", "allows group dba"},
		{"dave", "allows group dba"},
	} {
		w.as(tc.who)
		_, errOut, err := w.exec("", "runs", "confirm", run, "promote", "--yes")
		if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: exit %d, %v\n%s", tc.who, ExitCode(err), err, errOut)
		}
	}
	refused := 0
	for _, l := range w.lines() {
		if l.Error != "" && strings.Contains(l.Error, "tried to confirm step promote") {
			refused++
		}
	}
	if refused != 3 {
		t.Errorf("%d refusal lines, want 3: %+v", refused, w.lines())
	}
	if got := w.ofStep("promote"); len(got) != 1 {
		t.Errorf("a refusal answered the step: %v", got)
	}
	// bob, in the group and not the runner, can.
	w.as("bob")
	w.mustExec("runs", "confirm", run, "promote", "--yes")
	bg.wait(t)
	if bg.err != nil {
		t.Fatal(bg.err)
	}
	// The refusals between its lines are other runs' lines in the history, and
	// the run is still one run, alice's, whole.
	show := w.mustExec("runs", "show", run, "--output", "json")
	for _, want := range []string{`"user":"alice"`, `"result":"ok"`, `"run":"start"`, `"result":"awaiting"`, `"confirmed_by":"bob"`} {
		if !strings.Contains(show, want) {
			t.Errorf("runs show lacks %s:\n%s", want, show)
		}
	}
}

func TestDeclineStopsTheRunAndResumeAsksAgain(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	bg := w.start("carol", promoteArgs...)
	run := w.awaiting("promote")
	w.as("alice")
	if _, _, err := w.exec("", "runs", "decline", run, "promote"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--reason") {
		t.Errorf("decline without a reason: %v", err)
	}
	if got := w.mustExec("runs", "decline", run, "promote", "--reason", "the dashboard still shows writes"); !strings.Contains(got, "declined step promote") {
		t.Errorf("decline said:\n%s", got)
	}
	bg.wait(t)
	if ExitCode(bg.err) != ExitFailed || !strings.Contains(bg.err.Error(), "declined by alice: the dashboard still shows writes") {
		t.Fatalf("exit %d, %v", ExitCode(bg.err), bg.err)
	}
	if w.tool.post.applies != 0 {
		t.Error("the step after a decline ran")
	}
	// --resume asks again, and the decline is not an answer to the next ask.
	w.as("carol")
	_, _, err := w.exec("", append(promoteArgs[:len(promoteArgs):len(promoteArgs)], "--resume", "--confirm-wait", "0")...)
	if ExitCode(err) != ExitNeedsPerson || !engine.Awaited(err) {
		t.Fatalf("resume after a decline: exit %d, %v", ExitCode(err), err)
	}
}

func TestConfirmAfterTheRunStoppedThenResume(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	args := []string{"--target", "prod", "s", "r", "promote", "--confirm-wait", "0"}
	_, errOut, err := w.exec("", args...)
	if ExitCode(err) != ExitNeedsPerson || !strings.Contains(err.Error(), "waiting for group dba, not carol") || !strings.Contains(errOut, "tool runs confirm ") ||
		!strings.Contains(errOut, "note: the state is a directory on this machine: only a terminal of the same operating system user") {
		t.Fatalf("exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	run := w.awaiting("promote")
	w.as("alice")
	if got := w.mustExec("runs", "confirm", run, "promote", "--yes"); !strings.Contains(got, "the run has stopped") || !strings.Contains(got, "--resume") {
		t.Errorf("confirm said:\n%s", got)
	}
	// Confirmed once: another person's confirm of the same ask finds it answered.
	w.as("bob")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "was answered already") {
		t.Errorf("a second confirm before the run took the first: %v", err)
	}
	w.as("carol")
	out, errOut, err := w.exec("", append(args, "--resume")...)
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if strings.Contains(errOut, "awaiting") || w.tool.post.applies != 1 {
		t.Errorf("it awaited an answer it had, or didn't go on (post %d):\n%s", w.tool.post.applies, errOut)
	}
	if got := w.ofStep("promote"); !equalStrings(got, []string{"awaiting/carol", "failed/", "confirmed/alice/via=confirm", "confirmed/carol/by=alice"}) {
		t.Errorf("lines of the step: %v", got)
	}
	// An answer is used once: another confirm finds nothing waiting.
	w.as("bob")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "isn't waiting for anyone") {
		t.Errorf("a second confirm: %v", err)
	}
}

func TestConfirmRefusesWhenItCannotCheckTheAction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(w *confirmWorld, run string)
		want   string
	}{
		{"the action changed", func(w *confirmWorld, _ string) { w.tool.version = "2" }, "is not the one that is waiting"},
		{"its steps can't be built", func(w *confirmWorld, _ string) { w.tool.buildErr = errors.New("no such host") }, "can't check that this is the action that is waiting: building its steps"},
		{"the run didn't record its process", func(w *confirmWorld, _ string) {
			var kept []string
			filepath.WalkDir(w.state, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && d.Name() == "audit.jsonl" {
					data, _ := os.ReadFile(path)
					for line := range strings.Lines(string(data)) {
						var m map[string]any
						if json.Unmarshal([]byte(line), &m) == nil && m["result"] == "awaiting" {
							delete(m, "process")
							b, _ := json.Marshal(m)
							line = string(b) + "\n"
						}
						kept = append(kept, line)
					}
					os.WriteFile(path, []byte(strings.Join(kept, "")), 0o644)
				}
				return nil
			})
		}, "the run didn't record its process"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newConfirmWorld(t, confirmConfig)
			w.as("carol")
			_, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
			if !engine.Awaited(err) {
				t.Fatal(err)
			}
			run := w.awaiting("promote")
			tc.change(w, run)
			w.as("alice")
			_, _, err = w.exec("", "runs", "confirm", run, "promote", "--yes")
			if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("exit %d, %v; want %q", ExitCode(err), err, tc.want)
			}
			for _, l := range w.lines() {
				if l.Via == "confirm" {
					t.Errorf("a confirmation was written: %+v", l)
				}
			}
		})
	}
}

func TestConfirmAsksForYes(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	_, _, _ = w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	run := w.awaiting("promote")
	w.as("alice")
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	// Input that is not a terminal can't answer.
	_, _, err = execute(t.Context(), w.state, w.tool.systems(), devNull, "--config", w.cfg, "runs", "confirm", run, "promote")
	if ExitCode(err) != ExitNeedsPerson {
		t.Errorf("without a terminal: exit %d, %v", ExitCode(err), err)
	}
	// Anything but yes leaves it waiting.
	if _, errOut, err := w.exec("no\n", "runs", "confirm", run, "promote"); ExitCode(err) != ExitFailed || !strings.Contains(errOut, "Type yes to confirm") {
		t.Errorf("answering no: exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	if got := w.ofStep("promote"); len(got) != 2 { // awaiting, failed
		t.Errorf("lines of the step: %v", got)
	}
	// A step that isn't waiting, a run that isn't there.
	if _, _, err := w.exec("", "runs", "confirm", run, "nonsense", "--yes"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "it waits at: promote") {
		t.Errorf("a step that isn't waiting: %v", err)
	}
	if _, _, err := w.exec("", "runs", "confirm", "ffffff", "promote", "--yes"); ExitCode(err) != ExitUsage {
		t.Errorf("no such run: %v", err)
	}
	if _, _, err := w.exec("yes\n", "runs", "confirm", run, "promote"); err != nil {
		t.Errorf("typing yes: %v", err)
	}
	if got := w.ofStep("promote"); len(got) != 3 || got[2] != "confirmed/alice/via=confirm" {
		t.Errorf("lines of the step: %v", got)
	}
}

func TestStepsNoRuleHandsOffAreAskedOfTheRunner(t *testing.T) {
	// Staging has no rule: the step is asked of the runner as before (the test's
	// input has no answer).
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	_, errOut, err := w.exec("", "--target", "staging", "s", "r", "promote")
	if ExitCode(err) != ExitFailed || !strings.Contains(errOut, "asking") || strings.Contains(errOut, "awaiting") {
		t.Errorf("staging: exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	// The runner is a dba and the rule doesn't say another: asked locally.
	w.as("alice")
	_, errOut, err = w.exec("", "--target", "team", "s", "r", "promote")
	if ExitCode(err) != ExitFailed || !strings.Contains(errOut, "asking") || strings.Contains(errOut, "awaiting") {
		t.Errorf("a runner the rule allows: exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	for _, l := range w.lines() {
		if l.Result == "awaiting" {
			t.Errorf("a line that awaits: %+v", l)
		}
	}
	// Someone who isn't a dba running on team: handed off.
	w.as("carol")
	_, _, err = w.exec("", "--target", "team", "s", "r", "promote", "--confirm-wait", "0")
	if !engine.Awaited(err) {
		t.Errorf("a runner the rule doesn't allow: %v", err)
	}
}

func TestHandedOffGateIsNotPassedByYes(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	_, _, err := w.exec("", "--target", "prod", "s", "r", "go", "--yes", "--confirm-wait", "0")
	if !engine.Awaited(err) || w.tool.post.applies != 0 {
		t.Fatalf("a gate with --yes: %v", err)
	}
	var kind string
	for _, l := range w.lines() {
		if l.Result == "awaiting" {
			kind = l.Kind
		}
	}
	if kind != "gate" {
		t.Errorf("the awaiting line's kind is %q", kind)
	}
	// alice sees the gate's summary, and confirming lets the run go on.
	run := w.awaiting("go")
	w.as("alice")
	out, errOut, err := w.exec("", "runs", "confirm", run, "go", "--yes")
	if err != nil || !strings.Contains(errOut, "Go live.") {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	w.as("carol")
	if _, _, err := w.exec("", "--target", "prod", "s", "r", "go", "--yes", "--resume", "--confirm-wait", "0"); err != nil || w.tool.post.applies != 1 {
		t.Errorf("resume after the confirm: %v (post %d)", err, w.tool.post.applies)
	}
}

func TestConfirmRuleOnAUsedActionHoldsInsideTheComposite(t *testing.T) {
	// db replica rebuild is used by db cluster failover as "standby". A rule on
	// the used action names its step, "tell"; running the composite must hand
	// the step off as well, and confirm takes the step as the run names it.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	ct := newComposeTool()
	ct.innerHand = true
	ct.innerGate = true // not named by the rule: asked of the person running it
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {}, "rules": {"confirm": [
	  {"actions": ["db replica rebuild"], "steps": ["tell"], "groups": ["dba"], "other": true}]}}}}`)
	state := t.TempDir()
	cur := "carol"
	var mu sync.Mutex
	name := func() string { mu.Lock(); defer mu.Unlock(); return cur }
	oldOp, oldAs, oldPoll := operator, whopkg.As, confirmPoll
	operator, whopkg.As, confirmPoll = name, name, 5*time.Millisecond
	t.Cleanup(func() { operator, whopkg.As, confirmPoll = oldOp, oldAs, oldPoll })

	_, errOut, err := execute(t.Context(), state, ct.systems(), strings.NewReader("yes\n"),
		"--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "h2", "--confirm-wait", "0")
	if !engine.Awaited(err) || !strings.Contains(errOut, "standby/tell") {
		t.Fatalf("exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	if ct.post.applies != 0 {
		t.Error("the composite went past the step")
	}
	// The run's own action and its own step name: a rule on the composite
	// that names the same step as the run has it.
	w := &confirmWorld{t: t, state: state}
	run := w.awaiting("standby/tell")
	mu.Lock()
	cur = "alice"
	mu.Unlock()
	out, errOut, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""),
		"--config", cfg, "runs", "confirm", run, "standby/tell", "--yes")
	if err != nil || !strings.Contains(errOut, "Tell the DBAs about h2") {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	mu.Lock()
	cur = "carol"
	mu.Unlock()
	_, errOut, err = execute(t.Context(), state, ct.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "h2", "--resume", "--confirm-wait", "0")
	if err != nil || ct.post.applies != 1 {
		t.Fatalf("resume: %v (post %d)\n%s", err, ct.post.applies, errOut)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// asBoth makes both the cli and the engine say the user is name.
func asBoth(t *testing.T, name string) {
	t.Helper()
	as(t, name)
	old := whopkg.As
	whopkg.As = func() string { return name }
	t.Cleanup(func() { whopkg.As = old })
}

func TestRehearseReadsAHandedOffStepAsNeedingAPersonAtOnce(t *testing.T) {
	c := newRehCtx(t)
	people(t, teamPeople)
	asBoth(t, "carol")
	// Every rehearsal would otherwise wait 15 minutes for each such step.
	c.cfg = writeConfig(t, `{"targets": {"prod": {"production": true}, "stg": {"settings": {"host": "db.stg"},
	  "rules": {"confirm": [{"actions": ["s r"], "groups": ["dba"], "other": true}]}}}}`)
	start := time.Now()
	o := c.rehearse("stg", "--action", "s r asks")
	r := o.rows["s r asks"]
	if o.err != nil || r.Status != rehearsedNeeds || r.Step != "tell" || time.Since(start) > 10*time.Second {
		t.Fatalf("%v %+v", o.err, r)
	}
	awaiting := 0
	for _, l := range (&confirmWorld{t: t, state: c.state}).lines() {
		if l.Result == "awaiting" && l.Step == "tell" {
			awaiting++
		}
	}
	if awaiting != 1 {
		t.Errorf("%d awaiting lines, want 1", awaiting)
	}
}

func TestApplyOfAnApprovedPlanStillHandsTheStepOff(t *testing.T) {
	// The plan's approver answered a different question, at a different time:
	// the step is handed off when the plan is applied, to the people the rule
	// names.
	p := newPctx(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true,
	  "rules": {"confirm": [{"actions": ["s r"], "steps": ["tell"], "groups": ["dba"], "other": true}]}}}}`)
	p.tool.manual = true
	people(t, teamPeople)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	asBoth(t, "dave")
	p.makePlan()
	asBoth(t, "alice")
	p.mustRun("plan", "approve", p.plan)
	asBoth(t, "carol")
	_, errOut, err := p.run("apply", p.plan, "--confirm-wait", "0")
	if ExitCode(err) != ExitNeedsPerson || !engine.Awaited(err) || !strings.Contains(errOut, "runs confirm ") {
		t.Fatalf("exit %d, %v\n%s", ExitCode(err), err, errOut)
	}
	if p.tool.c.applies != 0 {
		t.Error("the step after the handed-off step ran")
	}
	w := &confirmWorld{t: t, state: p.state}
	run := w.awaiting("tell")
	// carol applies and may not confirm; bob, a dba, may.
	if _, _, err := p.run("runs", "confirm", run, "tell", "--yes"); ExitCode(err) != ExitNotAllowed {
		t.Errorf("the person who applies: exit %d, %v", ExitCode(err), err)
	}
	asBoth(t, "bob")
	p.mustRun("runs", "confirm", run, "tell", "--yes")
	asBoth(t, "carol")
	p.mustRun("apply", p.plan, "--resume")
	if p.tool.c.applies != 1 {
		t.Errorf("c applied %d times", p.tool.c.applies)
	}
}

func TestAwaitingStepReachesTheWebhook(t *testing.T) {
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	w := newConfirmWorld(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "settings": {},
	  "rules": {"confirm": [{"actions": ["s r"], "groups": ["dba"], "other": true}]}}}}`)
	w.as("carol")
	if _, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0"); !engine.Awaited(err) {
		t.Fatal(err)
	}
	var events []string
	var awaiting runMessage
	for _, m := range hook.got() {
		events = append(events, m.Event)
		if m.Event == "awaiting" {
			awaiting = m
		}
	}
	if !equalStrings(events, []string{"start", "awaiting", "end"}) {
		t.Fatalf("messages %v", events)
	}
	run := w.awaiting("promote")
	if awaiting.Step != "promote" || !strings.Contains(awaiting.Who, "group dba") ||
		awaiting.Command != "tool runs confirm "+run+" promote" || awaiting.Target != "prod" || awaiting.User != "carol" ||
		!strings.Contains(awaiting.Text, "waiting for") {
		t.Errorf("awaiting message %+v", awaiting)
	}
	if end := hook.got()[2]; end.Result != "needs-person" {
		t.Errorf("end message %+v", end)
	}
}

func TestConfirmRulesAreChecked(t *testing.T) {
	for _, tc := range []struct{ name, rule, want string }{
		{"empty list", `[]`, "rules.confirm is empty"},
		{"nobody named", `[{"actions": ["s r"]}]`, "name who confirms"},
		{"unknown group is a warning only", `[{"groups": ["nosuch"]}]`, ""},
		{"an action that doesn't exist", `[{"actions": ["s nothing"], "other": true}]`, "no action starts with"},
		{"an action written badly", `[{"actions": ["s  r"], "other": true}]`, "single spaces"},
		{"a step with a space or empty", `[{"steps": [""], "other": true}]`, "step"},
		{"other alone", `[{"other": true}]`, ""},
		{"a misspelled member", `[{"groupz": ["dba"]}]`, "groupz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newConfirmWorld(t, `{"targets": {"prod": {"settings": {}, "rules": {"confirm": `+tc.rule+`}}}}`)
			_, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--dry-run")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("err = %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheTargetsGateIsConfirmedByItsName(t *testing.T) {
	// A step name with a space is quoted in what the other person is told to
	// type, and confirm takes it as it is.
	w := newConfirmWorld(t, `{"targets": {"prod": {"confirm": true, "settings": {},
	  "rules": {"confirm": [{"groups": ["dba"], "other": true}]}}}}`)
	w.as("carol")
	args := []string{"--target", "prod", "s", "r", "promote", "--confirm-wait", "0"}
	_, errOut, err := w.exec("", args...)
	if !engine.Awaited(err) || !strings.Contains(errOut, "tool runs confirm ") || !strings.Contains(errOut, " 'target prod'") {
		t.Fatalf("%v\n%s", err, errOut)
	}
	run := w.awaiting("target prod")
	w.as("alice")
	w.mustExec("runs", "confirm", run, "target prod", "--yes")
	w.as("carol")
	if _, _, err := w.exec("", append(args, "--resume")...); !engine.Awaited(err) { // now at promote
		t.Fatalf("resume: %v", err)
	}
	w.as("alice")
	w.mustExec("runs", "confirm", run, "promote", "--yes")
	w.as("carol")
	w.mustExec(append(args, "--resume")...)
	if w.tool.post.applies != 1 {
		t.Errorf("post applied %d times", w.tool.post.applies)
	}
}

func TestAnAnswerTheRuleDoesNotAllowIsIgnoredByTheRun(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	bg := w.start("carol", promoteArgs...)
	run := w.awaiting("promote")
	var process string
	for _, l := range w.lines() {
		if l.Result == "awaiting" {
			process = l.Process
		}
	}
	// dave is no dba, and writes a line that says he confirmed.
	forged, err := json.Marshal(auditLine{Time: now(), RunID: run, Step: "promote", Result: "confirmed", User: "dave", Via: "confirm", Kind: "manual", Target: "prod", Process: process})
	if err != nil {
		t.Fatal(err)
	}
	filepath.WalkDir(w.state, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "audit.jsonl" {
			f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
			f.Write(append(forged, '\n'))
			f.Close()
		}
		return nil
	})
	select {
	case <-bg.done:
		t.Fatalf("the run went on with an answer the rule doesn't allow:\n%s", bg.errOut)
	case <-time.After(300 * time.Millisecond):
	}
	w.as("bob")
	w.mustExec("runs", "confirm", run, "promote", "--yes")
	bg.wait(t)
	if bg.err != nil || !strings.Contains(bg.errOut, "ignored the confirmed of step promote by dave") || !strings.Contains(bg.errOut, "confirmed by bob") {
		t.Fatalf("%v\n%s", bg.err, bg.errOut)
	}
}

func TestRevertIsNotHandedOff(t *testing.T) {
	// A revert's manual undo step is asked of the person who runs the revert:
	// the confirmer could not rebuild the steps of a revert.
	c := newRevCtx(t)
	c.cfg = writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}, "require_reason": true,
	  "rules": {"confirm": [{"other": true}]}}}}`)
	c.tool.manualUndo = &engine.Manual{StepName: "tell", Instruction: "tell the readers it is off"}
	id := c.ship()
	c.in = "no\n"
	_, errOut, err := c.undo(id)
	wantCode(t, err, ExitFailed, `step "undo a": ask: not confirmed`)
	if strings.Contains(errOut, "awaiting") || !strings.Contains(errOut, "asking") {
		t.Errorf("the revert:\n%s", errOut)
	}
}

func TestARunWithAnotherPersonsLineBetweenItsLinesIsStillOneRun(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	_, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	if !engine.Awaited(err) {
		t.Fatal(err)
	}
	run := w.awaiting("promote")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitNotAllowed { // carol, the runner: refused, a line of its own
		t.Fatal(err)
	}
	w.as("alice")
	w.mustExec("runs", "confirm", run, "promote", "--yes")
	got := w.mustExec("runs", "--output", "json")
	for _, want := range []string{`"user":"carol"`, `"resumable":true`} {
		if !strings.Contains(got, want) {
			t.Errorf("runs lacks %s:\n%s", want, got)
		}
	}
	if strings.Count(got, `"run_id":"`+run+`"`) < 1 {
		t.Errorf("runs:\n%s", got)
	}
}

func TestRehearseOfAHandedOffGateIsWaitingEveryNight(t *testing.T) {
	c := newRehCtx(t)
	people(t, teamPeople)
	asBoth(t, "carol")
	c.cfg = writeConfig(t, `{"targets": {"prod": {"production": true}, "stg": {"settings": {"host": "db.stg"},
	  "rules": {"confirm": [{"actions": ["s r"], "groups": ["dba"], "other": true}]}}}}`)
	c.tool.extra = []Action{{Name: "gated", Rehearse: &Rehearsal{}, Steps: []engine.Step{&engine.Gate{StepName: "confirm", Summary: "Do it."}, &simStep{rt: c.tool, name: "after-gate"}}}}
	for night := 1; night <= 3; night++ {
		o := c.rehearse("stg", "--action", "s r gated")
		r := o.rows["s r gated"]
		if o.err != nil || r.Status != rehearsedNeeds || r.Step != "confirm" {
			t.Fatalf("night %d: %v %+v", night, o.err, r)
		}
		if night > 1 && !strings.Contains(r.Error, "still waiting for a person at step confirm since ") {
			t.Errorf("night %d: %q", night, r.Error)
		}
	}
	if c.tool.on["after-gate"] {
		t.Error("the step after the gate ran")
	}
}

func TestAGroupRuleHoldsOnAMachineThatDoesNotKnowTheConfirmer(t *testing.T) {
	// alice is in the dba group on her machine, which the line says; the machine
	// that runs the process doesn't know her at all.
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	args := []string{"--target", "prod", "s", "r", "promote", "--confirm-wait", "0"}
	if _, _, err := w.exec("", args...); !engine.Awaited(err) {
		t.Fatal(err)
	}
	run := w.awaiting("promote")
	w.as("alice")
	w.mustExec("runs", "confirm", run, "promote", "--yes")
	var groups []string
	for _, l := range w.lines() {
		if l.Via == "confirm" {
			groups = l.Groups
		}
	}
	if !equalStrings(groups, []string{"dba"}) {
		t.Fatalf("the line's groups: %v", groups)
	}
	people(t, map[string][]string{"carol": nil, "bob": {"dba"}}) // the run's machine: no alice
	// alice's line answers the ask, so another confirm of it is refused as answered.
	w.as("bob")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "was answered already") {
		t.Errorf("a second confirm: %v", err)
	}
	w.as("carol")
	out, errOut, err := w.exec("", append(args, "--resume")...)
	if err != nil || w.tool.post.applies != 1 {
		t.Fatalf("%v (post %d)\n%s\n%s", err, w.tool.post.applies, out, errOut)
	}
}

func TestARecordedGroupCountsOnlyWhereTheRuleNamesIt(t *testing.T) {
	for _, tc := range []struct {
		name, rule, user string
		groups           []string
		want             string // "" accepted
	}{
		{"a group the rule names", `{"groups": ["dba"], "other": true}`, "zed", []string{"dba"}, ""},
		{"a group it doesn't", `{"groups": ["dba"], "other": true}`, "zed", []string{"leads"}, "allows group dba"},
		{"no group claimed, user unknown here", `{"groups": ["dba"], "other": true}`, "zed", nil, "couldn't be read on this machine"},
		{"users are by name, a claimed group doesn't help", `{"users": ["alice"], "other": true}`, "zed", []string{"dba"}, "allows user alice"},
		{"other still compares the runner", `{"groups": ["dba"], "other": true}`, "carol", []string{"dba"}, "the person running it"},
		{"a group claimed with nobody named is nothing to check", `{"other": true}`, "zed", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			people(t, teamPeople)
			var rule confirmRule
			if err := json.Unmarshal([]byte(tc.rule), &rule); err != nil {
				t.Fatal(err)
			}
			got := rule.refuses(&target{name: "prod"}, tc.user, "carol", tc.groups)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("refuses = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestARuleThatNamesAStepNoActionOfItHasRefusesTheRun(t *testing.T) {
	// "steps": ["shipp"] would hand nothing off, and the runner would answer
	// the step herself: it fails closed, and check says so.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	rt := newRuleTool() // s r ship, s r drop, s rx go, s q other: fixed steps, no parameters
	rule := func(actions, steps string) string {
		return `{"targets": {"prod": {"settings": {}, "rules": {"confirm": [{"actions": ` + actions + `, "steps": ` + steps + `, "groups": ["dba"], "other": true}]}}}}`
	}
	run := func(cfg string, args ...string) (string, string, error) {
		return execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), append([]string{"--config", writeConfig(t, cfg), "--target", "prod"}, args...)...)
	}
	_, _, err := run(rule(`["s r ship"]`, `["shipp"]`), "s", "r", "ship")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), `rules.confirm[1] of target prod names step "shipp" of s r ship, which has no such step`) {
		t.Fatalf("exit %d, %v", ExitCode(err), err)
	}
	if rt.ship.checks != 0 {
		t.Error("the run started")
	}
	out, _, err := run(rule(`["s r ship"]`, `["shipp"]`), "check", "--action", "s r ship")
	if ExitCode(err) != ExitCouldntCheck || !strings.Contains(out, `could not check: rules.confirm[1] of target prod names step "shipp"`) {
		t.Errorf("check: exit %d, %v\n%s", ExitCode(err), err, out)
	}
	// A typo among the actions of a system or resource, or in a rule for every action.
	for name, cfg := range map[string]string{
		"a resource":                           rule(`["s r"]`, `["shipp"]`),
		"every action":                         `{"targets": {"prod": {"settings": {}, "rules": {"confirm": [{"steps": ["shipp"], "groups": ["dba"], "other": true}]}}}}`,
		"two actions":                          rule(`["s r ship", "s r drop"]`, `["ship", "dropp"]`),
		"a step of an action outside the rule": rule(`["s r ship"]`, `["drop"]`),
	} {
		if _, _, err := run(cfg, "s", "r", "ship"); ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "which has no such step") {
			t.Errorf("%s: exit %d, %v", name, ExitCode(err), err)
		}
	}
	if !strings.Contains(func() string { _, _, e := run(rule(`[]`, `["shipp"]`), "s", "r", "ship"); return e.Error() }(), "any action of this tool") {
		t.Error("a rule for every action says which actions")
	}
	// Not typos: a step of the action, of another action the rule names, or of one under its prefix.
	for name, cfg := range map[string]string{
		"its own step":             rule(`["s r ship"]`, `["ship"]`),
		"a step of each of two":    rule(`["s r ship", "s r drop"]`, `["ship", "drop"]`),
		"a step of another under":  rule(`["s r"]`, `["drop"]`),
		"a rule of another action": rule(`["s r drop"]`, `["dropp"]`),
		"a step of another system": rule(`["s"]`, `["go"]`),
	} {
		if _, _, err := run(cfg, "s", "r", "ship"); err != nil && !engine.Awaited(err) && ExitCode(err) == ExitUsage {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestARuleIsNotRefusedForAStepThatDependsOnTheValues(t *testing.T) {
	// "drain" is a step only with --drain yes: with --drain no the run has no
	// such step, and the rule is right all the same. The action builds it for
	// one of the choices of --drain, which is how the rule can tell it from a typo.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	post := &fakeStep{name: "post"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "up",
		Params: []Param{{Name: "drain", Choices: []string{"no", "yes"}}},
		Build: func(v Values) ([]engine.Step, error) {
			steps := []engine.Step{}
			if v["drain"] == "yes" {
				steps = append(steps, &engine.Manual{StepName: "drain", Instruction: "Drain the node."})
			}
			return append(steps, post), nil
		},
	}}}}}}
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r up"], "steps": ["drain"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	for _, drain := range []string{"no", "yes"} {
		_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "up", "--drain", drain, "--confirm-wait", "0")
		if drain == "no" && err != nil || drain == "yes" && !engine.Awaited(err) {
			t.Errorf("--drain %s: exit %d, %v", drain, ExitCode(err), err)
		}
	}
	if post.applies != 1 {
		t.Errorf("post applied %d times, want 1 (--drain no)", post.applies)
	}
	out, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "check", "--action", "s r up")
	if strings.Contains(out, "could not check") {
		t.Errorf("check: %v\n%s", err, out)
	}
}

func TestARuleIsNotCalledATypoForAStepAnotherActionBuildsForAChoice(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	fixed := &fakeStep{name: "fixed"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "a", Steps: []engine.Step{fixed}},
		{Name: "b", Params: []Param{{Name: "mode", Choices: []string{"slow", "fast"}}}, Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{&engine.Manual{StepName: "pick-" + v["mode"], Instruction: "x"}}, nil
		}},
	}}}}}
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r"], "steps": ["pick-fast"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	// s r b comes with pick-fast for --mode fast, so the rule is not called a typo while running s r a.
	if _, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "a"); err != nil {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
}

func TestAStepOfAnActionBuiltWithoutParametersIsAStepOfTheRule(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "a", Steps: []engine.Step{&fakeStep{name: "fixed"}}},
		{Name: "c", Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{&engine.Manual{StepName: "tell", Instruction: "x"}}, nil
		}},
	}}}}}
	for step, refused := range map[string]bool{"tell": false, "tel": true} {
		cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
		  "rules": {"confirm": [{"actions": ["s r"], "steps": ["`+step+`"], "groups": ["dba"], "other": true}]}}}}`)
		asBoth(t, "carol")
		_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "a")
		if (ExitCode(err) == ExitUsage) != refused {
			t.Errorf("step %q: exit %d, %v", step, ExitCode(err), err)
		}
	}
}

func TestARuleNamingTwoActionsAndAStepOfEachIsNotRefused(t *testing.T) {
	w := newConfirmWorld(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r promote", "s r go"], "steps": ["promote", "go"], "groups": ["dba"], "other": true}]}}}}`)
	w.as("carol")
	for _, action := range []string{"promote", "go"} {
		if _, _, err := w.exec("", "--target", "prod", "s", "r", action, "--confirm-wait", "0"); !engine.Awaited(err) {
			t.Errorf("s r %s: exit %d, %v", action, ExitCode(err), err)
		}
	}
}

func TestARuleNamingACompositeAndItsUsedActionIsNotRefused(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	ct := newComposeTool()
	ct.innerHand = true
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {}, "rules": {"confirm": [
	  {"actions": ["db cluster failover", "db replica rebuild"], "steps": ["tell", "pre"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	_, _, err := execute(t.Context(), t.TempDir(), ct.systems(), strings.NewReader("yes\n"),
		"--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "h2", "--confirm-wait", "0")
	if ExitCode(err) == ExitUsage {
		t.Errorf("refused: %v", err)
	}
}

func TestConfirmNeedsARunID(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	_, _, _ = w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	w.as("alice")
	if _, _, err := w.exec("", "runs", "confirm", "", "promote", "--yes"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "give the run's ID") {
		t.Errorf("an empty run ID: exit %d, %v", ExitCode(err), err)
	}
}

func TestADeclineAfterTheStopIsReportedByTheFirstResumeAndThenItAsksAgain(t *testing.T) {
	w := newConfirmWorld(t, confirmConfig)
	w.as("carol")
	args := []string{"--target", "prod", "s", "r", "promote", "--confirm-wait", "0"}
	if _, _, err := w.exec("", args...); !engine.Awaited(err) {
		t.Fatal(err)
	}
	run := w.awaiting("promote")
	w.as("alice")
	w.mustExec("runs", "decline", run, "promote", "--reason", "not yet")
	w.as("carol")
	if _, _, err := w.exec("", append(args, "--resume")...); ExitCode(err) != ExitFailed || !strings.Contains(err.Error(), "declined by alice: not yet") {
		t.Fatalf("the first resume: exit %d, %v", ExitCode(err), err)
	}
	if _, _, err := w.exec("", append(args, "--resume")...); !engine.Awaited(err) {
		t.Fatalf("the second resume: %v", err)
	}
}

func TestARuleByAPrefixIsRefusedWhenNoActionUnderItBuildsTheStepWithAnyOfItsValues(t *testing.T) {
	// s r go and s r promote take --host, and their step names are made of it:
	// "gone" is none of the names they build with the placeholder or a choice, so it is
	// refused, with the nearest name; the way out is a name they do build.
	w := newConfirmWorld(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r"], "steps": ["gone"], "groups": ["dba"], "other": true}]}}}}`)
	w.as("carol")
	_, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), `did you mean "go"?`) {
		t.Errorf("exit %d: %v", ExitCode(err), err)
	}
}

// A failover with a parameter whose steps are the same for every value, and a rule that names a
// step with a typo: the two-person rule would be dropped without a word.
func failoverWithAParameter(t *testing.T, rule string) (systems []System, cfg string, post *fakeStep) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	post = &fakeStep{name: "post"}
	systems = []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "failover",
		Params: []Param{{Name: "host", Default: "db1"}},
		Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{&engine.Manual{StepName: "fence-old-primary", Instruction: "Fence it."}, post}, nil
		},
	}}}}}}
	cfg = writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r failover"], "steps": ["`+rule+`"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	return systems, cfg, post
}

func TestATypoInARuleIsRefusedForAnActionThatTakesParameters(t *testing.T) {
	systems, cfg, post := failoverWithAParameter(t, "fence-old-primry")
	args := []string{"--config", cfg, "--target", "prod"}
	_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), append(args, "s", "r", "failover", "--host", "db2", "--yes", "--confirm-wait", "0")...)
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), `did you mean "fence-old-primary"?`) || !strings.Contains(err.Error(), "fix the step name in the rule") {
		t.Errorf("run: exit %d, %v", ExitCode(err), err)
	}
	if post.applies != 0 {
		t.Errorf("a step ran (%d) although the run was refused", post.applies)
	}
	out, _, _ := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), append(args, "check", "--action", "s r failover")...)
	if !strings.Contains(out, "could not check") || !strings.Contains(out, "fence-old-primry") {
		t.Errorf("check:\n%s", out)
	}
	out, _, err = execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), append(args, "rules", "explain", "s", "r", "failover", "--output", "json")...)
	answers := explainAnswers(t, out)
	if len(answers) != 1 || answers[0].Verdict != verdictMayNot || answers[0].Exit != ExitUsage || !strings.Contains(answers[0].Text, "fence-old-primry") {
		t.Errorf("rules explain: %v\n%s", err, out)
	}
	// The right name hands the step off, as before.
	systems, cfg, _ = failoverWithAParameter(t, "fence-old-primary")
	_, _, err = execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "failover", "--host", "db2", "--confirm-wait", "0")
	if !engine.Awaited(err) {
		t.Errorf("the real name: exit %d, %v", ExitCode(err), err)
	}
}

func TestAStepAYesNoParameterAddsIsAStepOfTheRule(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	post := &fakeStep{name: "post"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "up",
		Params: []Param{{Name: "drain", Type: Bool}},
		Build: func(v Values) ([]engine.Step, error) {
			var steps []engine.Step
			if v["drain"] == "true" {
				steps = append(steps, &engine.Manual{StepName: "drain", Instruction: "Drain the node."})
			}
			return append(steps, post), nil
		},
	}}}}}}
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r up"], "steps": ["drain"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	out, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "up", "--confirm-wait", "0")
	if err != nil || strings.Contains(out+errOut, "warning") {
		t.Errorf("the flag off: exit %d, %v\n%s%s", ExitCode(err), err, out, errOut)
	}
	if post.applies != 1 {
		t.Errorf("post applied %d times", post.applies)
	}
}

func TestARuleNamingAStepNotInThisRunWarnsWhenTheActionCantBeBuiltToTell(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	post := &fakeStep{name: "post"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "up",
		Params: []Param{{Name: "host"}},
		Build: func(v Values) ([]engine.Step, error) {
			if arePlaceholders(v) {
				return nil, errors.New("host must be a real host")
			}
			return []engine.Step{post}, nil
		},
	}}}}}}
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"actions": ["s r up"], "steps": ["drian"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	out, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "up", "--host", "db2", "--yes", "--confirm-wait", "0")
	if err != nil {
		t.Fatalf("exit %d, %v", ExitCode(err), err)
	}
	if !strings.Contains(out+errOut, `warning: rules.confirm[1] of target prod names step "drian"`) {
		t.Errorf("no warning:\n%s%s", out, errOut)
	}
	if post.applies != 1 {
		t.Errorf("post applied %d times: a warning doesn't stop the run", post.applies)
	}
}

// A rule for every action makes a run look at the other actions' steps; a Build of another
// action that panics must not stop this run, and the name that can't be told is a warning.
func TestAPanicInAnotherActionsBuildDoesNotStopTheRun(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	post := &fakeStep{name: "post"}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "deploy", Steps: []engine.Step{post}},
		{Name: "other", Params: []Param{{Name: "host"}}, Build: func(Values) ([]engine.Step, error) {
			panic("other's Build has a bug")
		}},
	}}}}}
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {},
	  "rules": {"confirm": [{"steps": ["no-such-step"], "groups": ["dba"], "other": true}]}}}}`)
	asBoth(t, "carol")
	out, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes")
	if err != nil {
		t.Fatalf("exit %d, %v", ExitCode(err), err)
	}
	if !strings.Contains(out+errOut, "Build panicked: other's Build has a bug") {
		t.Errorf("no warning that says why:\n%s%s", out, errOut)
	}
	if post.applies != 1 {
		t.Errorf("post applied %d times", post.applies)
	}
}
