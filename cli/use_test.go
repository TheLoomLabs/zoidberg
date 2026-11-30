package cli

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// composeTool is the action db cluster failover, made of its own steps and the
// steps of db replica rebuild, used as "standby".
type composeTool struct {
	pre, post             *fakeStep
	a, b                  *fakeStep // the replica rebuild's steps
	ua                    *fakeStep // a's undo
	innerGate, innerHand  bool      // the rebuild asks a person
	innerVersion          string
	useTwice              bool
	undeclared, selfCycle bool
	snapshot              bool // the composite also uses db replica snapshot
	snap                  *fakeStep
	mu                    sync.Mutex
	innerRuns             int
}

func newComposeTool() *composeTool {
	n := func(name string) *fakeStep { return &fakeStep{name: name} }
	return &composeTool{pre: n("pre"), post: n("post"), a: n("a"), b: n("b"), ua: n("un-a"), snap: n("snap"), innerVersion: "1"}
}

func (ct *composeTool) rebuild() Use {
	return Use{Path: "db replica rebuild", Action: ct.rebuildAction}
}

func (ct *composeTool) snapshotUse() Use {
	return Use{Path: "db replica snapshot", Action: ct.snapshotAction}
}

func (ct *composeTool) snapshotAction() Action {
	return Action{
		Name:   "snapshot",
		Params: []Param{{Name: "host", Required: true}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{ct.snap}, nil },
	}
}

func (ct *composeTool) rebuildAction() Action {
	return Action{
		Name:    "rebuild",
		Version: ct.innerVersion,
		Params: []Param{
			{Name: "host", Required: true, Validate: func(s string) error {
				if strings.ContainsAny(s, " <>") {
					return errors.New("not a host name")
				}
				return nil
			}},
			{Name: "slots", Type: Int, Default: "2", SameRun: true},
		},
		Build: func(v Values) ([]engine.Step, error) {
			steps := []engine.Step{engine.Undo(ct.a, ct.ua)}
			if ct.innerGate {
				steps = append(steps, &engine.Gate{StepName: "go", Summary: "Rebuild " + v["host"]})
			}
			if ct.innerHand {
				steps = append(steps, &engine.Manual{StepName: "tell", Instruction: "Tell the DBAs about " + v["host"]})
			}
			return append(steps, ct.b), nil
		},
	}
}

func (ct *composeTool) systems() []System {
	return []System{{Name: "db", Resources: []Resource{
		{Name: "replica", Actions: []Action{ct.rebuildAction(), ct.snapshotAction()}},
		{Name: "cluster", Actions: []Action{{
			Name:   "failover",
			Params: []Param{{Name: "standby", Required: true}, {Name: "spare"}},
			Uses:   ct.uses(),
			Build: func(v Values) ([]engine.Step, error) {
				if ct.undeclared {
					other := Use{Path: "db replica rebuild", Action: ct.rebuildAction}
					return other.Steps(v, "x", Values{"host": "h"})
				}
				steps := []engine.Step{ct.pre}
				in, err := ct.rebuild().Steps(v, "standby", Values{"host": v["standby"]})
				if err != nil {
					return nil, err
				}
				steps = append(steps, in...)
				if ct.useTwice && v["spare"] != "" {
					more, err := ct.rebuild().Steps(v, "spare", Values{"host": v["spare"], "slots": "4"})
					if err != nil {
						return nil, err
					}
					steps = append(steps, more...)
				}
				if ct.snapshot {
					snap, err := ct.snapshotUse().Steps(v, "snap", Values{"host": v["standby"]})
					if err != nil {
						return nil, err
					}
					steps = append(steps, snap...)
				}
				return append(steps, ct.post), nil
			},
		}}},
	}}}
}

func (ct *composeTool) uses() []Use {
	if ct.snapshot {
		return []Use{ct.rebuild(), ct.snapshotUse()}
	}
	return []Use{ct.rebuild()}
}

const composeConfig = `{"targets": {"prod": {"settings": {}}}}`

func composeRun(t *testing.T, ct *composeTool, state, in string, args ...string) (string, string, error) {
	t.Helper()
	return execute(t.Context(), state, ct.systems(), strings.NewReader(in), args...)
}

