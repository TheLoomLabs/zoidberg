package cli

import (
	"encoding/csv"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

const exportTargets = `{"targets": {"dev": {"settings": {"host": "db.dev"}}, "prod": {"settings": {"host": "db.prod"}}}}`

// exportRows runs `runs export` and reads its CSV, with the header as the first row.
func exportRows(t *testing.T, dir, cfg string, rt *reasonTool, args ...string) (rows [][]string, raw, errOut string) {
	t.Helper()
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "runs", "export"}, args...)...)
	if err != nil {
		t.Fatalf("runs export %v: %v\n%s", args, err, errOut)
	}
	rows, err = csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil {
		t.Fatalf("not CSV: %v\n%s", err, out)
	}
	return rows, out, errOut
}

// col is the cell of the column named in a row of the CSV.
func col(t *testing.T, header, row []string, name string) string {
	t.Helper()
	for i, h := range header {
		if h == name {
			return row[i]
		}
	}
	t.Fatalf("no column %q in %v", name, header)
	return ""
}

// A period's runs in a CSV: a header, one row for each run, the people and the tickets of every invocation, UTC
// times; a refusal is a row; a value that begins like a formula is text.
func TestExportCSV(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	clock := newRecClock(t)
	dir, rt := t.TempDir(), newReasonTool()
	cfg := writeConfig(t, exportTargets)
	run := func(who string, args ...string) error {
		as(t, who)
		asUser(t, who)
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "dev", "s", "r", "deploy"}, args...)...)
		return err
	}
	rt.second.applyErr = errors.New("boom")
	if err := run("alice", "--change", "CHG-1", "--reason", "=HYPERLINK(\"http://x\")"); ExitCode(err) != ExitFailed {
		t.Fatal(err)
	}
	clock.take(2 * time.Hour)()
	rt.second.applyErr = nil
	if err := run("bob", "--resume", "--change", "CHG-2", "--reason", "after the fix"); err != nil {
		t.Fatal(err)
	}
	rows, raw, errOut := exportRows(t, dir, cfg, rt, "--since", "2026-12-01T00:00:00Z", "--until", "2026-12-31T00:00:00Z")
	if len(rows) != 2 {
		t.Fatalf("%d rows:\n%s", len(rows), raw)
	}
	if strings.Join(rows[0], ",") != strings.Join(exportColumns, ",") {
		t.Errorf("header %v", rows[0])
	}
	r, h := rows[1], rows[0]
	for name, want := range map[string]string{
		"action": "s r deploy", "target": "dev", "run_by": "alice; bob", "started": "2026-12-10T09:00:00Z", "ended": "2026-12-10T11:00:00Z",
		"result": "ok", "change": "CHG-1; CHG-2", "reason": "'=HYPERLINK(\"http://x\")", "standard": "", "plan_id": "", "confirmed_by": "",
	} {
		if got := col(t, h, r, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !strings.Contains(raw, "\r\n") || strings.Contains(strings.ReplaceAll(raw, "\r\n", ""), "\n") {
		t.Errorf("line ends aren't CRLF (RFC 4180): %q", raw)
	}
	if !strings.Contains(errOut, "runs with a record from 2026-12-01 00:00:00 UTC up to 2026-12-31 00:00:00 UTC (not included)") {
		t.Errorf("stderr: %q", errOut)
	}
}

// A run is in the period when any record of it is; the end is not included.
func TestExportPeriod(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	clock := newRecClock(t)
	clock.at = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	dir, rt := t.TempDir(), newReasonTool()
	cfg := writeConfig(t, exportTargets)
	run := func(target string, args ...string) error {
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", target, "s", "r", "deploy"}, args...)...)
		return err
	}
	rt.second.applyErr = errors.New("boom")
	if err := run("dev"); ExitCode(err) != ExitFailed { // 30 September: fails at its second step
		t.Fatal(err)
	}
	clock.at = time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	rt.second.applyErr = nil
	if err := run("dev", "--resume"); err != nil { // 2 October: the change is made
		t.Fatal(err)
	}
	rt.first.done, rt.second.done = false, false
	if err := run("prod"); err != nil { // another run, wholly in October
		t.Fatal(err)
	}
	ids := func(args ...string) string {
		rows, _, _ := exportRows(t, dir, cfg, rt, args...)
		var out []string
		for _, r := range rows[1:] {
			out = append(out, col(t, rows[0], r, "target"))
		}
		slicesSort(out)
		return strings.Join(out, ",")
	}
	for _, tc := range []struct {
		since, until, want string
	}{
		{"2026-10-01T00:00:00Z", "2027-01-01T00:00:00Z", "dev,prod"}, // the resumed run began in September and is in October's
		{"2026-07-01T00:00:00Z", "2026-10-01T00:00:00Z", "dev"},      // and in September's: it is in two periods
		{"2026-10-03T00:00:00Z", "2027-01-01T00:00:00Z", ""},
		{"2026-10-02T09:00:00Z", "2027-01-01T00:00:00Z", "dev,prod"}, // a record at the start is in
		{"2026-07-01T00:00:00Z", "2026-09-30T12:00:00Z", ""},         // the end is not included
		{"all", "2027-01-01T00:00:00Z", "dev,prod"},
	} {
		if got := ids("--since", tc.since, "--until", tc.until); got != tc.want {
			t.Errorf("%s to %s: %q, want %q", tc.since, tc.until, got, tc.want)
		}
	}
	if got := ids("--since", "all", "--until", "2027-01-01T00:00:00Z", "--target", "prod"); got != "prod" {
		t.Errorf("--target: %q", got)
	}
	if got := ids("--since", "all", "--until", "2027-01-01T00:00:00Z", "--action", "s r"); got != "dev,prod" {
		t.Errorf("--action: %q", got)
	}
	for _, args := range [][]string{{}, {"--since", " "}, {"--since", "soon"}, {"--since", "2026-12-01T00:00:00Z", "--until", "2026-11-01T00:00:00Z"}, {"--since", "all", "--output", "xml"}, {"--since", "all", "--change", " "}} {
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "runs", "export"}, args...)...)
		if ExitCode(err) != ExitUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export"); err == nil || !strings.Contains(err.Error(), "--since is needed") {
		t.Errorf("no --since: %v", err)
	}
}

