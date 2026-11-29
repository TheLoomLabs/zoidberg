package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/store"
)

// failTargets makes the step fail on the named targets.
func failTargets(names ...string) func(context.Context, string) error {
	return func(_ context.Context, target string) error {
		for _, n := range names {
			if n == target {
				return errors.New("boom on " + target)
			}
		}
		return nil
	}
}

// Targets in name order: db-1, web-1, web-2, web-3.

// The canary runs alone, and the rest start only after every canary ended.
func TestFleetCanaryPassesThenTheRestRun(t *testing.T) {
	for _, tt := range []struct {
		spec   string
		canary []string
	}{{"2", []string{"db-1", "web-1"}}, {"web-3,db-1", []string{"db-1", "web-3"}}, {"web-[3]", []string{"web-3"}}} {
		ft := newFleetTool()
		var canaryEnded atomic.Int32
		inCanary := func(n string) bool {
			for _, c := range tt.canary {
				if c == n {
					return true
				}
			}
			return false
		}
		ft.apply = func(_ context.Context, target string) error {
			if inCanary(target) {
				time.Sleep(50 * time.Millisecond)
				canaryEnded.Add(1)
				return nil
			}
			if int(canaryEnded.Load()) != len(tt.canary) {
				return errors.New(target + " started before every canary ended")
			}
			return nil
		}
		cfg := writeConfig(t, fleetTargets)
		out, errOut, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--concurrency", "4", "--canary", tt.spec)
		if err != nil {
			t.Fatalf("--canary %s: %v\n%s\n%s", tt.spec, err, out, errOut)
		}
		if ft.total() != 4 || !strings.Contains(out, "4 of 4 targets succeeded") {
			t.Errorf("--canary %s: %v\n%s", tt.spec, ft.applied, out)
		}
	}
}

func TestFleetCanaryFailureStopsTheFleet(t *testing.T) {
	for _, tt := range []struct {
		name  string
		spec  string
		fail  []string
		code  int
		run   int // targets that ran
		wants string
	}{
		{"one canary failed", "1", []string{"db-1"}, ExitFailed, 1, "canary db-1 did not succeed"},
		{"one of two canaries failed, the other finished", "2", []string{"web-1"}, ExitFailed, 2, "canary web-1 did not succeed"},
		{"a failure beyond the canary is no canary failure", "1", []string{"web-2"}, ExitFailed, 4, ""},
	} {
		ft := newFleetTool()
		ft.apply = failTargets(tt.fail...)
		cfg := writeConfig(t, fleetTargets)
		out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--canary", tt.spec)
		if ExitCode(err) != tt.code || ft.total() != tt.run {
			t.Errorf("%s: exit %d (%v), ran %v", tt.name, ExitCode(err), err, ft.applied)
		}
		if tt.wants == "" {
			continue
		}
		rows := summaryRows(t, out)
		notStarted := 0
		for n, r := range rows {
			if r[0] == "not-started" {
				notStarted++
				if !strings.Contains(r[1], tt.wants) {
					t.Errorf("%s: %s: %q", tt.name, n, r[1])
				}
			}
		}
		if notStarted != 4-tt.run || !strings.Contains(out, "the rest weren't started: "+tt.wants) {
			t.Errorf("%s: %d not started\n%s", tt.name, notStarted, out)
		}
	}
}

