package processtest_test

import (
	"errors"
	"fmt"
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