// A run with no end line is unfinished and has no end time.
func TestExportUnfinishedRunHasNoEnd(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	raw, _ := os.ReadFile(matches[0])
	lines := strings.SplitAfter(strings.TrimRight(string(raw), "\n"), "\n")
	if err := os.WriteFile(matches[0], []byte(strings.Join(lines[:len(lines)-1], "")+"\n"), 0o600); err != nil { // the end line is not there
		t.Fatal(err)
	}
	rows, _, _ := exportRows(t, dir, cfg, rt, "--since", "all")
	if len(rows) != 2 || col(t, rows[0], rows[1], "result") != "unfinished" || col(t, rows[0], rows[1], "ended") != "" || col(t, rows[0], rows[1], "started") == "" {
		t.Errorf("%v", rows)
	}
}

func slicesSort(s []string) {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}

// A value that a spreadsheet would take for a formula is text, whatever the cell; invisible characters are escapes.
func TestExportCellsAreText(t *testing.T) {
	for in, want := range map[string]string{
		"=1+1":     "'=1+1",
		"+1":       "'+1",
		"-5":       "'-5",
		"@SUM(A1)": "'@SUM(A1)",
		"\t=1":     "\\t=1", // a tab is written as an escape, which isn't a formula
		"\r=1":     "\\x0d=1",
		"CHG-1":    "CHG-1",
		"a=b":      "a=b",
		"":         "",
		"x‮evil":   "x\\u202eevil",
		"  =1":     "  =1", // leading spaces: not a formula to a spreadsheet
	} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", in, got, want)
		}
	}
	// Whatever the person ran with: the ticket and the reason go through the same cells.
	row := exportRow{RunID: "r", Changes: []string{"-5", "=2"}, RunBy: []string{"@me"}, Reason: "+x", Started: time.Unix(0, 0)}
	cells := row.cells()
	h := exportColumns
	if col(t, h, cells, "change") != "'-5; =2" || col(t, h, cells, "run_by") != "'@me" || col(t, h, cells, "reason") != "'+x" {
		t.Errorf("%q", cells)
	}
	// Times and numbers are never prefixed.
	if got := col(t, h, cells, "started"); got != "1970-01-01T00:00:00Z" {
		t.Errorf("started %q", got)
	}
}

