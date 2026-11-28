package cli

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

var reportT = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

// rl is an audit line at a number of seconds after reportT.
func rl(sec int, id, rest string) string {
	return fmt.Sprintf(`{"time":%q,"run_id":%q,%s}`, reportT.Add(time.Duration(sec)*time.Second).Format(time.RFC3339), id, rest)
}

// reportHistory writes the audit logs the report tests read: two runs of
// s r deploy (with a gate, and a refused step in a third), and a run of
// s r restore on target prod from before the logs said which steps were
// gates.
func reportHistory(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	const day = 86400
	writeLog(t, base, "s/r/deploy", reportT.Add(400000*time.Second),
		rl(0, "r1", `"run":"start","user":"ann"`),
		rl(10, "r1", `"step":"build","result":"applied"`),
		rl(70, "r1", `"step":"approve","result":"confirmed","user":"ann","kind":"manual"`),
		rl(75, "r1", `"step":"go-live","result":"confirmed","user":"ann","kind":"gate"`),
		rl(195, "r1", `"step":"announce","result":"confirmed","user":"ann","kind":"manual"`),
		rl(196, "r1", `"run":"end","result":"ok"`),

		rl(day, "r2", `"run":"start","user":"bob"`),
		rl(day+30, "r2", `"step":"approve","result":"confirmed","user":"bob","kind":"manual"`),
		rl(day+31, "r2", `"step":"go-live","result":"confirmed","user":"bob","kind":"gate","yes":true`),
		rl(day+151, "r2", `"step":"announce","result":"confirmed","user":"bob","kind":"manual"`),
		rl(day+152, "r2", `"run":"end","result":"ok"`),

		rl(300000, "r4", `"run":"start","user":"ann"`),
		rl(300050, "r4", `"step":"approve","result":"refused","user":"ann","kind":"manual"`),
		rl(300051, "r4", `"run":"end","result":"failed"`))
	writeLog(t, base, "s/r/restore/target-prod", reportT.Add(200602*time.Second),
		rl(200000, "r3", `"run":"start","user":"ann","target":"prod"`),
		rl(200600, "r3", `"step":"page","result":"confirmed","user":"ann","target":"prod"`),
		rl(200601, "r3", `"step":"legacy-gate","result":"confirmed","user":"ann","yes":true`),
		rl(200602, "r3", `"run":"end","result":"ok"`))
	return base
}

func report(t *testing.T, base string, args ...string) ([]ReportRow, string) {
	t.Helper()
	no := false
	out, errOut, err := history(t, base, &no, append([]string{"runs", "report", "--output", "json"}, args...)...)
	if err != nil {
		t.Fatalf("runs report %v: %v\n%s", args, err, errOut)
	}
	var rows []ReportRow
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var r ReportRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		rows = append(rows, r)
	}
	return rows, errOut
}

func brief(rows []ReportRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s/%s runs=%d n=%d total=%.0f typical=%.0f longest=%.0f", r.Action, r.Step, r.Runs, r.Confirmed, r.TotalSeconds, r.TypicalSeconds, r.LongestSeconds))
	}
	return out
}

