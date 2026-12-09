package cli

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// hidden holds characters that print as nothing or reorder text: a zero-width
// space, a right-to-left override and a word joiner.
const hidden = "a\u200bb\u202ec\u2060d"

// shown is hidden as printable text writes it.
const shown = `a\u200bb\u202ec\u2060d`

func noHidden(t *testing.T, what, out string) {
	t.Helper()
	for _, r := range "\u200b\u202e\u2060" {
		if strings.ContainsRune(out, r) {
			t.Errorf("%s prints %U as it is", what, r)
		}
	}
	if !strings.Contains(out, shown) {
		t.Errorf("%s lacks the escaped text %s:\n%.600s", what, shown, out)
	}
}

// Text from a runbook, a file or a server reaches the terminal with its
// invisible characters escaped, in every output that shows it; JSON keeps
// the exact text.
func TestInvisibleCharactersInOutputs(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship",
		Steps: []engine.Step{
			&engine.Manual{StepName: "tell-" + hidden, Instruction: "Tell " + hidden + " now."},
			&engine.Gate{StepName: "go", Summary: "Going " + hidden},
		},
	}}}}}}
	dir := t.TempDir()
	check := func(what string, out string) { t.Helper(); noHidden(t, what, out) }

	// docs: the instruction and the step's name.
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "docs")
	if err != nil {
		t.Fatal(err)
	}
	check("docs", out)
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "tell-") && !strings.Contains(line, "tell-"+shown) {
			t.Errorf("docs shows the step name unescaped: %q", line)
		}
	}
	// A dry run's plan, and the prompt of a run that asks.
	out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "ship", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	check("--dry-run", out+errOut)
	out, errOut, _ = execute(t.Context(), dir, systems, strings.NewReader("yes\nno\n"), "s", "r", "ship")
	check("the prompt", out+errOut)

	// Audit files: the action's name is a directory's, so the text is in the
	// step, the user and the reason.
	line := func(rest string) string {
		return `{"time":"2026-03-01T10:00:00Z","run_id":"abcdef12-0000","` + rest + `}`
	}
	esc := strings.ReplaceAll(hidden, "\u200b", `\u200b`)
	esc = strings.ReplaceAll(esc, "\u202e", `\u202e`)
	esc = strings.ReplaceAll(esc, "\u2060", `\u2060`)
	audit := t.TempDir()
	writeLog(t, audit, "s/r/ship", reportT,
		line(`run":"start","user":"`+esc+`","reason":"`+esc+`"`),
		line(`step":"step-`+esc+`","result":"confirmed","user":"`+esc+`","kind":"manual"`),
		line(`run":"end","result":"ok"`))
	for _, args := range [][]string{
		{"runs"}, {"runs", "show", "abcdef12"}, {"runs", "show", "abcdef12", "--output", "markdown"}, {"runs", "report", "--since", "all"},
	} {
		out, _, err := execute(t.Context(), audit, systems, strings.NewReader(""), args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		check(strings.Join(args, " "), out)
	}
	// JSON keeps the exact text.
	out, _, err = execute(t.Context(), audit, systems, strings.NewReader(""), "runs", "show", "abcdef12", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var r runInfo
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.User != hidden || r.Reason != hidden {
		t.Errorf("runs show --output json: user %q reason %q, %v", r.User, r.Reason, err)
	}
	out, _, _ = execute(t.Context(), audit, systems, strings.NewReader(""), "runs", "report", "--since", "all", "--output", "json")
	var row ReportRow
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &row); err != nil || row.Step != "step-"+hidden || row.Users[0].User != hidden {
		t.Errorf("runs report --output json: %+v, %v", row, err)
	}
}