// A run that another person's line split is one row, and found by --change; a refusal is a row; the
// confirmers are those who confirmed, not those who declined.
func TestExportSplitRunsRefusalsAndConfirmers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy", "--change", "CHG-1"); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	raw, _ := os.ReadFile(matches[0])
	lines := strings.SplitAfter(strings.TrimRight(string(raw), "\n"), "\n")
	var id string
	for _, l := range lines {
		if i := strings.Index(l, `"run_id":"`); i >= 0 && id == "" {
			id = l[i+len(`"run_id":"`):]
			id = id[:strings.Index(id, `"`)]
		}
	}
	refusal := `{"time":"2026-12-10T10:00:00Z","run_id":"refused-1","run":"refused","result":"refused","user":"mallory","error":"x"}` + "\n"
	confirmed := `{"time":"2026-12-10T10:00:01Z","run_id":"` + id + `","step":"a","result":"confirmed","user":"alice","confirmed_by":"bob"}` + "\n"
	declined := `{"time":"2026-12-10T10:00:02Z","run_id":"` + id + `","step":"b","result":"refused","user":"alice","confirmed_by":"carol","error":"no"}` + "\n"
	split := lines[0] + refusal + confirmed + declined + strings.Join(lines[1:], "") + "\n"
	if err := os.WriteFile(matches[0], []byte(split), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, _, _ := exportRows(t, dir, cfg, rt, "--since", "all", "--change", "CHG-1")
	if len(rows) != 2 || col(t, rows[0], rows[1], "run_id") != id || col(t, rows[0], rows[1], "confirmed_by") != "bob" || col(t, rows[0], rows[1], "result") != "ok" {
		t.Fatalf("a split run: %v", rows)
	}
	rows, _, _ = exportRows(t, dir, cfg, rt, "--since", "all")
	results := map[string]string{}
	for _, r := range rows[1:] {
		results[col(t, rows[0], r, "result")] = col(t, rows[0], r, "run_by")
	}
	if len(rows) != 3 || results["refused"] != "mallory" || results["ok"] == "" {
		t.Errorf("with the refusal: %v", rows)
	}
}

// The runs of one log are written before the next log is read, and a log of no run in the window gives no row.
func TestExportReadsOneLogAtATime(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	for _, target := range []string{"dev", "prod", "dev"} {
		rt.first.done, rt.second.done = false, false
		if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", target, "s", "r", "deploy"); err != nil {
			t.Fatal(err)
		}
	}
	d := store.Local(dir)
	logs, err := windowLogs(t.Context(), d, runQuery{}, os.Stderr)
	if err != nil || len(logs) != 2 {
		t.Fatalf("%d logs: %v", len(logs), err)
	}
	var sizes []int
	var skipped []string
	err = eachLog(t.Context(), d, logs, runQuery{}, os.Stderr, &skipped, func(runs []*runInfo) error {
		sizes = append(sizes, len(runs))
		return nil
	})
	if err != nil || len(sizes) != 2 || sizes[0]+sizes[1] != 3 {
		t.Errorf("emitted %v, %v", sizes, err)
	}
	if err := eachLog(t.Context(), d, logs, runQuery{}, os.Stderr, &skipped, func([]*runInfo) error { return errors.New("stop") }); err == nil || err.Error() != "stop" {
		t.Errorf("an error from emit: %v", err)
	}
	_ = engine.Operator
}