func TestReportRanking(t *testing.T) {
	base := reportHistory(t)
	rows, errOut := report(t, base, "--since", "all")
	want := []string{
		"s r restore/page runs=1 n=1 total=600 typical=600 longest=600",
		"s r deploy/announce runs=2 n=2 total=240 typical=120 longest=120",
		"s r deploy/approve runs=2 n=2 total=90 typical=45 longest=60",
	}
	if got := brief(rows); !slices.Equal(got, want) {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Gates, by their kind or by --yes, are left out; a refused step isn't a
	// confirmation.
	for _, r := range rows {
		if r.Step == "go-live" || r.Step == "legacy-gate" {
			t.Errorf("%s is a gate", r.Step)
		}
	}
	if a := rows[1]; a.Users[0] != (ReportUser{"ann", 1}) || a.Users[1] != (ReportUser{"bob", 1}) {
		t.Errorf("users = %v", a.Users)
	}
	if !rows[0].First.Equal(reportT.Add(200600*time.Second)) || !rows[0].Last.Equal(rows[0].First) {
		t.Errorf("first/last = %v %v", rows[0].First, rows[0].Last)
	}
	// The log from before kinds were written is read as manual steps, and
	// the report says so; the ones that say their kind don't need to.
	if !rows[0].AssumedManual || rows[1].AssumedManual || !strings.Contains(errOut, "1 of these steps") {
		t.Errorf("assumed = %v %v, stderr %q", rows[0].AssumedManual, rows[1].AssumedManual, errOut)
	}
	if _, errOut := report(t, base, "--since", "all", "--action", "s r deploy"); errOut != "" {
		t.Errorf("a note about logs the filter left out: %q", errOut)
	}
}

func TestReportWindowsAndFilters(t *testing.T) {
	base := reportHistory(t)
	at := func(sec int) string { return reportT.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"until the second day", []string{"--since", "all", "--until", at(86400)}, []string{
			"s r deploy/announce runs=1 n=1 total=120 typical=120 longest=120",
			"s r deploy/approve runs=1 n=1 total=60 typical=60 longest=60"}},
		// since falls inside run r2, after its start line: its approve is in
		// the window and is still timed from the start.
		{"inside a run", []string{"--since", at(86420), "--until", at(100000)}, []string{
			"s r deploy/announce runs=1 n=1 total=120 typical=120 longest=120",
			"s r deploy/approve runs=1 n=1 total=30 typical=30 longest=30"}},
		{"only the last run", []string{"--since", at(190000)}, []string{
			"s r restore/page runs=1 n=1 total=600 typical=600 longest=600"}},
		{"empty window", []string{"--since", at(250000), "--until", at(299000)}, nil},
		{"action", []string{"--since", "all", "--action", "s r deploy"}, []string{
			"s r deploy/announce runs=2 n=2 total=240 typical=120 longest=120",
			"s r deploy/approve runs=2 n=2 total=90 typical=45 longest=60"}},
		{"system", []string{"--since", "all", "--action", "s r restore"}, []string{
			"s r restore/page runs=1 n=1 total=600 typical=600 longest=600"}},
		{"target", []string{"--since", "all", "--target", "prod"}, []string{
			"s r restore/page runs=1 n=1 total=600 typical=600 longest=600"}},
		{"limit", []string{"--since", "all", "--limit", "1"}, []string{
			"s r restore/page runs=1 n=1 total=600 typical=600 longest=600"}},
	} {
		rows, _ := report(t, base, c.args...)
		if got := brief(rows); !slices.Equal(got, c.want) {
			t.Errorf("%s: rows:\n%s\nwant:\n%s", c.name, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
	// A start given as how long ago counts back from --until.
	rows, _ := report(t, base, "--until", at(90000))
	if got := brief(rows); len(got) != 2 || !strings.HasPrefix(got[0], "s r deploy/announce runs=2") {
		t.Errorf("--until alone: %v", got)
	}
	// The default window is the last 30 days: these runs are older.
	if rows, _ := report(t, base); len(rows) != 0 {
		t.Errorf("default window: %v", brief(rows))
	}
}

func TestReportText(t *testing.T) {
	base := reportHistory(t)
	no := false
	out, errOut, err := history(t, base, &no, "runs", "report", "--since", "all")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("report:\n%s", out)
	}
	for i, want := range [][]string{
		{"ACTION", "STEP", "RUNS", "TOTAL", "TYPICAL", "LONGEST", "CONFIRMED BY"},
		{"s r restore", "page", "1", "10m0s", "10m0s", "10m0s", "ann (1)"},
		{"s r deploy", "announce", "2", "4m0s", "2m0s", "2m0s", "ann (1), bob (1)"},
		{"s r deploy", "approve", "2", "1m30s", "45s", "1m0s"},
	} {
		if got := strings.Join(strings.Fields(lines[i]), " "); !strings.HasPrefix(got, strings.Join(want, " ")) {
			t.Errorf("line %d = %q, want it to start %q", i, got, strings.Join(want, " "))
		}
	}
	if !strings.Contains(errOut, "note:") {
		t.Errorf("stderr = %q", errOut)
	}
	// Nothing to report says so.
	out, _, _ = history(t, base, &no, "runs", "report")
	if strings.TrimSpace(out) != "no manual steps confirmed in this time" {
		t.Errorf("empty report:\n%s", out)
	}
}

func TestReportRefusesBadFlags(t *testing.T) {
	base := reportHistory(t)
	no := false
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--since", "yesterday"}, `--since: "yesterday" is not a time`},
		{[]string{"--until", "x"}, `--until: "x" is not a time`},
		{[]string{"--since", "2026-03-02", "--until", "2026-03-01"}, "is not before"},
		{[]string{"--output", "xml"}, "--output must be text or json"},
	} {
		_, _, err := history(t, base, &no, append([]string{"runs", "report"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) || ExitCode(err) != ExitUsage {
			t.Errorf("%v: err = %v, code %d", c.args, err, ExitCode(err))
		}
	}
}

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.Local)
	for in, want := range map[string]time.Time{
		"now":                  now,
		"all":                  {},
		"30d":                  now.AddDate(0, 0, -30),
		"2w":                   now.AddDate(0, 0, -14),
		"36h":                  now.Add(-36 * time.Hour),
		"2026-03-01":           time.Date(2026, 3, 1, 0, 0, 0, 0, time.Local),
		"2026-03-01T10:00:00Z": time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC),
	} {
		if got, err := parseWhen(in, now); err != nil || !got.Equal(want) {
			t.Errorf("parseWhen(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-3d", "3 days", "2026-13-01", "d"} {
		if _, err := parseWhen(bad, now); err == nil {
			t.Errorf("parseWhen(%q) succeeded", bad)
		}
	}
}

func TestTimeText(t *testing.T) {
	for in, want := range map[float64]string{0: "0s", 0.4: "0s", 45: "45s", 90: "1m30s", 3600 * 2.25: "2h15m0s", 3*86400 + 40: "72h1m0s"} {
		if got := timeText(in); got != want {
			t.Errorf("timeText(%v) = %q, want %q", in, got, want)
		}
	}
}

// The report reads what the engine writes: a manual step confirmed at the
// prompt is in it, a gate passed by --yes or at the prompt isn't, and a
// step whose check says done never asked.
func TestReportFromRealRuns(t *testing.T) {
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "ship",
		Steps: []engine.Step{
			&engine.Manual{StepName: "tell-ops", Instruction: "Tell ops."},
			&engine.Gate{StepName: "go-live"},
			&engine.Manual{StepName: "already", Instruction: "Done already.", Done: func(context.Context, *engine.Env) (bool, error) { return true, nil }},
		},
	}}}}}}
	base := t.TempDir()
	for _, c := range []struct {
		in   string
		args []string
	}{{"yes\n", []string{"--yes"}}, {"yes\nyes\n", nil}} {
		if _, _, err := execute(t.Context(), base, systems, strings.NewReader(c.in), append([]string{"s", "r", "ship"}, c.args...)...); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, err := execute(t.Context(), base, systems, strings.NewReader(""), "runs", "report", "--output", "json")
	if err != nil || errOut != "" {
		t.Fatalf("%v\n%s", err, errOut)
	}
	var rows []ReportRow
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var r ReportRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	if len(rows) != 1 || rows[0].Step != "tell-ops" || rows[0].Runs != 2 || rows[0].Action != "s r ship" ||
		rows[0].Users[0].User != operatorName() || rows[0].AssumedManual {
		t.Errorf("rows = %+v", rows)
	}
}

