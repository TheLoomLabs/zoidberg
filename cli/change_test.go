package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const changeTargets = `{
  "targets": {
    "prod": {"require_change": true, "change_pattern": "CHG[0-9]{7}", "webhook": "env:TEST_RUN_WEBHOOK",
             "settings": {"host": "db.prod"}, "secrets": {"dsn": "keychain:tool/prod"}},
    "loose": {"change_pattern": "CHG[0-9]+", "settings": {"host": "db.loose"}},
    "gated": {"require_change": true, "require_plan": true, "settings": {"host": "db.gated"}},
    "tkt": {"require_change": true, "settings": {"host": "db.tkt"}},
    "dev": {"settings": {"host": "db.dev"}}
  }
}`

// --change is recorded on each invocation's start line, in the start event,
// runs, runs show and the change record; runs --change finds a run by any of
// its invocations; a run without one shows nothing.
func TestChangeRecorded(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, rt := t.TempDir(), newReasonTool()
	rt.second.applyErr = errors.New("boom")
	cfg := writeConfig(t, changeTargets)

	out, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "dev", "s", "r", "deploy", "--change", "  CHG-1 ", "--reason", "rotate", "--output", "json")
	if ExitCode(err) != ExitFailed || !strings.Contains(out, `"event":"start"`) || !strings.Contains(out, `"change":"CHG-1"`) {
		t.Fatalf("exit %d, output:\n%s", ExitCode(err), out)
	}
	rt.second.applyErr = nil
	if _, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "dev", "s", "r", "deploy", "--resume", "--change", "CHG-2"); err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}
	// Another run, with no ticket.
	other := t.TempDir()
	if _, _, err := execute(t.Context(), other, newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}

	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	audit, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var starts []string
	for line := range strings.Lines(string(audit)) {
		var l auditLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Run == "start" {
			starts = append(starts, l.Change)
		}
	}
	if len(starts) != 2 || starts[0] != "CHG-1" || starts[1] != "CHG-2" {
		t.Errorf("start lines' changes = %q", starts)
	}

	runs := func(args ...string) string {
		t.Helper()
		o, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "runs"}, args...)...)
		if err != nil {
			t.Fatalf("runs %v: %v", args, err)
		}
		return o
	}
	if out := runs(); !strings.Contains(out, "[CHG-1] rotate") {
		t.Errorf("runs lacks [CHG-1] rotate:\n%s", out)
	}
	if out := runs("--output", "json"); !strings.Contains(out, `"change":"CHG-1"`) || !strings.Contains(out, `"changes":["CHG-1","CHG-2"]`) {
		t.Errorf("runs --output json:\n%s", out)
	}
	for _, id := range []string{"CHG-1", "CHG-2"} { // a run resumed under another ticket turns up under both
		if out := runs("--change", id, "--output", "json"); strings.Count(out, `"changes"`) != 1 {
			t.Errorf("runs --change %s:\n%s", id, out)
		}
	}
	for _, id := range []string{"CHG-", "chg-1", "CHG-3"} { // exact
		if out := runs("--change", id, "--output", "json"); strings.TrimSpace(out) != "" {
			t.Errorf("runs --change %s found:\n%s", id, out)
		}
	}
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "--change", " "); ExitCode(err) != ExitUsage {
		t.Errorf("empty --change: %v", err)
	}

	id := latestRun(t, dir, rt.systems())
	show, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", id)
	user := engine.Operator()
	for _, want := range []string{
		"change   CHG-1, CHG-2\n",
		"started     by " + user + " (change CHG-1): rotate\n",
		"resumed     by " + user + " (change CHG-2)",
	} {
		if err != nil || !strings.Contains(show, want) {
			t.Errorf("runs show lacks %q: %v\n%s", want, err, show)
		}
	}
	md, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", id, "--output", "markdown")
	if err != nil || !strings.Contains(md, "`CHG-1`, `CHG-2`") || !strings.Contains(md, ", change `CHG-2`") {
		t.Errorf("the change record: %v\n%s", err, md)
	}

	// The run with no ticket shows nothing of one.
	o, _, err := execute(t.Context(), other, newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "runs", "--output", "json")
	if err != nil || strings.Contains(o, "change") {
		t.Errorf("a run without a ticket: %v\n%s", err, o)
	}
	o, _, err = execute(t.Context(), other, newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "runs", "show", latestRun(t, other, rt.systems()))
	if err != nil || strings.Contains(o, "change") {
		t.Errorf("runs show of a run without a ticket: %v\n%s", err, o)
	}
}