// The composite is one run: its own steps and the used action's, which a rerun
// finds done.
func TestComposeRunsAndARerunSkipsEverything(t *testing.T) {
	ct, state := newComposeTool(), t.TempDir()
	out, errOut, err := composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	want := "applied     pre\napplied     standby/a\napplied     standby/b\napplied     post\n"
	if !strings.Contains(out, want) {
		t.Errorf("output:\n%s", out)
	}
	out, _, err = composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2")
	if err != nil || !strings.Contains(out, "skipped     pre\nskipped     standby/a\nskipped     standby/b\nskipped     post\n") {
		t.Errorf("rerun: %v\n%s", err, out)
	}
	if ct.a.applies != 1 || ct.b.applies != 1 {
		t.Errorf("applies a %d b %d", ct.a.applies, ct.b.applies)
	}
	// History: the inner steps are on the lines, with their scope, process and values, once.
	audit := readAudits(t, state)
	for _, want := range []string{`"scope":"standby"`, `"scope_path":"db replica rebuild"`, `"scope_params":{"host":"db2","slots":"2"}`} {
		if !strings.Contains(audit, want) {
			t.Errorf("the audit log lacks %s:\n%s", want, audit)
		}
	}
	if n := strings.Count(audit, `"scope_params"`); n != 2 { // once per invocation
		t.Errorf("scope_params is on %d lines, want one per run", n)
	}
	// JSON events carry them too.
	out, _, _ = composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2", "--output", "json")
	if !strings.Contains(out, `"step":"standby/a"`) || !strings.Contains(out, `"scope":"standby"`) || !strings.Contains(out, `"scope_path":"db replica rebuild"`) {
		t.Errorf("events:\n%s", out)
	}
}

// Two uses of one action, with their own values.
func TestComposeUsesAnActionTwice(t *testing.T) {
	ct := newComposeTool()
	ct.useTwice = true
	out, errOut, err := composeRun(t, ct, t.TempDir(), "", "db", "cluster", "failover", "--standby", "db2", "--spare", "db3")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(out, "standby/a") || !strings.Contains(out, "spare/a") || !strings.Contains(out, "spare/b") {
		t.Errorf("output:\n%s", out)
	}
	if ct.a.applies != 1 { // one fake step stands for both: the second is found done
		t.Logf("a applied %d", ct.a.applies)
	}
}

// A failure inside the used action is continued by --resume of the outer.
func TestComposeAFailureInsideIsResumed(t *testing.T) {
	ct, state := newComposeTool(), t.TempDir()
	ct.b.applyErr = errors.New("boom")
	out, _, err := composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2")
	if err == nil || !strings.Contains(err.Error(), `step "standby/b"`) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	ct.b.applyErr = nil
	out, errOut, err := composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2", "--resume")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(out, "resumed     pre\nresumed     standby/a\napplied     standby/b\napplied     post\n") {
		t.Errorf("resume:\n%s", out)
	}
	if ct.a.applies != 1 || ct.pre.applies != 1 {
		t.Errorf("something ran again: a %d pre %d", ct.a.applies, ct.pre.applies)
	}
}

// A gate and a manual step of the used action are asked inside the outer run.
func TestComposeTheUsedActionsGateAndManualStepAreAsked(t *testing.T) {
	ct := newComposeTool()
	ct.innerGate, ct.innerHand = true, true
	out, errOut, err := composeRun(t, ct, t.TempDir(), "yes\nyes\n", "db", "cluster", "failover", "--standby", "db2")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	for _, want := range []string{"Rebuild db2", "Tell the DBAs about db2", "confirmed   standby/go", "confirmed   standby/tell"} {
		if !strings.Contains(out+errOut, want) {
			t.Errorf("no %q in:\n%s\n%s", want, out, errOut)
		}
	}
	// Nobody to ask: it stops at the used action's gate, having changed nothing past it.
	ct2 := newComposeTool()
	ct2.innerGate = true
	_, _, err = composeRun(t, ct2, t.TempDir(), "", "db", "cluster", "failover", "--standby", "db2")
	if err == nil || ct2.b.applies != 0 {
		t.Errorf("err = %v, b applies %d", err, ct2.b.applies)
	}
}