// A description from a runbook (an action's Short is its title) is escaped in
// --help at every level, and in docs.
func TestInvisibleCharactersInDescriptions(t *testing.T) {
	systems := []System{{Name: "s", Short: "System " + hidden, Resources: []Resource{{Name: "r", Short: "Resource " + hidden, Actions: []Action{{
		Name: "x", Short: "Action " + hidden,
		Steps: []engine.Step{&engine.Manual{StepName: "m", Instruction: "Do it."}},
	}}}}}}
	dir := t.TempDir()
	for _, args := range [][]string{{"--help"}, {"s", "--help"}, {"s", "r", "--help"}, {"s", "r", "x", "--help"}, {"docs"}} {
		out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		for _, r := range "​‮⁠" {
			if strings.ContainsRune(out+errOut, r) {
				t.Errorf("%v prints %U as it is", args, r)
			}
		}
		if !strings.Contains(out+errOut, shown) {
			t.Errorf("%v lacks the escaped text:\n%.400s", args, out+errOut)
		}
	}
}

// The values and the target in the line that starts a run, and the settings
// and targets config show prints, are escaped, as text from a targets file or
// the command line can hold anything.
func TestInvisibleCharactersInRunHeaderAndConfig(t *testing.T) {
	systems := []System{{Name: "s", Config: map[string]string{"k" + hidden: "v" + hidden}, Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "x",
		Params: []Param{{Name: "host"}},
		Build:  func(Values) ([]engine.Step, error) { return []engine.Step{&fakeStep{name: "one"}}, nil },
	}}}}}}
	// Target names can't hold such characters, but a setting's value can.
	cfg := writeConfig(t, `{"targets": {"prod": {"settings": {"host": "h`+"\\u202e"+`c"}}}}`)
	dir := t.TempDir()
	for _, args := range [][]string{
		{"s", "r", "x", "--host", "v" + hidden},
		{"--config", cfg, "--target", "prod", "s", "r", "x"},
		{"--config", cfg, "s", "config", "show"},
	} {
		out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, errOut)
		}
		for _, r := range "\u200b\u202e\u2060" {
			if strings.ContainsRune(out+errOut, r) {
				t.Errorf("%v prints %U as it is:\n%q", args, r, out)
			}
		}
		if !strings.Contains(out, "\\u") {
			t.Errorf("%v shows no escaped character:\n%s", args, out)
		}
	}
	// A target name that is refused is shown escaped in the error.
	_, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--config", cfg, "--target", "t"+hidden, "s", "r", "x")
	if err == nil || strings.ContainsAny(err.Error(), "\u200b\u202e\u2060") || !strings.Contains(err.Error(), "\\u200b") {
		t.Errorf("--target with hidden characters: err = %v", err)
	}
}

// jsonStrings collects every string in a decoded JSON value, keys included.
func jsonStrings(v any, into *[]string) {
	switch x := v.(type) {
	case string:
		*into = append(*into, x)
	case []any:
		for _, e := range x {
			jsonStrings(e, into)
		}
	case map[string]any:
		for k, e := range x {
			*into = append(*into, k)
			jsonStrings(e, into)
		}
	}
}

// noHiddenJSON says a JSON output has its invisible characters as escapes, not as they are, and that
// decoding it gives the exact text back.
func noHiddenJSON(t *testing.T, what, out string) {
	t.Helper()
	for _, r := range "\u200b\u202e\u2060" {
		if strings.ContainsRune(out, r) {
			t.Errorf("%s writes %U as it is", what, r)
		}
	}
	if !strings.Contains(out, shown) {
		t.Errorf("%s lacks the escaped text %s:\n%.600s", what, shown, out)
	}
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var v any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Errorf("%s: a line that isn't JSON: %v\n%.300s", what, err, line)
			continue
		}
		var all []string
		jsonStrings(v, &all)
		for _, s := range all {
			found = found || strings.Contains(s, hidden)
		}
	}
	if !found {
		t.Errorf("%s: no decoded string holds the exact text %q:\n%.600s", what, hidden, out)
	}
}

