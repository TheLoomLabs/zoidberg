package processtest_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/processtest"
)

// recorder is a test that records what a failing assertion says, so a test can
// check the message.
type recorder struct {
	testing.TB
	msgs []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

func action(steps ...engine.Step) cli.Action {
	return cli.Action{Name: "ship", Steps: steps}
}

func TestRunAndResume(t *testing.T) {
	dir := processtest.NewStep("create-dir").Done()
	page := processtest.NewStep("write-page").FailApply(1, errors.New("disk full"))
	publish := processtest.NewStep("publish")
	tool := processtest.New(t, action(dir, page, publish))

	res := tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertFailed("write-page", "disk full")
	res.AssertSteps("create-dir skipped", "write-page failed")
	if publish.Checks() != 0 {
		t.Error("a step after the failed one was checked")
	}

	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("create-dir resumed", "write-page applied", "publish applied")
	if page.Applies() != 2 || publish.Applies() != 1 {
		t.Errorf("applies: write-page %d, publish %d", page.Applies(), publish.Applies())
	}
	// A new run finds everything done.
	res = tool.Run(nil)
	res.AssertSteps("create-dir skipped", "write-page skipped", "publish skipped")
}

func TestDryRun(t *testing.T) {
	a, b := processtest.NewStep("a").Done(), processtest.NewStep("b")
	tool := processtest.New(t, action(a, b))
	res := tool.DryRun(nil)
	res.AssertOK()
	res.AssertSteps("a would-skip", "b would-apply")
	if a.Applies()+b.Applies() != 0 {
		t.Error("a dry run applied a step")
	}
	if len(tool.Audit()) != 0 {
		t.Errorf("a dry run wrote the audit log: %v", tool.Audit())
	}
	if got := tool.Args(nil, "--dry-run", "--exit-code"); got.Code != cli.ExitWouldChange {
		t.Errorf("--exit-code: exit code %d, want %d", got.Code, cli.ExitWouldChange)
	}
}

func TestScriptedRetries(t *testing.T) {
	flaky := processtest.NewStep("flaky").FailApply(2, errors.New("busy"))
	step := engine.Limit(flaky, engine.Limits{Attempts: 3, Wait: time.Millisecond})
	res := processtest.New(t, action(step)).Run(nil)
	res.AssertOK()
	res.AssertSteps("flaky retrying", "flaky retrying", "flaky applied")
	if flaky.Applies() != 3 {
		t.Errorf("applies = %d, want 3", flaky.Applies())
	}
	// More failures than attempts: the run fails.
	stubborn := processtest.NewStep("stubborn").FailApply(5, errors.New("busy"))
	res = processtest.New(t, action(engine.Limit(stubborn, engine.Limits{Attempts: 2, Wait: time.Millisecond}))).Run(nil)
	res.AssertFailed("stubborn", "busy")
}

func TestManualStepsAndGates(t *testing.T) {
	after := processtest.NewStep("after")
	act := action(
		&engine.Gate{StepName: "confirm", Summary: "unpublish the site"},
		&engine.Manual{StepName: "tell-readers", Instruction: "tell the readers"},
		after,
	)

	tool := processtest.New(t, act).Answer("confirm", true).Answer("tell-readers", true)
	res := tool.Run(nil)
	res.AssertOK()
	res.AssertAsked("confirm", "tell-readers")
	res.AssertSteps("confirm confirmed", "tell-readers confirmed", "after applied")

	// The person refuses the manual step: the run stops there.
	after = processtest.NewStep("after")
	act = action(&engine.Manual{StepName: "tell-readers", Instruction: "tell the readers"}, after)
	tool = processtest.New(t, act).Answer("tell-readers", false)
	res = tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertSteps("tell-readers refused")
	if after.Checks() != 0 {
		t.Error("a step after a refused one was checked")
	}
	// And a resume asks again.
	tool.Answer("tell-readers", true)
	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("tell-readers confirmed", "after applied")

	// Nobody to ask: the run stops, with the exit code of a script.
	tool = processtest.New(t, act).NonInteractive()
	res = tool.Run(nil)
	res.AssertCode(cli.ExitNeedsPerson)
	res.AssertAsked("tell-readers")
}

func TestUnansweredQuestionFailsTheTest(t *testing.T) {
	rec := &recorder{TB: t}
	tool := processtest.New(rec, action(&engine.Manual{StepName: "tell", Instruction: "tell them"}))
	res := tool.Run(nil)
	if len(rec.msgs) != 1 || !strings.Contains(rec.msgs[0], `step "tell" asked and the test gave no answer`) {
		t.Errorf("messages: %q", rec.msgs)
	}
	if res.Code != cli.ExitFailed {
		t.Errorf("the run's exit code = %d, want %d (refused)", res.Code, cli.ExitFailed)
	}
}

func TestValuesAndTargets(t *testing.T) {
	var built []cli.Values
	act := cli.Action{
		Name:   "ship",
		Params: []cli.Param{{Name: "host", Required: true}, {Name: "count", Type: cli.Int, Default: "1"}},
		Build: func(v cli.Values) ([]engine.Step, error) {
			built = append(built, v)
			return []engine.Step{processtest.NewStep("only")}, nil
		},
	}
	tool := processtest.New(t, act)
	// A required value is checked as the command does.
	res := tool.Run(nil)
	res.AssertCode(cli.ExitUsage)
	if len(built) != 0 {
		t.Error("Build ran for values that were refused")
	}
	tool.Run(cli.Values{"host": "db1", "count": "x"}).AssertCode(cli.ExitUsage)
	tool.Run(cli.Values{"host": "db1"}).AssertOK()
	if len(built) != 1 || built[0]["host"] != "db1" || built[0]["count"] != "1" {
		t.Errorf("Build got %v", built)
	}
	// A target's settings give the values.
	built = nil
	prod := processtest.New(t, act).Target("prod", map[string]string{"host": "db.prod"})
	prod.Run(nil).AssertOK()
	if len(built) != 1 || built[0]["host"] != "db.prod" {
		t.Errorf("Build got %v from the target", built)
	}
	// A value the target sets can't be given.
	prod.Run(cli.Values{"host": "other"}).AssertCode(cli.ExitUsage)
	lines := prod.Audit()
	if len(lines) == 0 || lines[0].Target != "prod" || lines[0].Params["host"] != "db.prod" {
		t.Errorf("the audit log: %+v", lines)
	}
}

func TestAudit(t *testing.T) {
	tool := processtest.New(t, action(processtest.NewStep("a"), processtest.NewStep("b")))
	tool.Args(nil, "--reason", "CHG-1 ship it").AssertOK()
	var got []string
	for _, l := range tool.Audit() {
		got = append(got, strings.Join(strings.Fields(l.Run+" "+l.Step+" "+l.Result+" "+l.Reason), " "))
	}
	want := []string{"start CHG-1 ship it", "a applied", "b applied", "end ok"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit = %q, want %q", got, want)
	}
}

func TestAssertionsSayWhatHappened(t *testing.T) {
	tool := processtest.New(t, action(processtest.NewStep("a").Done(), processtest.NewStep("b")))
	res := tool.Run(nil)
	rec := &recorder{TB: t}
	bad := processtest.WithTest(res, rec)
	bad.AssertSteps("a skipped", "b skipped")
	bad.AssertFailed("b", "boom")
	bad.AssertCode(3)
	all := strings.Join(rec.msgs, "\n")
	for _, want := range []string{"the steps were:\n  a skipped\n  b applied\nwant:\n  a skipped\n  b skipped", `step "b": "applied", want failed`, "exit code 0, want 3"} {
		if !strings.Contains(all, want) {
			t.Errorf("no message with %q in:\n%s", want, all)
		}
	}
}

// The kit reads nothing of the developer's: a targets file in the home
// directory, whatever it says, doesn't reach the runs.
func TestHermetic(t *testing.T) {
	for name, content := range map[string]string{
		"a default target that asks": `{"default":"prod","targets":{"prod":{"confirm":true,"require_reason":true}}}`,
		"not JSON":                   "this is not json",
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			for _, dir := range []string{filepath.Join(home, ".config", "tool"), filepath.Join(home, "Library", "Application Support", "tool")} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "targets.json"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a := processtest.NewStep("a")
			res := processtest.New(t, action(a)).Run(nil)
			res.AssertOK()
			res.AssertSteps("a applied")
		})
	}
}

