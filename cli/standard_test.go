package cli

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const standardTargets = `{"targets": {
  "gated": {"require_plan": true, "standard": ["s r ship"]},
  "open": {"standard": ["s r ship"]},
  "strict": {"require_plan": true, "require_reason": true, "require_change": true, "standard": ["s r ship"],
             "rules": {"run": [{"users": ["alice"]}]}},
  "hooked": {"require_plan": true, "standard": ["s r ship"], "webhook": "env:TEST_RUN_WEBHOOK"}
}}`

func standardRun(t *testing.T, rt *ruleTool, state, cfg, who string, args ...string) (string, string, error) {
	t.Helper()
	as(t, who)
	asUser(t, who)
	return execute(t.Context(), state, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
}

// A listed action runs on a target that requires a plan, without one, and is
// recorded as a standard change; every other action still needs a plan.
func TestStandardChangeRunsWithoutAPlan(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, standardTargets)

	out, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "ship", "--output", "json")
	if err != nil || !strings.Contains(out, `"event":"start"`) || !strings.Contains(out, `"standard":true`) {
		t.Fatalf("a listed action: %v\n%s", err, out)
	}
	// Not listed: a plan is still needed, and nothing ran.
	before := rt.applies()
	_, _, err = standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "drop")
	if ExitCode(err) != ExitPlanRefused || !strings.Contains(err.Error(), "needs an approved plan") || rt.applies() != before {
		t.Errorf("an action not listed: exit %d, %v", ExitCode(err), err)
	}
	// A path is the whole action: listing "s r ship" doesn't cover the actions beside it or under a part of it.
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "rx", "go"); ExitCode(err) != ExitPlanRefused {
		t.Errorf("s rx go: %v", err)
	}
	// On a target that doesn't require a plan, listing means nothing: the run is not marked.
	out, _, err = standardRun(t, rt, state, cfg, "alice", "--target", "open", "s", "r", "ship", "--output", "json")
	if err != nil || strings.Contains(out, "standard") {
		t.Errorf("a target with no require_plan: %v\n%s", err, out)
	}
	// A dry run is as before.
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "drop", "--dry-run"); err != nil {
		t.Errorf("dry run: %v", err)
	}
	// A dry run of a listed action is not a standard change: it changes nothing, and says so as before.
	if out, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "ship", "--dry-run", "--output", "json"); err != nil || !strings.Contains(out, `"event":"start"`) || strings.Contains(out, "standard") {
		t.Errorf("dry run of a listed action: %v\n%s", err, out)
	}

	// The audit log, runs, runs show and the change record say so.
	matches, _ := filepath.Glob(filepath.Join(state, "s", "r", "ship", "target-gated", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	audit, _ := os.ReadFile(matches[0])
	standard := 0
	for line := range strings.Lines(string(audit)) {
		var l auditLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Run == "start" && l.Standard {
			standard++
		}
	}
	if standard != 1 {
		t.Errorf("%d start lines are standard:\n%s", standard, audit)
	}
	runs, _, err := standardRun(t, rt, state, cfg, "alice", "runs", "--action", "s r ship", "--target", "gated", "--output", "json")
	if err != nil || !strings.Contains(runs, `"standard":true`) {
		t.Errorf("runs --output json: %v\n%s", err, runs)
	}
	var first runInfo
	if err := json.Unmarshal([]byte(strings.SplitN(runs, "\n", 2)[0]), &first); err != nil {
		t.Fatal(err)
	}
	id := first.ID
	show, _, err := standardRun(t, rt, state, cfg, "alice", "runs", "show", id)
	if err != nil || !strings.Contains(show, "standard  standard change, no plan\n") || !strings.Contains(show, "(standard change)") {
		t.Errorf("runs show: %v\n%s", err, show)
	}
	md, _, err := standardRun(t, rt, state, cfg, "alice", "runs", "show", id, "--output", "markdown")
	if err != nil || !strings.Contains(md, "standard change, no plan") {
		t.Errorf("the change record: %v\n%s", err, md)
	}
	// A run of the other target, and old runs, are not standard.
	other, _, _ := standardRun(t, rt, state, cfg, "alice", "runs", "--target", "open", "--output", "json")
	if strings.Contains(other, "standard") {
		t.Errorf("a run on a target without require_plan is marked:\n%s", other)
	}
}

// Everything but the plan still applies to a standard change: who may run it,
// the reason and the ticket.
func TestStandardChangeKeepsTheOtherRules(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, standardTargets)
	run := func(who string, extra ...string) error {
		_, _, err := standardRun(t, rt, state, cfg, who, append([]string{"--target", "strict", "s", "r", "ship"}, extra...)...)
		return err
	}
	if err := run("carol", "--reason", "r", "--change", "CHG-1"); ExitCode(err) != ExitNotAllowed {
		t.Errorf("rules.run: %v", err)
	}
	if err := run("alice", "--change", "CHG-1"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs --reason") {
		t.Errorf("require_reason: %v", err)
	}
	if err := run("alice", "--reason", "r"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs --change") {
		t.Errorf("require_change: %v", err)
	}
	if rt.applies() != 0 {
		t.Errorf("a refused run looked at %d steps", rt.applies())
	}
	if err := run("alice", "--reason", "r", "--change", "CHG-1"); err != nil {
		t.Errorf("all given: %v", err)
	}
}

