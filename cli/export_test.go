package cli

import (
	"encoding/csv"
	"encoding/json/v2"
	"errors"
	"fmt"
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
	// The run's start line is replaced by something that isn't a record at all.
	if err := os.WriteFile(matches[0], []byte("not an audit record\n"+strings.Join(lines[1:], "")+"\n"), 0o600); err != nil {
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

// tornFixture makes a tool's audit log of two runs of one action against prod and gives its path.
func tornFixture(t *testing.T) (dir, cfg string, rt *reasonTool, log string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg = writeConfig(t, exportTargets)
	dir, rt = t.TempDir(), newReasonTool()
	for range 2 {
		if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--change", "CHG-9"); err != nil {
			t.Fatal(err)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("logs: %v", matches)
	}
	return dir, cfg, rt, matches[0]
}

// export runs `runs export --since all` over dir and gives what it wrote and said, and its exit code.
func exportAll(t *testing.T, dir, cfg string, rt *reasonTool, args ...string) (rows [][]string, errOut string, code int) {
	t.Helper()
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg, "runs", "export", "--since", "all"}, args...)...)
	rows, rerr := csv.NewReader(strings.NewReader(out)).ReadAll()
	if rerr != nil {
		t.Fatalf("not CSV: %v\n%s", rerr, out)
	}
	return rows, errOut, ExitCode(err)
}

