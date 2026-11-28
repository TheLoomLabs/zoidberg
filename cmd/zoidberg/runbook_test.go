package main

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func names(rb *runbook) []string {
	var out []string
	for _, s := range rb.Steps {
		out = append(out, s.Name)
	}
	return out
}

func TestRunbookNumberedList(t *testing.T) {
	const md = "# Restore the orders database\n" +
		"\n" +
		"Use this when the primary is lost.\n" +
		"\n" +
		"1. **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).\n" +
		"2. Stop the writers:\n" +
		"\n" +
		"   ```sh\n" +
		"   # 3. not a step\n" +
		"   systemctl stop orders-api\n" +
		"   ```\n" +
		"\n" +
		"   Wait for the queue to drain.\n" +
		"3) Restore the snapshot with `pg_restore`.\n" +
		"   1. a nested item stays inside step 3\n" +
		"\n" +
		"## Afterwards\n" +
		"\n" +
		"4. Check the row count\n" +
		"\n" +
		"Closing words.\n"
	rb, err := parseRunbook("runbook.md", []byte(md))
	if err != nil {
		t.Fatal(err)
	}
	if rb.Title != "Restore the orders database" {
		t.Errorf("title = %q", rb.Title)
	}
	if got, want := names(rb), []string{"page-the-on-call", "stop-the-writers", "restore-the-snapshot-with", "check-the-row-count"}; !slices.Equal(got, want) {
		t.Fatalf("names = %q, want %q", got, want)
	}
	want := []runbookStep{
		{Line: 5, Text: "Use this when the primary is lost.\n\n**Page the on-call DBA** in [#db-oncall](https://chat.example.com/db)."},
		{Line: 6, Text: "Stop the writers:\n\n```sh\n# 3. not a step\nsystemctl stop orders-api\n```\n\nWait for the queue to drain."},
		{Line: 14, Text: "Restore the snapshot with `pg_restore`.\n1. a nested item stays inside step 3"},
		{Line: 19, Text: "## Afterwards\n\nCheck the row count\n\nClosing words."},
	}
	for i, w := range want {
		if rb.Steps[i].Line != w.Line || rb.Steps[i].Text != w.Text {
			t.Errorf("step %d = line %d %q, want line %d %q", i+1, rb.Steps[i].Line, rb.Steps[i].Text, w.Line, w.Text)
		}
	}
}

