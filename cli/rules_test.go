package cli

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// people sets who the machine knows and the groups each is in. A user or
// group that isn't listed is unknown.
func people(t *testing.T, groups map[string][]string) {
	t.Helper()
	oldU, oldG, oldM := lookupUser, lookupGroup, groupsOf
	known := map[string]bool{}
	for name, gs := range groups {
		known["u:"+name] = true
		for _, g := range gs {
			known["g:"+g] = true
		}
	}
	lookupUser = func(n string) (*user.User, error) {
		if known["u:"+n] {
			return &user.User{Username: n}, nil
		}
		return nil, user.UnknownUserError(n)
	}
	lookupGroup = func(n string) (*user.Group, error) {
		if known["g:"+n] {
			return &user.Group{Name: n}, nil
		}
		return nil, user.UnknownGroupError(n)
	}
	groupsOf = func(n string) ([]string, error) {
		gs, ok := groups[n]
		if !ok {
			return nil, user.UnknownUserError(n)
		}
		return gs, nil
	}
	t.Cleanup(func() { lookupUser, lookupGroup, groupsOf = oldU, oldG, oldM })
}

// teamPeople: alice and bob are on the dba team, carol is on no team, dave
// leads, erin is a lead and a dba.
var teamPeople = map[string][]string{"alice": {"dba"}, "bob": {"dba"}, "carol": nil, "dave": {"leads"}, "erin": {"leads", "dba"}}

// ruleTool has actions s r ship, s r drop, s rx go and s q other, which
// count their runs.
type ruleTool struct {
	ship, drop, rx, other *fakeStep
}

func newRuleTool() *ruleTool {
	return &ruleTool{&fakeStep{name: "ship"}, &fakeStep{name: "drop"}, &fakeStep{name: "go"}, &fakeStep{name: "other"}}
}

func (rt *ruleTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{
		{Name: "r", Actions: []Action{
			{Name: "ship", Steps: []engine.Step{rt.ship}},
			{Name: "drop", Steps: []engine.Step{rt.drop}},
		}},
		{Name: "rx", Actions: []Action{{Name: "go", Steps: []engine.Step{rt.rx}}}},
		{Name: "q", Actions: []Action{{Name: "other", Steps: []engine.Step{rt.other}}}},
	}}}
}

// applies counts the steps that were looked at: a refused run looks at none.
func (rt *ruleTool) applies() int {
	return rt.ship.checks + rt.drop.checks + rt.rx.checks + rt.other.checks
}

// The run rules: a grant by action prefix, user and group.
const runRules = `{"targets": {"prod": {"rules": {"run": [
  {"actions": ["s r"], "users": ["alice"]},
  {"actions": ["s q"], "groups": ["dba"]},
  {"actions": ["s r drop"], "groups": ["leads"]}
]}}, "staging": {}}}`

