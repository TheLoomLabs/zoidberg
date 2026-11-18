package cli

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// historySystems has s r ok, which succeeds, and s r flaky --n, whose
// second step fails while fail is set.
func historySystems(fail *bool) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "ok", Steps: []engine.Step{&fakeStep{name: "one"}}},
		{
			Name:   "flaky",
			Params: []Param{{Name: "n", Default: "1"}, {Name: "host"}},
			Build: func(Values) ([]engine.Step, error) {
				var err error
				if *fail {
					err = errors.New("boom")
				}
				return []engine.Step{&fakeStep{name: "first"}, &fakeStep{name: "second", applyErr: err}}, nil
			},
		},
	}}}}}
}

// history runs the tool with args against the state in dir and returns
// stdout and stderr.
func history(t *testing.T, dir string, fail *bool, args ...string) (string, string, error) {
	t.Helper()
	return execute(t.Context(), dir, historySystems(fail), strings.NewReader(""), args...)
}

// makeHistory makes three runs in dir: ok, flaky --n 2 that fails, and a
// flaky run on target prod that fails and is resumed to success.
func makeHistory(t *testing.T, dir, cfg string) {
	t.Helper()
	fail := false
	for _, args := range [][]string{
		{"s", "r", "ok"},
		{"s", "r", "flaky", "--n", "2"},
		{"--config", cfg, "--target", "prod", "s", "r", "flaky"},
		{"--config", cfg, "--target", "prod", "s", "r", "flaky", "--resume"},
	} {
		fail = args[len(args)-1] != "--resume" && args[len(args)-1] != "ok"
		history(t, dir, &fail, args...)
	}
}

func historyConfig(t *testing.T) string {
	return writeConfig(t, `{"targets": {"prod": {"settings": {"host": "db.prod"}}}}`)
}

func TestRunsList(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	makeHistory(t, dir, historyConfig(t))
	no := false
	out, errOut, err := history(t, dir, &no, "runs")
	if err != nil || errOut != "" {
		t.Fatalf("%v\n%s", err, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("runs:\n%s", out)
	}
	for i, want := range [][]string{
		{"STARTED", "ACTION", "TARGET", "RESULT", "USER", "RUN", "VALUES"},
		{"s r flaky", "prod", "ok", operatorName(), "host=db.prod n=1"},
		{"s r flaky", "-", "failed at second", "n=2"},
		{"s r ok", "-", "ok"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d lacks %q:\n%s", i, w, out)
			}
		}
	}

	tests := []struct {
		args []string
		want []string // the actions listed, newest first, with the result
	}{
		{[]string{"--action", "s r flaky"}, []string{"s r flaky:ok", "s r flaky:failed"}},
		{[]string{"--action", "s r"}, []string{"s r flaky:ok", "s r flaky:failed", "s r ok:ok"}},
		{[]string{"--action", "s r fl"}, nil},
		{[]string{"--target", "prod"}, []string{"s r flaky:ok"}},
		{[]string{"--result", "failed"}, []string{"s r flaky:failed"}},
		{[]string{"--limit", "1"}, []string{"s r flaky:ok"}},
	}
	for _, tt := range tests {
		out, _, err := history(t, dir, &no, append([]string{"runs", "--output", "json"}, tt.args...)...)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range jsonRuns(t, out) {
			got = append(got, r.Action+":"+r.Result)
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("runs %s: %v, want %v", tt.args, got, tt.want)
		}
	}
}

// operatorName is the OS user, as the audit log records it.
func operatorName() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}

func jsonRuns(t *testing.T, out string) []runInfo {
	t.Helper()
	var runs []runInfo
	for line := range strings.Lines(out) {
		var r runInfo
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		runs = append(runs, r)
	}
	return runs
}