// A run begun before the period, with a refusal written inside it, is exported whole: the person, the
// reason and the ticket of its first line are not lost to the stop at --since.
func TestExportRunThatSpansTheStartOfThePeriod(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	clock := newRecClock(t)
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	deploy := func(args ...string) {
		t.Helper()
		if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod", "s", "r", "deploy"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	// An earlier run of the same log, wholly in September.
	clock.at = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	deploy("--change", "CHG-1")
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "audit.jsonl"))
	first, _ := os.ReadFile(matches[0])
	n := len(strings.SplitAfter(strings.TrimRight(string(first), "\n"), "\n"))
	// The run that spans the start of October.
	clock.at = time.Date(2026, 9, 30, 22, 0, 0, 0, time.UTC)
	rt.first.done, rt.second.done = false, false
	rt.first.onApply = func() { clock.at = time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC) } // the change is made in October
	deploy("--change", "CHG-7", "--reason", "spans the boundary")
	raw, _ := os.ReadFile(matches[0])
	lines := strings.SplitAfter(strings.TrimRight(string(raw), "\n"), "\n")
	// Someone was refused while it went on (a refusal takes no lock), on 30 September.
	refusal := `{"time":"2026-09-30T23:00:00Z","run_id":"refused-1","run":"refused","result":"refused","user":"mallory","error":"x"}` + "\n"
	refusal2 := strings.NewReplacer("refused-1", "refused-2", "23:00:00", "23:30:00").Replace(refusal)
	split := strings.Join(lines[:n+1], "") + refusal + refusal2 + strings.Join(lines[n+1:], "") + "\n"
	if err := os.WriteFile(matches[0], []byte(split), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--change", "CHG-7"}, {}} {
		rows, _, _ := exportRows(t, dir, cfg, rt, append([]string{"--since", "2026-10-01T00:00:00Z", "--until", "2027-01-01T00:00:00Z"}, args...)...)
		if len(rows) != 2 { // neither the refusal nor the run of 1 September is in October's file
			t.Fatalf("%v: %v", args, rows)
		}
		r, h := rows[1], rows[0]
		if col(t, h, r, "started") != "2026-09-30T22:00:00Z" || col(t, h, r, "change") != "CHG-7" || col(t, h, r, "reason") != "spans the boundary" || col(t, h, r, "run_by") == "" || col(t, h, r, "result") != "ok" {
			t.Errorf("%v: %v", args, r)
		}
	}
	rows, _, _ := exportRows(t, dir, cfg, rt, "--since", "all")
	if len(rows) != 5 { // the header, the two refusals and the two runs
		t.Errorf("all: %v", rows)
	}
	// What the reader gives for a start time: the run that spans it, whole, and the run that began before
	// it that it had reached (a refusal), but not those it only passed on the way to the first line of the run.
	st := store.Local(dir)
	logs, _ := windowLogs(t.Context(), st, runQuery{since: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, os.Stderr)
	var got []*runInfo
	for _, l := range logs {
		runs, err := readAudit(t.Context(), st, l, runQuery{since: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, "", os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, runs...)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.Result+" "+r.Change)
	}
	if len(got) != 2 || !slices.Contains(ids, "ok CHG-7") || !slices.Contains(ids, "refused ") {
		t.Errorf("from 1 October the reader gives %v", ids)
	}
}

// An export must not look complete when it isn't: a log that can't be read is named on stderr, the
// command exits non-zero, and the rows of the logs that could be read are still written.
func TestExportSaysWhatItCouldNotRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file can't be made unreadable here")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	for _, target := range []string{"dev", "prod"} {
		rt.first.done, rt.second.done = false, false
		if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", target, "s", "r", "deploy"); err != nil {
			t.Fatal(err)
		}
	}
	prod, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "audit.jsonl"))
	if len(prod) != 1 {
		t.Fatalf("logs: %v", prod)
	}
	if err := os.Chmod(prod[0], 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(prod[0], 0o600) })
	for _, since := range []string{"all", "2020-01-01T00:00:00Z"} { // a start time must not drop the log without a word
		out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", since)
		if ExitCode(err) != ExitFailed {
			t.Errorf("--since %s: exit %d, %v", since, ExitCode(err), err)
		}
		rows, rerr := csv.NewReader(strings.NewReader(out)).ReadAll()
		if rerr != nil || len(rows) != 2 || col(t, rows[0], rows[1], "target") != "dev" {
			t.Errorf("--since %s: the rows of the log that could be read: %v %v", since, rows, rerr)
		}
		if !strings.Contains(errOut, "this file is not complete: 1 audit log couldn't be read in full, so runs of it are not in this file: s r deploy on prod") {
			t.Errorf("--since %s: stderr:\n%s", since, errOut)
		}
	}
}

// --result is one of the results a run has: a typo isn't an empty file.
func TestExportRefusesAnUnknownResult(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	for _, result := range []string{"bogus", "OK", "needs-person"} {
		_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all", "--result", result)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "--result must be one of ok, failed, parked, abandoned, unfinished, refused, unlocked") {
			t.Errorf("%s: exit %d, %v", result, ExitCode(err), err)
		}
	}
	for _, result := range exportResults {
		if _, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all", "--result", result); err != nil {
			t.Errorf("%s: %v", result, err)
		}
	}
}

