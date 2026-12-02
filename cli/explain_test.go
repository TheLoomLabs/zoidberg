package cli

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
)

// explainRun runs `rules explain` as who, against target prod, with the tool's
// state in a directory of its own.
func explainRun(t *testing.T, rt *ruleTool, cfg, who string, args ...string) (string, string, error) {
	t.Helper()
	as(t, who)
	return execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod", "rules", "explain"}, args...)...)
}

func explainAnswers(t *testing.T, out string) []explainAnswer {
	t.Helper()
	var answers []explainAnswer
	for sc := bufio.NewScanner(strings.NewReader(out)); sc.Scan(); {
		var a explainAnswer
		if err := json.Unmarshal([]byte(sc.Text()), &a); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		answers = append(answers, a)
	}
	return answers
}

func checkOf(a explainAnswer, rule string) (explainCheck, bool) {
	for _, c := range a.Checks {
		if c.Rule == rule && c.Status != "ok" && c.Status != "note" {
			return c, true
		}
	}
	return explainCheck{}, false
}

const (
	windowRules   = `{"targets": {"prod": {"windows": ` + berlinNights + `}}}`
	overrideRules = `{"targets": {"prod": {"windows": ` + berlinNights + `, "rules": {"override_window": {"users": ["alice"]}}}}}`
	planRules     = `{"targets": {"prod": {"require_plan": true}}}`
	reasonRules   = `{"targets": {"prod": {"require_reason": true}}}`
)

// A run and its explanation are made by one function, so what the run refuses
// with is what the explanation says: the same words, the same exit code, for
// each kind of stop.
func TestWhatARunRefusesWithIsWhatRulesExplainSays(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// Monday noon in Berlin (11:00 UTC): outside the nightly window.
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin")
	for _, tt := range []struct {
		name     string
		cfg      string
		who      string
		action   []string
		flags    []string // what the run is given
		rule     string   // the stop the run meets
		code     int
		explains []string // flags of explain
	}{
		{"a run grant of a user", runRules, "bob", []string{"s", "r", "ship"}, nil, "run", ExitNotAllowed, nil},
		{"a run grant of a group", runRules, "dave", []string{"s", "r", "ship"}, nil, "run", ExitNotAllowed, nil},
		{"no grant covers it", runRules, "alice", []string{"s", "rx", "go"}, nil, "run", ExitNotAllowed, nil},
		{"the window is closed", windowRules, "alice", []string{"s", "r", "ship"}, nil, "window", ExitOutsideWindow, nil},
		{"the window is closed, and the user may override it", overrideRules, "alice", []string{"s", "r", "ship"}, nil, "window", ExitOutsideWindow, nil},
		{"the window is closed, and the user may not", overrideRules, "bob", []string{"s", "r", "ship"}, nil, "window", ExitOutsideWindow, nil},
		{"a plan is needed", planRules, "alice", []string{"s", "r", "ship"}, nil, "plan", ExitPlanRefused, nil},
		{"a reason is needed", reasonRules, "alice", []string{"s", "r", "ship"}, nil, "reason", ExitUsage, nil},
		{"outside the window, not allowed to", overrideRules, "bob", []string{"s", "r", "ship"}, []string{"--outside-window", "--reason", "CHG-1"}, "override_window", ExitNotAllowed, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt, state, cfg := newRuleTool(), t.TempDir(), writeConfig(t, tt.cfg)
			_, _, runErr := rulesRun(t, rt, state, cfg, tt.who, append(slicesClone(tt.action), tt.flags...)...)
			if runErr == nil || ExitCode(runErr) != tt.code {
				t.Fatalf("the run: %v (code %d), want code %d", runErr, ExitCode(runErr), tt.code)
			}
			out, errOut, err := explainRun(t, rt, cfg, tt.who, append(slicesClone(tt.action), "--output", "json")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, errOut)
			}
			a := explainAnswers(t, out)[0]
			c, ok := checkOf(a, tt.rule)
			if !ok {
				t.Fatalf("no stop %s in %+v", tt.rule, a.Checks)
			}
			// The words and the code are the run's own.
			if c.Text != runErr.Error() || c.Exit != tt.code {
				t.Errorf("explained %q (exit %d)\n   the run %q (exit %d)", c.Text, c.Exit, runErr.Error(), ExitCode(runErr))
			}
			if a.Verdict != verdictMayNot && !(tt.rule == "reason" || tt.rule == "window") {
				t.Errorf("verdict %s", a.Verdict)
			}
		})
	}
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