func TestRunsShow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	cfg := historyConfig(t)
	makeHistory(t, dir, cfg)
	fail := true
	// A failed run on prod that is not resumed yet.
	history(t, dir, &fail, "--config", cfg, "--target", "prod", "s", "r", "flaky", "--n", "3")
	no := false
	out, _, _ := history(t, dir, &no, "runs", "--output", "json")
	runs := jsonRuns(t, out)
	failedProd, resumedProd, failed := runs[0], runs[1], runs[2]

	out, _, err := history(t, dir, &no, "--config", cfg, "runs", "show", failedProd.ID[:6])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"run      " + failedProd.ID + "\n", "action   s r flaky\n", "target   prod\n", "values   host=db.prod n=3\n",
		"result   failed at second\n", "  started     by ", "applied     first\n", "failed      second: boom\n", "ended       failed\n",
		// host comes from the target, which refuses it as a flag.
		"continue it with: tool --state-dir " + dir + " --config " + cfg + " --target prod s r flaky --n=3 --resume\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}

	out, _, _ = history(t, dir, &no, "runs", "show", resumedProd.ID)
	for _, want := range []string{"resumed     by ", "resumed     first\n", "applied     second\n", "ended       ok\n", "result   ok\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("show of a resumed run lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "continue it") {
		t.Errorf("a finished run has a resume hint:\n%s", out)
	}

	// The failed run without a target: the next run of the same values
	// replaced its state, so it can't be continued.
	if !failed.Resumable {
		t.Errorf("run %s isn't resumable", failed.ID)
	}
	history(t, dir, &no, "s", "r", "flaky", "--n", "2")
	out, _, _ = history(t, dir, &no, "runs", "show", failed.ID, "--output", "json")
	var r runInfo
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.Resumable || r.Result != "failed" || len(r.Lines) != 4 || r.Lines[2].Error != "boom" {
		t.Errorf("show --output json: %+v", r)
	}

	for _, id := range []string{"zzz", ""} {
		_, _, err := history(t, dir, &no, "runs", "show", id)
		if ExitCode(err) != ExitUsage {
			t.Errorf("show %q: %v", id, err)
		}
	}
}

// writeAudit writes lines to the audit log of action in dir.
func writeAudit(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, "s", "r", "old", "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunsOldAndCorruptAudit(t *testing.T) {
	dir := t.TempDir()
	path := writeAudit(t, dir,
		// Runs from before start and end lines: one failed, one not.
		`{"time":"2026-01-01T10:00:00Z","run_id":"old-failed","step":"a","result":"applied"}`,
		`{"time":"2026-01-01T10:00:01Z","run_id":"old-failed","step":"b","result":"failed","error":"boom"}`,
		`{"time":"2026-01-02T10:00:00Z","run_id":"old-ok","step":"a","result":"applied","params":{"n":"1"}}`,
		`not json`,
		`{"time":"2026-01-03T10:00:00Z","step":"a"}`,
		`{"time":"2026-01-04T10:00:00Z","run_id":"long","step":"a","result":"failed","error":"`+strings.Repeat("x", 200_000)+`"}`,
		// Killed after starting: no end line.
		`{"time":"2026-01-05T10:00:00Z","run_id":"killed","run":"start","user":"ops"}`,
		`{"time":"2026-01-05T10:00:01Z","run_id":"killed","step":"a","result":"applied"}`,
		`{"time":"2026-01-06T10:00:00Z","run_id":"new","future":"field","run":"start"}`,
	)
	no := false
	out, errOut, err := history(t, dir, &no, "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{4, 5} {
		if want := fmt.Sprintf("warning: %s:%d: skipped a line that isn't an audit record\n", path, n); !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	var got []string
	for _, r := range jsonRuns(t, out) {
		got = append(got, fmt.Sprintf("%s:%s:%s:%s", r.ID, r.Result, r.FailedStep, r.User))
	}
	want := "new:unfinished::,killed:unfinished::ops,long:failed:a:,old-ok:::,old-failed:failed:b:"
	if strings.Join(got, ",") != want {
		t.Errorf("runs:\n%s\nwant:\n%s", strings.Join(got, ","), want)
	}
	out, _, err = history(t, dir, &no, "runs")
	if err != nil || !strings.Contains(out, "s r old  -       -  ") {
		t.Errorf("text with blank fields: %v\n%s", err, out)
	}
}

func TestRunsEmpty(t *testing.T) {
	no := false
	out, _, err := history(t, filepath.Join(t.TempDir(), "none"), &no, "runs")
	if err != nil || out != "no runs\n" {
		t.Errorf("%q, %v", out, err)
	}
}

// TestRunsTiming lists a history of 3000 runs, 7 audit lines each, over 30
// actions' directories.
func TestRunsTiming(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for a := range 30 {
		var b bytes.Buffer
		for r := range 100 {
			at := start.Add(time.Duration(a*100+r) * time.Minute)
			id := fmt.Sprintf("run-%02d-%03d", a, r)
			line := func(extra string, sec int) {
				fmt.Fprintf(&b, `{"time":%q,"run_id":%q,"params":{"version":"1.%d.0"},%s}`+"\n", at.Add(time.Duration(sec)*time.Second).Format(time.RFC3339), id, r, extra)
			}
			line(`"run":"start","user":"ops"`, 0)
			for s := range 5 {
				line(fmt.Sprintf(`"step":"step-%d","result":"applied"`, s), s+1)
			}
			line(`"run":"end","result":"ok"`, 6)
		}
		path := filepath.Join(dir, "s", "r", fmt.Sprintf("a%02d", a), "abc", "audit.jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	no := false
	began := time.Now()
	out, _, err := history(t, dir, &no, "runs", "--limit", "0", "--output", "json")
	took := time.Since(began)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "\n"); n != 3000 {
		t.Errorf("%d runs listed, want 3000", n)
	}
	t.Logf("listed 3000 runs (21000 audit lines) in %v", took)
	if took > 5*time.Second {
		t.Errorf("listing took %v", took)
	}
}

// shellWords splits a command line that shellQuote wrote.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var w strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quoted && c == '\'':
			quoted = false
		case quoted:
			w.WriteByte(c)
		case c == '\'':
			quoted, inWord = true, true
		case c == '\\':
			i++
			w.WriteByte(line[i])
		case c == ' ':
			if inWord {
				words = append(words, w.String())
				w.Reset()
			}
			inWord = false
		default:
			w.WriteByte(c)
			inWord = true
		}
	}
	if quoted {
		t.Fatalf("unclosed quote in %q", line)
	}
	if inWord {
		words = append(words, w.String())
	}
	return words
}