func rulesRun(t *testing.T, rt *ruleTool, state, cfg, who string, args ...string) (string, string, error) {
	t.Helper()
	as(t, who)
	return execute(t.Context(), state, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
}

func TestRulesRunByActionUserAndGroup(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	for _, tt := range []struct {
		who     string
		action  []string
		allowed bool
	}{
		{"alice", []string{"s", "r", "ship"}, true},     // a user, an action under the prefix s r
		{"alice", []string{"s", "r", "drop"}, true},     // also under s r
		{"alice", []string{"s", "q", "other"}, true},    // alice is a dba, and s q is for the group
		{"alice", []string{"s", "rx", "go"}, false},     // s rx is not under "s r": whole words
		{"bob", []string{"s", "q", "other"}, true},      // a group member
		{"bob", []string{"s", "r", "ship"}, false},      // dba may only run s q
		{"dave", []string{"s", "r", "drop"}, true},      // leads may drop
		{"dave", []string{"s", "r", "ship"}, false},     // but not ship
		{"carol", []string{"s", "r", "ship"}, false},    // on no list
		{"carol", []string{"s", "q", "other"}, false},   // not in a group
		{"mallory", []string{"s", "q", "other"}, false}, // unknown to the machine
	} {
		before := rt.applies()
		_, errOut, err := rulesRun(t, rt, state, cfg, tt.who, tt.action...)
		name := tt.who + " " + strings.Join(tt.action, " ")
		switch {
		case tt.allowed && err != nil:
			t.Errorf("%s: %v\n%s", name, err, errOut)
		case tt.allowed && rt.applies() != before+1:
			t.Errorf("%s: didn't run", name)
		case !tt.allowed && ExitCode(err) != ExitNotAllowed:
			t.Errorf("%s: exit code %d, err %v; want %d", name, ExitCode(err), err, ExitNotAllowed)
		case !tt.allowed && rt.applies() != before:
			t.Errorf("%s: ran although refused", name)
		case !tt.allowed && (!strings.Contains(err.Error(), "rules.run of target prod") || !strings.Contains(err.Error(), strings.Join(tt.action, " ")) ||
			!strings.Contains(err.Error(), tt.who) && !strings.Contains(err.Error(), "lets nobody run")):
			t.Errorf("%s: the refusal doesn't name the rule, the user and the action: %v", name, err)
		}
	}
	// A target without rules is as before: anyone runs anything.
	if _, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "staging", "s", "rx", "go"); err != nil {
		t.Errorf("target without rules: %v", err)
	}
}

func TestRulesRefusalMessage(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	_, _, err := rulesRun(t, rt, state, cfg, "bob", "s", "r", "ship")
	want := "rules.run of target prod doesn't let bob run s r ship: it allows user alice"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant %s", err, want)
	}
	// No grant covers the action at all.
	cfg = writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"actions": ["s q"], "users": ["alice"]}]}}}}`)
	_, _, err = rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship")
	want = "rules.run of target prod lets nobody run s r ship: no grant covers that action"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant %s", err, want)
	}
}

// Everything that changes things is held to the rules, before any step.
func TestRulesHoldResumeApplyRevertAndUndo(t *testing.T) {
	people(t, teamPeople)
	pt := newPlanTool()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db"}, "rules": {"run": [{"users": ["alice", "bob"]}]}}}}`)
	state, plan := t.TempDir(), filepath.Join(t.TempDir(), "p.plan")
	do := func(who string, args ...string) (string, error) {
		t.Helper()
		as(t, who)
		out, errOut, err := execute(t.Context(), state, pt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
		return out + errOut, err
	}
	// alice plans (open to anyone: a dry run), bob approves, carol may not apply.
	if out, err := do("carol", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatalf("carol makes a plan: %v\n%s", err, out)
	}
	if out, err := do("bob", "plan", "approve", plan); err != nil {
		t.Fatalf("approve: %v\n%s", err, out)
	}
	pt.a.checks = 0
	refusedForCarol := func(args ...string) {
		t.Helper()
		out, err := do("carol", args...)
		if ExitCode(err) != ExitNotAllowed {
			t.Errorf("carol %v: exit code %d, err %v\n%s", args, ExitCode(err), err, out)
		}
	}
	for _, args := range [][]string{
		{"s", "r", "ship"},
		{"s", "r", "ship", "--resume"},
		{"s", "r", "ship", "--revert", "abcd"},
		{"s", "r", "ship", "--undo-on-failure"},
		{"apply", plan},
	} {
		refusedForCarol(args...)
	}
	// bob's apply fails part-way, so the plan can be resumed; carol may not.
	pt.b.applyErr = errors.New("boom")
	if _, err := do("bob", "apply", plan); err == nil {
		t.Fatal("the apply should fail")
	}
	pt.b.applyErr = nil
	pt.a.checks, pt.b.checks = 0, 0
	refusedForCarol("apply", plan, "--resume")
	if pt.a.checks != 0 || pt.b.checks != 0 {
		t.Errorf("a step ran for carol: a checked %d times, b %d", pt.a.checks, pt.b.checks)
	}
	if out, err := do("bob", "apply", plan, "--resume"); err != nil {
		t.Errorf("bob resumes: %v\n%s", err, out)
	}
}