// A resume is not the beginning of a run: a run whose first invocation is before --since, with another
// person's line between its invocations, is exported with its first start (the person, the ticket, the
// time), and not from the resume alone.
func TestExportResumeIsNotTheBeginningOfARun(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	clock := newRecClock(t)
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	run := func(who string, args ...string) error {
		as(t, who)
		asUser(t, who)
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod", "s", "r", "deploy"}, args...)...)
		return err
	}
	clock.at = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	rt.second.applyErr = errors.New("boom")
	if err := run("alice", "--change", "CHG-1"); ExitCode(err) != ExitFailed {
		t.Fatal(err)
	}
	// Someone is refused on 25 October, between the two invocations (a refusal takes no lock).
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "audit.jsonl"))
	f, err := os.OpenFile(matches[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"time":"2026-10-25T10:00:00Z","run_id":"refused-1","run":"refused","result":"refused","user":"mallory","error":"x"}` + "\n")
	f.Close()
	clock.at = time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	rt.second.applyErr = nil
	if err := run("bob", "--resume", "--change", "CHG-2"); err != nil {
		t.Fatal(err)
	}
	rows, _, _ := exportRows(t, dir, cfg, rt, "--since", "2026-10-27T00:00:00Z", "--until", "2026-12-01T00:00:00Z")
	if len(rows) != 2 {
		t.Fatalf("%v", rows)
	}
	r, h := rows[1], rows[0]
	if col(t, h, r, "started") != "2026-10-22T09:00:00Z" || col(t, h, r, "run_by") != "alice; bob" || col(t, h, r, "change") != "CHG-1; CHG-2" {
		t.Errorf("the run is exported from its resume alone: %v", r)
	}
}

// The values of a run are not in the export, in either format.
func TestExportHasNoValues(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy", "--name", "app-7f3a"); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"json", "csv"} {
		out, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all", "--output", format)
		if err != nil || !strings.Contains(out, "s r deploy") {
			t.Fatalf("%s: %v\n%s", format, err, out)
		}
		if strings.Contains(out, "app-7f3a") || strings.Contains(out, "db.dev") || strings.Contains(out, "params") || strings.Contains(out, "values") {
			t.Errorf("%s holds a value:\n%s", format, out)
		}
	}
	// And nothing but the fields of exportRow: the JSON keys are those of the CSV's columns.
	out, _, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all", "--output", "json")
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"change": true, "changes": true}
	for _, c := range exportColumns {
		allowed[c] = true
	}
	for k := range obj {
		if !allowed[k] {
			t.Errorf("the JSON export has a field %q that the CSV has no column for", k)
		}
	}
}

// A line of a log that isn't a record (damaged, or half written by a crash) is left out of the
// reader's runs, so the export says so, as it does for a log it can't read.
func TestExportSaysWhenALineIsDamaged(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, exportTargets)
	dir, rt := t.TempDir(), newReasonTool()
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--change", "CHG-9"); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if _, _, err := execute(t.Context(), other, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "audit.jsonl"))
	raw, _ := os.ReadFile(matches[0])
	lines := strings.SplitAfter(strings.TrimRight(string(raw), "\n"), "\n")
	// The run's start line is cut to its first 40 bytes.
	if err := os.WriteFile(matches[0], []byte(lines[0][:40]+"\n"+strings.Join(lines[1:], "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all", "--change", "CHG-9")
	if ExitCode(err) != ExitFailed {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
	if !strings.Contains(errOut, "this file is not complete: 1 audit log couldn't be read in full, so runs of it are not in this file: s r deploy on prod (1 line that isn't a record)") {
		t.Errorf("stderr:\n%s", errOut)
	}
	if rows, rerr := csv.NewReader(strings.NewReader(out)).ReadAll(); rerr != nil || len(rows) < 1 {
		t.Errorf("the header is still written: %v %v", rows, rerr)
	}
	// A log whole again gives exit 0.
	if err := os.WriteFile(matches[0], raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", "all"); err != nil || strings.Contains(errOut, "not complete") {
		t.Errorf("a whole log: %v\n%s", err, errOut)
	}
}