// TestResumeHintRuns runs the hint runs show prints, for each kind of
// parameter: it must parse and continue the run.
func TestResumeHintRuns(t *testing.T) {
	fail := true
	var built Values
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a",
		Params: []Param{
			{Name: "force", Type: Bool},
			{Name: "on", Type: Bool, Default: "true"},
			{Name: "count", Type: Int, Default: "1"},
			{Name: "env", Choices: []string{"dev", "prod"}},
			{Name: "note", Default: "x"},
			{Name: "msg"},
			{Name: "plain"},
		},
		Build: func(v Values) ([]engine.Step, error) {
			built = v
			var err error
			if fail {
				err = errors.New("boom")
			}
			return []engine.Step{&fakeStep{name: "one"}, &fakeStep{name: "two", applyErr: err}}, nil
		},
	}}}}}}
	tests := [][]string{
		{"--force", "--on=false", "--count", "-3", "--env", "prod", "--note=", "--msg", "-x 'it's'"},
		{"--count", "5"},
	}
	for _, args := range tests {
		dir := t.TempDir()
		fail = true
		if _, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), append([]string{"s", "r", "a"}, args...)...); err == nil {
			t.Fatal("want a failure")
		}
		want := built
		out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", "-")
		if err == nil {
			t.Fatalf("show - matched: %s", out)
		}
		out, _, _ = execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "--output", "json")
		id := jsonRuns(t, out)[0].ID
		out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", id)
		if err != nil {
			t.Fatal(err)
		}
		_, hint, ok := strings.Cut(out, "continue it with: ")
		if !ok {
			t.Fatalf("no hint:\n%s", out)
		}
		words := shellWords(t, strings.TrimSpace(hint))
		if words[0] != "tool" {
			t.Fatalf("hint %q", hint)
		}
		fail = false
		if out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), words[1:]...); err != nil || !strings.Contains(out, "resumed     one") {
			t.Errorf("hint %s: %v\n%s", hint, err, out)
		}
		if built.String() != want.String() {
			t.Errorf("hint %s: Build got %v, want %v", hint, built, want)
		}
	}
}

