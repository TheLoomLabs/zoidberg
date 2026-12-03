package cli

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// cleanHistory makes, under a new state directory, 10 runs of s r a that
// ended 100 days ago, in a directory of their own values, and 5 of s r b
// on target prod an hour ago, one a minute.
func cleanHistory(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	historyLog(t, base, "s/r/a/0123456789abcdef", time.Now().Add(-100*24*time.Hour), ids("a", 10), nil)
	historyLog(t, base, "s/r/b/target-prod", time.Now().Add(-time.Hour), ids("b", 5), nil)
	return base
}

// listed is the IDs of the runs in base, newest first.
func listed(t *testing.T, base string) []string {
	t.Helper()
	no := false
	out, _, err := history(t, base, &no, "runs", "--limit", "0", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	return runIDs(t, out)
}

func clean(t *testing.T, base string, args ...string) string {
	t.Helper()
	no := false
	out, errOut, err := history(t, base, &no, append([]string{"runs", "clean"}, args...)...)
	if err != nil {
		t.Fatalf("runs clean %s: %v\n%s", strings.Join(args, " "), err, errOut)
	}
	return out
}

func newest(prefix string, from, to int) []string {
	var out []string
	for i := to; i >= from; i-- {
		out = append(out, ids(prefix, i+1)[i])
	}
	return out
}

// --older-than reads the same durations as the rest: days and weeks, hours
// and minutes.
func TestParseAge(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"90d": 90 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "12h": 12 * time.Hour, "30m": 30 * time.Minute, "1d": 24 * time.Hour,
	} {
		if got, err := parseAge(in); err != nil || got != want {
			t.Errorf("parseAge(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0d", "-1d", "1.5d", "d", "w", "soon", "0s", "99999999999999d"} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("parseAge(%q) succeeded", bad)
		}
	}
}

func TestRunsClean(t *testing.T) {
	allB, allA := newest("b", 0, 4), newest("a", 0, 9)
	for _, c := range []struct {
		args []string
		want []string // the runs left
	}{
		{[]string{"--older-than", "30d"}, allB},
		{[]string{"--older-than", "2h"}, allB},
		{[]string{"--older-than", "30m"}, nil},
		{[]string{"--keep", "3"}, allB[:3]},
		{[]string{"--keep", "0"}, nil},
		// Old and not among the newest 7.
		{[]string{"--older-than", "30d", "--keep", "7"}, append(slices.Clone(allB), allA[:2]...)},
		{[]string{"--keep", "2", "--action", "s r a"}, append(slices.Clone(allB), allA[:2]...)},
		{[]string{"--keep", "0", "--action", "s r"}, nil},
		{[]string{"--keep", "1", "--target", "prod"}, append(allB[:1:1], allA...)},
		{[]string{"--older-than", "30d", "--action", "s r b"}, append(slices.Clone(allB), allA...)},
	} {
		base := cleanHistory(t)
		out := clean(t, base, c.args...)
		removed := 15 - len(c.want)
		if !strings.Contains(out, "removed "+plural(removed, "run")+"\n") {
			t.Errorf("runs clean %s says:\n%s", strings.Join(c.args, " "), out)
		}
		if got := listed(t, base); !slices.Equal(got, c.want) {
			t.Errorf("runs clean %s left %v, want %v", strings.Join(c.args, " "), got, c.want)
		}
	}
}

// A directory left with no runs is removed, up to the action's.
func TestRunsCleanRemovesEmptyDirectories(t *testing.T) {
	base := cleanHistory(t)
	clean(t, base, "--keep", "0")
	for _, gone := range []string{"s/r/a/0123456789abcdef", "s/r/b/target-prod"} {
		if _, err := os.Stat(filepath.Join(base, gone)); !os.IsNotExist(err) {
			t.Errorf("%s is left: %v", gone, err)
		}
	}
	for _, kept := range []string{"s/r/a", "s/r/b"} {
		if _, err := os.Stat(filepath.Join(base, kept)); err != nil {
			t.Errorf("action directory %s: %v", kept, err)
		}
	}
}