// --change must be one line of at most 500 bytes, without characters that hide
// text.
func TestChangeChecked(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, changeTargets)
	for _, change := range []string{"two\nlines", "esc \x1b[2J", strings.Repeat("x", 501), "CHG-1 \u202eko", "zero\u200bwidth", "bad \xff utf-8"} {
		for _, args := range [][]string{{"--target", "dev"}, {"--targets", "dev,loose"}} {
			rt := newReasonTool()
			_, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""),
				append(append([]string{"--config", cfg}, args...), "s", "r", "deploy", "--change", change)...)
			if ExitCode(err) != ExitUsage || !strings.Contains(errOut+err.Error(), "--change must be one line of text, at most 500 bytes") || rt.first.checks != 0 {
				t.Errorf("%v change %q: exit %d, %v, %d checks", args, change, ExitCode(err), err, rt.first.checks)
			}
		}
	}
	rt := newReasonTool()
	if _, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy", "--change", strings.Repeat("é", 250)); err != nil {
		t.Errorf("500 bytes: %v", err)
	}
}

// A target with require_change refuses a run without --change before any check;
// a dry run needs none; change_pattern must match the whole ID, whenever one is
// given.
func TestChangeRequired(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TEST_RUN_WEBHOOK", "http://127.0.0.1:1/unused")
	cfg := writeConfig(t, changeTargets)
	run := func(rt *reasonTool, dir string, args ...string) (string, error) {
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "s", "r", "deploy"}, args...)...)
		if err != nil {
			return err.Error(), err
		}
		return "", nil
	}
	for _, change := range []string{"", "  "} {
		dir, rt := t.TempDir(), newReasonTool()
		args := []string{"--target", "prod", "--yes"}
		if change != "" {
			args = append(args, "--change", change)
		}
		msg, err := run(rt, dir, args...)
		want := "target prod needs --change, the ID of the change ticket this run is made under, which must match CHG[0-9]{7}"
		if ExitCode(err) != ExitUsage || !strings.Contains(msg, want) || rt.first.checks != 0 {
			t.Errorf("change %q: exit %d, %q, %d checks", change, ExitCode(err), msg, rt.first.checks)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("change %q: the state directory has %d entries", change, len(entries))
		}
	}
	// The pattern is the whole ID, wherever it is read.
	for _, change := range []string{"n/a", "n/a CHG1234567", "CHG1234567 and more", "CHG123456", "CHG12345678", "chg1234567"} {
		rt := newReasonTool()
		msg, err := run(rt, t.TempDir(), "--target", "prod", "--yes", "--change", change)
		if ExitCode(err) != ExitUsage || !strings.Contains(msg, "is not a change ID it accepts: it must match CHG[0-9]{7}") || rt.first.checks != 0 {
			t.Errorf("change %q: exit %d, %q", change, ExitCode(err), msg)
		}
	}
	rt := newReasonTool()
	if msg, err := run(rt, t.TempDir(), "--target", "prod", "--yes", "--change", "CHG1234567"); err != nil {
		t.Errorf("a good ID: %s", msg)
	}
	// A target that doesn't require one still checks the shape of one given.
	rt = newReasonTool()
	if msg, err := run(rt, t.TempDir(), "--target", "loose", "--change", "n/a CHG1"); ExitCode(err) != ExitUsage || !strings.Contains(msg, "it must match CHG[0-9]+") {
		t.Errorf("loose, n/a CHG1: %q", msg)
	}
	if msg, err := run(newReasonTool(), t.TempDir(), "--target", "loose"); err != nil {
		t.Errorf("loose, none: %s", msg)
	}
	if msg, err := run(newReasonTool(), t.TempDir(), "--target", "loose", "--change", "CHG42"); err != nil {
		t.Errorf("loose, CHG42: %s", msg)
	}
	// A dry run needs none, and a bad one given is refused all the same.
	rt = newReasonTool()
	if msg, err := run(rt, t.TempDir(), "--target", "prod", "--dry-run"); err != nil || rt.first.checks != 1 {
		t.Errorf("dry run: %v %s, %d checks", err, msg, rt.first.checks)
	}
	// A resume asks again.
	dir, rt2 := t.TempDir(), newReasonTool()
	rt2.second.applyErr = errors.New("boom")
	if _, err := run(rt2, dir, "--target", "prod", "--yes", "--change", "CHG1234567"); ExitCode(err) != ExitFailed {
		t.Fatalf("first run: %v", err)
	}
	rt2.second.applyErr = nil
	if msg, err := run(rt2, dir, "--target", "prod", "--yes", "--resume"); ExitCode(err) != ExitUsage || !strings.Contains(msg, "needs --change") {
		t.Errorf("resume without one: %q", msg)
	}
	if msg, err := run(rt2, dir, "--target", "prod", "--yes", "--resume", "--change", "CHG7654321"); err != nil {
		t.Errorf("resume: %s", msg)
	}
	// A run that finds a target without one needing it is not stopped; a fleet judges each target.
	rt3 := newReasonTool()
	_, _, err := execute(t.Context(), t.TempDir(), rt3.systems(), strings.NewReader(""), "--config", cfg, "--targets", "dev,loose", "s", "r", "deploy", "--change", "CHG1")
	if err != nil {
		t.Errorf("fleet of targets that need none: %v", err)
	}
	rt4 := newReasonTool()
	_, errOut, err := execute(t.Context(), t.TempDir(), rt4.systems(), strings.NewReader(""), "--config", cfg, "--targets", "dev,tkt", "s", "r", "deploy", "--yes")
	if err == nil || rt4.first.checks == 0 || !strings.Contains(errOut+err.Error(), "needs --change") {
		t.Errorf("fleet: dev must run and tkt must be refused: %v, %d checks\n%s", err, rt4.first.checks, errOut)
	}
}