// An action made of others is standard only when it and each of them is listed.
func TestStandardChangeOfAComposedAction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	step := func(n string) []engine.Step { return []engine.Step{&fakeStep{name: n}} }
	inner := func() Action {
		return Action{Name: "inner", Build: func(Values) ([]engine.Step, error) { return step("in"), nil }}
	}
	outer := Action{Name: "outer", Uses: []Use{{Path: "s r inner", Action: inner}},
		Build: func(Values) ([]engine.Step, error) { return step("out"), nil }}
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{outer, inner()}}}}}
	for name, tc := range map[string]struct {
		list []string
		ok   bool
	}{
		"both":       {[]string{"s r outer", "s r inner"}, true},
		"outer only": {[]string{"s r outer"}, false},
		"inner only": {[]string{"s r inner"}, false},
	} {
		b, _ := json.Marshal(map[string]any{"targets": map[string]any{"t": map[string]any{"require_plan": true, "standard": tc.list}}})
		cfg := writeConfig(t, string(b))
		_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "outer")
		if tc.ok != (err == nil) || (!tc.ok && ExitCode(err) != ExitPlanRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A listed action is checked when the file is read: the whole path of an action,
// written plainly.
func TestStandardIsChecked(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for list, want := range map[string]string{
		`["s r"]`:       `no action is called "s r"`,
		`["s r shop"]`:  `no action is called "s r shop"`,
		`["s  r ship"]`: "write a command path with single spaces",
		`[""]`:          "write a command path with single spaces",
	} {
		cfg := writeConfig(t, `{"targets": {"t": {"require_plan": true, "standard": `+list+`}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), newRuleTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "t", "s", "r", "ship")
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "target t: standard:") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: exit %d, %v", list, ExitCode(err), err)
		}
	}
}

// The webhook says a run is a standard change; rules explain says so too.
func TestStandardChangeInTheWebhookAndExplain(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, standardTargets)
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "hooked", "s", "r", "ship"); err != nil {
		t.Fatal(err)
	}
	got := hook.got()
	if len(got) != 2 {
		t.Fatalf("%d messages", len(got))
	}
	for _, m := range got {
		if !m.Standard || !strings.Contains(m.Text, " (standard change)") {
			t.Errorf("message %+v", m)
		}
	}
	out, _, err := standardRun(t, rt, state, cfg, "alice", "rules", "explain", "--targets", "gated", "s", "r", "ship")
	if err != nil || !strings.Contains(out, "standard change") || strings.Contains(out, "needs an approved plan") {
		t.Errorf("rules explain, listed: %v\n%s", err, out)
	}
	out, _, _ = standardRun(t, rt, state, cfg, "alice", "rules", "explain", "--targets", "gated", "s", "r", "drop")
	if !strings.Contains(out, "needs an approved plan") {
		t.Errorf("rules explain, not listed:\n%s", out)
	}
}

// A resume of a listed action needs no plan either, and is recorded; an apply of
// a plan is a plan's run, not a standard change.
func TestStandardChangeResumeAndApply(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, standardTargets)
	rt.ship.applyErr = os.ErrDeadlineExceeded
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "ship"); ExitCode(err) != ExitFailed {
		t.Fatalf("first: %v", err)
	}
	rt.ship.applyErr = nil
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "ship", "--resume"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	plan := filepath.Join(t.TempDir(), "p.plan")
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "--target", "gated", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := standardRun(t, rt, state, cfg, "bob", "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := standardRun(t, rt, state, cfg, "alice", "apply", plan); err != nil {
		t.Fatal(err)
	}
	out, _, _ := standardRun(t, rt, state, cfg, "alice", "runs", "--output", "json")
	var standard, withPlan int
	for line := range strings.Lines(out) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Standard {
			standard++
		}
		if r.Plan != nil {
			withPlan++
			if r.Standard {
				t.Errorf("a plan's run is marked standard: %+v", r)
			}
		}
	}
	if standard != 1 || withPlan != 1 {
		t.Errorf("%d standard runs, %d with a plan:\n%s", standard, withPlan, out)
	}
}

// A listed path is the whole action: not one that starts with the same letters,
// nor one under it.
func TestStandardChangeMatchesTheWholePath(t *testing.T) {
	tgt := &target{name: "t", RequirePlan: true, Standard: []string{"s r ship"}}
	for path, want := range map[string]bool{"s r ship": true, "s r shipper": false, "s r ship x": false, "s r shi": false, "s": false} {
		if got := standardChange(tgt, strings.Fields(path), Action{}); got != want {
			t.Errorf("%q: %v, want %v", path, got, want)
		}
	}
	if standardChange(nil, []string{"s", "r", "ship"}, Action{}) {
		t.Error("no target")
	}
}