// A canary that was refused, was locked or needs a person did not succeed.
func TestFleetCanaryRefusedOrLockedStopsTheFleet(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {
  "a": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}},
  "b": {}, "c": {}}}`)
	ft := newFleetTool()
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--canary", "1")
	if ExitCode(err) != ExitNotAllowed || ft.total() != 0 {
		t.Errorf("refused canary: exit %d (%v), ran %v\n%s", ExitCode(err), err, ft.applied, out)
	}
	if rows := summaryRows(t, out); rows["a"][0] != "not-allowed" || rows["b"][0] != "not-started" || rows["c"][0] != "not-started" {
		t.Errorf("summary: %v", rows)
	}
	// The same refusal is no canary: it doesn't count toward --max-failures.
	ft = newFleetTool()
	_, _, err = fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--max-failures", "0")
	if ExitCode(err) != ExitNotAllowed || ft.total() != 2 {
		t.Errorf("refused, no canary: exit %d (%v), ran %v", ExitCode(err), err, ft.applied)
	}
	// Locked.
	state := t.TempDir()
	held, err := store.Local(state).Dir(actionKey([]string{"s", "r", "ship"}, &target{name: "b"}, nil)).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ft = newFleetTool()
	_, _, err = fleetRun(t, ft, cfg, state, nil, "--targets", "b,c", "--canary", "b")
	if ExitCode(err) != ExitLocked || ft.total() != 0 {
		t.Errorf("locked canary: exit %d (%v), ran %v", ExitCode(err), err, ft.applied)
	}
}

func TestFleetCanaryIsChecked(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, tt := range []struct{ spec, want string }{
		{"0", "give a number from 1 to 4"},
		{"5", "the fleet has 4 targets"},
		{"-1", "give a number from 1 to 4"},
		{"web-9", `"web-9" matches none of the selected targets`},
		{"db-1,,web-1", "give target names or patterns"},
	} {
		ft := newFleetTool()
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--canary", tt.spec)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) || ft.total() != 0 {
			t.Errorf("--canary %s: %v (exit %d), ran %d", tt.spec, err, ExitCode(err), ft.total())
		}
	}
	// A canary outside the selection is refused: names are the selection's.
	ft := newFleetTool()
	_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "web-*", "--canary", "db-1")
	if ExitCode(err) != ExitUsage || ft.total() != 0 {
		t.Errorf("canary outside the selection: %v", err)
	}
	// And the rollout flags are for --targets.
	for _, flag := range [][]string{{"--canary", "1"}, {"--max-failures", "1"}, {"--fleet", "ab"}} {
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, append([]string{"--target", "web-1"}, flag...)...)
		if ExitCode(err) != ExitUsage || ft.total() != 0 {
			t.Errorf("%v with --target: %v", flag, err)
		}
	}
}

// --max-failures N tolerates N failed targets and stops when one more fails.
func TestFleetMaxFailures(t *testing.T) {
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}, "e": {}}}`)
	for _, tt := range []struct {
		name string
		max  string
		fail []string
		ran  int
		code int
	}{
		{"no limit: all run", "", []string{"a", "b", "c", "d", "e"}, 5, ExitFailed},
		{"0 stops at the first", "0", []string{"b"}, 2, ExitFailed},
		{"1 tolerates one", "1", []string{"a", "c"}, 3, ExitFailed},
		{"2 tolerates two", "2", []string{"a", "b"}, 5, ExitFailed},
		{"a percentage rounds down: 10% of 5 is 0", "10%", []string{"a"}, 1, ExitFailed},
		{"40% of 5 is 2", "40%", []string{"a", "b", "c"}, 3, ExitFailed},
		{"100% never stops", "100%", []string{"a", "b", "c", "d", "e"}, 5, ExitFailed},
		{"nothing failed", "0", nil, 5, ExitOK},
	} {
		ft := newFleetTool()
		ft.apply = failTargets(tt.fail...)
		args := []string{"--targets", "*"}
		if tt.max != "" {
			args = append(args, "--max-failures", tt.max)
		}
		out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, args...)
		if ft.total() != tt.ran || ExitCode(err) != tt.code {
			t.Errorf("%s: ran %d (%v), exit %d (%v)\n%s", tt.name, ft.total(), ft.applied, ExitCode(err), err, out)
			continue
		}
		if tt.ran < 5 {
			rows := summaryRows(t, out)
			n := 0
			for _, r := range rows {
				if r[0] == "not-started" {
					n++
					if !strings.Contains(r[1], "--max-failures "+tt.max+" allows") {
						t.Errorf("%s: reason %q", tt.name, r[1])
					}
				}
			}
			if n != 5-tt.ran || !strings.Contains(out, "the rest weren't started: ") {
				t.Errorf("%s: %d not started\n%s", tt.name, n, out)
			}
		}
	}
}

func TestFleetMaxFailuresIsChecked(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, spec := range []string{"-1", "x", "101%", "-5%", "1.5", "%"} {
		ft := newFleetTool()
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--max-failures", spec)
		if ExitCode(err) != ExitUsage || ft.total() != 0 || err == nil || !strings.Contains(err.Error(), "--max-failures") {
			t.Errorf("--max-failures %s: %v, ran %d", spec, err, ft.total())
		}
	}
}