// An audit log or a directory that can't be read hides only its own runs,
// with a warning; the rest still list.
func TestRunsUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions that apply to the test")
	}
	// The state lives in the home directory, which warnings write as ~.
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "state")
	no := false
	history(t, dir, &no, "s", "r", "ok")
	history(t, dir, &no, "s", "r", "flaky", "--n", "2")
	file := filepath.Join(dir, "s", "r", "ok", "audit.jsonl")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	flaky := filepath.Join(dir, "s", "r", "flaky")
	subdirs, _ := os.ReadDir(flaky)
	locked := filepath.Join(flaky, subdirs[0].Name())
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	history(t, dir, &no, "s", "r", "flaky", "--n", "3")

	out, errOut, err := history(t, dir, &no, "runs", "--output", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	runs := jsonRuns(t, out)
	if len(runs) != 1 || runs[0].Params["n"] != "3" {
		t.Errorf("runs: %+v", runs)
	}
	tilde := func(p string) string { return "~" + strings.TrimPrefix(p, home) }
	for _, want := range []string{"warning: open " + tilde(file) + ": permission denied; its runs aren't listed\n", "warning: open " + tilde(locked) + ": permission denied; its runs aren't listed\n"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if _, _, err := history(t, dir, &no, "runs", "show", runs[0].ID); err != nil {
		t.Errorf("show: %v", err)
	}
}

// Text from the audit log reaches the terminal without its control
// characters: a stored error or value can't move the cursor, change
// colours or set the window title. JSON keeps it exact.
func TestRunsEscapeControlCharacters(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s", "r", "flaky", "abc", "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	evil := "\x1b]0;pwned\x07\x1b[31mred\x1b[2J"
	line := func(extra string) string {
		params, _ := json.Marshal(map[string]string{"n": "1", "host": "h\x1b[1A"})
		return `{"time":"2026-01-01T10:00:00Z","run_id":"esc","params":` + string(params) + `,` + extra + "}\n"
	}
	msg, _ := json.Marshal(evil)
	audit := line(`"run":"start","user":"ops\u001b[0m"`) + line(`"step":"first","result":"failed","error":`+string(msg)) + line(`"run":"end","result":"failed"`)
	if err := os.WriteFile(path, []byte(audit), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "state.json"), []byte(`{"run_id":"esc","completed":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	no := false
	for _, args := range [][]string{{"runs"}, {"runs", "show", "esc"}} {
		out, _, err := history(t, dir, &no, args...)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(out, "\x1b\x07") {
			t.Errorf("%s prints control characters:\n%q", args, out)
		}
		for _, want := range []string{`h\x1b[1A`, `ops\x1b[0m`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %s:\n%s", args, want, out)
			}
		}
	}
	out, _, _ := history(t, dir, &no, "runs", "show", "esc")
	for _, want := range []string{`failed      first: \x1b]0;pwned\x07\x1b[31mred\x1b[2J`, `$'--host=h\x1b[1A'`} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %s:\n%s", want, out)
		}
	}
	out, _, _ = history(t, dir, &no, "runs", "show", "esc", "--output", "json")
	var r runInfo
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.Error != evil || r.Params["host"] != "h\x1b[1A" {
		t.Errorf("JSON isn't exact: %q, %q", r.Error, r.Params["host"])
	}
}

func TestShellQuoteControlCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"plain":           "plain",
		"it's":            `'it'\''s'`,
		"a\x1bb":          `$'a\x1bb'`,
		"c1 \u009b31m":    `$'c1 \xc2\x9b31m'`,
		"it's\n\"x\"\\ ✓": `$'it\'s\n"x"\\ ✓'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// A log removed between being found and being read, as runs clean removes
// one, has no runs, and runs doesn't warn that its runs are missing. A
// dangling link stands in for it here.
func TestRunsLogRemovedWhileListing(t *testing.T) {
	base := t.TempDir()
	historyLog(t, base, "s/r/a", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), ids("a", 3), nil)
	gone := filepath.Join(base, "s/r/b/audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(gone), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "nowhere"), gone); err != nil {
		t.Fatal(err)
	}
	no := false
	for _, limit := range []string{"0", "2"} {
		out, errOut, err := history(t, base, &no, "runs", "--limit", limit, "--output", "json")
		if err != nil {
			t.Fatal(err)
		}
		if errOut != "" {
			t.Errorf("--limit %s warns: %s", limit, errOut)
		}
		if got := runIDs(t, out); len(got) == 0 || got[0] != "a-002" {
			t.Errorf("--limit %s lists %v", limit, got)
		}
	}
}
