package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// goodStep is a step that is written right: it has a check, and the check is
// not the apply.
func goodStep(name string) *shell.Step {
	return &shell.Step{StepName: name, CheckArgv: []string{"test", "-f", "/x"}, ApplyArgv: []string{"touch", "/x"}}
}

// noCheckStep has no check.
func noCheckStep(name string) *shell.Step {
	return &shell.Step{StepName: name, ApplyArgv: []string{"touch", "/x"}}
}

func lintTool(acts ...Action) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: acts}}}}
}

// lintRun runs the tool's lint command and returns its output and exit code.
func lintRun(t *testing.T, systems []System, args ...string) (string, int) {
	t.Helper()
	root := New("tool", systems...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"lint"}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), ExitCode(err)
}

// A tool with no actions yet is not a mistake: the CI step a new tool has runs lint before its first
// action is written, and must not be red for that.
func TestLintWithNoActionsYetExitsZero(t *testing.T) {
	out, code := lintRun(t, nil)
	if code != ExitOK || !strings.Contains(out, "no actions yet") {
		t.Errorf("exit %d\n%s", code, out)
	}
	out, code = lintRun(t, nil, "--output", "json")
	if code != ExitOK || !strings.Contains(out, `"type":"summary"`) || !strings.Contains(out, `"actions":0`) {
		t.Errorf("json: exit %d\n%s", code, out)
	}
	// --action names one that is not there: still a mistake of the person who typed it.
	if _, code := lintRun(t, nil, "--action", "x y z"); code != ExitUsage {
		t.Errorf("--action with no actions: exit %d", code)
	}
}

// A tool written right has nothing to report, which is what a team puts in CI.
func TestLintCleanTool(t *testing.T) {
	out, code := lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{goodStep("one"), &engine.Gate{StepName: "sure"}, goodStep("two")}}))
	if code != ExitOK || !strings.Contains(out, "1 action: 0 findings, 0 not checked") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// Each rule the cli owns: a case that fires, and the nearby correct code that
// doesn't.
func TestLintActionRules(t *testing.T) {
	buildGateLast := func(Values) ([]engine.Step, error) {
		return []engine.Step{goodStep("one"), &engine.Gate{StepName: "last"}}, nil
	}
	for _, tc := range []struct {
		name string
		act  Action
		want string // the finding's rule, or "" for none
	}{
		{"no steps, fixed", Action{Name: "a", Steps: []engine.Step{}}, ruleNoSteps},
		{"no steps, a Build that may depend on values", Action{Name: "a", Build: func(Values) ([]engine.Step, error) { return nil, nil }}, ""},
		{"a duplicate step name", Action{Name: "a", Steps: []engine.Step{goodStep("x"), goodStep("x")}}, ruleStepName},
		{"an empty step name", Action{Name: "a", Steps: []engine.Step{goodStep("")}}, ruleStepName},
		{"a name that isn't UTF-8", Action{Name: "a", Steps: []engine.Step{goodStep("\xff")}}, ruleStepName},
		{"a gate last, fixed", Action{Name: "a", Steps: []engine.Step{goodStep("one"), &engine.Gate{StepName: "last"}}}, ruleGateLast},
		{"a gate last, built: it may depend on the values", Action{Name: "a", Build: buildGateLast}, ""},
		{"the stub step zoidberg new writes", Action{Name: "a", Steps: []engine.Step{todoStep{}}}, ruleStubStep},
		{"the stub step among real ones", Action{Name: "a", Steps: []engine.Step{goodStep("one"), todoStep{}}}, ruleStubStep},
		{"a step called todo that is not the stub", Action{Name: "a", Steps: []engine.Step{goodStep("todo")}}, ""},
		{"a gate first", Action{Name: "a", Steps: []engine.Step{&engine.Gate{StepName: "g"}, goodStep("one")}}, ""},
		{"a manual step last", Action{Name: "a", Steps: []engine.Step{goodStep("one"), &engine.Manual{StepName: "by-hand", Instruction: "do it"}}}, ""},
	} {
		out, code := lintRun(t, lintTool(tc.act))
		switch {
		case tc.want == "" && (code != ExitOK || strings.Contains(out, "(https://")):
			t.Errorf("%s: exit %d, want a clean run\n%s", tc.name, code, out)
		case tc.want != "" && (code != ExitFailed || !strings.Contains(out, ": "+tc.want+": ") || !strings.Contains(out, "linting.md#"+tc.want)):
			t.Errorf("%s: exit %d, want %s\n%s", tc.name, code, tc.want, out)
		}
	}
}