// What stays open to everyone: it changes nothing.
func TestRulesReadOnlyCommandsStayOpen(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state := newRuleTool(), t.TempDir()
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"users": ["alice"]}], "approve": {"users": ["bob"]}}}}}`)
	plan := filepath.Join(t.TempDir(), "p.plan")
	for _, args := range [][]string{
		{"s", "r", "ship", "--dry-run"},
		{"s", "r", "ship", "--plan", plan},
		{"plan", "show", plan},
		{"check"},
		{"runs"},
		{"docs"},
		{"s", "config", "show"},
	} {
		_, errOut, err := rulesRun(t, rt, state, cfg, "carol", args...)
		// check says what would change, with exit code 5: it ran.
		if err != nil && ExitCode(err) != ExitWouldChange {
			t.Errorf("%v: %v\n%s", args, err, errOut)
		}
	}
	for _, s := range []*fakeStep{rt.ship, rt.drop, rt.rx, rt.other} {
		if s.done {
			t.Errorf("a read-only command changed something (%s)", s.name)
		}
	}
}

// The refusal is recorded: who tried what, with no run, lock or state.
func TestRulesRefusalIsRecorded(t *testing.T) {
	people(t, teamPeople)
	setClock(t, utcTime("2026-11-26 10:00"), "UTC")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	_, _, err := rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship", "--reason", "CHG-1 ship it")
	if ExitCode(err) != ExitNotAllowed {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "s", "r", "ship", "target-prod")
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "audit.jsonl" {
		t.Errorf("the directory holds %v: want the audit log only (no state, no lock)", names)
	}
	f, err := os.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []auditLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l auditLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	if len(lines) != 1 {
		t.Fatalf("%d audit lines: %+v", len(lines), lines)
	}
	l := lines[0]
	if l.Run != "refused" || l.Result != "refused" || l.User != "carol" || l.Target != "prod" || l.Reason != "CHG-1 ship it" || l.RunID == "" ||
		l.Time.Format("2006-01-02T15:04:05Z") != "2026-11-26T10:00:00Z" ||
		!strings.Contains(l.Error, "carol tried to run s r ship: rules.run of target prod doesn't let carol run s r ship") {
		t.Errorf("audit line = %+v", l)
	}
	// A second refusal is a second line with its own ID, and runs lists both.
	if _, _, err := rulesRun(t, rt, state, cfg, "bob", "s", "r", "ship"); ExitCode(err) != ExitNotAllowed {
		t.Fatal(err)
	}
	out, errOut, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatalf("runs: %v\n%s", err, errOut)
	}
	if n := strings.Count(out, `"result":"refused"`); n != 2 || !strings.Contains(out, `"user":"carol"`) || !strings.Contains(out, `"user":"bob"`) {
		t.Errorf("runs shows %d refusals:\n%s", n, out)
	}
	// What a user can do with a refusal listed as a run: it changed nothing.
	if _, errOut, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship", "--revert", "zzzz"); err == nil || ExitCode(err) == ExitOK {
		t.Errorf("revert of nothing: %v %s", err, errOut)
	}
}

func TestRulesJSONEnd(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	out, _, err := rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship", "--output", "json")
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(out, `"event":"end","result":"not-allowed","exit_code":9`) {
		t.Errorf("err = %v\n%s", err, out)
	}
}

// Approvers: who may approve, and an approval that no longer stands.
func TestRulesApprove(t *testing.T) {
	people(t, teamPeople)
	setClock(t, utcTime("2026-11-26 10:00"), "UTC")
	pt := newPlanTool()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfgWith := func(approve string) string {
		return writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db"}, "rules": {"approve": `+approve+`}}}}`)
	}
	cfg := cfgWith(`{"groups": ["leads"]}`)
	state, plan := t.TempDir(), filepath.Join(t.TempDir(), "p.plan")
	do := func(cfg, who string, args ...string) (string, error) {
		t.Helper()
		as(t, who)
		out, errOut, err := execute(t.Context(), state, pt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
		return out + errOut, err
	}
	if out, err := do(cfg, "alice", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// bob is not a lead: refused, recorded, the plan unapproved.
	out, err := do(cfg, "bob", "plan", "approve", plan)
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "rules.approve of target prod doesn't let bob approve plans: it allows group leads") {
		t.Fatalf("bob: exit %d, %v\n%s", ExitCode(err), err, out)
	}
	if pf, _ := readPlan(plan); pf.Approved != nil {
		t.Error("the plan was approved")
	}
	data, err := os.ReadFile(filepath.Join(state, "s", "r", "ship", "target-prod", "audit.jsonl"))
	if err != nil || !strings.Contains(string(data), `"run":"refused"`) || !strings.Contains(string(data), "bob tried to approve plan") {
		t.Errorf("audit: %v\n%s", err, data)
	}
	// dave is a lead.
	if out, err := do(cfg, "dave", "plan", "approve", plan); err != nil {
		t.Fatalf("dave: %v\n%s", err, out)
	}
	// Later the approvers are only erin: dave's approval no longer stands.
	cfg2 := cfgWith(`{"users": ["erin"]}`)
	out, err = do(cfg2, "alice", "apply", plan)
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "plan approved by dave, whom rules.approve of target prod doesn't allow (it allows user erin)") {
		t.Fatalf("apply: exit %d, %v\n%s", ExitCode(err), err, out)
	}
	if pt.b.applies != 0 {
		t.Error("the plan ran")
	}
	// With dave allowed again it applies.
	if out, err := do(cfg, "alice", "apply", plan); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	// Without the rule, anyone but the planner still approves (the plan's own
	// rule is unchanged).
	cfg3 := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db"}}}}`)
	plan = filepath.Join(t.TempDir(), "q.plan")
	if out, err := do(cfg3, "alice", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := do(cfg3, "alice", "plan", "approve", plan); ExitCode(err) != ExitPlanRefused {
		t.Errorf("planner approves own plan: %v\n%s", err, out)
	}
	if out, err := do(cfg3, "bob", "plan", "approve", plan); err != nil {
		t.Errorf("bob approves: %v\n%s", err, out)
	}
}