// Every --output json writes text from a runbook, a file or a server with its invisible characters as
// \uXXXX escapes, so a CI job that prints a field doesn't show a name or an error that reads differently
// from what it is, and the text decodes exactly.
func TestInvisibleCharactersInJSONOutputs(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship",
		Steps: []engine.Step{
			&engine.Manual{StepName: "tell-" + hidden, Instruction: "Tell " + hidden + " now."},
			&engine.Gate{StepName: "go-" + hidden, Summary: "Going " + hidden},
		},
	}}}}}}
	dir := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, _, _ := execute(t.Context(), dir, systems, strings.NewReader(""), args...)
		return out // the JSON is on stdout
	}
	// The events of a dry run, and of a run that stops where it needs a person.
	noHiddenJSON(t, "--dry-run --output json", run(dir, "s", "r", "ship", "--dry-run", "--output", "json"))
	noHiddenJSON(t, "a run's events", run(dir, "s", "r", "ship", "--output", "json", "--non-interactive"))
	// lint and check say what they found about the steps.
	noHiddenJSON(t, "check --output json", run(dir, "check", "--output", "json"))
	noHiddenJSON(t, "lint --output json", run(dir, "lint", "--output", "json"))

	// The history: a start line, a step and an end, with the text in the user, the reason and the step.
	esc := strings.NewReplacer("\u200b", `\u200b`, "\u202e", `\u202e`, "\u2060", `\u2060`).Replace(hidden)
	line := func(rest string) string {
		return `{"time":"2026-03-01T10:00:00Z","run_id":"abcdef12-0000","` + rest + `}`
	}
	audit := t.TempDir()
	writeLog(t, audit, "s/r/ship", reportT,
		line(`run":"start","user":"`+esc+`","reason":"`+esc+`"`),
		line(`step":"step-`+esc+`","result":"confirmed","user":"`+esc+`","kind":"manual"`),
		line(`run":"end","result":"ok"`))
	for _, args := range [][]string{
		{"runs", "--output", "json"},
		{"runs", "show", "abcdef12", "--output", "json"},
		{"runs", "report", "--since", "all", "--output", "json"},
	} {
		noHiddenJSON(t, strings.Join(args, " "), run(audit, args...))
	}
}

// The webhook's receiver decodes the JSON and shows the text, so escaping in the JSON can't help: the
// fields a person reads in a chat hold the escapes themselves, and the fields a program matches on are exact.
func TestWebhookShowsInvisibleCharactersAsEscapes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL+"/hooks/T01/x")
	cfg := writeConfig(t, reasonTargets)
	rt := newReasonTool()
	rt.second.name = "second-" + hidden
	rt.second.applyErr = errors.New("disk full")
	_, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "prod", "s", "r", "deploy", "--name", "app-"+hidden, "--yes", "--reason", "CHG-1 deploy")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d: %v", ExitCode(err), err)
	}
	got := hook.got()
	if len(got) != 2 {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	for _, m := range got {
		// The text the chat shows has the values and the step as escapes, and none as it is.
		noHidden(t, m.Event+" text", m.Text)
		// The values are exact, as a receiver may match on them.
		if m.Values["name"] != "app-"+hidden {
			t.Errorf("%s: the value is %q, want it exact", m.Event, m.Values["name"])
		}
	}
	end := got[1]
	if end.FailedStep != "second-"+shown {
		t.Errorf("failed_step = %q, want the step as an escaped name %q", end.FailedStep, "second-"+shown)
	}
	for _, raw := range hook.raw {
		for _, r := range "\u200b\u202e\u2060" {
			if strings.Contains(strings.ReplaceAll(raw, "app-"+hidden, ""), string(r)) {
				// Only the exact values may hold them (as the JSON of a value holds them: raw, since
				// the receiver decodes it).
				t.Errorf("a message holds %U outside the values: %s", r, raw)
			}
		}
	}
}

// Every field of a webhook message a person reads is shown as an escape, and the others are not changed.
func TestWebhookMessageForPeople(t *testing.T) {
	m := runMessage{V: 1, Event: "awaiting", Text: "t" + hidden, Tool: "tool", Action: "s r a", Target: "prod",
		Values: map[string]string{"k": hidden}, Reason: "r" + hidden, User: "u" + hidden, Reverts: "run1",
		Result: "failed", FailedStep: "f" + hidden, Step: "s" + hidden, Who: "w" + hidden, Command: "c" + hidden, Time: "2026-01-01T00:00:00Z"}
	got := m.forPeople()
	for name, v := range map[string]string{"text": got.Text, "reason": got.Reason, "user": got.User,
		"failed_step": got.FailedStep, "step": got.Step, "who": got.Who, "command": got.Command} {
		if !strings.HasSuffix(v, shown) {
			t.Errorf("%s = %q, want it to end with the escapes %q", name, v, shown)
		}
		noHidden(t, name, v)
	}
	if got.Values["k"] != hidden || got.Tool != "tool" || got.Action != "s r a" || got.Target != "prod" || got.Reverts != "run1" || got.Result != "failed" {
		t.Errorf("a field for programs was changed: %+v", got)
	}
	if m.Text != "t"+hidden || m.Values["k"] != hidden {
		t.Error("the message itself was changed")
	}
}