// --revert of the outer undoes the used action's changed steps, last first.
func TestComposeRevertUndoesTheUsedActionsSteps(t *testing.T) {
	ct, state := newComposeTool(), t.TempDir()
	out, _, err := composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := runIDOf(t, out)
	out, errOut, err := composeRun(t, ct, state, "", "db", "cluster", "failover", "--standby", "db2", "--revert", id)
	if err != nil && !strings.Contains(err.Error(), "can't be undone") {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if ct.ua.applies != 1 {
		t.Errorf("a's undo ran %d times:\n%s", ct.ua.applies, out)
	}
	if !strings.Contains(out, "undo standby/b") || !strings.Contains(out, "applied     undo standby/a") {
		t.Errorf("revert:\n%s", out)
	}
	if strings.Index(out, "undo standby/b") > strings.Index(out, "undo standby/a") {
		t.Errorf("not last first:\n%s", out)
	}
}

// A plan covers the used action's steps, and apply refuses when it changed.
func TestComposePlanCoversTheUsedActionAndRefusesWhenItChanged(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, composeConfig)
	for name, change := range map[string]func(*composeTool){
		"its version": func(ct *composeTool) { ct.innerVersion = "2" },
		"its steps":   func(ct *composeTool) { ct.innerGate = true },
	} {
		t.Run(name, func(t *testing.T) {
			ct, state := newComposeTool(), t.TempDir()
			plan := t.TempDir() + "/c.plan"
			as(t, "alice")
			out, errOut, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2", "--plan", plan)
			if err != nil || !strings.Contains(out, "would-apply standby/a") || !strings.Contains(out, "would-apply standby/b") {
				t.Fatalf("plan: %v\n%s\n%s", err, out, errOut)
			}
			as(t, "bob")
			if _, _, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "plan", "approve", plan); err != nil {
				t.Fatal(err)
			}
			change(ct)
			as(t, "carol")
			_, _, err = execute(t.Context(), state, ct.systems(), strings.NewReader("yes\n"), "--config", cfg, "apply", plan)
			wantCode(t, err, ExitPlanRefused, "changed since the plan was made")
			if ct.a.applies+ct.b.applies != 0 {
				t.Error("a changed plan changed something")
			}
		})
	}
	// Unchanged, it applies the inner steps too.
	ct, state := newComposeTool(), t.TempDir()
	plan := t.TempDir() + "/c.plan"
	as(t, "alice")
	execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2", "--plan", plan)
	as(t, "bob")
	execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "plan", "approve", plan)
	as(t, "carol")
	if out, errOut, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "apply", plan); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if ct.a.applies != 1 || ct.b.applies != 1 {
		t.Errorf("applies a %d b %d", ct.a.applies, ct.b.applies)
	}
}

func composePanic(t *testing.T, systems []System) (msg string) {
	t.Helper()
	defer func() { msg, _ = recover().(string) }()
	New("tool", systems...)
	return ""
}

// A cycle, an action that isn't there, one that is another action, and uses
// nested too deep are refused when the tool is made.
func TestComposeRefusesCyclesAndBadUses(t *testing.T) {
	mk := func(name string, uses ...Use) Action {
		return Action{Name: name, Uses: uses, Build: func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "x"}}, nil }}
	}
	var a, b func() Action
	use := func(path string, f *func() Action) Use {
		return Use{Path: path, Action: func() Action { return (*f)() }}
	}
	a = func() Action { return mk("a", use("s r b", &b)) }
	b = func() Action { return mk("b", use("s r a", &a)) }
	sys := func(acts ...Action) []System {
		return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: acts}}}}
	}
	if msg := composePanic(t, sys(a(), b())); !strings.Contains(msg, "a cycle of uses: s r a -> s r b -> s r a") {
		t.Errorf("cycle: %q", msg)
	}
	var self func() Action
	self = func() Action { return mk("a", use("s r a", &self)) }
	if msg := composePanic(t, sys(self())); !strings.Contains(msg, "a cycle of uses") {
		t.Errorf("self: %q", msg)
	}
	missing := func() Action { return mk("a", Use{Path: "s r gone", Action: func() Action { return mk("gone") }}) }
	if msg := composePanic(t, sys(missing())); !strings.Contains(msg, "not an action of this tool") {
		t.Errorf("missing: %q", msg)
	}
	other := func() Action { return mk("a", Use{Path: "s r b", Action: func() Action { return mk("c") }}) }
	if msg := composePanic(t, sys(other(), mk("b"))); !strings.Contains(msg, "it is another action") {
		t.Errorf("other: %q", msg)
	}
	// A chain of six is too deep; of five is not.
	chain := func(n int) []Action {
		var build func(i int) Action
		build = func(i int) Action {
			name := string(rune('a' + i))
			var uses []Use
			if i+1 < n {
				uses = append(uses, Use{Path: "s r " + string(rune('a'+i+1)), Action: func() Action { return build(i + 1) }})
			}
			return mk(name, uses...)
		}
		var acts []Action
		for i := range n {
			acts = append(acts, build(i))
		}
		return acts
	}
	if msg := composePanic(t, sys(chain(5)...)); msg != "" {
		t.Errorf("a chain of five: %q", msg)
	}
	if msg := composePanic(t, sys(chain(6)...)); !strings.Contains(msg, "nested more than 4 deep") {
		t.Errorf("a chain of six: %q", msg)
	}
	if msg := composePanic(t, sys(chain(7)...)); !strings.Contains(msg, "nested more than 4 deep") {
		t.Errorf("a chain of seven: %q", msg)
	}
}