// Names built from parameters that are optional and empty by default don't
// collide: every parameter gets a placeholder of its own.
func TestLintPlaceholdersAreDistinct(t *testing.T) {
	act := Action{Name: "a", Params: []Param{{Name: "a"}, {Name: "b"}}, Build: func(v Values) ([]engine.Step, error) {
		return []engine.Step{goodStep("open " + v["a"]), goodStep("open " + v["b"])}, nil
	}}
	if out, code := lintRun(t, lintTool(act)); code != ExitOK {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// A duplicate step name is for a fixed action: names built from two Int, two
// Bool or two Choices parameters are the same under the placeholders and
// different for real values, so an action that is right isn't reported. An
// empty name is reported either way.
func TestLintDuplicateNamesAreForFixedActions(t *testing.T) {
	build := func(a, b string) Action {
		return Action{Name: "a", Params: []Param{{Name: "from", Type: Int}, {Name: "to", Type: Int},
			{Name: "x", Type: Bool}, {Name: "y", Type: Bool},
			{Name: "m", Choices: []string{"p", "q"}}, {Name: "n", Choices: []string{"p", "q"}}},
			Build: func(v Values) ([]engine.Step, error) {
				return []engine.Step{goodStep(a + v["from"] + v["m"] + v["x"]), goodStep(b + v["to"] + v["n"] + v["y"])}, nil
			}}
	}
	if out, code := lintRun(t, lintTool(build("set-", "set-"))); code != ExitOK {
		t.Errorf("two Int, Bool and Choices parameters: exit %d\n%s", code, out)
	}
	empty := Action{Name: "a", Params: []Param{{Name: "n", Type: Int}}, Build: func(Values) ([]engine.Step, error) {
		return []engine.Step{goodStep("")}, nil
	}}
	if out, code := lintRun(t, lintTool(empty)); code != ExitFailed || !strings.Contains(out, "step-name") {
		t.Errorf("an empty name in a built action: exit %d\n%s", code, out)
	}
}

// check-is-apply compares a check with an apply that may be built from
// parameters. Under the placeholders two Int, Bool or Choices parameters are
// the same, so for an action that is right it isn't reported; with plain
// string parameters, whose placeholders differ, it still is.
func TestLintCheckIsApplyNeedsDistinctPlaceholders(t *testing.T) {
	step := func(from, to string) engine.Step {
		return &shell.Step{StepName: "move", CheckArgv: []string{"get", from}, ApplyArgv: []string{"get", to}}
	}
	act := func(params ...Param) Action {
		return Action{Name: "a", Params: params, Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{step(v["from"], v["to"])}, nil
		}}
	}
	for name, params := range map[string][]Param{
		"two numbers": {{Name: "from", Type: Int}, {Name: "to", Type: Int}},
		"two yes/no":  {{Name: "from", Type: Bool}, {Name: "to", Type: Bool}},
		"two choices": {{Name: "from", Choices: []string{"p", "q"}}, {Name: "to", Choices: []string{"p", "q"}}},
	} {
		if out, code := lintRun(t, lintTool(act(params...))); code != ExitOK {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
	// The same check and apply, from one string parameter, is a mistake.
	same := Action{Name: "a", Params: []Param{{Name: "p"}}, Build: func(v Values) ([]engine.Step, error) {
		return []engine.Step{step(v["p"], v["p"])}, nil
	}}
	if out, code := lintRun(t, lintTool(same)); code != ExitFailed || !strings.Contains(out, "check-is-apply") {
		t.Errorf("string parameters: exit %d\n%s", code, out)
	}
}

// The rules the steps report show through every wrapper, and the undo of a
// step is checked as the step is. Manual steps and gates, which can't be
// wrapped, don't break it.
func TestLintSeesThroughWrappersAndUndo(t *testing.T) {
	act := Action{Name: "a", Steps: []engine.Step{
		engine.Purpose(noCheckStep("purposeful"), "why"),
		engine.Limit(noCheckStep("limited"), engine.Limits{Attempts: 2}),
		engine.Undo(goodStep("undoable"), noCheckStep("remove")),
		engine.Undo(goodStep("undone-right"), goodStep("remove-right")),
		&engine.Manual{StepName: "by-hand", Instruction: "do it", Undo: noCheckStep("undo-by-script")},
		&engine.Gate{StepName: "g"},
		goodStep("end"),
	}}
	out, code := lintRun(t, lintTool(act))
	if code != ExitFailed {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, want := range []string{"s r a: purposeful: no-check", "s r a: limited: no-check", "s r a: undoable (undo): no-check", "s r a: by-hand (undo): no-check"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "undone-right") || strings.Contains(out, ": end:") {
		t.Errorf("a step that is written right was reported:\n%s", out)
	}
	if !strings.Contains(out, "4 findings") {
		t.Errorf("the summary:\n%s", out)
	}
}

// A finding can be silenced for the action it is about, with a reason; a
// silence that silences nothing is a finding.
func TestLintIgnore(t *testing.T) {
	ignore := LintIgnore{Rule: "no-check", Name: "sync", Reason: "rsync is safe to repeat"}
	steps := []engine.Step{noCheckStep("sync"), goodStep("verify")}
	if out, code := lintRun(t, lintTool(Action{Name: "a", Steps: steps, LintIgnore: []LintIgnore{ignore}})); code != ExitOK {
		t.Errorf("an ignored finding: exit %d\n%s", code, out)
	}
	// An ignore silences the step it names, and that rule, and nothing else.
	two := []engine.Step{noCheckStep("sync"), noCheckStep("other")}
	out, code := lintRun(t, lintTool(Action{Name: "a", Steps: two, LintIgnore: []LintIgnore{ignore}}))
	if code != ExitFailed || !strings.Contains(out, "s r a: other: no-check") || strings.Contains(out, "s r a: sync: no-check") || !strings.Contains(out, "1 finding") {
		t.Errorf("another step of the action:\nexit %d\n%s", code, out)
	}
	// An ignore with no Name is for the action as a whole, not for every step.
	out, code = lintRun(t, lintTool(Action{Name: "a", Steps: two, LintIgnore: []LintIgnore{{Rule: "no-check", Reason: "r"}}}))
	if code != ExitFailed || !strings.Contains(out, "s r a: sync: no-check") || !strings.Contains(out, "s r a: other: no-check") {
		t.Errorf("an ignore with no Name:\nexit %d\n%s", code, out)
	}
	wrongRule := LintIgnore{Rule: "check-is-apply", Name: "sync", Reason: "r"}
	out, code = lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{noCheckStep("sync")}, LintIgnore: []LintIgnore{wrongRule}}))
	if code != ExitFailed || !strings.Contains(out, "s r a: sync: no-check") || !strings.Contains(out, "s r a: sync: stale-ignore") {
		t.Errorf("another rule:\nexit %d\n%s", code, out)
	}
	// Another action isn't covered: there is no global silence.
	out, code = lintRun(t, lintTool(
		Action{Name: "a", Steps: steps, LintIgnore: []LintIgnore{ignore}},
		Action{Name: "b", Steps: steps}))
	if code != ExitFailed || !strings.Contains(out, "s r b: sync: no-check") || strings.Contains(out, "s r a: sync") {
		t.Errorf("the second action:\nexit %d\n%s", code, out)
	}
	// Stale: the step is right, so the rule has nothing to silence.
	out, code = lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{goodStep("sync")}, LintIgnore: []LintIgnore{ignore}}))
	if code != ExitFailed || !strings.Contains(out, "s r a: sync: stale-ignore") {
		t.Errorf("a stale ignore:\nexit %d\n%s", code, out)
	}
	// Stale: a fixed action that has no such step.
	out, code = lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{goodStep("verify")}, LintIgnore: []LintIgnore{ignore}}))
	if code != ExitFailed || !strings.Contains(out, "stale-ignore") {
		t.Errorf("an ignore of a step that isn't there:\nexit %d\n%s", code, out)
	}
	// Never stale in an action built from parameters: the step has the mistake,
	// or exists, only for some values (a Bool, or a choice); an action that
	// wasn't built wasn't looked at.
	force := Action{Name: "f", Params: []Param{{Name: "force", Type: Bool}}, LintIgnore: []LintIgnore{{Rule: "no-check", Name: "copy", Reason: "with --force the copy runs every time, on purpose"}},
		Build: func(v Values) ([]engine.Step, error) {
			if v["force"] == "true" {
				return []engine.Step{noCheckStep("copy")}, nil
			}
			return []engine.Step{goodStep("copy")}, nil
		}}
	mode := Action{Name: "m", Params: []Param{{Name: "mode", Choices: []string{"safe", "fast"}}}, LintIgnore: []LintIgnore{{Rule: "no-check", Name: "copy", Reason: "the fast mode has no check, on purpose"}},
		Build: func(v Values) ([]engine.Step, error) {
			if v["mode"] == "fast" {
				return []engine.Step{noCheckStep("copy")}, nil
			}
			return []engine.Step{goodStep("copy")}, nil
		}}
	if out, code := lintRun(t, lintTool(force, mode)); code != ExitOK || strings.Contains(out, "stale-ignore") {
		t.Errorf("an ignore of what depends on a value: exit %d\n%s", code, out)
	}
	// Its findings are still silenced when they match: the ignore is used.
	mustFire := Action{Name: "g", Params: []Param{{Name: "x"}}, LintIgnore: []LintIgnore{ignore},
		Build: func(Values) ([]engine.Step, error) { return []engine.Step{noCheckStep("sync")}, nil }}
	if out, code := lintRun(t, lintTool(mustFire)); code != ExitOK {
		t.Errorf("a matching ignore in a built action: exit %d\n%s", code, out)
	}
	build := Action{Name: "a", Params: []Param{{Name: "x"}}, LintIgnore: []LintIgnore{ignore},
		Build: func(Values) ([]engine.Step, error) { return []engine.Step{goodStep("verify")}, nil }}
	broken := Action{Name: "b", LintIgnore: []LintIgnore{ignore},
		Build: func(Values) ([]engine.Step, error) { return nil, errors.New("needs a real value") }}
	if out, code := lintRun(t, lintTool(build, broken, Action{Name: "c", Steps: []engine.Step{goodStep("ok")}})); code != ExitOK || strings.Contains(out, "stale-ignore") {
		t.Errorf("an ignore lint couldn't judge: exit %d\n%s", code, out)
	}
	// An ignore of the whole-action rules.
	if out, code := lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{}, LintIgnore: []LintIgnore{{Rule: "no-steps", Reason: "filled in later"}}})); code != ExitOK {
		t.Errorf("no-steps ignored: exit %d\n%s", code, out)
	}
	// The undo of a step is named as lint shows it.
	undoer := Action{Name: "a", Steps: []engine.Step{engine.Undo(goodStep("x"), noCheckStep("y"))},
		LintIgnore: []LintIgnore{{Rule: "no-check", Name: "x (undo)", Reason: "the undo is safe to repeat"}}}
	if out, code := lintRun(t, lintTool(undoer)); code != ExitOK {
		t.Errorf("an ignored undo: exit %d\n%s", code, out)
	}
}