// A dry run lists the runs it would remove and changes nothing.
func TestRunsCleanDryRun(t *testing.T) {
	base := cleanHistory(t)
	path := filepath.Join(base, "s/r/a/0123456789abcdef/audit.jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := clean(t, base, "--older-than", "30d", "--dry-run")
	if !strings.Contains(out, "would remove 10 runs\n") || strings.Count(out, "s r a") != 10 || strings.Contains(out, "s r b") {
		t.Errorf("dry run says:\n%s", out)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("dry run changed the log: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "state.json.lock")); !os.IsNotExist(err) {
		t.Errorf("dry run took the lock: %v", err)
	}
	if got := listed(t, base); len(got) != 15 {
		t.Errorf("%d runs left", len(got))
	}
}

// A run --resume can continue is kept, with its state, unless asked.
func TestRunsCleanResumable(t *testing.T) {
	base := cleanHistory(t)
	dir := filepath.Join(base, "s/r/a/0123456789abcdef")
	// The last run failed, and the state holds it.
	historyLog(t, base, "s/r/a/0123456789abcdef", time.Now().Add(-100*24*time.Hour), ids("a", 10), func(i int) bool { return i == 9 })
	state := filepath.Join(dir, "state.json")
	if err := os.WriteFile(state, []byte(`{"run_id":"a-009","completed":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := clean(t, base, "--older-than", "30d")
	if !strings.Contains(out, "removed 9 runs\nkept 1 run that --resume can continue; --include-resumable removes them too\n") {
		t.Errorf("clean says:\n%s", out)
	}
	if got := listed(t, base); !slices.Equal(got, append(newest("b", 0, 4), "a-009")) {
		t.Errorf("left %v", got)
	}
	if _, err := os.Stat(state); err != nil {
		t.Errorf("state of the resumable run: %v", err)
	}
	out = clean(t, base, "--older-than", "30d", "--include-resumable")
	if !strings.Contains(out, "removed 1 run\n") {
		t.Errorf("clean --include-resumable says:\n%s", out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the run's directory is left: %v", err)
	}
}

// The runs of an action that is running are left as they are.
func TestRunsCleanLocked(t *testing.T) {
	base := cleanHistory(t)
	dir := filepath.Join(base, "s/r/a/0123456789abcdef")
	before, err := os.ReadFile(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := engine.LockState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	no := false
	out, errOut, err := history(t, base, &no, "runs", "clean", "--keep", "0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "removed 5 runs\nleft 10 runs of actions in use\n") || !strings.Contains(errOut, "warning: s r a is in use, by a run or another clean") {
		t.Errorf("clean says:\n%s%s", out, errOut)
	}
	after, err := os.ReadFile(filepath.Join(dir, "audit.jsonl"))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("the running action's log changed: %v", err)
	}
	if got := listed(t, base); !slices.Equal(got, newest("a", 0, 9)) {
		t.Errorf("left %v", got)
	}
}

// The log keeps its mode, and a line that isn't an audit record stays.
func TestRunsCleanKeepsModeAndOtherLines(t *testing.T) {
	base := cleanHistory(t)
	path := filepath.Join(base, "s/r/b/target-prod/audit.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte("not json\n"), data...), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	clean(t, base, "--keep", "0", "--target", "prod")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want 0640", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(path); string(data) != "not json\n" {
		t.Errorf("log left as %q", data)
	}
}

func TestRunsCleanUsage(t *testing.T) {
	base := cleanHistory(t)
	no := false
	for _, args := range [][]string{{}, {"--older-than", "90"}, {"--older-than", "-1d"}, {"--older-than", "0s"}, {"--keep", "-1"}, {"--action", "s r a"}} {
		_, _, err := history(t, base, &no, append([]string{"runs", "clean"}, args...)...)
		if ExitCode(err) != ExitUsage {
			t.Errorf("runs clean %s: %v, want a usage error", strings.Join(args, " "), err)
		}
	}
	if got := listed(t, base); len(got) != 15 {
		t.Errorf("%d runs left", len(got))
	}
}

// Runs go on while the history is cleaned: each either runs whole, with
// every line of it kept, or finds the lock taken and changes nothing.
func TestRunsCleanWhileRunning(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "s/r/ok/audit.jsonl")
	statePath := filepath.Join(base, "s/r/ok/state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// addOld adds runs that ended 100 days ago to the log, holding the lock
	// as a run does, so each clean has runs to remove.
	addOld := func(n int) {
		lock, err := engine.LockState(statePath)
		if err != nil {
			return // a run is writing
		}
		defer lock.Close()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		at := time.Now().Add(-100 * 24 * time.Hour).Format(time.RFC3339Nano)
		for i := range 10 {
			id := fmt.Sprintf("old-%d-%d", n, i)
			fmt.Fprintf(f, `{"time":%q,"run_id":%q,"run":"start"}`+"\n"+`{"time":%q,"run_id":%q,"run":"end","result":"ok"}`+"\n", at, id, at, id)
		}
	}
	var ran, locked int
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
		defer close(done)
		no := false
		for attempt := 0; ran < 30 && attempt < 5000; attempt++ {
			_, _, err := history(t, base, &no, "s", "r", "ok")
			switch ExitCode(err) {
			case ExitOK:
				ran++
			case ExitLocked:
				locked++
			default:
				t.Errorf("run: %v", err)
			}
		}
	})
	cleans := 0
	for running := true; running; cleans++ {
		select {
		case <-done:
			running = false
		default:
		}
		addOld(cleans)
		no := false
		if _, _, err := history(t, base, &no, "runs", "clean", "--older-than", "30d"); err != nil {
			t.Errorf("clean: %v", err)
		}
	}
	wg.Wait()
	t.Logf("%d runs, %d found the lock taken, %d cleans", ran, locked, cleans)
	if ran < 30 {
		t.Errorf("only %d runs ran", ran)
	}
	no := false
	out, _, err := history(t, base, &no, "runs", "--limit", "0", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	runs := jsonRuns(t, out)
	if len(runs) != ran {
		t.Errorf("%d runs listed, %d ran", len(runs), ran)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.Result != "ok" || strings.HasPrefix(r.ID, "old-") {
			// Said with what the log holds, so that a run that lost a line to a clean (a
			// bug of the product) can be told from one that is listed wrongly: this test
			// failed once, unexplained, and a run that is not "ok" here must explain itself.
			var mine []string
			for line := range strings.Lines(string(data)) {
				if strings.Contains(line, `"run_id":"`+r.ID+`"`) {
					mine = append(mine, strings.TrimSpace(line))
				}
			}
			t.Errorf("run %s: %s; its %d lines in the log, which has %d lines, after %d cleans and %d runs that found the lock taken:\n%s",
				r.ID, r.Result, len(mine), strings.Count(string(data), "\n"), cleans, locked, strings.Join(mine, "\n"))
		}
	}
	for line := range strings.Lines(string(data)) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Errorf("line %q: %v", line, err)
		}
	}
}

// A run whose directory clean removes as it starts still runs, or finds
// the lock taken.
func TestRunsCleanRemovesDirectoryWhileRunning(t *testing.T) {
	base := t.TempDir()
	var ran, locked int
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
		defer close(done)
		no := false
		for range 300 {
			_, _, err := history(t, base, &no, "s", "r", "flaky", "--n", "7")
			switch ExitCode(err) {
			case ExitOK:
				ran++
			case ExitLocked:
				locked++
			default:
				t.Errorf("run: %v", err)
			}
		}
	})
	cleans := 0
	for running := true; running; cleans++ {
		select {
		case <-done:
			running = false
		default:
		}
		no := false
		if _, _, err := history(t, base, &no, "runs", "clean", "--keep", "0"); err != nil {
			t.Errorf("clean: %v", err)
		}
	}
	wg.Wait()
	t.Logf("%d runs, %d found the lock taken, %d cleans", ran, locked, cleans)
	if ran == 0 {
		t.Error("no run ran")
	}
}

// The rewritten log keeps its group, so whoever cleans it, the runs that
// write it still can.
func TestRunsCleanKeepsGroup(t *testing.T) {
	base := cleanHistory(t)
	path := filepath.Join(base, "s/r/b/target-prod/audit.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	have := int(info.Sys().(*syscall.Stat_t).Gid)
	groups, _ := os.Getgroups()
	other := slices.IndexFunc(groups, func(g int) bool { return g != have })
	if other < 0 {
		t.Skip("this user is in one group only")
	}
	gid := groups[other]
	if err := os.Chown(path, -1, gid); err != nil {
		t.Fatal(err)
	}
	clean(t, base, "--keep", "2", "--target", "prod")
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := int(info.Sys().(*syscall.Stat_t).Gid); got != gid {
		t.Errorf("the log's group is %d, want %d", got, gid)
	}
}

// Two cleans at once each leave the other's directories alone, and
// between them remove everything.
func TestRunsCleanTwiceAtOnce(t *testing.T) {
	for range 3 {
		base := t.TempDir()
		for i := range 200 {
			historyLog(t, base, fmt.Sprintf("s/r/a/%016x", i), time.Now().Add(-100*24*time.Hour), ids(fmt.Sprint(i), 2), nil)
		}
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				no := false
				if _, errOut, err := history(t, base, &no, "runs", "clean", "--keep", "0"); err != nil {
					t.Errorf("clean: %v\n%s", err, errOut)
				}
			})
		}
		wg.Wait()
		clean(t, base, "--keep", "0") // what each left to the other
		entries, err := os.ReadDir(filepath.Join(base, "s/r/a"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%d directories are left, such as %s", len(entries), entries[0].Name())
		}
	}
}

// A new log a killed clean was writing is removed by the next clean there.
func TestRunsCleanRemovesItsTemps(t *testing.T) {
	base := cleanHistory(t)
	temp := filepath.Join(base, "s/r/b/target-prod/audit.jsonl.tmp123")
	if err := os.WriteFile(temp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	clean(t, base, "--keep", "3")
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Errorf("the temporary file is left: %v", err)
	}
}

// A directory that can't be cleaned is reported, the others are cleaned,
// and the exit code is 1.
func TestRunsCleanUnwritableDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	base := cleanHistory(t)
	dir := filepath.Join(base, "s/r/a/0123456789abcdef")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	no := false
	out, errOut, err := history(t, base, &no, "runs", "clean", "--keep", "0")
	if ExitCode(err) != ExitFailed {
		t.Errorf("exit %d (%v), want %d", ExitCode(err), err, ExitFailed)
	}
	if !strings.Contains(out, "removed 5 runs\nleft 10 runs that couldn't be removed\n") || !strings.Contains(errOut, "permission denied; its runs are left") {
		t.Errorf("clean says:\n%s%s", out, errOut)
	}
	if got := listed(t, base); !slices.Equal(got, newest("a", 0, 9)) {
		t.Errorf("left %v", got)
	}
}