// Who may run outside the maintenance window.
func TestRulesOverrideWindow(t *testing.T) {
	people(t, teamPeople)
	// A Monday at 12:00 Berlin: closed (nights only).
	setClock(t, utcTime("2026-03-02 11:00"), "UTC")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state := newRuleTool(), t.TempDir()
	cfg := writeConfig(t, `{"targets": {"prod": {"windows": `+berlinNights+`, "rules": {"override_window": {"users": ["alice"]}}}}}`)
	// Within the window nobody needs an override, so nobody is stopped.
	for _, tt := range []struct {
		who  string
		args []string
		code int
	}{
		{"bob", []string{"s", "r", "ship"}, ExitOutsideWindow},                                              // closed, no override asked: as before
		{"bob", []string{"s", "r", "ship", "--outside-window", "--reason", "CHG-9 outage"}, ExitNotAllowed}, // not allowed to override
		{"alice", []string{"s", "r", "ship", "--outside-window", "--reason", "CHG-9 outage"}, ExitOK},
		{"bob", []string{"s", "r", "ship", "--dry-run", "--outside-window"}, ExitOK}, // a dry run changes nothing
	} {
		before := rt.applies()
		_, errOut, err := rulesRun(t, rt, state, cfg, tt.who, tt.args...)
		if ExitCode(err) != tt.code {
			t.Errorf("%s %v: exit %d (%v), want %d\n%s", tt.who, tt.args, ExitCode(err), err, tt.code, errOut)
		}
		if tt.code != ExitOK && rt.applies() != before {
			t.Errorf("%s %v: ran", tt.who, tt.args)
		}
		if tt.code == ExitNotAllowed && !strings.Contains(err.Error(), "rules.override_window of target prod doesn't let bob run outside the maintenance window: it allows user alice") {
			t.Errorf("message: %v", err)
		}
	}
	// With the window open, --outside-window needs no permission.
	setClock(t, utcTime("2026-03-02 21:30"), "UTC")
	if _, errOut, err := rulesRun(t, rt, state, cfg, "bob", "s", "r", "ship", "--outside-window", "--reason", "x"); err != nil {
		t.Errorf("window open: %v\n%s", err, errOut)
	}
}