// A LintIgnore that can't work is a mistake in the registration, as the other
// ones are.
func TestLintIgnoreIsChecked(t *testing.T) {
	for name, ig := range map[string]LintIgnore{
		"no reason":    {Rule: "no-check", Name: "x"},
		"blank reason": {Rule: "no-check", Name: "x", Reason: "  "},
		"unknown rule": {Rule: "no-such-rule", Name: "x", Reason: "r"},
		"stale-ignore": {Rule: "stale-ignore", Name: "x", Reason: "r"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: New didn't panic", name)
				}
			}()
			New("tool", lintTool(Action{Name: "a", Steps: []engine.Step{goodStep("x")}, LintIgnore: []LintIgnore{ig}})...)
		}()
	}
}

// An action whose steps can't be built with placeholders is reported as not
// checked, and a tool where none could be built doesn't pass.
func TestLintNotChecked(t *testing.T) {
	// Build parses the value, so a placeholder fails: Validate isn't called.
	parses := Action{Name: "p", Params: []Param{{Name: "version", Required: true, Validate: func(string) error { return nil }}},
		Build: func(v Values) ([]engine.Step, error) {
			if v["version"] == "<version>" {
				return nil, errors.New("not a version")
			}
			return []engine.Step{goodStep("x")}, nil
		}}
	out, code := lintRun(t, lintTool(parses, Action{Name: "ok", Steps: []engine.Step{goodStep("x")}}))
	if code != ExitOK || !strings.Contains(out, "s r p: not checked: Build needs real values: not a version") || !strings.Contains(out, "2 actions: 0 findings, 1 not checked") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if out, code := lintRun(t, lintTool(parses)); code != ExitCouldntCheck {
		t.Errorf("nothing linted: exit %d\n%s", code, out)
	}
	// A Build that is given a parameter with Choices, a Bool and an Int gets values of each type.
	typed := Action{Name: "t", Params: []Param{{Name: "env", Choices: []string{"prod", "dev"}}, {Name: "n", Type: Int}, {Name: "f", Type: Bool}},
		Build: func(v Values) ([]engine.Step, error) {
			if v["env"] != "prod" || v["n"] != "1" || v["f"] != "false" {
				return nil, errors.New("wrong placeholders: " + v["env"] + v["n"] + v["f"])
			}
			return []engine.Step{goodStep("x")}, nil
		}}
	if out, code := lintRun(t, lintTool(typed)); code != ExitOK || strings.Contains(out, "not checked:") {
		t.Errorf("typed placeholders: exit %d\n%s", code, out)
	}
}