// What counts: a target refused by its rules doesn't, a failed or locked one does.
func TestFleetMaxFailuresCountsWhatFailed(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {
  "a": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}},
  "b": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}},
  "c": {}, "d": {}, "e": {}}}`)
	ft := newFleetTool()
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--max-failures", "1")
	if ft.total() != 3 || ExitCode(err) != ExitNotAllowed {
		t.Errorf("two refusals: ran %v, exit %d (%v)\n%s", ft.applied, ExitCode(err), err, out)
	}
	// A locked target counts.
	state := t.TempDir()
	for _, n := range []string{"c", "d"} {
		held, err := store.Local(state).Dir(actionKey([]string{"s", "r", "ship"}, &target{name: n}, nil)).Lock(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
	}
	ft = newFleetTool()
	_, _, err = fleetRun(t, ft, cfg, state, nil, "--targets", "c,d,e", "--max-failures", "1")
	if ExitCode(err) != ExitLocked || ft.total() != 0 {
		t.Errorf("two locked: ran %v, exit %d (%v)", ft.applied, ExitCode(err), err)
	}
}

// Targets that are running when the limit is passed finish; no more start.
func TestFleetMaxFailuresLetsRunningTargetsFinish(t *testing.T) {
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}, "e": {}}}`)
	ft := newFleetTool()
	aStarted, release := make(chan struct{}), make(chan struct{})
	ft.apply = func(ctx context.Context, target string) error {
		switch target {
		case "a":
			close(aStarted)
			<-release
			return nil
		case "b":
			<-aStarted
			defer close(release) // a ends after b failed
			return errors.New("boom")
		}
		return nil
	}
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--concurrency", "2", "--max-failures", "0")
	if ExitCode(err) != ExitFailed || ft.total() != 2 {
		t.Fatalf("exit %d (%v), ran %v\n%s", ExitCode(err), err, ft.applied, out)
	}
	rows := summaryRows(t, out)
	if rows["a"][0] != "ok" || rows["b"][0] != "failed" || rows["c"][0] != "not-started" {
		t.Errorf("summary: %v", rows)
	}
}