// What a person may do, and what they must add, is the rules' verdict.
func TestRulesExplainVerdicts(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin") // the window is closed
	rt := newRuleTool()
	for _, tt := range []struct {
		name, cfg, who string
		action         []string
		verdict        string
		text           string
		exit           int
	}{
		{"allowed", runRules, "alice", []string{"s", "r", "ship"}, verdictMayRun, "may run it now: the rules allow it", 0},
		{"not allowed", runRules, "bob", []string{"s", "r", "ship"}, verdictMayNot, "may not run it now: rules.run of target prod doesn't let bob run s r ship", ExitNotAllowed},
		{"a reason is the one thing needed", reasonRules, "alice", []string{"s", "r", "ship"}, verdictMayRunWith, "may run it now, giving --reason", ExitUsage},
		{"closed, anyone may override", windowRules, "alice", []string{"s", "r", "ship"}, verdictMayRunWith, "giving --outside-window and --reason", ExitOutsideWindow},
		{"closed, the user may override", overrideRules, "alice", []string{"s", "r", "ship"}, verdictMayRunWith, "giving --outside-window and --reason", ExitOutsideWindow},
		{"closed, the user may not", overrideRules, "bob", []string{"s", "r", "ship"}, verdictMayNot, "may not run it now: target prod is outside its maintenance window", ExitOutsideWindow},
		{"a plan is needed", planRules, "alice", []string{"s", "r", "ship"}, verdictMayNot, "needs an approved plan", ExitPlanRefused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, errOut, err := explainRun(t, rt, writeConfig(t, tt.cfg), tt.who, append(slicesClone(tt.action), "--output", "json")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, errOut)
			}
			a := explainAnswers(t, out)[0]
			if a.Verdict != tt.verdict || !strings.Contains(a.Text, tt.text) || a.Exit != tt.exit || a.User != tt.who {
				t.Errorf("%+v\nwant verdict %s with %q, exit %d", a, tt.verdict, tt.text, tt.exit)
			}
		})
	}
}

// With --exit-code, one action on one target gives the code a run would give;
// several give 9 when any is stopped, then 6 when any can't be told.
func TestRulesExplainExitCode(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin")
	rt, cfg := newRuleTool(), writeConfig(t, runRules)
	code := func(who string, args ...string) int {
		t.Helper()
		_, _, err := explainRun(t, rt, cfg, who, append(args, "--exit-code")...)
		return ExitCode(err)
	}
	if got := code("alice", "s", "r", "ship"); got != 0 {
		t.Errorf("allowed: %d", got)
	}
	if got := code("bob", "s", "r", "ship"); got != ExitNotAllowed {
		t.Errorf("not allowed: %d", got)
	}
	// Several actions: alice may run s r, not s rx.
	if got := code("alice"); got != ExitNotAllowed {
		t.Errorf("one of several is stopped: %d", got)
	}
	if got := code("alice", "s", "r"); got != 0 {
		t.Errorf("both of s r are allowed: %d", got)
	}
	// Without --exit-code the answer is 0 whoever asks.
	if _, _, err := explainRun(t, rt, cfg, "carol", "s", "r", "ship"); err != nil {
		t.Errorf("an answer is not a failure: %v", err)
	}
	// A plan is the run's 8, a closed window its 7, a reason its 2.
	for cfgJSON, want := range map[string]int{planRules: ExitPlanRefused, windowRules: ExitOutsideWindow, reasonRules: ExitUsage} {
		_, _, err := explainRun(t, rt, writeConfig(t, cfgJSON), "alice", "s", "r", "ship", "--exit-code")
		if ExitCode(err) != want {
			t.Errorf("%s: %d, want %d", cfgJSON, ExitCode(err), want)
		}
	}
}