// --output json is one object per finding and a summary, and --action picks.
func TestLintOutputAndSelection(t *testing.T) {
	systems := lintTool(
		Action{Name: "a", Steps: []engine.Step{noCheckStep("x")}},
		Action{Name: "b", Steps: []engine.Step{noCheckStep("y"), noCheckStep("z")}},
		Action{Name: "c", Steps: []engine.Step{goodStep("w")}})
	out, code := lintRun(t, systems, "--output", "json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != ExitFailed || len(lines) != 4 || !strings.HasPrefix(lines[0], `{"type":"finding","action":"s r a","step":"x","rule":"no-check"`) ||
		lines[3] != `{"type":"summary","actions":3,"findings":3,"not_checked":0}` {
		t.Errorf("json: exit %d\n%s", code, out)
	}
	// The order is the registration's, then the steps': it doesn't churn.
	first, _ := lintRun(t, systems)
	for range 5 {
		if again, _ := lintRun(t, systems); again != first {
			t.Fatalf("the output changed between runs:\n%s\nthen\n%s", first, again)
		}
	}
	if i, j := strings.Index(first, "s r a:"), strings.Index(first, "s r b:"); i < 0 || j < i {
		t.Errorf("order:\n%s", first)
	}
	out, code = lintRun(t, systems, "--action", "s r c")
	if code != ExitOK || !strings.Contains(out, "1 action: 0 findings") {
		t.Errorf("--action: exit %d\n%s", code, out)
	}
	out, code = lintRun(t, systems, "--action", "s r b")
	if code != ExitFailed || strings.Contains(out, "s r a") || !strings.Contains(out, "2 findings") {
		t.Errorf("--action b: exit %d\n%s", code, out)
	}
	if _, code := lintRun(t, systems, "--action", "nope"); code != ExitUsage {
		t.Errorf("--action nope: exit %d", code)
	}
	if _, code := lintRun(t, systems, "--output", "xml"); code != ExitUsage {
		t.Errorf("--output xml: exit %d", code)
	}
}

// A step name with a control character is shown escaped.
func TestLintEscapesNames(t *testing.T) {
	out, _ := lintRun(t, lintTool(Action{Name: "a", Steps: []engine.Step{noCheckStep("x\x1b[31m")}}))
	if strings.Contains(out, "\x1b") {
		t.Errorf("an escape sequence reached the output: %q", out)
	}
}

// The count of findings is in the summary; what lint says after it is not the same count over again.
func TestLintSaysWhatToDoNotTheCountTwice(t *testing.T) {
	root := New("tool", lintTool(Action{Name: "a", Steps: []engine.Step{noCheckStep("one"), noCheckStep("two")}})...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d", ExitCode(err))
	}
	if !strings.Contains(out.String(), "1 action: 2 findings, 0 not checked") || errOut.String() != "2 findings to fix, listed above\n" {
		t.Errorf("stdout:\n%s\nstderr:\n%s", out.String(), errOut.String())
	}
}

// todoStep is the project's stub step, as zoidberg new writes it (todo.go).
type todoStep struct{}

func (todoStep) Name() string                                     { return "todo" }
func (todoStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (todoStep) Apply(context.Context, *engine.Env) error         { return errors.New("not implemented yet") }