// The order that makes a limit hold: the rule a target sets is in force before
// its place is freed, so no waiting target takes the place and starts. Without
// the seam the window is a few instructions; with it, the loop has all the time.
func TestFleetFailureStopsBeforeThePlaceIsFreed(t *testing.T) {
	oldBefore, oldAfter := fleetBeforeRecord, fleetAfterRecord
	fleetBeforeRecord = func() { time.Sleep(20 * time.Millisecond) }
	t.Cleanup(func() { fleetBeforeRecord, fleetAfterRecord = oldBefore, oldAfter })
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}, "e": {}, "f": {}}}`)
	for _, spec := range []struct {
		flags []string
		ran   int
	}{{[]string{"--max-failures", "0"}, 1}, {[]string{"--canary", "1"}, 1}} {
		ft := newFleetTool()
		ft.apply = failTargets("a")
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, append([]string{"--targets", "*", "--concurrency", "1"}, spec.flags...)...)
		if ExitCode(err) != ExitFailed || ft.total() != spec.ran {
			t.Errorf("%v: ran %v, exit %d (%v)", spec.flags, ft.applied, ExitCode(err), err)
		}
	}
	// With others held in their steps: one fails, and the next must not start.
	// a and b are held until c's failure is recorded and its place is still to
	// be freed (fleetAfterRecord), so nothing frees a place before the rule is in
	// force: the only place free after that is c's, and a loop that took it
	// before the rule was recorded would start d. c's recording waits for such a
	// start, for up to 300ms, so that a product that frees the place first fails
	// this test however the machine is loaded.
	ft := newFleetTool()
	held, hold, late := make(chan struct{}, 6), make(chan struct{}), make(chan struct{}, 6)
	ft.apply = func(ctx context.Context, target string) error {
		switch target {
		case "a", "b":
			held <- struct{}{}
			<-hold // they end after c's failure is recorded
			return nil
		case "c":
			<-held
			<-held // the two others are in their steps
			return errors.New("boom")
		}
		late <- struct{}{} // a target started after c failed
		return nil
	}
	var first, released sync.Once
	fleetBeforeRecord = func() {
		first.Do(func() { // c is the first to end: a and b are held
			select {
			case <-late:
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
	fleetAfterRecord = func() { released.Do(func() { close(hold) }) }
	// If the record is never reached, fail instead of waiting on a and b.
	var stuck atomic.Bool
	watchdog := time.AfterFunc(30*time.Second, func() { stuck.Store(true); released.Do(func() { close(hold) }) })
	defer watchdog.Stop()
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--concurrency", "3", "--max-failures", "0")
	if stuck.Load() {
		t.Fatal("c's failure was not recorded within 30s")
	}
	if ExitCode(err) != ExitFailed || ft.total() != 3 {
		t.Fatalf("ran %v, exit %d (%v)\n%s", ft.applied, ExitCode(err), err, out)
	}
}

// A fleet that was stopped by a rule never exits 0: a rule fires only after a
// target did not succeed.
func TestFleetStoppedByARuleNeverExitsOK(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, flags := range [][]string{{"--max-failures", "0"}, {"--canary", "1"}, {"--canary", "2", "--max-failures", "5"}} {
		ft := newFleetTool()
		ft.apply = failTargets("db-1", "web-1")
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, append([]string{"--targets", "*"}, flags...)...)
		if err == nil || ExitCode(err) != ExitFailed {
			t.Errorf("%v: exit %d (%v)", flags, ExitCode(err), err)
		}
	}
}

func TestFleetJSONSaysWhyItStopped(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	ft := newFleetTool()
	ft.apply = failTargets("db-1")
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--canary", "1", "--output", "json")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d (%v)", ExitCode(err), err)
	}
	var e struct {
		Event      string `json:"event"`
		Stopped    string `json:"stopped"`
		NotStarted int    `json:"not_started"`
		Results    []struct {
			Target string `json:"target"`
			Result string `json:"result"`
			Note   string `json:"note"`
		} `json:"results"`
	}
	found := false
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if err := json.Unmarshal([]byte(line), &e); err == nil && e.Event == "fleet" {
			found = true
			break
		}
	}
	if !found || e.Stopped != "canary db-1 did not succeed" || e.NotStarted != 3 {
		t.Fatalf("fleet event: %+v\n%s", e, out)
	}
	for _, r := range e.Results {
		if r.Result == "not-started" && r.Note != e.Stopped {
			t.Errorf("%s: note %q", r.Target, r.Note)
		}
	}
	// A fleet that ran to the end has no "stopped".
	ft = newFleetTool()
	out, _, _ = fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--output", "json")
	if strings.Contains(out, `"stopped"`) {
		t.Errorf("a complete fleet says it stopped:\n%s", out)
	}
}

// A state store kind whose opens fail once the test says so: with the error a
// store that doesn't answer gives, or with another. Registered once: a kind
// can't be registered again, and a test can run more than once.
var (
	flakyOnce sync.Once
	flakyMu   sync.Mutex
	flakyDir  string
	flakyFail error // opens fail with this, when set
)

func registerFlakyStore() {
	flakyOnce.Do(func() {
		store.Register("flakystore", func(context.Context, []byte, string) (store.Store, error) {
			flakyMu.Lock()
			defer flakyMu.Unlock()
			if flakyFail != nil {
				return nil, flakyFail
			}
			return store.Local(flakyDir), nil
		})
	})
}

func setFlaky(t *testing.T, dir string, err error) {
	flakyMu.Lock()
	defer flakyMu.Unlock()
	flakyDir, flakyFail = dir, err
	t.Cleanup(func() { setFlaky2(nil) })
}

func setFlaky2(err error) { flakyMu.Lock(); flakyFail = err; flakyMu.Unlock() }

// A target whose store didn't answer stops the fleet, whatever the flags: the
// others share the store. Another failure to open it does not.
func TestFleetStoreThatDoesNotAnswerStopsTheFleet(t *testing.T) {
	registerFlakyStore()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"state": {"flakystore": {}}, "targets": {"a": {}, "b": {}, "c": {}, "d": {}}}`)
	for _, tt := range []struct {
		name    string
		err     error
		ran     int
		code    int
		started int // targets whose run was tried after the first
		stopped bool
	}{
		{"it didn't answer", fmt.Errorf("s3store: bucket %q: %w within 30s", "b", store.ErrNotAnswering), 1, ExitUsage, 1, true},
		{"another error", errors.New("the bucket is gone"), 1, ExitUsage, 3, false},
	} {
		setFlaky(t, t.TempDir(), nil)
		ft := newFleetTool()
		ft.apply = func(_ context.Context, target string) error {
			if target == "a" {
				setFlaky2(tt.err) // from now on the store fails
			}
			return nil
		}
		out, _, err := fleetRun(t, ft, cfg, "", nil, "--targets", "*")
		_ = err
		rows := summaryRows(t, out)
		if ft.total() != tt.ran || ExitCode(err) != tt.code {
			t.Errorf("%s: ran %v, exit %d (%v)\n%s", tt.name, ft.applied, ExitCode(err), err, out)
		}
		notStarted := 0
		for _, r := range rows {
			if r[0] == "not-started" {
				notStarted++
			}
		}
		if tt.stopped {
			if notStarted != 2 || rows["b"][0] != "usage" || !strings.Contains(out, "the rest weren't started: the state store failed for b") {
				t.Errorf("%s: %d not started, %v\n%s", tt.name, notStarted, rows, out)
			}
		} else if notStarted != 0 || rows["b"][0] != "usage" || rows["c"][0] != "usage" || rows["d"][0] != "usage" {
			t.Errorf("%s: %d not started, %v\n%s", tt.name, notStarted, rows, out)
		}
	}
}