// Another user: their groups as this machine knows them; one it doesn't know is
// said, decided where the rules name the user and not guessed where they name
// groups; --groups says them.
func TestRulesExplainAnotherUser(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, cfg := newRuleTool(), writeConfig(t, runRules)
	ask := func(args ...string) explainAnswer {
		t.Helper()
		out, errOut, err := explainRun(t, rt, cfg, "carol", append(args, "--output", "json")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		return explainAnswers(t, out)[0]
	}
	// bob, as the machine knows him: a dba, who may run s q and not s r ship.
	if a := ask("--user", "bob", "s", "q", "other"); a.Verdict != verdictMayRun || a.User != "bob" || len(a.Groups) != 1 || a.Groups[0] != "dba" {
		t.Errorf("bob on s q: %+v", a)
	}
	if a := ask("--user", "bob", "s", "r", "ship"); a.Verdict != verdictMayNot {
		t.Errorf("bob on s r ship: %+v", a)
	}
	// zed is not known here. Where the rule names a user, it is decided; where it
	// names a group, it can't be told.
	zed := ask("--user", "zed", "s", "r", "ship")
	if zed.Verdict != verdictMayNot || zed.GroupsKnown {
		t.Errorf("zed on s r ship (a rule names alice): %+v", zed)
	}
	zq := ask("--user", "zed", "s", "q", "other")
	if zq.Verdict != verdictCantTell || zq.GroupsKnown || zq.Exit != ExitCouldntCheck {
		t.Errorf("zed on s q (a rule names group dba): %+v", zq)
	}
	// With the groups said, it is decided.
	if a := ask("--user", "zed", "--groups", "dba", "s", "q", "other"); a.Verdict != verdictMayRun || !a.GroupsKnown {
		t.Errorf("zed in dba: %+v", a)
	}
	if a := ask("--user", "zed", "--groups", "ops", "s", "q", "other"); a.Verdict != verdictMayNot {
		t.Errorf("zed in ops: %+v", a)
	}
	// --groups is for --user.
	if _, _, err := explainRun(t, rt, cfg, "carol", "--groups", "dba", "s", "q", "other"); ExitCode(err) != ExitUsage {
		t.Errorf("--groups without --user: %v", err)
	}
}

// A person this machine doesn't know, and an override rule that names only
// groups: whether they may run outside the window can't be told, and with the
// groups said it is. The flags the verdict names are the ones that make a run work.
func TestRulesExplainUnknownUserAndTheOverride(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin")
	rt := newRuleTool()
	cfg := writeConfig(t, `{"targets": {"prod": {"windows": `+berlinNights+`, "rules": {"override_window": {"groups": ["dba"]}}}}}`)
	ask := func(args ...string) explainAnswer {
		t.Helper()
		out, errOut, err := explainRun(t, rt, cfg, "carol", append(args, "--output", "json", "--exit-code")...)
		if ExitCode(err) != ExitCouldntCheck && ExitCode(err) != ExitOutsideWindow && err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		return explainAnswers(t, out)[0]
	}
	if a := ask("--user", "ghost", "s", "r", "ship"); a.Verdict != verdictCantTell || a.Exit != ExitCouldntCheck {
		t.Errorf("ghost, groups not known: %+v", a)
	}
	ghost := ask("--user", "ghost", "s", "r", "ship")
	for _, c := range ghost.Checks {
		if (c.Rule == "window" || c.Rule == "override_window") && c.Status != "unknown" {
			t.Errorf("ghost: %s is %q, want unknown", c.Rule, c.Status)
		}
	}
	a := ask("--user", "ghost", "--groups", "dba", "s", "r", "ship")
	if a.Verdict != verdictMayRunWith || !strings.Contains(a.Text, "--outside-window and --reason") {
		t.Errorf("ghost in dba: %+v", a)
	}
	if a := ask("--user", "ghost", "--groups", "ops", "s", "r", "ship"); a.Verdict != verdictMayNot {
		t.Errorf("ghost in ops: %+v", a)
	}
	// The run with exactly the flags the verdict names is not refused.
	if _, _, err := rulesRun(t, rt, t.TempDir(), cfg, "alice", "s", "r", "ship", "--outside-window", "--reason", "fix"); ExitCode(err) == ExitUsage || ExitCode(err) == ExitOutsideWindow {
		t.Errorf("the named flags were refused: %v", err)
	}
}

// A usage error, as everywhere: no target, no such action.
func TestRulesExplainUsage(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, cfg := newRuleTool(), writeConfig(t, runRules)
	as(t, "alice")
	run := func(args ...string) error {
		_, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "rules", "explain"}, args...)...)
		return err
	}
	if err := run("s", "r", "ship"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "give --target or --targets") || !strings.Contains(err.Error(), "prod") {
		t.Errorf("no target: %v", err)
	}
	if _, _, err := explainRun(t, rt, cfg, "alice", "s", "nosuch"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "matches no action") {
		t.Errorf("no such action: %v", err)
	}
	if _, _, err := explainRun(t, rt, cfg, "alice", "--output", "xml"); ExitCode(err) != ExitUsage {
		t.Errorf("bad output: %v", err)
	}
	// An explanation starts no run and writes no history.
	state := t.TempDir()
	if _, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "rules", "explain", "s", "r", "ship"); err != nil {
		t.Fatal(err)
	}
	if rt.applies() != 0 {
		t.Errorf("explain looked at %d steps", rt.applies())
	}
}

