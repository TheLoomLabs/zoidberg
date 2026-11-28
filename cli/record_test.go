package cli

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// recordLog writes an audit log of the action s r ship with lines, which
// are the parts after the time and the run ID, one every ten seconds from
// 10:00:00 on 2026-03-01 UTC, and returns the state directory.
func recordLog(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	var all []string
	for i, rest := range lines {
		at := reportT.Add(time.Duration(i) * 10 * time.Second).Format(time.RFC3339)
		all = append(all, fmt.Sprintf(`{"time":%q,"run_id":"abcdef12-0000",%s}`, at, rest))
	}
	writeLog(t, dir, "s/r/ship", reportT, all...)
	return dir
}

func record(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, errOut, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""),
		append([]string{"runs", "show", "abcdef12", "--output", "markdown"}, args...)...)
	if err != nil || errOut != "" {
		t.Fatalf("%v\n%s\n%s", err, errOut, out)
	}
	return out
}

const processLine = `"process":"0123456789abcdef"`

func TestRecordSuccess(t *testing.T) {
	dir := recordLog(t,
		`"run":"start","user":"ops","reason":"CHG-1234 rotate the keys","target":"prod","params":{"host":"db.prod","n":"2"},`+processLine,
		`"step":"create-dir","result":"applied",`+processLine,
		`"step":"write-page","result":"skipped",`+processLine,
		`"step":"approve","result":"confirmed","user":"lead","kind":"gate",`+processLine,
		`"step":"tell-readers","result":"confirmed","user":"ops","kind":"manual","yes":true,`+processLine,
		`"run":"end","result":"ok",`+processLine)
	want := "# Change record: s r ship on prod\n\n" +
		"| | |\n|---|---|\n" +
		"| Action | `s r ship` |\n" +
		"| Target | `prod` |\n" +
		"| Started | 2026-03-01 10:00:00 UTC by `ops` |\n" +
		"| Reason | CHG-1234 rotate the keys |\n" +
		"| Ended | 2026-03-01 10:00:50 UTC |\n" +
		"| Result | `ok` |\n" +
		"| Run | `abcdef12-0000` |\n" +
		"| Process | `0123456789abcdef` |\n\n" +
		"## Values\n\n| Name | Value |\n|---|---|\n" +
		"| `host` | `db.prod` |\n| `n` | `2` |\n\n" +
		"## Steps\n\n| Time | Step | Result | Took | By |\n|---|---|---|---|---|\n" +
		"| 10:00:10 | `create-dir` | done | 10s |  |\n" +
		"| 10:00:20 | `write-page` | already done | 10s |  |\n" +
		"| 10:00:30 | `approve` (gate) | confirmed | 10s | `lead` |\n" +
		"| 10:00:40 | `tell-readers` (manual step) | confirmed | 10s | `ops` (--yes) |\n" +
		"| 10:00:50 | | ended: ok | | |\n\n"
	if got := record(t, dir); got != want {
		t.Errorf("record:\n%s\nwant:\n%s", got, want)
	}
	// md is the same.
	if got := record(t, dir, "--output", "md"); got != want {
		t.Errorf("--output md differs:\n%s", got)
	}
}