// Rules that can't mean what they say are refused when the file is read;
// a name the machine doesn't know is a warning.
func TestRulesInTheFile(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state := newRuleTool(), t.TempDir()
	for _, tt := range []struct{ rules, want string }{
		{`{"run": []}`, "rules.run is empty, which would let nobody run anything"},
		{`{"run": [{"actions": ["s r"]}]}`, "rules.run[1]: name at least one user or group"},
		{`{"run": [{"users": []}]}`, "rules.run[1]: name at least one user or group"},
		{`{"run": [{"users": ["alice", "*"]}]}`, `"*" isn't a user or group name`},
		{`{"run": [{"users": ["alice,bob"]}]}`, `"alice,bob" isn't a user or group name`},
		{`{"run": [{"users": [" alice"]}]}`, `" alice" isn't a user or group name`},
		{`{"run": [{"actions": ["s nothing"], "users": ["alice"]}]}`, `no action starts with "s nothing", so this grant would never apply`},
		{`{"run": [{"actions": ["s  r"], "users": ["alice"]}]}`, `write a command path with single spaces`},
		{`{"run": [{"actions": [""], "users": ["alice"]}]}`, `write a command path with single spaces`},
		{`{"run": [{"actions": ["s r"], "users": ["alice"], "everyone": true}]}`, `"everyone"`},
		{`{"approve": {}}`, "rules.approve: name at least one user or group"},
		{`{"override_window": {"groups": [""]}}`, "rules.override_window"},
		{`{"deny": {}}`, `"deny"`},
	} {
		cfg := writeConfig(t, `{"targets": {"prod": {"rules": `+tt.rules+`}}}`)
		_, _, err := rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship", "--dry-run")
		if err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.rules, err, tt.want)
		}
	}
	// Unknown names are warnings: config show says so, and so does a refusal.
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"users": ["alice", "zed"], "groups": ["dba", "ghosts"]}], "approve": {"users": ["zed"]}}}}}`)
	out, errOut, err := rulesRun(t, rt, state, cfg, "alice", "s", "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"prod (has rules on who may change things)", "rule, run every action: users alice, zed and groups dba, ghosts", "rule, approve plans: user zed"} {
		if !strings.Contains(out, want) {
			t.Errorf("config show lacks %q:\n%s", want, out)
		}
	}
	for _, want := range []string{"warning: target prod: user zed isn't known on this machine, so it matches nobody here", "warning: target prod: group ghosts isn't known on this machine, so it matches nobody here"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("config show warns without %q:\n%s", want, errOut)
		}
	}
	if strings.Count(errOut, "user zed") != 1 {
		t.Errorf("a name warned about twice:\n%s", errOut)
	}
	_, _, err = rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship")
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "; note: ") || !strings.Contains(err.Error(), "group ghosts isn't known on this machine") {
		t.Errorf("refusal: %v", err)
	}
	// The note is about the rule that refused: a window override refused
	// doesn't carry the run rule's unknown names, and the other way round.
	cfg = writeConfig(t, `{"targets": {"prod": {"windows": `+berlinNights+`, "rules": {"run": [{"groups": ["ghosts"]}, {"users": ["bob"]}], "override_window": {"users": ["zed"]}}}}}`)
	setClock(t, utcTime("2026-03-02 11:00"), "UTC")
	_, _, err = rulesRun(t, rt, state, cfg, "bob", "s", "r", "ship", "--outside-window", "--reason", "x")
	if ExitCode(err) != ExitNotAllowed || strings.Contains(err.Error(), "ghosts") || !strings.Contains(err.Error(), "; note: user zed isn't known") {
		t.Errorf("override refusal: %v", err)
	}
	_, _, err = rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship")
	if ExitCode(err) != ExitNotAllowed || strings.Contains(err.Error(), "zed") || !strings.Contains(err.Error(), "; note: group ghosts isn't known") {
		t.Errorf("run refusal: %v", err)
	}
	// Known names: no warning.
	cfg = writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"users": ["alice"], "groups": ["dba"]}]}}}}`)
	if _, errOut, err := rulesRun(t, rt, state, cfg, "alice", "s", "config", "show"); err != nil || errOut != "" {
		t.Errorf("known names: %v %q", err, errOut)
	}
}