// Many targets are a few lines: those with the same answer are one.
func TestRulesExplainGroupsTargetsWithTheSameAnswer(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var targets []string
	for i := 1; i <= 8; i++ {
		targets = append(targets, fmt.Sprintf(`"web-%d": {"rules": {"run": [{"groups": ["dba"]}]}}`, i))
	}
	targets = append(targets, `"prod": {}`, `"locked": {"rules": {"run": [{"users": ["alice"]}]}}`)
	cfg := writeConfig(t, `{"targets": {`+strings.Join(targets, ",")+`}}`)
	rt := newRuleTool()
	out, errOut, err := explainRun(t, rt, cfg, "bob", "s", "r", "ship", "--targets", "*")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	// 8 web targets allow bob; prod has no rules; locked doesn't allow bob.
	for _, want := range []string{"web-1, web-2, web-3, web-4, web-5 and 3 more (8 of 10)", "may-not-run", "target locked", "target prod", "may-run "} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "\n") > 6 {
		t.Errorf("one line for each group of targets, not each target:\n%s", out)
	}
	// JSON names every target of the group.
	out, _, err = explainRun(t, rt, cfg, "bob", "s", "r", "ship", "--targets", "web-*", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	answers := explainAnswers(t, out)
	if len(answers) != 1 || len(answers[0].Targets) != 8 || answers[0].Targets[7] != "web-8" {
		t.Errorf("%+v", answers)
	}
}

// A target from an inventory carries the rules the inventory's defaults give it.
func TestRulesExplainATargetFromAnInventory(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := inventoryDir(t, fileLocal,
		`{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"rules": {"run": [{"groups": ["dba"]}]}}}`, threeWeb)
	it := newInvTool()
	as(t, "carol")
	out, errOut, err := execute(t.Context(), t.TempDir(), it.systems(), strings.NewReader(""), "--config", cfg, "--target", "web-2", "rules", "explain", "s", "r", "ship", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	a := explainAnswers(t, out)[0]
	if a.Verdict != verdictMayNot || len(a.Targets) != 1 || a.Targets[0] != "web-2" || !strings.Contains(a.Text, "rules.run of target web-2 doesn't let carol run s r ship") {
		t.Errorf("%+v", a)
	}
	// And the real run, which refuses with the same words.
	_, _, runErr := execute(t.Context(), t.TempDir(), it.systems(), strings.NewReader(""), "--config", cfg, "--target", "web-2", "s", "r", "ship")
	if runErr == nil || !strings.Contains(a.Text, runErr.Error()) {
		t.Errorf("the run: %v", runErr)
	}
	// The local target has no rules.
	out, _, err = execute(t.Context(), t.TempDir(), it.systems(), strings.NewReader(""), "--config", cfg, "--target", "ops-box", "rules", "explain", "s", "r", "ship", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if a := explainAnswers(t, out)[0]; a.Verdict != verdictMayRun || a.WhoMayRun != "anyone" {
		t.Errorf("%+v", a)
	}
}

// An action made of others is run only by someone who may run each of them; the
// explanation says so in the run's words.
func TestRulesExplainAnActionThatUsesAnother(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ct := newComposeTool()
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"actions": ["db cluster"], "users": ["alice"]}]}}}}`)
	as(t, "alice")
	_, _, runErr := execute(t.Context(), t.TempDir(), ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "db", "cluster", "failover", "--standby", "db2")
	if ExitCode(runErr) != ExitNotAllowed {
		t.Fatalf("the run: %v", runErr)
	}
	out, errOut, err := execute(t.Context(), t.TempDir(), ct.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "rules", "explain", "db", "cluster", "failover", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	a := explainAnswers(t, out)[0]
	c, ok := checkOf(a, "run")
	if !ok || c.Text != runErr.Error() || !strings.Contains(c.Text, "(it is a part of db cluster failover)") || a.Verdict != verdictMayNot {
		t.Errorf("explained %+v\nthe run %q", a.Checks, runErr)
	}
}

// Who may approve a plan is the refusal of `plan approve`, in its words.
func TestRulesExplainWhoMayApprove(t *testing.T) {
	people(t, teamPeople)
	setClock(t, utcTime("2026-11-26 10:00"), "UTC")
	pt := newPlanTool()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db"}, "rules": {"approve": {"groups": ["leads"]}}}}}`)
	state, plan := t.TempDir(), t.TempDir()+"/p.plan"
	do := func(who string, args ...string) (string, error) {
		t.Helper()
		as(t, who)
		out, errOut, err := execute(t.Context(), state, pt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
		return out + errOut, err
	}
	if out, err := do("alice", "s", "r", "ship", "--plan", plan); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, who := range []string{"bob", "dave"} {
		_, approveErr := do(who, "plan", "approve", plan)
		out, err := do(who, "rules", "explain", "s", "r", "ship", "--output", "json")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		var line string
		for _, c := range explainAnswers(t, out)[0].Checks {
			if c.Rule == "approve" {
				line = c.Text
			}
		}
		if who == "bob" && (approveErr == nil || line != approveErr.Error()) {
			t.Errorf("bob: explained %q\n    the refusal %v", line, approveErr)
		}
		if who == "dave" && (approveErr != nil || !strings.Contains(line, "dave may approve a plan of target prod: rules.approve allows group leads")) {
			t.Errorf("dave: %q, approving gave %v", line, approveErr)
		}
	}
}