func TestRecordFailedAndResumed(t *testing.T) {
	dir := recordLog(t,
		`"run":"start","user":"ops","reason":"first try",`+processLine,
		`"step":"build","result":"applied",`+processLine,
		`"step":"upload","result":"retrying","attempt":1,"error":"timeout",`+processLine,
		`"step":"upload","result":"failed","attempt":2,"error":"host is down",`+processLine,
		`"run":"end","result":"failed","error":"step \"upload\": apply: host is down",`+processLine,
		`"run":"start","resume":true,"user":"lead","reason":"host is back",`+processLine,
		`"step":"build","result":"resumed",`+processLine,
		`"step":"upload","result":"waited","checks":3,"waited":"30s",`+processLine,
		`"run":"end","result":"ok",`+processLine)
	got := record(t, dir)
	for _, want := range []string{
		"| Result | `ok` |",
		"## Attempt 1\n\n2026-03-01 10:00:00 UTC by `ops`: first try\n",
		"| 10:00:20 | `upload` | retrying (attempt 1) | 10s |  |",
		"| 10:00:30 | `upload` | failed (attempt 2) | 10s |  |",
		"| 10:00:40 | | ended: failed | | |",
		"## Attempt 2, resumed\n\n2026-03-01 10:00:50 UTC by `lead`: host is back\n",
		"| 10:01:00 | `build` | done in an earlier attempt | 10s |  |",
		"| 10:01:10 | `upload` | done, after waiting (30s, 3 checks) | 10s |  |",
		"## Errors\n\n- 10:00:20, `upload` (attempt 1): `timeout`\n- 10:00:30, `upload` (attempt 2): `host is down`\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("record lacks %q:\n%s", want, got)
		}
	}
	// A run that stopped at a failure says where, and how to go on.
	dir = t.TempDir()
	fail := true
	if _, _, err := execute(t.Context(), dir, historySystems(&fail), strings.NewReader(""), "s", "r", "flaky", "--n", "2"); err == nil {
		t.Fatal("the run didn't fail")
	}
	out, _, err := execute(t.Context(), dir, historySystems(&fail), strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := out[strings.Index(out, `"run_id":"`)+len(`"run_id":"`):][:8]
	out, _, err = execute(t.Context(), dir, historySystems(&fail), strings.NewReader(""), "runs", "show", id, "--output", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Result | `failed` at `second` |", "## Errors\n\n- ", "The run didn't finish. Continue it with `tool --state-dir ", " s r flaky --n=2 --resume`"} {
		if !strings.Contains(out, want) {
			t.Errorf("record lacks %q:\n%s", want, out)
		}
	}
}

func TestRecordWouldResults(t *testing.T) {
	// A dry run writes no audit log, so there is no run to show...
	dir := t.TempDir()
	if _, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "s", "r", "ok", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	out, _, _ := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "runs")
	if strings.Contains(out, "s r ok") {
		t.Errorf("a dry run is in runs:\n%s", out)
	}
	// ...but a log that holds its results is told in words.
	got := record(t, recordLog(t,
		`"step":"a","result":"would-apply"`, `"step":"b","result":"would-skip"`,
		`"step":"c","result":"would-ask","kind":"gate"`, `"step":"d","result":"would-wait"`))
	for _, want := range []string{"| `a` | would change |", "| `b` | already done |", "| `c` (gate) | would ask |", "| `d` | would wait |"} {
		if !strings.Contains(got, want) {
			t.Errorf("record lacks %q:\n%s", want, got)
		}
	}
}

func TestRecordOldAuditLog(t *testing.T) {
	// From before start and end lines, fingerprints and kinds.
	got := record(t, recordLog(t,
		`"step":"a","result":"applied"`, `"step":"b","result":"failed","error":"boom"`))
	want := "# Change record: s r ship\n\n" +
		"| | |\n|---|---|\n" +
		"| Action | `s r ship` |\n" +
		"| Started | 2026-03-01 10:00:00 UTC |\n" +
		"| Ended | 2026-03-01 10:00:10 UTC |\n" +
		"| Result | `failed` at `b` |\n" +
		"| Run | `abcdef12-0000` |\n\n" +
		"## Steps\n\n| Time | Step | Result | Took | By |\n|---|---|---|---|---|\n" +
		"| 10:00:00 | `a` | done |  |  |\n" +
		"| 10:00:10 | `b` | failed | 10s |  |\n\n" +
		"## Errors\n\n- 10:00:10, `b`: `boom`\n\n"
	if got != want {
		t.Errorf("record:\n%s\nwant:\n%s", got, want)
	}
}

// hostile is text that, shown as it is, would break Markdown or put
// something in it: a table cell, a heading, a link, a tag, an image,
// emphasis, a code span and a line break; invisible characters too.
const hostile = "a|b `c` ``d`` # h\n## h2 <b>t</b> <script>x</script> [l](http://e.test) ![i](http://e.test/i.png) *b* _i_ ~~s~~ &amp; $x$ \u202e\u200b\x1b[31m- item\n1. n\n> q"

