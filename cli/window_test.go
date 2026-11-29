package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// setClock makes the tool's clock say at, and the user's time zone zone.
func setClock(t *testing.T, at time.Time, zone string) {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	oldNow, oldZone := now, userZone
	now, userZone = func() time.Time { return at }, func() *time.Location { return loc }
	t.Cleanup(func() { now, userZone = oldNow, oldZone })
}

func utcTime(s string) time.Time {
	at, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return at
}

// windowTarget is a target with the windows, as JSON members.
func windowTarget(windows string) *target {
	c := &config{}
	err := json.Unmarshal([]byte(`{"targets": {"prod": {"windows": `+windows+`}}}`), c)
	if err != nil {
		panic(err)
	}
	if err := c.check(nil, nil); err != nil {
		panic(err)
	}
	return c.Targets["prod"]
}

const berlinNights = `[{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}]`

func TestWindowContains(t *testing.T) {
	// Mon 2026-03-02 is a Monday; Berlin is on winter time (UTC+1) until
	// 2026-03-29.
	tgt := windowTarget(berlinNights)
	for _, tt := range []struct {
		at   string // UTC
		open bool
		what string
	}{
		{"2026-03-02 20:59", false, "Monday 21:59 Berlin, a minute before"},
		{"2026-03-02 21:00", true, "Monday 22:00 Berlin, the start"},
		{"2026-03-02 23:30", true, "Tuesday 00:30 Berlin, across midnight"},
		{"2026-03-03 03:59", true, "Tuesday 04:59 Berlin, the last minute"},
		{"2026-03-03 04:00", false, "Tuesday 05:00 Berlin, the end"},
		{"2026-03-03 12:00", false, "Tuesday noon"},
		{"2026-03-07 03:30", true, "Saturday 04:30 Berlin, Friday's window"},
		{"2026-03-07 04:00", false, "Saturday 05:00 Berlin"},
		{"2026-03-07 21:30", false, "Saturday 22:30 Berlin: Saturday isn't a day"},
		{"2026-03-08 02:00", false, "Sunday 03:00 Berlin: Saturday isn't a day"},
		{"2026-03-02 02:00", false, "Monday 03:00 Berlin: Sunday isn't a day"},
	} {
		if open, _, _ := tgt.windowOpen(utcTime(tt.at)); open != tt.open {
			t.Errorf("%s (%s UTC): open = %v, want %v", tt.what, tt.at, open, tt.open)
		}
	}
	// No windows: always open.
	if open, _, _ := (&target{}).windowOpen(utcTime("2026-03-07 21:30")); !open {
		t.Error("a target with no windows is closed")
	}
}

func TestWindowSameDayAndWholeDay(t *testing.T) {
	tgt := windowTarget(`[{"days": "sat,sun", "from": "09:00", "to": "17:30", "zone": "UTC"}, {"days": "wed", "from": "00:00", "to": "24:00", "zone": "UTC"}]`)
	for at, want := range map[string]bool{
		"2026-03-07 08:59": false, "2026-03-07 09:00": true, "2026-03-08 17:29": true, "2026-03-08 17:30": false,
		"2026-03-04 00:00": true, "2026-03-04 23:59": true, "2026-03-05 00:00": false, "2026-03-03 23:59": false,
	} {
		if open, _, _ := tgt.windowOpen(utcTime(at)); open != want {
			t.Errorf("%s: open = %v, want %v", at, open, want)
		}
	}
}