// A plan is made under a ticket, as a run is; apply uses the plan's and refuses
// another.
func TestChangeAndPlans(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state, rt := t.TempDir(), newReasonTool()
	cfg := writeConfig(t, changeTargets)
	plan := filepath.Join(t.TempDir(), "d.plan")
	run := func(who string, args ...string) (string, string, error) {
		t.Helper()
		as(t, who)
		asUser(t, who)
		return execute(t.Context(), state, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
	}
	// A plan on a target that needs a ticket is refused without one.
	if _, _, err := run("alice", "--target", "gated", "s", "r", "deploy", "--plan", plan); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs --change") {
		t.Fatalf("plan without a ticket: %v", err)
	}
	if _, err := os.Stat(plan); err == nil {
		t.Error("a plan file was written")
	}
	if _, _, err := run("alice", "--target", "gated", "s", "r", "deploy", "--plan", plan, "--change", "CHG-9"); err != nil {
		t.Fatal(err)
	}
	if out, _, err := run("alice", "plan", "show", plan); err != nil || !strings.Contains(out, "change CHG-9") {
		t.Errorf("plan show: %v\n%s", err, out)
	}
	// The ticket is part of what is approved: editing it breaks the digest.
	edited := filepath.Join(t.TempDir(), "e.plan")
	b, _ := os.ReadFile(plan)
	if !strings.Contains(string(b), `"change":"CHG-9"`) && !strings.Contains(string(b), `"change": "CHG-9"`) {
		t.Fatalf("the plan has no change:\n%s", b)
	}
	if err := os.WriteFile(edited, []byte(strings.Replace(string(b), "CHG-9", "CHG-8", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("bob", "plan", "approve", edited); err == nil {
		t.Error("a plan with an edited ticket was approved")
	}
	if _, _, err := run("bob", "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	_, _, err := run("alice", "apply", plan, "--change", "CHG-10")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "was approved under change CHG-9") || rt.first.applies != 0 {
		t.Errorf("apply under another ticket: %v, %d applies", err, rt.first.applies)
	}
	if _, _, err := run("alice", "apply", plan, "--change", "CHG-9"); err != nil {
		t.Fatalf("apply under its own: %v", err)
	}
	out, _, err := run("alice", "runs", "--output", "json")
	if err != nil || !strings.Contains(out, `"change":"CHG-9"`) {
		t.Errorf("the apply is recorded under the plan's ticket: %v\n%s", err, out)
	}
	// Left out, the plan's is used.
	if err := os.Remove(plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("alice", "--target", "gated", "s", "r", "deploy", "--plan", plan, "--change", "CHG-11"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("bob", "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("alice", "apply", plan); err != nil {
		t.Fatalf("apply without --change: %v", err)
	}
	if out, _, _ := run("alice", "runs", "--change", "CHG-11", "--output", "json"); strings.Count(out, `"change":"CHG-11"`) != 1 {
		t.Errorf("runs --change CHG-11:\n%s", out)
	}
	// A plan made without a ticket, on a target that doesn't need one, is applied without one.
	plain := filepath.Join(t.TempDir(), "p.plan")
	if _, _, err := run("alice", "--target", "dev", "s", "r", "deploy", "--plan", plain); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("alice", "apply", plain, "--change", "CHG-1"); err == nil || !strings.Contains(err.Error(), "was made without a change ticket") {
		t.Errorf("a ticket the plan lacks: %v", err)
	}
}

// --abandon records --change when it is given, and is never stopped for lacking
// one, or for one that doesn't fit the pattern: it recovers a run.
func TestChangeAndRecovery(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"require_change": true, "change_pattern": "CHG[0-9]{7}"}}}`)
	state, tool := t.TempDir(), newParkTool()
	do := func(args ...string) (string, error) {
		out, _, err := execute(t.Context(), state, tool.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod"}, args...)...)
		return out, err
	}
	for _, abandon := range [][]string{{"--abandon", "--reason", "called off"}, {"--abandon", "--reason", "called off", "--change", "CHG-5"}} {
		if _, err := do("s", "r", "soak", "--change", "CHG1234567"); ExitCode(err) != ExitParked {
			t.Fatalf("park: %v", err)
		}
		if _, err := do(append([]string{"s", "r", "soak"}, abandon...)...); err != nil {
			t.Errorf("%v: %v", abandon, err)
		}
	}
	out, err := do("runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, `"CHG-5"`); got != 1 {
		t.Errorf("the abandon with a ticket is recorded %d times:\n%s", got, out)
	}
	// Starting a run still needs one.
	if _, err := do("s", "r", "soak"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs --change") {
		t.Errorf("a run without one: %v", err)
	}
}

// The change is in the target's webhook messages, as a field and in the text.
func TestChangeInTheWebhook(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, changeTargets)
	rt := newReasonTool()
	if _, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes", "--change", "CHG1234567", "--reason", "rotate"); err != nil {
		t.Fatal(err)
	}
	got := hook.got()
	if len(got) != 2 {
		t.Fatalf("%d messages", len(got))
	}
	for _, m := range got {
		if m.Change != "CHG1234567" || !strings.HasSuffix(m.Text, " (change CHG1234567): rotate") {
			t.Errorf("message %+v", m)
		}
	}
	// With none given, the message has no change at all.
	hook2 := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook2.URL)
	cfg2 := writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK"}}}`)
	if _, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg2, "--target", "prod", "s", "r", "deploy", "--yes"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range hook2.raw {
		if strings.Contains(raw, "change") {
			t.Errorf("a message holds a change: %s", raw)
		}
	}
}

// config show says which targets need --change; rules explain says what a
// run needs; a pattern that isn't a regular expression is refused when the
// file is read.
func TestChangeInConfigAndExplain(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, changeTargets)
	out, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "s", "config", "show")
	if err != nil || !strings.Contains(out, "  prod (needs --change, webhook from env:TEST_RUN_WEBHOOK):") {
		t.Errorf("config show: %v\n%s", err, out)
	}
	out, _, err = execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "rules", "explain", "--targets", "prod", "s", "r", "deploy")
	if err != nil || !strings.Contains(out, "--change") {
		t.Errorf("rules explain: %v\n%s", err, out)
	}
	bad := writeConfig(t, `{"targets": {"prod": {"change_pattern": "CHG[0-9"}}}`)
	_, _, err = execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", bad, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), `target prod: change_pattern "CHG[0-9" is not a regular expression`) {
		t.Errorf("bad pattern: exit %d, %v", ExitCode(err), err)
	}
}