func TestRecordHostileText(t *testing.T) {
	esc := func(s string) string { // as JSON text
		return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\x1b", `\u001b`).Replace(s)
	}
	h := esc(hostile)
	dir := recordLog(t,
		`"run":"start","user":"`+h+`","reason":"`+h+`","target":"`+h+`","params":{"`+h+`":"`+h+`"},"process":"`+h+`"`,
		`"step":"`+h+`","result":"`+h+`","user":"`+h+`","kind":"manual","attempt":2,"error":"`+h+`","checks":1,"waited":"`+h+`"`,
		`"step":"ok","result":"confirmed","kind":"`+h+`","user":"`+h+`"`,
		`"run":"end","result":"`+h+`","error":"`+h+`"`)
	got := record(t, dir)
	checkMarkdownSafe(t, got)
	// A code span is fenced with more backticks than its text has in a row.
	if !strings.Contains(got, "```a\\|b `c` ``d`` # h\\n## h2") {
		t.Errorf("the code spans aren't fenced to hold backticks:\n%s", got)
	}
	// The text is all there, as escapes where it is invisible.
	for _, want := range []string{`\u202e`, `\u200b`, `\x1b`, `\n`} {
		if !strings.Contains(got, want) {
			t.Errorf("record lacks the escape %q", want)
		}
	}
	for _, bad := range []string{"\u202e", "\u200b", "\x1b"} {
		if strings.Contains(got, bad) {
			t.Errorf("record holds the raw character %q", bad)
		}
	}
}

var (
	unescaped = regexp.MustCompile(`(^|[^\\])[<>\[\]*_&~#!$]`)
	pipeRE    = regexp.MustCompile(`(^|[^\\])\|`)
)

// checkMarkdownSafe fails unless every line of the record is what the
// record's own layout makes: headings, table rows with the right number of
// cells, and text in which Markdown's special characters are escaped or in
// code spans.
func checkMarkdownSafe(t *testing.T, doc string) {
	t.Helper()
	inTable := false
	cols := 0
	for _, line := range strings.Split(strings.TrimSuffix(doc, "\n"), "\n") {
		switch {
		case line == "":
			inTable = false
			continue
		case strings.HasPrefix(line, "# Change record: "), line == "## Values", line == "## Steps", line == "## Errors",
			strings.HasPrefix(line, "## Attempt "):
			// our own headings; the title's text is checked below
			if strings.HasPrefix(line, "# ") {
				line = strings.TrimPrefix(line, "# ")
			} else {
				continue
			}
		case strings.HasPrefix(line, "|"):
			if !inTable {
				inTable, cols = true, strings.Count(line, "|")
			}
			if pipes := len(pipeRE.FindAllStringIndex(line, -1)); pipes != cols {
				t.Errorf("a table row with %d unescaped pipes, want %d: %q", pipes, cols, line)
			}
			if strings.HasPrefix(line, "|---") {
				continue
			}
		case strings.HasPrefix(line, "- "):
			line = strings.TrimPrefix(line, "- ")
		case strings.HasPrefix(line, "The run didn't finish."):
		default:
			// a line of the attempt's start, which begins with a time
			if !regexp.MustCompile(`^\d{4}-\d\d-\d\d `).MatchString(line) {
				t.Errorf("a line that isn't ours: %q", line)
			}
		}
		if rest := withoutCode(line); unescaped.MatchString(rest) {
			t.Errorf("an unescaped special character outside a code span: %q", line)
		}
	}
}

// outStep sets an output, as steps do to pass a value on, and fails when
// failing is set.
type outStep struct {
	name    string
	failing bool
}

func (o *outStep) Name() string { return o.name }
func (o *outStep) Check(context.Context, *engine.Env) (bool, error) {
	return false, nil
}
func (o *outStep) Apply(_ context.Context, env *engine.Env) error {
	env.SetOutput("token", "s3cret-output-value")
	if o.failing {
		return fmt.Errorf("could not use the token")
	}
	return nil
}