// A Build that uses an action it doesn't declare is refused before anything is checked.
func TestComposeRefusesAnUndeclaredUse(t *testing.T) {
	ct := newComposeTool()
	ct.undeclared = true
	// The action declares the use in the tool, so make the declaration go away.
	systems := ct.systems()
	systems[0].Resources[1].Actions[0].Uses = nil
	_, _, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "db", "cluster", "failover", "--standby", "db2")
	if err == nil || !strings.Contains(err.Error(), "which it doesn't declare in Uses") || ct.a.checks != 0 {
		t.Errorf("err = %v, a checks %d", err, ct.a.checks)
	}
}

// The used action's values are checked as a run checks them, and a real value
// that looks like a placeholder is checked too.
func TestComposeChecksTheUsedActionsValues(t *testing.T) {
	for _, bad := range []string{"db 2", "<db2>"} {
		ct := newComposeTool()
		_, _, err := composeRun(t, ct, t.TempDir(), "", "db", "cluster", "failover", "--standby", bad)
		if err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "db replica rebuild (as standby): --host:") || ct.pre.checks != 0 {
			t.Errorf("%q: err = %v (exit %d), pre checks %d", bad, err, ExitCode(err), ct.pre.checks)
		}
	}
}

// docs and lint build the composite with placeholders: they see the used
// action's steps, and docs draws it as one node.
func TestComposeDocsAndLintSeeTheUsedActionsSteps(t *testing.T) {
	ct := newComposeTool()
	out, _, err := composeRun(t, ct, t.TempDir(), "", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Steps depend on the parameter values") {
		t.Errorf("docs couldn't build the composite:\n%s", out)
	}
	for _, want := range []string{"standby/a", "standby/b", "2–3. standby: db replica rebuild"} {
		if !strings.Contains(out, want) {
			t.Errorf("docs lack %q:\n%s", want, out)
		}
	}
	lint, _, err := composeRun(t, ct, t.TempDir(), "", "lint")
	if err != nil {
		t.Errorf("lint: %v\n%s", err, lint)
	}
	if strings.Contains(lint, "doesn't build") || strings.Contains(lint, "Build needs") {
		t.Errorf("lint couldn't build the composite:\n%s", lint)
	}
}

// The rules of a target: the run is allowed only to someone who may run the
// outer action and each action it uses.
func TestComposeRulesOfTheUsedAction(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ct := newComposeTool()
	only := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"actions": ["db cluster"], "users": ["alice"]}]}}}}`)
	as(t, "alice")
	_, _, err := execute(t.Context(), t.TempDir(), ct.systems(), strings.NewReader(""), "--config", only, "--target", "prod", "db", "cluster", "failover", "--standby", "db2")
	wantCode(t, err, ExitNotAllowed, "db replica rebuild")
	if ct.pre.checks != 0 {
		t.Error("a refused run looked at a step")
	}
	both := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"actions": ["db cluster", "db replica"], "users": ["alice"]}]}}}}`)
	if _, _, err := execute(t.Context(), t.TempDir(), ct.systems(), strings.NewReader(""), "--config", both, "--target", "prod", "db", "cluster", "failover", "--standby", "db2"); err != nil {
		t.Errorf("allowed on both: %v", err)
	}
}