// When a group can't be read, a rule that names users still works, and a
// refusal says why the groups didn't count.
func TestRulesGroupsUnreadable(t *testing.T) {
	people(t, map[string][]string{"alice": {"dba"}})
	groupsOf = func(string) ([]string, error) { return nil, errors.New("no group database") }
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state := newRuleTool(), t.TempDir()
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"users": ["alice"]}, {"groups": ["dba"]}]}}}}`)
	if _, errOut, err := rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship"); err != nil {
		t.Errorf("alice by name: %v\n%s", err, errOut)
	}
	_, _, err := rulesRun(t, rt, state, cfg, "bob", "s", "r", "ship")
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "(the groups of bob couldn't be read: no group database)") {
		t.Errorf("err = %v", err)
	}
}

// rulesExample is the targets file the guide shows.
const rulesExample = `{"targets": {"prod": {"rules": {
  "run": [
    {"actions": ["postgres role"], "users": ["alice"], "groups": ["dba"]},
    {"groups": ["ops"]}
  ],
  "approve": {"groups": ["leads"]},
  "override_window": {"users": ["alice"]}
}}}}`

// rulesFlow is the refusal the guide shows: carol is on no list.
func rulesFlow(t *testing.T) string {
	t.Helper()
	people(t, map[string][]string{"alice": {"dba"}, "carol": nil, "dave": {"leads"}, "ops1": {"ops"}})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, rulesExample)
	systems := []System{{Name: "postgres", Resources: []Resource{{Name: "role", Actions: []Action{
		{Name: "create", Steps: []engine.Step{&fakeStep{name: "create-role"}}},
		{Name: "drop", Steps: []engine.Step{&fakeStep{name: "drop-role"}}},
	}}}}}
	as(t, "carol")
	out, errOut, err := execute(t.Context(), t.TempDir(), systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "postgres", "role", "create")
	return "$ tool --target prod postgres role create\n" + out + errOut + "exit " + string(rune('0'+ExitCode(err))) + "\n"
}

// The guide shows the targets file it tests, and what the tool says.
func TestRulesDocsExample(t *testing.T) {
	flow := rulesFlow(t)
	doc, err := os.ReadFile("../docs/guides/teams.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{rulesExample, flow} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("the teams guide lacks:\n%s", want)
		}
	}
	if !strings.HasPrefix(flow, "$ tool --target prod postgres role create\nError: rules.run of target prod doesn't let carol run postgres role create: it allows user alice and group dba; group ops\n") {
		t.Errorf("flow:\n%s", flow)
	}
}

// The rules speak before the state of a plan does: someone who may not run
// the action isn't told whether the plan is approved or ever applied, and
// the attempt is recorded.
func TestRulesBeforeThePlanState(t *testing.T) {
	people(t, teamPeople)
	pt := newPlanTool()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db"}, "rules": {"run": [{"users": ["alice", "bob"]}]}}}}`)
	state, plan := t.TempDir(), filepath.Join(t.TempDir(), "p.plan")
	do := func(who string, args ...string) (string, error) {
		t.Helper()
		as(t, who)
		out, errOut, err := execute(t.Context(), state, pt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
		return out + errOut, err
	}
	if out, err := do("alice", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Not approved yet: the person the rules allow hears that (exit 8), carol
	// hears that she may not (exit 9).
	if _, err := do("bob", "apply", plan); ExitCode(err) != ExitPlanRefused {
		t.Errorf("bob, unapproved: exit %d, %v", ExitCode(err), err)
	}
	if _, err := do("carol", "apply", plan); ExitCode(err) != ExitNotAllowed {
		t.Errorf("carol, unapproved: exit %d, %v", ExitCode(err), err)
	}
	if out, err := do("bob", "plan", "approve", plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Approved and never applied: --resume has nothing to continue (exit 8)
	// for bob, and is not allowed (exit 9) for carol.
	if _, err := do("bob", "apply", plan, "--resume"); ExitCode(err) != ExitPlanRefused {
		t.Errorf("bob, nothing to resume: exit %d, %v", ExitCode(err), err)
	}
	if _, err := do("carol", "apply", plan, "--resume"); ExitCode(err) != ExitNotAllowed {
		t.Errorf("carol, nothing to resume: exit %d, %v", ExitCode(err), err)
	}
	var data []byte
	filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" {
			b, _ := os.ReadFile(path)
			data = append(data, b...)
		}
		return nil
	})
	if n := strings.Count(string(data), `"run":"refused"`); n != 2 || !strings.Contains(string(data), "carol tried to resume the apply of plan") || !strings.Contains(string(data), "carol tried to apply plan") {
		t.Errorf("%d refusals recorded:\n%s", n, data)
	}
	// A plan whose target values changed: carol still hears about the rules only.
	cfg = writeConfig(t, `{"targets": {"prod": {"settings": {"host": "elsewhere"}, "rules": {"run": [{"users": ["alice", "bob"]}]}}}}`)
	if _, err := do("carol", "apply", plan); ExitCode(err) != ExitNotAllowed {
		t.Errorf("carol, values changed: exit %d, %v", ExitCode(err), err)
	}
	if _, err := do("bob", "apply", plan); ExitCode(err) != ExitPlanRefused {
		t.Errorf("bob, values changed: exit %d, %v", ExitCode(err), err)
	}
}

// A refusal takes no lock: it is recorded while another run holds the action's
// lock, and the run's own lines and the refusal both stay.
func TestRulesRefusalWhileAnotherRunHoldsTheLock(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, runRules)
	// alice's run: it holds the lock while carol is refused.
	var during error
	rt.ship.onApply = func() {
		_, _, during = rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship")
	}
	if _, errOut, err := rulesRun(t, rt, state, cfg, "alice", "s", "r", "ship"); err != nil {
		t.Fatalf("alice: %v\n%s", err, errOut)
	}
	if ExitCode(during) != ExitNotAllowed {
		t.Errorf("carol during alice's run: exit %d, %v; want %d, not the lock's %d", ExitCode(during), during, ExitNotAllowed, ExitLocked)
	}
	data, err := os.ReadFile(filepath.Join(state, "s", "r", "ship", "target-prod", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if strings.Count(log, `"run":"refused"`) != 1 || strings.Count(log, `"run":"start"`) != 1 || strings.Count(log, `"run":"end"`) != 1 || !strings.Contains(log, `"step":"ship"`) {
		t.Errorf("the log lost a line or has an extra one:\n%s", log)
	}
}