// Text between numbered sections, and after the last one, is in the steps.
func TestRunbookKeepsAllText(t *testing.T) {
	rb, err := parseRunbook("r.md", []byte(strings.Join([]string{
		"# Rotate keys", "Intro words.", "1. Announce in #ops.", "2. Stop the app.",
		"## Phase 2", "WARNING: the next step deletes the old keys. Take a backup first.",
		"3. Delete old keys.", "4. Start the app.", "## Rollback", "If anything fails, restore the backup.", "",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Intro words.\n\nAnnounce in #ops.",
		"Stop the app.",
		"## Phase 2\nWARNING: the next step deletes the old keys. Take a backup first.\n\nDelete old keys.",
		"Start the app.\n\n## Rollback\nIf anything fails, restore the backup.",
	}
	if got := names(rb); !slices.Equal(got, []string{"announce-in-ops", "stop-the-app", "delete-old-keys", "start-the-app"}) {
		t.Errorf("names = %q", got)
	}
	for i, w := range want {
		if rb.Steps[i].Text != w {
			t.Errorf("step %d = %q, want %q", i+1, rb.Steps[i].Text, w)
		}
	}
	if rb.Title != "Rotate keys" {
		t.Errorf("title = %q", rb.Title)
	}
}

func TestRunbookHeadings(t *testing.T) {
	for _, tc := range []struct {
		name, md string
		want     []string
		text0    string
	}{
		{"one title above the steps", "# Rotate keys\n\nintro\n\n## Create the key\nRun it.\n\n### Detail\nmore\n\n## Retire the old key\n", []string{"create-the-key", "retire-the-old-key"}, "intro\n\nCreate the key\nRun it.\n\n### Detail\nmore"},
		{"no title", "## First thing\na\n## Second thing\nb\n", []string{"first-thing", "second-thing"}, "First thing\na"},
		{"title and a trailing appendix", "# Title\nPreamble\n## Prepare\na\n## Do it\nb\n# Appendix\nc\n", []string{"prepare", "do-it"}, "Preamble\n\nPrepare\na"},
		{"two titles", "# One\na\n# Two\nb\n", []string{"one", "two"}, "One\na"},
		{"a heading alone", "# Only\nbody\n", []string{"only"}, "Only\nbody"},
		{"closing hashes and no body", "## Do it ##\n## Then this\n", []string{"do-it", "then-this"}, "Do it"},
		{"heading inside a code block", "## A\n```\n## not a step\n```\n## B\n", []string{"a", "b"}, "A\n```\n## not a step\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rb, err := parseRunbook("r.md", []byte(tc.md))
			if err != nil {
				t.Fatal(err)
			}
			if got := names(rb); !slices.Equal(got, tc.want) {
				t.Errorf("names = %q, want %q", got, tc.want)
			}
			if rb.Steps[0].Text != tc.text0 {
				t.Errorf("text = %q, want %q", rb.Steps[0].Text, tc.text0)
			}
		})
	}
}

func TestRunbookAppendixIsKept(t *testing.T) {
	rb, err := parseRunbook("r.md", []byte("# Title\n## Prepare\na\n## Do it\nb\n# Appendix\nc\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := rb.Steps[1].Text; got != "Do it\nb\n\n# Appendix\nc" {
		t.Errorf("last step = %q", got)
	}
}

func TestRunbookNames(t *testing.T) {
	rb, err := parseRunbook("r.md", []byte(strings.Join([]string{
		"1. Deploy",
		"2. Deploy",
		"3. ```sh",
		"   make release",
		"   ```",
		"4.",
		"   ```",
		"   echo hi",
		"   ```",
		"5. Déployer maintenant",
		"6. - [ ] Tick the **box**",
		"7. A very long first line that goes on and on, and on, and then some more",
		"8. Deploy",
		"9. step-3",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"deploy", "deploy-2", "step-3", "step-4", "déployer-maintenant", "tick-the-box", "a-very-long-first", "deploy-3", "step-3-2"}
	if got := names(rb); !slices.Equal(got, want) {
		t.Errorf("names = %q, want %q", got, want)
	}
}

func TestRunbookNamesKeepLetters(t *testing.T) {
	rb, err := parseRunbook("r.md", []byte("1. Déployer la base ÜBER\n2. 重启 服务\n3. Перезапустить сервис сейчас же\n4. 🎉\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"déployer-la-base-über", "重启-服务", "перезапустить-сервис-сейчас-же", "step-4"}
	if got := names(rb); !slices.Equal(got, want) {
		t.Errorf("names = %q, want %q", got, want)
	}
	for _, s := range rb.Steps {
		if !utf8.ValidString(s.Name) || utf8.RuneCountInString(s.Name) > 32 {
			t.Errorf("name %q", s.Name)
		}
	}
	if _, err := generate(t, rb); err != nil {
		t.Error(err)
	}
}

// A name follows the step's text, so a step added above renames nothing.
func TestRunbookNamesAreStable(t *testing.T) {
	a, _ := parseRunbook("r.md", []byte("1. Build it\n2. Ship it\n"))
	b, _ := parseRunbook("r.md", []byte("1. Warm up\n2. Build it\n3. Ship it\n"))
	if got := names(b); !slices.Equal(got, []string{"warm-up", "build-it", "ship-it"}) || names(a)[0] != got[1] || names(a)[1] != got[2] {
		t.Errorf("names = %q and %q", names(a), got)
	}
}

func TestRunbookOddInput(t *testing.T) {
	long := strings.Repeat("1. step\n", maxRunbookSteps+1)
	for _, tc := range []struct{ name, md, err string }{
		{"empty", "", "is empty"},
		{"blank", " \n\t\n\n", "is empty"},
		{"no steps", "Just some prose.\n\nMore prose.\n", "no steps found"},
		{"only a code block", "```\n1. not a step\n# nor this\n```\n", "no steps found"},
		{"nul byte", "1. a\x00b\n", "NUL byte"},
		{"invalid utf-8", "1. a\xffb\n", "not valid UTF-8"},
		{"too large", "1. " + strings.Repeat("x", maxRunbookBytes) + "\n", "larger than"},
		{"too many steps", long, "has 501 steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseRunbook("r.md", []byte(tc.md)); err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("err = %v, want one with %q", err, tc.err)
			}
		})
	}

	// These are steps, not errors.
	for _, tc := range []struct{ name, md, text string }{
		{"windows line ends and a BOM", "\uFEFF1. one\r\n   more\r\n2. two\r\n", "one\nmore"},
		{"old Mac line ends", "1. one\r2. two\r", "one"},
		{"tabs and trailing spaces", "1. one   \n\tindented\t\n", "one\n\tindented"},
		{"a step that is only a code block", "1.\n   ```sh\n   rm -rf /\n   ```\n", "```sh\nrm -rf /\n```"},
		{"template and shell text", "1. {{.System}} ${HOME} $(id) %s \\n\n", "{{.System}} ${HOME} $(id) %s \\n"},
		{"unterminated fence", "1. a\n   ```\n   2. b\n", "a\n```\n2. b"},
		{"emoji and a control character", "1. ok 🎉 \x1b[31mred\n", "ok 🎉 \x1b[31mred"},
		{"a huge line", "1. " + strings.Repeat("y", 100000) + "\n", strings.Repeat("y", 100000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rb, err := parseRunbook("r.md", []byte(tc.md))
			if err != nil {
				t.Fatal(err)
			}
			if rb.Steps[0].Text != tc.text {
				t.Errorf("text = %q, want %q", rb.Steps[0].Text, tc.text)
			}
			if _, err := generate(t, rb); err != nil {
				t.Error(err)
			}
		})
	}
}

// generate renders rb as an action in a scratch project, and checks that the
// file is gofmt-clean Go with one manual step per runbook step, each text
// intact.
func generate(t *testing.T, rb *runbook) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := newAction(dir, action{System: "app", Resource: "backup", Name: "run", Runbook: rb}); err != nil {
		return "", err
	}
	src := read(t, dir, "app_backup_run_action.go")
	if out, err := format.Source([]byte(src)); err != nil || string(out) != src {
		t.Errorf("not gofmt-clean: %v", err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	i := 0
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || len(lit.Elts) != 2 {
			return true
		}
		if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Manual" {
			return true
		}
		// The instruction's value is its Go string literal, evaluated.
		got := evalString(t, lit.Elts[1].(*ast.KeyValueExpr).Value)
		if i < len(rb.Steps) && got != rb.Steps[i].Text {
			t.Errorf("step %d instruction = %q, want %q", i+1, got, rb.Steps[i].Text)
		}
		i++
		return true
	})
	if i != len(rb.Steps) {
		t.Errorf("%d manual steps, want %d\n%s", i, len(rb.Steps), src)
	}
	return src, nil
}

func evalString(t *testing.T, e ast.Expr) string {
	t.Helper()
	switch e := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			t.Fatal(err)
		}
		return s
	case *ast.BinaryExpr:
		return evalString(t, e.X) + evalString(t, e.Y)
	}
	t.Fatalf("unexpected %T", e)
	return ""
}

func TestRunbookGeneratedSource(t *testing.T) {
	rb, err := parseRunbook("we ird\nname.md", []byte("# Back up the app\n\n1. Stop it with `systemctl stop app`\n2. Copy:\n\n   ```\n   cp a b\n   ```\n"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := generate(t, rb)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"// zoidberg:action app backup run\n",
		`Short: "Back up the app",`,
		"// we ird?name.md, line 3\n",
		"StepName:    \"stop-it-with-systemctl\",\n",
		"Instruction: \"Stop it with `systemctl stop app`\",\n",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("source lacks %q:\n%s", want, src)
		}
	}
	// A text with no backtick reads as a raw string.
	rb, _ = parseRunbook("r.md", []byte("1. Plain text\n"))
	if src, _ := generate(t, rb); !strings.Contains(src, "Instruction: `Plain text`,") {
		t.Errorf("no raw string:\n%s", src)
	}
}

func TestNewFromRunbook(t *testing.T) {
	file := filepath.Join(t.TempDir(), "runbook.md")
	if err := os.WriteFile(file, []byte("1. Do it\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rb, err := readRunbook(file); err != nil || rb.Source != "runbook.md" || len(rb.Steps) != 1 {
		t.Errorf("readRunbook = %+v, %v", rb, err)
	}
	for _, tc := range []struct{ path, err string }{
		{filepath.Join(t.TempDir(), "missing.md"), "no such file"},
		{t.TempDir(), "is not a regular file"},
	} {
		if _, err := readRunbook(tc.path); err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("readRunbook(%s) error = %v, want %q", tc.path, err, tc.err)
		}
	}
	// A refused runbook leaves the project as it was.
	dir := t.TempDir()
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	empty := filepath.Join(t.TempDir(), "empty.md")
	os.WriteFile(empty, nil, 0o644)
	cmd := command()
	cmd.SetArgs([]string{"new", "app", "backup", "run", "--from", empty})
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat("app_backup_run_action.go"); err == nil {
		t.Error("an action file was written")
	}
}

// The runbook's file name can't start a line that looks like a marker.
func TestRunbookFileNameLikeMarker(t *testing.T) {
	rb, err := parseRunbook("zoidberg:action a b c.md", []byte("1. Do it\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := generate(t, rb); err != nil {
		t.Error(err)
	}
}

func TestPlural(t *testing.T) {
	if plural(1, "manual step") != "1 manual step" || plural(4, "manual step") != "4 manual steps" {
		t.Error(plural(1, "manual step"), plural(4, "manual step"))
	}
}

// A line of a runbook that looks like an action marker must not become one.
func TestRunbookMarkerLine(t *testing.T) {
	rb, err := parseRunbook("r.md", []byte("1. Look at:\n// zoidberg:action evil x y\n2. Go on\n"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := generate(t, rb)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for l := range strings.SplitSeq(src, "\n") {
		if strings.HasPrefix(l, marker) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d marker lines, want 1:\n%s", n, src)
	}
}

// The from-a-runbook guide's runbook and run must stay true: the console block names every
// step of the runbook shown above it, with its text.
func TestReadmeRunbookExample(t *testing.T) {
	b, err := os.ReadFile("../../docs/guides/from-a-runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)
	_, rest, _ := strings.Cut(readme, "````markdown\n")
	md, rest, _ := strings.Cut(rest, "\n````")
	_, console, _ := strings.Cut(rest, "$ zoidberg new db orders restore --from restore-orders.md")
	console, _, _ = strings.Cut(console, "\n```")
	rb, err := parseRunbook("restore-orders.md", []byte(md))
	if err != nil || len(rb.Steps) == 0 {
		t.Fatalf("from-a-runbook guide runbook: %v", err)
	}
	if !strings.Contains(console, "with "+plural(len(rb.Steps), "manual step")+" from restore-orders.md") {
		t.Errorf("the from-a-runbook guide says another number of steps than %d", len(rb.Steps))
	}
	// Every step the page's runs confirm is a step of the runbook.
	names := map[string]bool{}
	for _, s := range rb.Steps {
		names[s.Name] = true
	}
	for l := range strings.SplitSeq(readme, "\n") {
		if name, ok := strings.CutPrefix(l, "confirmed   "); ok && !names[name] {
			t.Errorf("the from-a-runbook guide confirms %q, which is not a step of its runbook", name)
		}
	}
	for _, s := range rb.Steps {
		if !strings.Contains(console, "asking      "+s.Name+"\n") {
			t.Errorf("the from-a-runbook guide run doesn't ask %s", s.Name)
		}
		for l := range strings.SplitSeq(s.Text, "\n") {
			if l != "" && !strings.Contains(console, "\n    "+l+"\n") {
				t.Errorf("the from-a-runbook guide run doesn't show %q", l)
			}
		}
	}
}