// A crash leaves half a line at the end of the log. The export says so on stderr, names the line, and
// still exits 0: nothing else in the log is wrong. The run whose end line was cut off reads as unfinished.
func TestExportToleratesATornLastLine(t *testing.T) {
	dir, cfg, rt, log := tornFixture(t)
	raw, _ := os.ReadFile(log)
	lines := strings.SplitAfter(string(raw), "\n")
	last := len(lines) - 2 // the last line has its newline; the slice ends with ""
	torn := strings.Join(lines[:last], "") + lines[last][:40]
	if err := os.WriteFile(log, []byte(torn), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, errOut, code := exportAll(t, dir, cfg, rt)
	if code != 0 {
		t.Errorf("exit %d\n%s", code, errOut)
	}
	if strings.Contains(errOut, "not complete") {
		t.Errorf("a torn write is not a damaged file:\n%s", errOut)
	}
	if want := fmt.Sprintf("audit.jsonl:%d: skipped a half-written line", last+1); !strings.Contains(errOut, want) {
		t.Errorf("stderr lacks %q:\n%s", want, errOut)
	}
	if len(rows) != 3 {
		t.Fatalf("rows: %v", rows)
	}
	results := []string{col(t, rows[0], rows[1], "result"), col(t, rows[0], rows[2], "result")}
	slices.Sort(results)
	if !slices.Equal(results, []string{"ok", "unfinished"}) {
		t.Errorf("results %v: the run whose end line was cut off is unfinished, the other ok", results)
	}
	// runs and runs show warn in the same words, and still work.
	_, runsErr, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs")
	if err != nil || !strings.Contains(runsErr, "skipped a half-written line") {
		t.Errorf("runs: %v\n%s", err, runsErr)
	}
}

// The next run starts a line of its own, so the half line stays one line, and the run that comes after a
// crash keeps its start line: who, which ticket, why.
func TestAnExportKeepsTheRunThatCameAfterACrash(t *testing.T) {
	dir, cfg, rt, log := tornFixture(t)
	raw, _ := os.ReadFile(log)
	lines := strings.SplitAfter(string(raw), "\n")
	last := len(lines) - 2
	if err := os.WriteFile(log, []byte(strings.Join(lines[:last], "")+lines[last][:40]), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--change", "CHG-77", "--reason", "after the crash"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(log)
	if n := strings.Count(string(after), "\n{\"time\""); n < 1 || strings.Contains(string(after), lines[last][:40]+`{"time"`) {
		t.Fatalf("the half line has the next record glued on:\n%s", after)
	}
	rows, errOut, code := exportAll(t, dir, cfg, rt, "--change", "CHG-77")
	if code != 0 {
		t.Errorf("exit %d\n%s", code, errOut)
	}
	if want := fmt.Sprintf("audit.jsonl:%d: skipped a half-written line", last+1); !strings.Contains(errOut, want) {
		t.Errorf("stderr lacks %q:\n%s", want, errOut)
	}
	if len(rows) != 2 {
		t.Fatalf("the run after the crash is exported: %v", rows)
	}
	if got := col(t, rows[0], rows[1], "reason"); got != "after the crash" {
		t.Errorf("reason %q: its start line is intact", got)
	}
	if got := col(t, rows[0], rows[1], "result"); got != "ok" {
		t.Errorf("result %q", got)
	}
}

// What is torn is judged by the line, not by where it is: a half line in the middle, closed by the newline the next
// record starts after, is the same.
func TestExportToleratesATornLineInTheMiddle(t *testing.T) {
	dir, cfg, rt, log := tornFixture(t)
	raw, _ := os.ReadFile(log)
	lines := strings.SplitAfter(string(raw), "\n")
	mid := 3
	cut := strings.Join(lines[:mid], "") + lines[mid][:30] + "\n" + strings.Join(lines[mid+1:], "")
	if err := os.WriteFile(log, []byte(cut), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := exportAll(t, dir, cfg, rt)
	if code != 0 || strings.Contains(errOut, "not complete") {
		t.Errorf("exit %d\n%s", code, errOut)
	}
	if want := fmt.Sprintf("audit.jsonl:%d: skipped a half-written line", mid+1); !strings.Contains(errOut, want) {
		t.Errorf("stderr lacks %q:\n%s", want, errOut)
	}
}

// Everything else that isn't a record is damage, wherever it is, and the export still says the file isn't whole.
func TestExportStillFailsOnRealDamage(t *testing.T) {
	for name, damage := range map[string]func(line string) string{
		"garbage":                           func(string) string { return "not an audit record" },
		"a closed object, cut-short fields": func(line string) string { return `{"time":"not a time","run_id":"x"}` },
		"bad UTF-8":                         func(line string) string { return `{"time":"2026-12-11T19:55:55Z","run_id":"` + "\xff" + `"}` },
		"a cut line with more after it":     func(line string) string { return line[:40] + line },
		"the front of something else":       func(line string) string { return `{"run_id":"x","user":"y` },
		"the front of a string":             func(string) string { return `"abc` },
		"the front of a list":               func(string) string { return `[1,2` },
	} {
		t.Run(name, func(t *testing.T) {
			dir, cfg, rt, log := tornFixture(t)
			raw, _ := os.ReadFile(log)
			lines := strings.SplitAfter(string(raw), "\n")
			lines[3] = damage(strings.TrimRight(lines[3], "\n")) + "\n"
			if err := os.WriteFile(log, []byte(strings.Join(lines, "")), 0o600); err != nil {
				t.Fatal(err)
			}
			_, errOut, code := exportAll(t, dir, cfg, rt)
			if code != ExitFailed {
				t.Errorf("exit %d, want %d\n%s", code, ExitFailed, errOut)
			}
			if !strings.Contains(errOut, "(1 line that isn't a record)") || strings.Contains(errOut, "half-written") {
				t.Errorf("stderr:\n%s", errOut)
			}
		})
	}
}

// tornLine is a cut-short front of a record and nothing else: every cut of a real line is, and none of these is.
func TestTornLine(t *testing.T) {
	line := `{"time":"2026-12-11T19:55:55.705013+01:00","run_id":"71d67301-899e-4e7f","run":"end","result":"ok","user":"é","process":"a5d3"}`
	check := func(data string) bool { return tornLine([]byte(data)) }
	for i := 1; i < len(line); i++ {
		if !check(line[:i]) {
			t.Errorf("a line cut after %d bytes (%q) isn't torn", i, line[:i])
		}
	}
	// What a power loss leaves: the front of a record, or nothing, then zero bytes.
	for _, data := range []string{line[:60] + strings.Repeat("\x00", 64), strings.Repeat("\x00", 64), "\x00", line[:1] + "\x00\x00", recordStart + "\x00", "  " + line[:30], line[:30] + "\x00\x00 \r"} {
		if !check(data) {
			t.Errorf("%q isn't torn", data)
		}
	}
	for name, data := range map[string]string{
		"a whole record":           line,
		"blank":                    "   ",
		"garbage":                  "abc",
		"a bad field":              `{"time":"nope","run_id":"x"}`,
		"bad UTF-8":                `{"time":"2026-12-11T19:55:55Z","run_id":"` + "\xff" + `"}`,
		"a record and more":        line + "x",
		"glued":                    line[:40] + line,
		"a NUL with text after it": line[:40] + "\x00" + "abc",
		"a whole record and NULs":  line + strings.Repeat("\x00", 8),
		"a bad field and NULs":     `{"time":"nope","run_id":"x"}` + strings.Repeat("\x00", 8),
		"another object":           `{"foo":"ba`,
		"a string":                 `"abc`,
		"a list":                   `[1,2`,
	} {
		if check(data) {
			t.Errorf("%s (%q) is torn", name, data)
		}
	}
}

// A power loss can leave the end of the log as zero bytes, after the front of a line or after a whole one whose newline
// never landed. A torn front is skipped with a warning, a whole record is read as one, and a NUL with text after it is damage.
func TestExportToleratesAPowerLossTail(t *testing.T) {
	nuls := strings.Repeat("\x00", 64)
	front := `{"time":"2026-12-11T19:55:55.7`
	for name, c := range map[string]struct {
		change func(raw string) string // the log with its damage
		code   int
		warns  bool // the half-written line warning
	}{
		"front of a record and NULs":                 {func(raw string) string { return raw + front + nuls }, 0, true},
		"front, NULs and spaces":                     {func(raw string) string { return raw + front + nuls + "  " }, 0, true},
		"front, NULs and a carriage return":          {func(raw string) string { return raw + front + nuls + "\r" }, 0, true},
		"spaces and the front of a record":           {func(raw string) string { return raw + "   " + front }, 0, true},
		"only NULs":                                  {func(raw string) string { return raw + nuls }, 0, true},
		"a NUL, then text":                           {func(raw string) string { return raw + front + "\x00" + "x" }, ExitFailed, false},
		"the last record whole, NULs after it":       {func(raw string) string { return strings.TrimSuffix(raw, "\n") + nuls }, 0, false},
		"the last record whole, NULs and a line end": {func(raw string) string { return strings.TrimSuffix(raw, "\n") + nuls + "\n" }, 0, false},
		"a record in the middle, NULs after it": {func(raw string) string {
			lines := strings.SplitAfter(raw, "\n")
			lines[3] = strings.TrimSuffix(lines[3], "\n") + nuls + "\n"
			return strings.Join(lines, "")
		}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, cfg, rt, log := tornFixture(t)
			raw, _ := os.ReadFile(log)
			if err := os.WriteFile(log, []byte(c.change(string(raw))), 0o600); err != nil {
				t.Fatal(err)
			}
			rows, errOut, code := exportAll(t, dir, cfg, rt)
			if code != c.code {
				t.Errorf("exit %d, want %d\n%s", code, c.code, errOut)
			}
			if c.code != 0 {
				return
			}
			if strings.Contains(errOut, "not complete") || strings.Contains(errOut, "isn't an audit record") || len(rows) != 3 {
				t.Errorf("rows %d\n%s", len(rows), errOut)
			}
			if got := strings.Contains(errOut, "skipped a half-written line"); got != c.warns {
				t.Errorf("half-written warning: %v, want %v\n%s", got, c.warns, errOut)
			}
			// Both runs are whole in the file, with their end lines: none reads as unfinished when no half line cut one.
			for _, r := range rows[1:] {
				if got := col(t, rows[0], r, "result"); got != "ok" {
					t.Errorf("result %q, want ok:\n%s", got, errOut)
				}
			}
		})
	}
}

// A log is found for a period by the time of its last record. When that record is whole and zero bytes follow it, the log
// is still found: a period that begins at that record's time has it.
func TestExportFindsALogByItsLastRecordBeforeNULs(t *testing.T) {
	dir, cfg, rt, log := tornFixture(t)
	raw, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	var last struct {
		Time time.Time `json:"time"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+strings.Repeat("\x00", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "export", "--since", last.Time.UTC().Format(time.RFC3339Nano), "--until", last.Time.Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if rows, rerr := csv.NewReader(strings.NewReader(out)).ReadAll(); rerr != nil || len(rows) < 2 {
		t.Errorf("the run of the last record is in the period: %v %v\n%s", rows, rerr, errOut)
	}
}