// Assertions that can't fail are the worst bug in a test kit: each one is
// held by a run it must refuse.
func TestAssertionsCanFail(t *testing.T) {
	asks := processtest.NewStep("after")
	tool := processtest.New(t, action(&engine.Manual{StepName: "tell", Instruction: "tell them"}, asks)).Answer("tell", true)
	ok := tool.Run(nil)
	failing := processtest.NewStep("boom").FailApply(1, errors.New("disk full"))
	bad := processtest.New(t, action(failing)).Run(nil)

	rec := &recorder{TB: t}
	processtest.WithTest(ok, rec).AssertAsked("tell")      // right: no message
	processtest.WithTest(ok, rec).AssertAsked("other")     // wrong step
	processtest.WithTest(ok, rec).AssertAsked("tell", "x") // too many
	processtest.WithTest(ok, rec).AssertAsked()            // too few
	if len(rec.msgs) != 3 {
		t.Errorf("AssertAsked: %d failures, want 3:\n%s", len(rec.msgs), strings.Join(rec.msgs, "\n"))
	}

	rec = &recorder{TB: t}
	processtest.WithTest(bad, rec).AssertFailed("boom", "disk full") // right
	processtest.WithTest(bad, rec).AssertFailed("boom", "timeout")   // wrong text
	processtest.WithTest(bad, rec).AssertFailed("other", "")         // a step that didn't fail
	if len(rec.msgs) != 2 {
		t.Errorf("AssertFailed: %d failures, want 2:\n%s", len(rec.msgs), strings.Join(rec.msgs, "\n"))
	}
}