// fleetID is the ID a fleet run's summary ends with.
func fleetID(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	id, ok := strings.CutPrefix(lines[len(lines)-1], "fleet ")
	if !ok || id == "" {
		t.Fatalf("the summary doesn't end with the fleet ID:\n%s", out)
	}
	return id
}

// resume runs the fleet again: --resume --fleet ID with these arguments.
func resume(t *testing.T, ft *fleetTool, cfg, state, id string, args ...string) (string, string, error) {
	t.Helper()
	return fleetRun(t, ft, cfg, state, nil, append([]string{"--resume", "--fleet", id}, args...)...)
}

// A fleet that failed on some targets and never started others: resuming it
// runs the failed ones from their runs, starts the rest, and leaves what
// succeeded alone.
func TestFleetResume(t *testing.T) {
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	ft := newFleetTool()
	ft.apply = failTargets("web-1", "web-3")
	out, _, err := fleetRun(t, ft, cfg, state, nil, "--targets", "*", "--max-failures", "1")
	if ExitCode(err) != ExitFailed || ft.total() != 4 {
		t.Fatalf("first run: exit %d (%v), ran %v\n%s", ExitCode(err), err, ft.applied, out)
	}
	id := fleetID(t, out)
	first := map[string]string{}
	for n, r := range summaryRows(t, out) {
		first[n] = r[0]
	}
	if first["db-1"] != "ok" || first["web-1"] != "failed" || first["web-2"] != "ok" || first["web-3"] != "failed" {
		t.Fatalf("first summary: %v", first)
	}
	// Everything works now.
	ft.apply = nil
	out, errOut, err := resume(t, ft, cfg, state, id[:8], "--targets", "*")
	if err != nil {
		t.Fatalf("resume: %v\n%s\n%s", err, out, errOut)
	}
	if fleetID(t, out) != id {
		t.Errorf("the resumed fleet has another ID:\n%s", out)
	}
	if ft.count("db-1") != 1 || ft.count("web-2") != 1 || ft.count("web-1") != 2 || ft.count("web-3") != 2 {
		t.Errorf("what ran: %v (ok targets must be left alone, failed ones run again)", ft.applied)
	}
	rows := summaryRows(t, out)
	if rows["db-1"][0] != "ok" || !strings.Contains(rows["db-1"][1], "succeeded in this fleet already") || rows["web-1"][0] != "ok" || rows["web-3"][0] != "ok" {
		t.Errorf("summary: %v\n%s", rows, out)
	}
	if !strings.Contains(out, "4 of 4 targets succeeded") {
		t.Errorf("summary line:\n%s", out)
	}
	// Each resumed target has one run, the fleet's: its history shows it ended ok.
	runs, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "runs", "--fleet", id, "--output", "json")
	if err != nil || strings.Count(runs, `"run_id"`) != 4 || strings.Count(runs, `"result":"ok"`) != 4 {
		t.Errorf("runs --fleet: %v\n%s", err, runs)
	}
	// Resumed again, there is nothing left to do.
	ft2 := newFleetTool()
	out, _, err = resume(t, ft2, cfg, state, id, "--targets", "*")
	if err != nil || ft2.total() != 0 || strings.Count(out, "succeeded in this fleet already") != 4 {
		t.Errorf("a finished fleet: %v, ran %v\n%s", err, ft2.applied, out)
	}
}