func TestRecordShowsNoOutputs(t *testing.T) {
	// A step's outputs can be secrets: they are in the state file of a run
	// that can be resumed, never in the audit log, and not in the record.
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "go", Steps: []engine.Step{&outStep{name: "make"}, &outStep{name: "use", failing: true}},
	}}}}}}
	dir := t.TempDir()
	if _, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "go"); err == nil {
		t.Fatal("the run didn't fail")
	}
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := out[strings.Index(out, `"run_id":"`)+len(`"run_id":"`):][:8]
	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", id, "--output", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "could not use the token") {
		t.Errorf("record:\n%s", out)
	}
}

func TestRecordOutputFlag(t *testing.T) {
	dir := recordLog(t, `"step":"a","result":"applied"`)
	for _, args := range [][]string{
		{"runs", "show", "abcdef12", "--output", "yaml"},
		{"runs", "--output", "markdown"},
	} {
		_, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), args...)
		if ExitCode(err) != ExitUsage {
			t.Errorf("%v: err = %v, want a usage error", args, err)
		}
	}
	_, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "runs", "show", "abcdef12", "--output", "yaml")
	if err == nil || !strings.Contains(err.Error(), "text, json or markdown") {
		t.Errorf("err = %v", err)
	}
}

// withoutCode is line without its code spans: a run of backticks, up to the
// next run of as many.
func withoutCode(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		fence := line[i : i+n]
		end := -1
		for j := i + n; j < len(line); {
			if line[j] != '`' {
				j++
				continue
			}
			k := j
			for k < len(line) && line[k] == '`' {
				k++
			}
			if k-j == n {
				end = k
				break
			}
			j = k
		}
		if end < 0 { // no closing fence: the backticks are text
			b.WriteString(fence)
			i += n
			continue
		}
		i = end
	}
	return b.String()
}

// TestReadmeRecordExample holds the automation page's change record to what runs show
// writes for an audit log like the demo's, with the login shown as you.
func TestReadmeRecordExample(t *testing.T) {
	dir := t.TempDir()
	line := func(at, rest string) string {
		return `{"time":"2026-03-02T` + at + `Z","run_id":"d2e68430-5d1e-4a0b-9c7a-3f1b9f6c2a10",` + rest + `,"process":"a5d3e85416315390"}`
	}
	writeLog(t, dir, "notes/site/publish", reportT,
		line("14:05:12.552", `"run":"start","reason":"CHG-1234 publish the notes","user":"you"`),
		line("14:05:13.102", `"step":"create-dir","result":"applied"`),
		line("14:05:14.310", `"step":"write-page","result":"applied"`),
		line("14:05:17.845", `"step":"publish","result":"failed","error":"publish target unavailable (set DEMO_PUBLISH_OK=1)"`),
		line("14:05:17.846", `"result":"failed","error":"step \"publish\": apply: publish target unavailable (set DEMO_PUBLISH_OK=1)","run":"end"`),
		line("14:19:40.100", `"run":"start","resume":true,"reason":"CHG-1234 publish target is up","user":"you"`),
		line("14:19:40.101", `"step":"create-dir","result":"resumed"`),
		line("14:19:40.102", `"step":"write-page","result":"resumed"`),
		line("14:19:44.622", `"step":"publish","result":"applied"`),
		line("14:19:44.634", `"result":"ok","run":"end"`))
	out, _, err := execute(t.Context(), dir, historySystems(new(bool)), strings.NewReader(""), "runs", "show", "d2e68430", "--output", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("  ```markdown\n")
	for line := range strings.Lines(out) {
		if strings.TrimSpace(line) == "" {
			b.WriteString("\n")
		} else {
			b.WriteString("  " + line)
		}
	}
	b.WriteString("  ```\n")
	readme, err := os.ReadFile("../docs/guides/automation.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), b.String()) {
		t.Errorf("the automation page lacks this change record:\n%s", b.String())
	}
}