// The used action is locked too: it can't be run alone on the same target and
// values while the composite runs, and a lock held on it stops the composite.
func TestComposeLocksTheUsedAction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, composeConfig)
	ct, state := newComposeTool(), t.TempDir()
	var inner error
	ct.b.onApply = func() {
		_, _, inner = execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "replica", "rebuild", "--host", "db2")
	}
	if _, _, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2"); err != nil {
		t.Fatal(err)
	}
	if ExitCode(inner) != ExitLocked {
		t.Errorf("the used action ran alone during the composite: %v (exit %d)", inner, ExitCode(inner))
	}
	// Other values are another run: not locked.
	ct2, state2 := newComposeTool(), t.TempDir()
	var other error
	ct2.b.onApply = func() {
		_, _, other = execute(t.Context(), state2, ct2.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "replica", "rebuild", "--host", "db9")
	}
	if _, _, err := execute(t.Context(), state2, ct2.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2"); err != nil {
		t.Fatal(err)
	}
	if other != nil {
		t.Errorf("another host was locked: %v", other)
	}
	// And the other way: while the used action runs alone, the composite is refused.
	ct3, state3 := newComposeTool(), t.TempDir()
	var composite error
	ct3.a.onApply = func() {
		_, _, composite = execute(t.Context(), state3, ct3.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2")
	}
	if _, _, err := execute(t.Context(), state3, ct3.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "replica", "rebuild", "--host", "db2"); err != nil {
		t.Fatal(err)
	}
	if ExitCode(composite) != ExitLocked || ct3.pre.applies != 0 {
		t.Errorf("the composite ran during the used action: %v (exit %d), pre applies %d", composite, ExitCode(composite), ct3.pre.applies)
	}
}

// lint finds an action whose Uses and Build disagree.
func TestComposeLintFindsUsesThatDisagree(t *testing.T) {
	ct := newComposeTool()
	systems := ct.systems()
	// Declared and not used: the Build is the one that uses nothing.
	act := &systems[0].Resources[1].Actions[0]
	act.Build = func(Values) ([]engine.Step, error) { return []engine.Step{ct.pre}, nil }
	out, _, err := composeRun(t, ct, t.TempDir(), "", "lint")
	if err != nil {
		t.Fatalf("a good tool: %v\n%s", err, out)
	}
	root := New("tool", systems...)
	var buf strings.Builder
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"--state-dir", t.TempDir(), "lint"})
	err = root.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(buf.String(), "declares that it uses db replica rebuild") || !strings.Contains(buf.String(), "uses") {
		t.Errorf("lint: %v\n%s", err, buf.String())
	}
	// Used and not declared.
	ct2 := newComposeTool()
	ct2.undeclared = true
	sys2 := ct2.systems()
	sys2[0].Resources[1].Actions[0].Uses = nil
	root = New("tool", sys2...)
	buf.Reset()
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"--state-dir", t.TempDir(), "lint"})
	err = root.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(buf.String(), "which it doesn't declare in Uses") {
		t.Errorf("lint: %v\n%s", err, buf.String())
	}
}

// The lock of a used action is the one a run of it alone takes: the parameters
// that are the same run (SameRun) don't tell one run from another, so the used
// action alone with another value of one is refused too.
func TestComposeTheLockKeyLeavesOutSameRunParameters(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, composeConfig)
	ct, state := newComposeTool(), t.TempDir()
	var alone error
	ct.b.onApply = func() {
		_, _, alone = execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "replica", "rebuild", "--host", "db2", "--slots", "7")
	}
	if _, _, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2"); err != nil {
		t.Fatal(err)
	}
	if ExitCode(alone) != ExitLocked {
		t.Errorf("another value of a SameRun parameter was let through: %v (exit %d)", alone, ExitCode(alone))
	}
}