// A fleet stopped by its canary resumes the canary, and the rest only when it
// passes; targets that never started start.
func TestFleetResumeAfterAFailedCanary(t *testing.T) {
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	ft := newFleetTool()
	ft.apply = failTargets("db-1")
	out, _, _ := fleetRun(t, ft, cfg, state, nil, "--targets", "*", "--canary", "1")
	id := fleetID(t, out)
	// Still failing: the canary stops it again, the rest haven't run.
	out, _, err := resume(t, ft, cfg, state, id, "--targets", "*", "--canary", "1")
	if ExitCode(err) != ExitFailed || ft.total() != 2 || ft.count("db-1") != 2 {
		t.Errorf("canary still failing: exit %d (%v), ran %v\n%s", ExitCode(err), err, ft.applied, out)
	}
	if rows := summaryRows(t, out); rows["web-1"][0] != "not-started" || fleetID(t, out) != id {
		t.Errorf("summary: %v\n%s", rows, out)
	}
	// Fixed: the canary resumes, then the rest start.
	ft.apply = nil
	out, _, err = resume(t, ft, cfg, state, id, "--targets", "*", "--canary", "1")
	if err != nil || ft.count("db-1") != 3 || ft.count("web-1") != 1 || ft.count("web-3") != 1 {
		t.Errorf("canary fixed: %v, ran %v\n%s", err, ft.applied, out)
	}
}

// A target whose run was cut off by Ctrl-C resumes it.
func TestFleetResumeAnInterruptedTarget(t *testing.T) {
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	ft := newFleetTool()
	ctx, ctrlC := context.WithCancel(t.Context())
	defer ctrlC()
	ft.apply = func(ctx context.Context, _ string) error {
		ctrlC()
		<-ctx.Done()
		return ctx.Err()
	}
	as(t, "alice")
	out, _, err := execute(ctx, state, ft.systems(), strings.NewReader(""), "--config", cfg, "s", "r", "ship", "--targets", "*")
	if ExitCode(err) != ExitInterrupted {
		t.Fatalf("exit %d (%v)", ExitCode(err), err)
	}
	id := fleetID(t, out)
	ft.apply = nil
	out, _, err = resume(t, ft, cfg, state, id, "--targets", "*")
	if err != nil || ft.count("db-1") != 2 || ft.count("web-1") != 1 {
		t.Errorf("resume: %v, ran %v\n%s", err, ft.applied, out)
	}
}

func TestFleetResumeRefusesWhatItCannotContinue(t *testing.T) {
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	ft := newFleetTool()
	ft.apply = failTargets("web-2")
	out, _, _ := fleetRun(t, ft, cfg, state, nil, "--targets", "*", "--canary", "db-1,web-1", "--max-failures", "5")
	id := fleetID(t, out)
	hand := func(args ...string) {
		t.Helper()
		g := newFleetTool()
		if _, _, err := fleetRun(t, g, cfg, state, nil, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	refused := func(name, id, want string, args ...string) {
		t.Helper()
		before := ft.total()
		out, _, err := resume(t, ft, cfg, state, id, args...)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), want) || ft.total() != before {
			t.Errorf("%s: exit %d (%v), ran %d more\n%s", name, ExitCode(err), err, ft.total()-before, out)
		}
	}
	ft.apply = nil
	refused("unknown fleet", "ffffffff-nope", `no fleet "ffffffff-nope"`, "--targets", "*")
	refused("selection leaves out a target the fleet ran on", id, "the fleet also ran on db-1, which --targets leaves out", "--targets", "web-*")
	// web-2 failed in the fleet; a run made by hand since replaces its state.
	hand("--target", "web-2")
	refused("a later run replaced the fleet's", id, "web-2: its run", "--targets", "*")
}