func TestWindowDST(t *testing.T) {
	// Berlin's clocks go forward on 2026-03-29 at 02:00 and back on
	// 2026-10-25 at 03:00. Windows go by the wall clock.
	night := windowTarget(`[{"days": "sat", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}]`)
	for _, tt := range []struct {
		at   string
		open bool
		what string
	}{
		{"2026-03-28 20:59", false, "Sat 21:59 CET"},
		{"2026-03-28 21:00", true, "Sat 22:00 CET"},
		{"2026-03-29 02:59", true, "Sun 04:59 CEST, after the clocks went forward"},
		{"2026-03-29 03:00", false, "Sun 05:00 CEST: the night was an hour shorter"},
		{"2026-10-24 19:59", false, "Sat 21:59 CEST"},
		{"2026-10-24 20:00", true, "Sat 22:00 CEST"},
		{"2026-10-25 03:59", true, "Sun 04:59 CET, after the clocks went back"},
		{"2026-10-25 04:00", false, "Sun 05:00 CET: the night was an hour longer"},
	} {
		if open, _, _ := night.windowOpen(utcTime(tt.at)); open != tt.open {
			t.Errorf("%s (%s UTC): open = %v, want %v", tt.what, tt.at, open, tt.open)
		}
	}
	// An hour that comes twice is in the window both times; one that is
	// skipped never is.
	twice := windowTarget(`[{"days": "sun", "from": "02:00", "to": "03:00", "zone": "Europe/Berlin"}]`)
	for at, want := range map[string]bool{"2026-10-25 00:30": true, "2026-10-25 01:30": true, "2026-10-25 02:00": false} {
		if open, _, _ := twice.windowOpen(utcTime(at)); open != want {
			t.Errorf("fall back %s: open = %v, want %v", at, open, want)
		}
	}
	skipped := windowTarget(`[{"days": "sun", "from": "02:00", "to": "04:00", "zone": "Europe/Berlin"}]`)
	for at, want := range map[string]bool{"2026-03-29 00:59": false, "2026-03-29 01:00": true, "2026-03-29 01:59": true, "2026-03-29 02:00": false} {
		if open, _, _ := skipped.windowOpen(utcTime(at)); open != want {
			t.Errorf("spring forward %s: open = %v, want %v", at, open, want)
		}
	}
	// The next opening is the first minute the window holds, even when the
	// time it starts at doesn't exist that day.
	_, next, _ := skipped.windowOpen(utcTime("2026-03-29 00:30"))
	if !next.Equal(utcTime("2026-03-29 01:00")) {
		t.Errorf("next = %s, want 2026-03-29 01:00 UTC (03:00 CEST)", next.UTC())
	}
}

// A window that lies wholly in the hour the clocks skip never opens that
// day: the next opening is the next day's.
func TestWindowInSkippedHour(t *testing.T) {
	tgt := windowTarget(`[{"from": "02:00", "to": "03:00", "zone": "Europe/Berlin"}]`)
	open, next, _ := tgt.windowOpen(utcTime("2026-03-29 00:00")) // Sun 01:00 CET
	if open {
		t.Error("open in the skipped hour")
	}
	if want := utcTime("2026-03-30 00:00"); !next.Equal(want) { // Mon 02:00 CEST
		t.Errorf("next = %s, want %s (Monday 02:00 CEST)", next.UTC(), want)
	}
	// Any other day it opens as usual.
	_, next, _ = tgt.windowOpen(utcTime("2026-03-28 12:00"))
	if want := utcTime("2026-03-29 00:00"); next.Equal(want) {
		t.Errorf("next = %s: the skipped hour was offered", next.UTC())
	}
	if want := utcTime("2026-03-30 00:00"); !next.Equal(want) {
		t.Errorf("next after Saturday noon = %s, want %s", next.UTC(), want)
	}
}

func TestWindowNextOpening(t *testing.T) {
	tgt := windowTarget(berlinNights)
	for _, tt := range []struct{ now, next string }{
		{"2026-03-02 15:00", "2026-03-02 21:00"}, // Monday afternoon: tonight
		{"2026-03-03 12:00", "2026-03-03 21:00"}, // Tuesday noon
		{"2026-03-06 04:00", "2026-03-06 21:00"}, // Friday 05:00: tonight
		{"2026-03-07 12:00", "2026-03-09 21:00"}, // Saturday: Monday
		{"2026-03-08 20:30", "2026-03-09 21:00"}, // Sunday
		{"2026-03-29 12:00", "2026-03-29 20:00"}, // Sunday 14:00 CEST: Monday 22:00 CEST is 20:00 UTC on the 30th
	} {
		_, next, _ := tgt.windowOpen(utcTime(tt.now))
		want := utcTime(tt.next)
		if tt.now == "2026-03-29 12:00" {
			want = utcTime("2026-03-30 20:00")
		}
		if !next.Equal(want) {
			t.Errorf("at %s: next = %s, want %s", tt.now, next.UTC(), want)
		}
	}
	// With several windows, the earliest opening.
	two := windowTarget(`[{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}, {"days": "sat,sun", "from": "08:00", "to": "12:00", "zone": "UTC"}]`)
	_, next, win := two.windowOpen(utcTime("2026-03-07 12:00"))
	if !next.Equal(utcTime("2026-03-08 08:00")) || win.Zone != "UTC" {
		t.Errorf("several windows: next = %s (%s)", next.UTC(), win)
	}
	if open, _, _ := two.windowOpen(utcTime("2026-03-07 09:00")); !open {
		t.Error("Saturday 09:00 UTC is in the second window")
	}
}