// A large history is read only as far as the window reaches: the log is read
// from its end and stops at the first run before it.
func TestReportLargeHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 100,000 runs")
	}
	base := t.TempDir()
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var lines []string
	for i := range 100_000 {
		at := first.Add(time.Duration(i) * time.Minute)
		id := fmt.Sprintf("run-%06d", i)
		line := func(s int, rest string) string {
			return fmt.Sprintf(`{"time":%q,"run_id":%q,%s}`, at.Add(time.Duration(s)*time.Second).Format(time.RFC3339), id, rest)
		}
		lines = append(lines, line(0, `"run":"start","user":"ops"`), line(5, `"step":"check","result":"confirmed","user":"ops","kind":"manual"`), line(6, `"run":"end","result":"ok"`))
	}
	last := first.Add(99_999*time.Minute + 6*time.Second)
	writeLog(t, base, "s/r/a", last, lines...)
	// A second log, long finished: not even opened for the window.
	writeLog(t, base, "s/r/old", first, lines[:3]...)

	since := first.Add(99_000*time.Minute + 3*time.Second) // inside run 99000
	no := false
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	began := time.Now()
	out, _, err := history(t, base, &no, "runs", "report", "--output", "json", "--since", since.Format(time.RFC3339))
	took := time.Since(began)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	var row ReportRow
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &row); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if row.Action != "s r a" || row.Confirmed != 1000 || row.TotalSeconds != 5000 {
		t.Errorf("row = %+v, want 1000 confirmations of 5s", row)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("100,000 runs: reported the last 1,000 in %v, allocating %d KiB", took, allocated>>10)
	if took > 2*time.Second {
		t.Errorf("report took %v", took)
	}
	if allocated > 32<<20 {
		t.Errorf("report allocated %d MiB", allocated>>20)
	}
}