// A parameter can't be called change: every action takes --change.
func TestChangeReserved(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), `"change"`) {
			t.Errorf("recovered %v, want a panic naming change", r)
		}
	}()
	New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a", Params: []Param{{Name: "change"}}, Build: func(Values) ([]engine.Step, error) { return nil, nil },
	}}}}})
}

// A run the target's rules refuse is recorded with its ticket, and runs --change
// lists it.
func TestChangeOnARefusedRun(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	rt, state := newRuleTool(), t.TempDir()
	cfg := writeConfig(t, `{"targets": {"prod": {"rules": {"run": [{"users": ["alice"]}]}}}}`)
	if _, _, err := rulesRun(t, rt, state, cfg, "carol", "s", "r", "ship", "--change", "CHG-3"); ExitCode(err) == 0 {
		t.Fatal("carol ran it")
	}
	out, _, err := rulesRun(t, rt, state, cfg, "alice", "runs", "--change", "CHG-3", "--output", "json")
	if err != nil || !strings.Contains(out, `"change":"CHG-3"`) {
		t.Errorf("runs --change CHG-3: %v\n%s", err, out)
	}
}

// A pattern can't close the group the tool wraps it in; a run with no reason
// shows its ticket without a trailing space.
func TestChangePatternWrapAndColumn(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	bad := writeConfig(t, `{"targets": {"prod": {"change_pattern": "a)|(b"}}}`)
	_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", bad, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "is not a regular expression") {
		t.Errorf("a pattern that closes the group: %v", err)
	}
	if got := (&runInfo{Change: "CHG-1"}).reasonText(); got != "[CHG-1]" {
		t.Errorf("reasonText = %q", got)
	}
}