// The steps a confirm rule hands to someone else, and to whom: what a real run
// hands off, in the words it prints.
func TestRulesExplainTheStepsAreHandedOff(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt := newRevTool()
	rt.askBeforeC = true // a manual step "tell" before c
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"confirm": [{"steps": ["tell"], "groups": ["leads"], "other": true}]}}}}`)
	ask := func(who string) string {
		t.Helper()
		as(t, who)
		out, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "rules", "explain", "s", "r", "ship", "--output", "json")
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		for _, c := range explainAnswers(t, out)[0].Checks {
			if c.Rule == "confirm" {
				return c.Text
			}
		}
		return ""
	}
	// alice isn't a lead: the step waits for one, and the run says the same.
	line := ask("alice")
	if line != "step tell is handed to group leads, not alice: the run waits for them to confirm it" {
		t.Errorf("alice: %q", line)
	}
	as(t, "alice")
	_, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "ship", "--confirm-wait", "0", "--reason", "x")
	if !strings.Contains(errOut, "group leads, not alice") {
		t.Errorf("the run (exit %d, %v) says:\n%s", ExitCode(err), err, errOut)
	}
	// erin is a lead, but the rule wants another person: handed off to a lead who isn't her.
	if line := ask("erin"); line != "step tell is handed to group leads, not erin: the run waits for them to confirm it" {
		t.Errorf("erin: %q", line)
	}
	// Without the 'other', a lead answers it herself.
	cfg = writeConfig(t, `{"targets": {"prod": {"rules": {"confirm": [{"steps": ["tell"], "groups": ["leads"]}]}}}}`)
	if line := ask("dave"); line != "step tell: rules.confirm allows dave to answer it themselves" {
		t.Errorf("dave: %q", line)
	}
}

// A user this machine doesn't know, and a confirm rule that names a group: whether
// they answer the step themselves can't be told, and with the groups said it is.
func TestRulesExplainTheStepsOfAnUnknownUser(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt := newRevTool()
	rt.askBeforeC = true
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"confirm": [{"steps": ["tell"], "groups": ["leads"]}]}}}}`)
	line := func(args ...string) string {
		t.Helper()
		as(t, "alice")
		out, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod", "rules", "explain", "s", "r", "ship", "--output", "json"}, args...)...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		for _, c := range explainAnswers(t, out)[0].Checks {
			if c.Rule == "confirm" {
				return c.Text
			}
		}
		return ""
	}
	if got := line("--user", "ghost"); !strings.Contains(got, "can't tell whether ghost answers it themselves") || strings.Contains(got, "handed to group leads, not") {
		t.Errorf("unknown: %q", got)
	}
	if got := line("--user", "ghost", "--groups", "leads"); got != "step tell: rules.confirm allows ghost to answer it themselves" {
		t.Errorf("in leads: %q", got)
	}
	if got := line("--user", "ghost", "--groups", "ops"); !strings.Contains(got, "handed to group leads") {
		t.Errorf("in ops: %q", got)
	}
	// A rule that names the user is decided without their groups.
	cfg = writeConfig(t, `{"targets": {"prod": {"rules": {"confirm": [{"steps": ["tell"], "users": ["ghost"], "groups": ["leads"]}]}}}}`)
	if got := line("--user", "ghost"); got != "step tell: rules.confirm allows ghost to answer it themselves" {
		t.Errorf("named: %q", got)
	}
}