// readmeHistory writes the log behind the table in getting-started.md: nine runs of
// db orders restore, each confirming four steps after the waits below.
func readmeHistory(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	steps := []struct {
		name  string
		waits [9]int // seconds, by run
	}{
		{"page-the-on-call", [9]int{60, 70, 80, 90, 100, 110, 120, 130, 140}},
		{"stop-the-writers", [9]int{150, 180, 200, 210, 220, 240, 260, 280, 300}},
		{"restore-the-latest-snapshot", [9]int{900, 1200, 1500, 1500, 1800, 1800, 2100, 2400, 2400}},
		{"confirm-the-row-count", [9]int{60, 90, 100, 110, 120, 130, 140, 150, 180}},
	}
	users := []string{"ana", "ben", "ana", "carl"}
	var lines []string
	for i := range 9 {
		id, user, at := fmt.Sprintf("run-%d", i), users[i%4], i*3*86400
		lines = append(lines, rl(at, id, `"run":"start","user":"`+user+`"`))
		for _, s := range steps {
			at += s.waits[i]
			who := user
			if s.name == "confirm-the-row-count" {
				who = "carl"
			}
			lines = append(lines, rl(at, id, `"step":"`+s.name+`","result":"confirmed","user":"`+who+`","kind":"manual"`))
		}
		lines = append(lines, rl(at+1, id, `"run":"end","result":"ok"`))
	}
	writeLog(t, base, "db/orders/restore", reportT.Add(30*86400*time.Second), lines...)
	return base
}

// The table in getting-started.md is what the report prints for that log.
func TestReadmeReportExample(t *testing.T) {
	b, err := os.ReadFile("../docs/getting-started.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "$ ops runs report\n")
	if !ok {
		t.Fatal("getting-started.md has no runs report example")
	}
	table, _, _ := strings.Cut(rest, "```")
	no := false
	out, _, err := history(t, readmeHistory(t), &no, "runs", "report", "--since", "all")
	if err != nil {
		t.Fatal(err)
	}
	norm := func(s string) []string {
		var lines []string
		for l := range strings.SplitSeq(strings.TrimSpace(s), "\n") {
			lines = append(lines, strings.Join(strings.Fields(l), " "))
		}
		return lines
	}
	if got, want := norm(out), norm(table); !slices.Equal(got, want) {
		t.Errorf("the report prints\n%s\nbut getting-started.md shows\n%s", out, table)
	}
}
