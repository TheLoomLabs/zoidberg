package cli

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// historyLog writes runs into the audit log of the action dir under base,
// one run a minute from first, each a start, a step and an end line, with
// fail making run i fail. The log's modification time is its last line's,
// as a run leaves it.
func historyLog(t *testing.T, base, dir string, first time.Time, ids []string, fail func(i int) bool) {
	t.Helper()
	path := filepath.Join(base, dir, "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	var last time.Time
	for i, id := range ids {
		at := first.Add(time.Duration(i) * time.Minute)
		result := "ok"
		if fail != nil && fail(i) {
			result = "failed"
		}
		for s, rest := range []string{`"run":"start","user":"ops"`, `"step":"a","result":"applied"`, `"run":"end","result":"` + result + `"`} {
			last = at.Add(time.Duration(s) * time.Second)
			fmt.Fprintf(w, `{"time":%q,"run_id":%q,%s}`+"\n", last.Format(time.RFC3339Nano), id, rest)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(path, last, last); err != nil {
		t.Fatal(err)
	}
}

func ids(prefix string, n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("%s-%03d", prefix, i))
	}
	return out
}

func runIDs(t *testing.T, out string) []string {
	t.Helper()
	var got []string
	for _, r := range jsonRuns(t, out) {
		got = append(got, r.ID)
	}
	return got
}

// With a limit, runs reads the logs newest first and stops early, and gives
// the same runs as reading everything.
func TestRunsLimitNewestAcrossLogs(t *testing.T) {
	base := t.TempDir()
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	// Three actions' logs whose runs interleave in time.
	historyLog(t, base, "s/r/a", day, ids("a", 50), func(i int) bool { return i == 3 })
	historyLog(t, base, "s/r/b", day.Add(30*time.Second), ids("b", 50), nil)
	historyLog(t, base, "s/r/c/target-prod", day.Add(10*time.Hour), ids("c", 5), nil)
	no := false
	all, _, err := history(t, base, &no, "runs", "--limit", "0", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	every := runIDs(t, all)
	if len(every) != 105 {
		t.Fatalf("%d runs, want 105", len(every))
	}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--limit", "7"}, every[:7]},
		{[]string{"--limit", "3", "--action", "s r b"}, []string{"b-049", "b-048", "b-047"}},
		{[]string{"--limit", "2", "--target", "prod"}, []string{"c-004", "c-003"}},
		// The only failed run is old: the filter reads on until it finds it.
		{[]string{"--limit", "1", "--result", "failed"}, []string{"a-003"}},
	} {
		out, _, err := history(t, base, &no, append([]string{"runs", "--output", "json"}, c.args...)...)
		if err != nil {
			t.Fatal(err)
		}
		if got := runIDs(t, out); !slices.Equal(got, c.want) {
			t.Errorf("runs %s = %v, want %v", strings.Join(c.args, " "), got, c.want)
		}
	}
}

// writeLog writes lines to the audit log of the action dir under base and
// sets its modification time to modified.
func writeLog(t *testing.T, base, dir string, modified time.Time, lines ...string) {
	t.Helper()
	path := filepath.Join(base, dir, "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

// runs goes by the times in the logs, not by their files' modification
// times, which can be earlier than the lines in them: kept to the second,
// or stamped by a clock that was behind.
func TestRunsLimitIgnoresModTimes(t *testing.T) {
	at := func(ms int) string {
		return time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano)
	}
	second := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		old, new time.Time // the logs' modification times
	}{
		{"cut to the second", second.Add(time.Second), second},
		{"five minutes behind", second.Add(time.Second), second.Add(-5 * time.Minute)},
		{"years behind", second.Add(time.Second), time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		base := t.TempDir()
		// old started first and ended last; new ran in between.
		writeLog(t, base, "s/r/old", c.old,
			`{"time":"`+at(300)+`","run_id":"old","run":"start"}`,
			`{"time":"`+at(1900)+`","run_id":"old","run":"end","result":"ok"}`)
		writeLog(t, base, "s/r/new", c.new,
			`{"time":"`+at(500)+`","run_id":"new","run":"start"}`,
			`{"time":"`+at(900)+`","run_id":"new","run":"end","result":"ok"}`,
			`not a record, as a run being written leaves`)
		no := false
		out, _, err := history(t, base, &no, "runs", "--limit", "1", "--output", "json")
		if err != nil {
			t.Fatal(err)
		}
		if got := runIDs(t, out); !slices.Equal(got, []string{"new"}) {
			t.Errorf("%s: runs --limit 1 = %v, want [new]", c.name, got)
		}
	}
}

// Lines written at the same time keep the order they were written in.
func TestRunsShowSameTimeOrder(t *testing.T) {
	base := t.TempDir()
	const at = `"time":"2026-03-01T10:00:00Z","run_id":"same"`
	writeLog(t, base, "s/r/a", time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC),
		`{`+at+`,"run":"start"}`,
		`{`+at+`,"step":"first","result":"applied"}`,
		`{`+at+`,"step":"second","result":"applied"}`,
		`{`+at+`,"run":"end","result":"ok"}`)
	no := false
	out, _, err := history(t, base, &no, "runs", "show", "same", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var r runInfo
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range r.Lines {
		got = append(got, l.Run+l.Step)
	}
	if want := []string{"start", "first", "second", "end"}; !slices.Equal(got, want) {
		t.Errorf("lines in order %v, want %v", got, want)
	}
}

// A large history lists fast and in little memory: runs reads only the end
// of the log that --limit needs.
func TestRunsLargeHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 100,000 runs")
	}
	base := t.TempDir()
	historyLog(t, base, "s/r/a", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ids("run", 100_000), nil)
	no := false
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	began := time.Now()
	out, _, err := history(t, base, &no, "runs", "--limit", "20", "--output", "json")
	took := time.Since(began)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	got := runIDs(t, out)
	if len(got) != 20 || got[0] != "run-99999" || got[19] != "run-99980" {
		t.Errorf("listed %v", got)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("100,000 runs: listed 20 in %v, allocating %d KiB", took, allocated>>10)
	if took > 2*time.Second {
		t.Errorf("listing took %v", took)
	}
	if allocated > 16<<20 {
		t.Errorf("listing allocated %d MiB", allocated>>20)
	}
}