// The checks are in the order a run meets them, and the allowed ones are said too.
func TestRulesExplainChecksAreInTheOrderARunMeetsThem(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin")
	rt := newRuleTool()
	cfg := writeConfig(t, `{"targets": {"prod": {"require_reason": true, "require_plan": true, "windows": `+berlinNights+`, "rules": {"run": [{"users": ["alice"]}], "approve": {"groups": ["leads"]}, "override_window": {"users": ["alice"]}}}}}`)
	rules := func(who string) []string {
		t.Helper()
		out, errOut, err := explainRun(t, rt, cfg, who, "s", "r", "ship", "--output", "json")
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		var got []string
		for _, c := range explainAnswers(t, out)[0].Checks {
			got = append(got, c.Rule+":"+c.Status)
		}
		return got
	}
	if got, want := fmt.Sprint(rules("bob")), "[run:stops plan:stops window:stops override_window:stops reason:needs approve:note]"; got != want {
		t.Errorf("bob\n got %s\nwant %s", got, want)
	}
	if got, want := fmt.Sprint(rules("alice")), "[run:ok plan:stops window:needs override_window:ok reason:needs approve:note]"; got != want {
		t.Errorf("alice\n got %s\nwant %s", got, want)
	}
}

// What is allowed is said in words: who may run it.
func TestRulesExplainSaysWhatIsAllowed(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt := newRuleTool()
	say := func(cfg, who string) string {
		t.Helper()
		out, errOut, err := explainRun(t, rt, writeConfig(t, cfg), who, "s", "r", "ship", "--output", "json")
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		a := explainAnswers(t, out)[0]
		return a.WhoMayRun + " | " + a.Checks[0].Text
	}
	if got, want := say(runRules, "alice"), "user alice | rules.run of target prod lets alice run s r ship: it allows user alice"; got != want {
		t.Errorf("a grant: %q", got)
	}
	if got, want := say(`{"targets": {"prod": {}}}`, "alice"), "anyone | rules.run of target prod doesn't limit who runs actions: anyone may run s r ship"; got != want {
		t.Errorf("no rules: %q", got)
	}
	if got := say(`{"targets": {"prod": {"rules": {"approve": {"users": ["erin"]}}}}}`, "alice"); !strings.HasPrefix(got, "anyone | rules.run of target prod doesn't limit") {
		t.Errorf("rules without run: %q", got)
	}
}

// Targets with one answer are one answer, and the full explanation says so.
func TestRulesExplainSaysWhenSeveralTargetsAreOneAnswer(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"web-1": {}, "web-2": {}, "web-3": {}}}`)
	out, errOut, err := explainRun(t, newRuleTool(), cfg, "alice", "s", "r", "ship", "--targets", "web-*")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	for _, want := range []string{"s r ship on targets web-1, web-2, web-3 (3 of 3), for alice", "(the same for each of these targets; the words below name web-1)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// rules is a command of the tool's own: a system can't take the name.
func TestRulesIsAReservedName(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), `reserved command name "rules"`) {
			t.Errorf("recovered %v", r)
		}
	}()
	New("tool", System{Name: "rules", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: nil}}}}})
}

// A closed window suggests --outside-window only to someone who may use it, and
// names who may to someone who may not: the run says so, and so does the explanation.
func TestTheClosedWindowSuggestsOnlyWhatThePersonMayDo(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-03-02 11:00"), "Europe/Berlin")
	cfg := writeConfig(t, overrideRules)
	for _, tt := range []struct {
		who, want, notWant string
	}{
		{"alice", "; to run now anyway, give --outside-window and --reason", "someone whom"},
		{"bob", "; to run now anyway, someone whom rules.override_window of target prod allows (user alice) gives --outside-window and --reason", "give --outside-window and --reason\n"},
	} {
		_, _, runErr := rulesRun(t, newRuleTool(), t.TempDir(), cfg, tt.who, "s", "r", "ship")
		if ExitCode(runErr) != ExitOutsideWindow || !strings.HasSuffix(runErr.Error(), tt.want) || strings.Contains(runErr.Error(), tt.notWant) {
			t.Errorf("%s: the run says %v", tt.who, runErr)
		}
	}
	// Without an override rule anyone may: the usual words.
	_, _, runErr := rulesRun(t, newRuleTool(), t.TempDir(), writeConfig(t, windowRules), "bob", "s", "r", "ship")
	if !strings.HasSuffix(runErr.Error(), "; to run now anyway, give --outside-window and --reason") {
		t.Errorf("no override rule: %v", runErr)
	}
}