func TestScriptedStepSettings(t *testing.T) {
	// FailCheck fails the first n checks, and then the check answers.
	flaky := processtest.NewStep("flaky").FailCheck(2, errors.New("no route"))
	step := engine.Limit(flaky, engine.Limits{Attempts: 3, Wait: time.Millisecond})
	res := processtest.New(t, action(step)).Run(nil)
	res.AssertOK()
	res.AssertSteps("flaky retrying", "flaky retrying", "flaky applied")
	if flaky.Checks() != 3 || flaky.Applies() != 1 { // two that failed, and one that said not done
		t.Errorf("checks = %d, applies = %d, want 3 and 1", flaky.Checks(), flaky.Applies())
	}
	// Without a failure, FailCheck(0) leaves the check alone.
	if s := processtest.NewStep("s").FailCheck(0, nil); processtest.New(t, action(s)).Run(nil).Result("s") != engine.Applied {
		t.Error("FailCheck(0) changed the step")
	}

	// SetDone changes what the system is like between runs.
	s := processtest.NewStep("s").Done()
	tool := processtest.New(t, action(s))
	tool.DryRun(nil).AssertSteps("s would-skip")
	s.SetDone(false)
	tool.DryRun(nil).AssertSteps("s would-apply")
	tool.Run(nil).AssertSteps("s applied")
	s.SetDone(false)
	tool.Run(nil).AssertSteps("s applied")
	if s.Applies() != 2 {
		t.Errorf("applies = %d, want 2", s.Applies())
	}

	// Checks counts every call, a dry run's included.
	c := processtest.NewStep("c")
	ct := processtest.New(t, action(c))
	if c.Checks() != 0 {
		t.Error("checked before any run")
	}
	ct.DryRun(nil)
	ct.DryRun(nil)
	if c.Checks() != 2 || c.Applies() != 0 {
		t.Errorf("after two dry runs: checks = %d, applies = %d, want 2 and 0", c.Checks(), c.Applies())
	}
}

func TestRevert(t *testing.T) {
	a, b := processtest.NewStep("a"), processtest.NewStep("b").Done()
	ua, ub := processtest.NewStep("un-a"), processtest.NewStep("un-b")
	tool := processtest.New(t, action(engine.Undo(a, ua), engine.Undo(b, ub)))

	res := tool.Run(nil)
	res.AssertOK()
	id := res.RunID()
	if id == "" {
		t.Fatal("no run ID")
	}
	// b was found done: only a is undone.
	rev := tool.Revert(nil, id)
	rev.AssertOK()
	rev.AssertSteps("undo a applied")
	if ub.Applies() != 0 || ub.Checks() != 0 {
		t.Error("an undo of a step the run found done was called")
	}
	// A revert is a run: its own ID, and its audit lines say what it undoes.
	var reverts string
	for _, l := range tool.Audit() {
		if l.Run == "start" && l.Reverts != "" {
			reverts = l.Reverts
		}
	}
	if reverts != id || rev.RunID() == id {
		t.Errorf("the revert's start line reverts %q (run %q, revert %q)", reverts, id, rev.RunID())
	}
	// Twice: everything is undone already.
	tool.Revert(nil, id).AssertSteps("undo a skipped")
	// A run that doesn't exist.
	tool.Revert(nil, "nope").AssertCode(cli.ExitUsage)
}

func TestRevertAfterFailureAndResume(t *testing.T) {
	a := processtest.NewStep("a")
	ua := processtest.NewStep("un-a").FailApply(1, errors.New("locked"))
	tool := processtest.New(t, action(engine.Undo(a, ua)))
	id := tool.Run(nil).RunID()

	tool.Revert(nil, id).AssertFailed("undo a", "locked")
	tool.ResumeRevert(nil, id).AssertSteps("undo a applied")
}