func TestFleetResumeRefusesRunsMadeBesideTheFleet(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, tt := range []struct {
		name   string
		before []string // by hand, before the fleet: args for fleetRun
		after  []string // by hand, after it
		fail   bool     // the hand run fails: its run is unfinished
		want   string   // "" resumes
	}{
		{"a run before the fleet is fine", []string{"--target", "web-3"}, nil, false, ""},
		{"a run after it on a target that hasn't started", nil, []string{"--target", "web-3"}, false, "web-3: run "},
		{"an unfinished run that isn't the fleet's", []string{"--target", "web-3"}, nil, true, "which isn't the fleet's"},
	} {
		state := t.TempDir()
		hand := func(args []string, fail bool) {
			if args == nil {
				return
			}
			h := newFleetTool()
			if fail {
				h.apply = failTargets("web-3")
			}
			fleetRun(t, h, cfg, state, nil, args...)
		}
		hand(tt.before, tt.fail)
		time.Sleep(5 * time.Millisecond)
		ft := newFleetTool()
		ft.apply = failTargets("db-1")
		out, _, _ := fleetRun(t, ft, cfg, state, nil, "--targets", "*", "--canary", "1")
		id := fleetID(t, out)
		time.Sleep(5 * time.Millisecond)
		hand(tt.after, false)
		ft.apply = nil
		before := ft.total()
		out, _, err := resume(t, ft, cfg, state, id, "--targets", "*")
		if tt.want == "" {
			if err != nil || ft.count("web-3") != 1 {
				t.Errorf("%s: %v, ran %v\n%s", tt.name, err, ft.applied, out)
			}
			continue
		}
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) || ft.total() != before {
			t.Errorf("%s: exit %d (%v), ran %d more", tt.name, ExitCode(err), err, ft.total()-before)
		}
	}
}

func TestFleetResumeFlags(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--targets", "*", "--resume"}, "name it with --fleet"},
		{[]string{"--targets", "*", "--fleet", "ab"}, "--fleet is for --resume"},
		{[]string{"--targets", "*", "--resume", "--fleet", "ab", "--allow-changed"}, "--allow-changed"},
		{[]string{"--resume", "--fleet", "ab"}, "--targets"},
	} {
		ft := newFleetTool()
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, tt.args...)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) || ft.total() != 0 {
			t.Errorf("%v: exit %d (%v)", tt.args, ExitCode(err), err)
		}
	}
}

// A fleet id that is the start of two is refused, and `runs --fleet` warns.
func TestFleetIDPrefixOfSeveralFleets(t *testing.T) {
	cfg, state := writeConfig(t, `{"targets": {"a": {}}}`), t.TempDir()
	ft := newFleetTool()
	ids := map[byte]string{} // by first character
	var one, two string
	for range 20 {
		out, _, err := fleetRun(t, ft, cfg, state, nil, "--targets", "a")
		if err != nil {
			t.Fatal(err)
		}
		id := fleetID(t, out)
		if prev, ok := ids[id[0]]; ok {
			one, two = prev, id
			break
		}
		ids[id[0]] = id
	}
	if one == "" {
		t.Skip("no two fleet IDs share a first character")
	}
	prefix := one[:1]
	_, _, err := resume(t, ft, cfg, state, prefix, "--targets", "a")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "the start of 2 fleets") {
		t.Errorf("resume: %v", err)
	}
	_, errOut, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "runs", "--fleet", prefix)
	if err != nil || !strings.Contains(errOut, "the start of 2 fleets") {
		t.Errorf("runs --fleet: %v\n%s", err, errOut)
	}
	out, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "runs", "--fleet", two)
	if err != nil || strings.Count(out, "ok") < 1 {
		t.Errorf("runs --fleet %s: %v\n%s", two, err, out)
	}
	if _, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "runs", "--fleet", ""); ExitCode(err) != ExitUsage {
		t.Errorf("runs --fleet \"\": %v", err)
	}
}

// A canary that failed stops the other canaries that haven't started too.
func TestFleetFailedCanaryStopsTheCanariesStillWaiting(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	ft := newFleetTool()
	ft.apply = failTargets("db-1")
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--canary", "2", "--concurrency", "1")
	if ExitCode(err) != ExitFailed || ft.total() != 1 {
		t.Errorf("exit %d (%v), ran %v\n%s", ExitCode(err), err, ft.applied, out)
	}
}