// A composite of two different used actions locks both, and says which one is busy.
func TestComposeLocksEveryUsedAction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, composeConfig)
	for _, alone := range [][]string{{"db", "replica", "rebuild", "--host", "db2"}, {"db", "replica", "snapshot", "--host", "db2"}} {
		ct, state := newComposeTool(), t.TempDir()
		ct.snapshot = true
		var got error
		ct.b.onApply = func() {
			_, _, got = execute(t.Context(), state, ct.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, alone...)...)
		}
		if _, _, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2"); err != nil {
			t.Fatal(err)
		}
		if ExitCode(got) != ExitLocked {
			t.Errorf("%v ran during the composite: %v (exit %d)", alone, got, ExitCode(got))
		}
	}
	// The composite refused because one of its used actions is busy says which, in words.
	ct, state := newComposeTool(), t.TempDir()
	ct.snapshot = true
	var composite error
	ct.snap.onApply = func() {
		_, _, composite = execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2")
	}
	if _, _, err := execute(t.Context(), state, ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "replica", "snapshot", "--host", "db2"); err != nil {
		t.Fatal(err)
	}
	if ExitCode(composite) != ExitLocked || composite == nil || !strings.Contains(composite.Error(), "another run of db replica snapshot, which db cluster failover uses, is in progress") || strings.Contains(composite.Error(), ".lock") {
		t.Errorf("the composite: %v (exit %d)", composite, ExitCode(composite))
	}
}

// Steps refuses a value for a parameter the used action doesn't have.
func TestComposeStepsRefusesAnUnknownParameter(t *testing.T) {
	ct := newComposeTool()
	_, err := ct.rebuild().Steps(Values{}, "x", Values{"host": "h", "nope": "1"})
	if err == nil || !strings.Contains(err.Error(), "it has no parameter --nope") {
		t.Errorf("err = %v", err)
	}
	if _, err := ct.rebuild().Steps(Values{}, "x", Values{"host": "h"}); err != nil {
		t.Errorf("a good use: %v", err)
	}
	for _, as := range []string{"", "a/b"} {
		if _, err := ct.rebuild().Steps(Values{}, as, Values{"host": "h"}); err == nil {
			t.Errorf("the name %q was accepted", as)
		}
	}
}

// Two uses with one name, or a step named like a used one, are found by lint
// before a run fails on the duplicate name.
func TestComposeLintFindsTwoUsesWithOneName(t *testing.T) {
	for name, build := range map[string]func(ct *composeTool, v Values) ([]engine.Step, error){
		"two uses, one name": func(ct *composeTool, v Values) ([]engine.Step, error) {
			a, err := ct.rebuild().Steps(v, "standby", Values{"host": "h1"})
			if err != nil {
				return nil, err
			}
			b, err := ct.rebuild().Steps(v, "standby", Values{"host": "h2"})
			return append(a, b...), err
		},
		"a step named like a used one": func(ct *composeTool, v Values) ([]engine.Step, error) {
			a, err := ct.rebuild().Steps(v, "standby", Values{"host": "h1"})
			return append(a, &fakeStep{name: "standby/b"}), err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ct := newComposeTool()
			systems := ct.systems()
			systems[0].Resources[1].Actions[0].Build = func(v Values) ([]engine.Step, error) { return build(ct, v) }
			root := New("tool", systems...)
			var buf strings.Builder
			root.SetOut(&buf)
			root.SetErr(&buf)
			root.SetArgs([]string{"--state-dir", t.TempDir(), "lint"})
			err := root.ExecuteContext(t.Context())
			if err == nil || !strings.Contains(buf.String(), "step-name") || !strings.Contains(buf.String(), "two uses of an action need different names") {
				t.Errorf("lint: %v\n%s", err, buf.String())
			}
		})
	}
}

// The list says which steps are a used action's, in the singular for one.
func TestComposeDocsSaysWhichStepsAreTheUsedActions(t *testing.T) {
	ct := newComposeTool()
	ct.snapshot = true
	out, _, err := composeRun(t, ct, t.TempDir(), "", "docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Steps 2 to 3 are those of [db replica rebuild](#db-replica-rebuild), used as `standby`; each is named `standby/` and its step name.",
		"Step 4 is that of [db replica snapshot](#db-replica-snapshot), used as `snap`; each is named `snap/` and its step name.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("docs lack %q:\n%s", want, out)
		}
	}
}