// Every text an action's author writes is shown as the rest of the output shows it: a parameter's usage, default
// and choices, and an example's text, in --help and in docs, as the descriptions and the steps' text already were.
func TestInvisibleCharactersInAuthorText(t *testing.T) {
	hostile := func(tag string) string { return tag + "\u202e\u200b" }
	shownAs := func(tag string) string { return tag + `\u202e\u200b` }
	systems := []System{{Name: "s", Short: "System " + hostile("SYSSHORT"), Config: map[string]string{"k" + hostile("CFGK"): "v" + hostile("CFGV")},
		Resources: []Resource{{Name: "r", Short: "Resource " + hostile("RESSHORT"), Actions: []Action{{
			Name: "a", Short: "Action " + hostile("ACTSHORT"),
			Params: []Param{
				{Name: "alpha", Usage: "usage " + hostile("USAGE")},
				{Name: "beta", Usage: "u", Default: "def" + hostile("DEFAULT")},
				{Name: "gamma", Usage: "u", Choices: []string{"c1" + hostile("CHOICE"), "c2"}},
				{Name: "delta", Usage: "u", Choices: []string{"d1" + hostile("CHDEF"), "d2"}, Default: "d1" + hostile("CHDEF")},
			},
			Examples: []Example{{Args: "--alpha x", Text: "example " + hostile("EXTEXT")}},
			Build: func(Values) ([]engine.Step, error) {
				return []engine.Step{
					&engine.Manual{StepName: "man" + hostile("MANNAME"), Instruction: "do " + hostile("MANINSTR")},
					&engine.Gate{StepName: "gate" + hostile("GATENAME"), Summary: "sum " + hostile("GATESUM")},
					&fakeStep{name: "fake" + hostile("FAKENAME")},
				}, nil
			},
		}}}}}}
	dir := t.TempDir()
	// What each place shows of the author's text, as an escape.
	for _, tc := range []struct {
		args []string
		tags []string
	}{
		{[]string{"--help"}, []string{"SYSSHORT"}},
		{[]string{"s", "--help"}, []string{"RESSHORT"}},
		{[]string{"s", "r", "--help"}, []string{"ACTSHORT"}},
		{[]string{"s", "r", "a", "--help"}, []string{"USAGE", "CHOICE", "EXTEXT", "(default d1" + "CHDEF"}},
		{[]string{"docs"}, []string{"USAGE", "DEFAULT", "CHOICE", "EXTEXT", "MANNAME", "MANINSTR", "GATENAME", "GATESUM", "FAKENAME"}},
		{[]string{"s", "config", "show"}, []string{"CFGK", "CFGV"}},
	} {
		out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), tc.args...)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		all := out + errOut
		for _, r := range "\u200b\u202e" {
			if strings.ContainsRune(all, r) {
				t.Errorf("%v prints %U as it is", tc.args, r)
			}
		}
		for _, tag := range tc.tags {
			if !strings.Contains(all, shownAs(tag)) {
				t.Errorf("%v lacks %s as an escape %q", tc.args, tag, shownAs(tag))
			}
		}
	}
	// Nothing else a run or a check prints holds one as it is.
	for _, args := range [][]string{{"lint"}, {"check"}, {"s", "r", "a", "--dry-run"}, {"s", "r", "a", "--yes"}, {"s", "r", "a", "--gamma", "bad", "--dry-run"}} {
		out, errOut, _ := execute(t.Context(), dir, systems, strings.NewReader(""), args...)
		for _, r := range "\u200b\u202e" {
			if strings.ContainsRune(out+errOut, r) {
				t.Errorf("%v prints %U as it is", args, r)
			}
		}
	}
}