// A target the rules refuse is refused again by each resume, and none of those
// refusals is a run made beside the fleet: once the rules allow it, it starts.
func TestFleetResumeAgainAfterARefusal(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	refusing := `{"targets": {"a": {}, "e": {"rules": {"run": [{"actions": ["s r"], "users": ["nobody"]}]}}}}`
	allowing := `{"targets": {"a": {}, "e": {}}}`
	state := t.TempDir()
	ft := newFleetTool()
	cfg := writeConfig(t, refusing)
	out, _, err := fleetRun(t, ft, cfg, state, nil, "--targets", "a,e")
	if ExitCode(err) != ExitNotAllowed {
		t.Fatalf("first run: exit %d (%v)\n%s", ExitCode(err), err, out)
	}
	id := fleetID(t, out)
	for i := range 2 { // the refusals have later seconds than the fleet's first line
		time.Sleep(1100 * time.Millisecond)
		out, _, err = resume(t, ft, cfg, state, id, "--targets", "a,e")
		if ExitCode(err) != ExitNotAllowed {
			t.Fatalf("resume %d: exit %d (%v)\n%s", i+1, ExitCode(err), err, out)
		}
	}
	time.Sleep(1100 * time.Millisecond)
	cfg = writeConfig(t, allowing)
	out, _, err = resume(t, ft, cfg, state, id, "--targets", "a,e")
	if err != nil || ft.count("a") != 1 || ft.count("e") != 1 || !strings.Contains(out, "2 of 2 targets succeeded") {
		t.Errorf("resume once allowed: %v, ran %v\n%s", err, ft.applied, out)
	}
}

// A resume takes the selection the fleet had: a wider --targets, such as one
// that matches hosts added since, would roll out to targets that were never in
// it, and a narrower one leaves some out, whether or not they started.
func TestFleetResumeRefusesAnotherSelection(t *testing.T) {
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	ft := newFleetTool()
	ft.apply = failTargets("web-1")
	out, _, _ := fleetRun(t, ft, cfg, state, nil, "--targets", "web-*", "--max-failures", "0")
	id := fleetID(t, out) // web-1 failed; web-2 and web-3 never started
	ft.apply = nil
	for _, tt := range []struct{ name, spec, want string }{
		{"wider", "*", "didn't select db-1: give the same --targets"},
		{"narrower, a target that never started", "web-1,web-2", "the fleet also selected web-3, which --targets leaves out"},
		{"narrower, the target that ran", "web-2,web-3", "the fleet also ran on web-1, which --targets leaves out"},
	} {
		before := ft.total()
		_, _, err := resume(t, ft, cfg, state, id, "--targets", tt.spec)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) || ft.total() != before {
			t.Errorf("%s: exit %d (%v), ran %d more", tt.name, ExitCode(err), err, ft.total()-before)
		}
	}
	// A target of the fleet that was taken out of the targets file can't be named.
	gone := writeConfig(t, `{"targets": {"web-1": {}, "web-2": {}, "db-1": {}}}`)
	_, _, err := resume(t, ft, gone, state, id, "--targets", "web-1,web-2")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "web-3, which is no longer in the targets file") || !strings.Contains(err.Error(), "without --resume") {
		t.Errorf("a target no longer in the file: %v", err)
	}
	// The same for one that ran in the fleet.
	gone = writeConfig(t, `{"targets": {"web-2": {}, "web-3": {}, "db-1": {}}}`)
	_, _, err = resume(t, ft, gone, state, id, "--targets", "web-2,web-3")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "web-1, which is no longer in the targets file") {
		t.Errorf("a target that ran, no longer in the file: %v", err)
	}
	// The same selection, in another order or spelled as names, is the same.
	if _, _, err := resume(t, ft, cfg, state, id, "--targets", "web-3,web-2,web-1"); err != nil || ft.total() != 4 {
		t.Errorf("same selection: %v, ran %v", err, ft.applied)
	}
}

func TestFleetDryRunSummaryHasNoTrailingSpaces(t *testing.T) {
	ft := newFleetTool()
	out, _, err := fleetRun(t, ft, writeConfig(t, fleetTargets), t.TempDir(), nil, "--targets", "*", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out, "\n") {
		if l != strings.TrimRight(l, " ") {
			t.Errorf("a line ends in spaces: %q", l)
		}
	}
}