func TestWindowMessage(t *testing.T) {
	tgt := windowTarget(berlinNights)
	tgt.name = "prod"
	ny, _ := time.LoadLocation("America/New_York")
	berlin, _ := time.LoadLocation("Europe/Berlin")
	// Monday 16:00 in Berlin, 10:00 in New York.
	got := tgt.closedMessage(utcTime("2026-03-02 15:00"), ny)
	want := "target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Mon 2026-03-02 22:00 CET (Mon 2026-03-02 16:00 EST for you)"
	if got != want {
		t.Errorf("message:\n%s\nwant:\n%s", got, want)
	}
	// In the window's own zone there is one time to read.
	got = tgt.closedMessage(utcTime("2026-03-02 15:00"), berlin)
	if want := "target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Mon 2026-03-02 22:00 CET"; got != want {
		t.Errorf("message:\n%s\nwant:\n%s", got, want)
	}
}

func TestWindowFileErrors(t *testing.T) {
	for _, tt := range []struct{ window, want string }{
		{`{"days": "mo-fr", "from": "22:00", "to": "05:00", "zone": "UTC"}`, `window 1: days: "mo" is not a day`},
		{`{"days": "mon-", "from": "22:00", "to": "05:00", "zone": "UTC"}`, `days: "" is not a day`},
		{`{"from": "25:00", "to": "05:00", "zone": "UTC"}`, `from: "25:00" is not a time`},
		{`{"from": "9:00", "to": "05:00", "zone": "UTC"}`, `from: "9:00" is not a time`},
		{`{"from": "22:60", "to": "05:00", "zone": "UTC"}`, `from: "22:60" is not a time`},
		{`{"from": "24:00", "to": "05:00", "zone": "UTC"}`, `from: "24:00" is not a time`},
		{`{"from": "22:00", "to": "5pm", "zone": "UTC"}`, `to: "5pm" is not a time`},
		{`{"from": "-1:30", "to": "05:00", "zone": "UTC"}`, `from: "-1:30" is not a time`},
		{`{"from": "+1:00", "to": "05:00", "zone": "UTC"}`, `from: "+1:00" is not a time`},
		{`{"from": "01:-5", "to": "05:00", "zone": "UTC"}`, `from: "01:-5" is not a time`},
		{`{"from": "+1:+5", "to": "05:00", "zone": "UTC"}`, `is not a time`},
		{`{"from": "22:00", "to": "٠٥:٠٠", "zone": "UTC"}`, `is not a time`},
		{`{"from": "22:00", "to": "22:00", "zone": "UTC"}`, `from and to are the same time`},
		{`{"from": "22:00", "to": "05:00"}`, `zone is missing`},
		{`{"from": "22:00", "to": "05:00", "zone": "Mars/Base"}`, `zone "Mars/Base" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "Local"}`, `zone "Local" is whatever zone`},
		{`{"from": "22:00", "to": "05:00", "zone": "CET"}`, `zone "CET" is not a time zone name such as Europe/Berlin`},
		{`{"from": "22:00", "to": "05:00", "zone": "EST"}`, `a name with no region`},
		{`{"from": "22:00", "to": "05:00", "zone": "utc"}`, `zone "utc" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "Europe"}`, `zone "Europe" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "europe/berlin"}`, `zone "europe/berlin" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "EUROPE/BERLIN"}`, `zone "EUROPE/BERLIN" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "Europe/berlin"}`, `zone "Europe/berlin" is not a time zone name`},
		// A path that reaches the file but isn't the name.
		{`{"from": "22:00", "to": "05:00", "zone": "Europe//Berlin"}`, `zone "Europe//Berlin" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "./Europe/Berlin"}`, `zone "./Europe/Berlin" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "Europe/./Berlin"}`, `zone "Europe/./Berlin" is not a time zone name`},
		{`{"from": "22:00", "to": "05:00", "zone": "UTC", "weekday": "mon"}`, `weekday`},
	} {
		cfg := writeConfig(t, `{"targets": {"prod": {"windows": [`+tt.window+`]}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--dry-run")
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want a usage error with %q", tt.window, err, tt.want)
		}
	}
	// The error names the target and the window.
	cfg := writeConfig(t, `{"targets": {"prod": {"windows": [`+berlinNights[1:len(berlinNights)-1]+`, {"from": "22:00", "to": "05:00", "zone": "UTC", "days": "xyz"}]}}}`)
	_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "s", "r", "deploy", "--dry-run", "--target", "prod")
	if err == nil || !strings.Contains(err.Error(), "target prod: window 2: days:") {
		t.Errorf("err = %v", err)
	}
	// Day lists, ranges that wrap and a missing days member are fine.
	for _, days := range []string{`"days": "sat-mon",`, `"days": "Mon, wed ,FRI",`, `"days": "sun",`, ""} {
		windowTarget(`[{` + days + `"from": "22:00", "to": "24:00", "zone": "America/New_York"}]`)
	}
	wrap := windowTarget(`[{"days": "sat-mon", "from": "00:00", "to": "24:00", "zone": "UTC"}]`)
	for at, want := range map[string]bool{"2026-03-07 12:00": true, "2026-03-08 12:00": true, "2026-03-02 12:00": true, "2026-03-03 12:00": false, "2026-03-06 12:00": false} {
		if open, _, _ := wrap.windowOpen(utcTime(at)); open != want {
			t.Errorf("sat-mon at %s: open = %v, want %v", at, open, want)
		}
	}
}

const windowConfig = `{"targets": {
  "prod": {"settings": {"host": "db.prod"}, "webhook": "env:TEST_RUN_WEBHOOK",
           "windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}]},
  "dev": {"settings": {"host": "db.dev"}}
}}`

func TestWindowRun(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, windowConfig)
	run := func(dir string, rt *reasonTool, args ...string) (string, string, error) {
		t.Helper()
		return execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append([]string{"--config", cfg}, args...)...)
	}

	// Outside: refused before any step, nothing written, nothing sent.
	setClock(t, utcTime("2026-03-02 15:00"), "America/New_York")
	dir, rt := t.TempDir(), newReasonTool()
	_, _, err := run(dir, rt, "--target", "prod", "s", "r", "deploy")
	want := "target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Mon 2026-03-02 22:00 CET (Mon 2026-03-02 16:00 EST for you); to run now anyway, give --outside-window and --reason"
	if ExitCode(err) != ExitOutsideWindow || ExitCode(err) != 7 || err == nil || err.Error() != want {
		t.Fatalf("outside: exit %d, err %v\nwant %s", ExitCode(err), err, want)
	}
	// As JSON, the end event says it too.
	out, _, _ := run(t.TempDir(), newReasonTool(), "--target", "prod", "s", "r", "deploy", "--output", "json")
	if !strings.Contains(out, `"event":"end","result":"outside-window","exit_code":7`) {
		t.Errorf("end event:\n%s", out)
	}
	if rt.first.checks+rt.first.applies != 0 {
		t.Error("a step ran")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 || len(hook.got()) != 0 {
		t.Errorf("the refused run wrote %v and sent %d messages", entries, len(hook.got()))
	}
	// Another target has no window.
	if _, _, err := run(dir, rt, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Errorf("a target with no window: %v", err)
	}

	// Always allowed outside the window: a dry run, check, runs, config show.
	for _, args := range [][]string{
		{"--target", "prod", "s", "r", "deploy", "--dry-run"},
		{"--target", "prod", "check"},
		{"--target", "prod", "runs"},
		{"--target", "prod", "s", "config", "show"},
	} {
		if _, _, err := run(t.TempDir(), newReasonTool(), args...); ExitCode(err) != ExitOK && ExitCode(err) != ExitWouldChange {
			t.Errorf("%v: %v", args, err)
		}
	}
	out, _, _ = run(dir, rt, "s", "config", "show")
	if !strings.Contains(out, "runs only in: mon-fri 22:00-05:00 Europe/Berlin)") {
		t.Errorf("config show:\n%s", out)
	}

	// The override needs a reason, even inside the window.
	for _, args := range [][]string{
		{"--target", "prod", "s", "r", "deploy", "--outside-window"},
		{"--target", "prod", "s", "r", "deploy", "--outside-window", "--reason", "  "},
	} {
		_, _, err = run(t.TempDir(), newReasonTool(), args...)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "--outside-window needs --reason") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	// A dry run with it is allowed and needs nothing.
	if _, _, err := run(t.TempDir(), newReasonTool(), "--target", "prod", "s", "r", "deploy", "--dry-run", "--outside-window"); err != nil {
		t.Errorf("dry run with --outside-window: %v", err)
	}

	// With the override and a reason it runs, and says so everywhere.
	dir, rt = t.TempDir(), newReasonTool()
	if out, errOut, err := run(dir, rt, "--target", "prod", "s", "r", "deploy", "--outside-window", "--reason", "CHG-9 fix the outage", "--output", "json"); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	} else if !strings.Contains(out, `"event":"start"`) || !strings.Contains(out, `"outside_window":true`) {
		t.Errorf("the start event doesn't say it:\n%s", out)
	}
	audit := readAudits(t, dir)
	if !strings.Contains(audit, `"run":"start"`) || strings.Count(audit, `"outside_window":true`) != 1 {
		t.Errorf("audit log:\n%s", audit)
	}
	msgs := hook.got()
	if len(msgs) != 2 || !msgs[0].OutsideWindow || !strings.Contains(msgs[0].Text, "started by "+engine.Operator()+" outside the maintenance window: CHG-9 fix the outage") || msgs[1].OutsideWindow != true {
		t.Errorf("webhook: %+v", msgs)
	}
	list, _, _ := run(dir, rt, "runs")
	if !strings.Contains(list, "[outside the window] CHG-9 fix the outage") {
		t.Errorf("runs:\n%s", list)
	}
	jsonOut, _, _ := run(dir, rt, "runs", "--output", "json")
	if !strings.Contains(jsonOut, `"outside_window":true`) {
		t.Errorf("runs json:\n%s", jsonOut)
	}
	runID := jsonOut[strings.Index(jsonOut, `"run_id":"`)+len(`"run_id":"`):][:8]
	show, _, _ := run(dir, rt, "runs", "show", runID)
	if !strings.Contains(show, "started outside the maintenance window, with --outside-window") || !strings.Contains(show, " by "+engine.Operator()+" outside the window: CHG-9") {
		t.Errorf("runs show:\n%s", show)
	}
	md, _, _ := run(dir, rt, "runs", "show", runID, "--output", "markdown")
	if !strings.Contains(md, "| Window | started outside the maintenance window, with `--outside-window` |") {
		t.Errorf("change record:\n%s", md)
	}

	// Inside the window, the flag changes nothing and is not recorded.
	setClock(t, utcTime("2026-03-02 21:30"), "America/New_York")
	dir, rt = t.TempDir(), newReasonTool()
	if _, _, err := run(dir, rt, "--target", "prod", "s", "r", "deploy", "--outside-window", "--reason", "just in case"); err != nil {
		t.Fatal(err)
	}
	audit = readAudits(t, dir)
	if strings.Contains(audit, "outside_window") {
		t.Errorf("a run inside the window is marked:\n%s", audit)
	}
}

// A run that starts in the window isn't stopped when the window ends; a
// resume after it is a new start, and needs the window or the override.
func TestWindowResumeAndLongRun(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TEST_RUN_WEBHOOK", "http://127.0.0.1:1/unused")
	cfg := writeConfig(t, windowConfig)
	inside, outside := utcTime("2026-03-03 03:55"), utcTime("2026-03-03 04:05") // 04:55 and 05:05 in Berlin
	setClock(t, inside, "UTC")
	dir, rt := t.TempDir(), newReasonTool()
	rt.second.applyErr = errors.New("boom")
	// The first step ends the window: the run goes on, and fails at the second.
	rt.first.onApply = func() { setClock(t, outside, "UTC") }
	args := []string{"--config", cfg, "--target", "prod", "s", "r", "deploy"}
	_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), args...)
	if ExitCode(err) != ExitFailed || rt.second.applies != 1 {
		t.Fatalf("the run past the window's end: exit %d, %v, second ran %d times", ExitCode(err), err, rt.second.applies)
	}
	rt.second.applyErr = nil

	// Resuming outside the window is refused...
	_, _, err = execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append(args, "--resume")...)
	if ExitCode(err) != ExitOutsideWindow || err == nil || !strings.Contains(err.Error(), "outside its maintenance window") || rt.second.applies != 1 {
		t.Fatalf("resume outside: exit %d, %v", ExitCode(err), err)
	}
	// ...unless overridden, which is recorded for that invocation only.
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), append(args, "--resume", "--outside-window", "--reason", "CHG-9 finish")...); err != nil {
		t.Fatal(err)
	}
	audit := readAudits(t, dir)
	var starts, marked int
	for _, line := range strings.Split(audit, "\n") {
		if strings.Contains(line, `"run":"start"`) {
			starts++
			if strings.Contains(line, `"outside_window":true`) {
				marked++
				if !strings.Contains(line, `"resume":true`) {
					t.Errorf("the marked start isn't the resume: %s", line)
				}
			}
		}
	}
	if starts != 2 || marked != 1 {
		t.Errorf("%d start lines, %d marked:\n%s", starts, marked, audit)
	}
}

// readAudits is the audit logs under dir, one after the other.
func readAudits(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" {
			data, rerr := os.ReadFile(path)
			all.Write(data)
			return rerr
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// The refusal the safe-production-changes guide shows is what the tool says.
func TestWindowDocsExample(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	setClock(t, utcTime("2026-11-24 18:40"), "Europe/Berlin") // Tuesday 19:40 in Berlin
	cfg := writeConfig(t, `{"targets": {"prod": {"windows": [{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}, {"days": "sat,sun", "from": "08:00", "to": "12:00", "zone": "Europe/Berlin"}]}}}`)
	_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--reason", "CHG-1234 release 1.4.0")
	if err == nil {
		t.Fatal("the run wasn't refused")
	}
	shown := "Error: " + err.Error()
	const file = "../docs/guides/safe-production-changes.md"
	doc, rerr := os.ReadFile(file)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !strings.Contains(string(doc), shown) {
		t.Errorf("%s lacks the refusal:\n%s", file, shown)
	}
}

// A wrong-case name is refused wherever the tool runs, and the error says the
// right one where the system's zone files show it.
func TestWindowZoneSuggestion(t *testing.T) {
	if _, err := os.Stat("/usr/share/zoneinfo/Europe"); err != nil {
		t.Skip("no system zone files to suggest from")
	}
	for name, want := range map[string]string{
		"europe/berlin": "Europe/Berlin", "EUROPE/BERLIN": "Europe/Berlin", "Europe/berlin": "Europe/Berlin",
		"america/argentina/buenos_aires": "America/Argentina/Buenos_Aires", "utc": "UTC",
	} {
		w := &window{From: "22:00", To: "05:00", Zone: name}
		err := w.check()
		if err == nil || !strings.Contains(err.Error(), "(did you mean "+want+"?)") {
			t.Errorf("%s: err = %v, want a suggestion of %s", name, err, want)
		}
	}
	// A name that is exact is accepted, with a slash or as UTC.
	for _, name := range []string{"Europe/Berlin", "America/Argentina/Buenos_Aires", "Etc/GMT+5", "UTC", "Asia/Kolkata"} {
		if err := (&window{From: "22:00", To: "05:00", Zone: name}).check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
