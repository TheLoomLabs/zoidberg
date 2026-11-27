package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// fleetTool is the action s r ship, one step that records which targets it
// ran on and how many ran at once, and that a test can hold or fail by target.
type fleetTool struct {
	mu            sync.Mutex
	running, peak int
	started       []string       // targets, in the order their step began
	applied       map[string]int // by target
	// apply, if set, is what the step does for a target, after it is counted.
	apply func(ctx context.Context, target string) error
	extra []engine.Step // steps after the first
}

func newFleetTool() *fleetTool { return &fleetTool{applied: map[string]int{}} }

type fleetStep struct{ ft *fleetTool }

func (fleetStep) Name() string                                     { return "work" }
func (fleetStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (s fleetStep) Apply(ctx context.Context, env *engine.Env) error {
	ft, target := s.ft, env.Target()
	ft.mu.Lock()
	ft.running++
	ft.peak = max(ft.peak, ft.running)
	ft.started = append(ft.started, target)
	ft.applied[target]++
	apply := ft.apply
	ft.mu.Unlock()
	defer func() { ft.mu.Lock(); ft.running--; ft.mu.Unlock() }()
	if apply != nil {
		return apply(ctx, target)
	}
	return nil
}

func (ft *fleetTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "ship", Steps: append([]engine.Step{fleetStep{ft}}, ft.extra...)},
	}}}}}
}

func (ft *fleetTool) count(target string) int {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return ft.applied[target]
}

func (ft *fleetTool) total() int {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	n := 0
	for _, c := range ft.applied {
		n += c
	}
	return n
}

const fleetTargets = `{"targets": {"web-1": {}, "web-2": {}, "web-3": {}, "db-1": {}}}`

// fleetRun runs s r ship with the targets file cfg, as alice.
func fleetRun(t *testing.T, ft *fleetTool, cfg, state string, in io.Reader, args ...string) (string, string, error) {
	t.Helper()
	as(t, "alice")
	if in == nil {
		in = strings.NewReader("")
	}
	return execute(t.Context(), state, ft.systems(), in, append([]string{"--config", cfg, "s", "r", "ship"}, args...)...)
}

// summaryRows reads the table a fleet run prints: result and detail by target.
func summaryRows(t *testing.T, out string) map[string][2]string {
	t.Helper()
	rows := map[string][2]string{}
	_, table, ok := strings.Cut(out, "\ntarget ")
	if !ok {
		t.Fatalf("no summary table in:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace("target "+table), "\n")
	for _, l := range lines[1:] {
		if strings.Contains(l, " targets succeeded") {
			break // the summary line, after the rows
		}
		f := strings.Fields(l)
		if len(f) < 3 {
			t.Fatalf("a row of the table: %q", l)
		}
		detail := ""
		if len(f) > 3 {
			detail = strings.Join(f[3:], " ")
		}
		rows[f[0]] = [2]string{f[1], detail}
	}
	return rows
}

func TestFleetRunsEachTarget(t *testing.T) {
	ft := newFleetTool()
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	out, errOut, err := fleetRun(t, ft, cfg, state, nil, "--targets", "web-*,db-1", "--reason", "CHG-1 roll")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	for _, n := range []string{"web-1", "web-2", "web-3", "db-1"} {
		if ft.count(n) != 1 {
			t.Errorf("%s ran %d times", n, ft.count(n))
		}
	}
	rows := summaryRows(t, out)
	if len(rows) != 4 || rows["web-2"][0] != "ok" {
		t.Errorf("summary: %v\n%s", rows, out)
	}
	if !strings.Contains(out, "4 of 4 targets succeeded") {
		t.Errorf("no summary line:\n%s", out)
	}
	// Each target's run is its own: its own history, with the target and the
	// fleet on its start line.
	st := store.Local(state)
	fleets := map[string]bool{}
	for _, n := range []string{"web-1", "web-2", "web-3", "db-1"} {
		starts := 0
		err := st.Dir(actionKey([]string{"s", "r", "ship"}, &target{name: n}, nil)).Audit().Read(t.Context(), func(l store.Line) bool {
			var al auditLine
			if json.Unmarshal(l.Data, &al) != nil || al.Run != "start" {
				return true
			}
			starts++
			if al.Target != n || al.Reason != "CHG-1 roll" || al.Fleet == "" {
				t.Errorf("%s start line: %+v", n, al)
			}
			fleets[al.Fleet] = true
			return true
		})
		if err != nil || starts != 1 {
			t.Errorf("%s: %d start lines, %v", n, starts, err)
		}
	}
	if len(fleets) != 1 {
		t.Errorf("the runs name %d fleets: %v", len(fleets), fleets)
	}
	// And runs show says which fleet it was part of.
	runs, _, err := execute(t.Context(), state, ft.systems(), strings.NewReader(""), "--config", cfg, "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(runs, `"fleet"`); n != 4 {
		t.Errorf("runs shows the fleet of %d runs:\n%s", n, runs)
	}
}

func TestFleetTargetsAreChosenByNameAndPattern(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, tt := range []struct {
		spec string
		want []string
		err  string
	}{
		{"web-1", []string{"web-1"}, ""},
		{"web-*", []string{"web-1", "web-2", "web-3"}, ""},
		{"web-?", []string{"web-1", "web-2", "web-3"}, ""},
		{"web-[12]", []string{"web-1", "web-2"}, ""},
		{"db-1,web-3,web-*", []string{"db-1", "web-1", "web-2", "web-3"}, ""}, // once each, in name order
		{"*", []string{"db-1", "web-1", "web-2", "web-3"}, ""},
		{"wbe-*", nil, `nothing matches "wbe-*"; the targets are db-1, web-1, web-2, web-3`},
		{"web-1,web-9", nil, `no target "web-9"`},
		{"web-1,,web-2", nil, "give target names or patterns separated by commas"},
		{"web-[", nil, `isn't a pattern`},
	} {
		ft := newFleetTool()
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", tt.spec)
		if tt.err != "" {
			if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("--targets %q: %v (exit %d), want %q", tt.spec, err, ExitCode(err), tt.err)
			}
			if ft.total() != 0 {
				t.Errorf("--targets %q: a target ran although the list was refused", tt.spec)
			}
			continue
		}
		if err != nil {
			t.Errorf("--targets %q: %v", tt.spec, err)
			continue
		}
		var ran []string
		for n, c := range ft.applied {
			if c != 1 {
				t.Errorf("--targets %q: %s ran %d times", tt.spec, n, c)
			}
			ran = append(ran, n)
		}
		slices.Sort(ran)
		if !slices.Equal(ran, tt.want) {
			t.Errorf("--targets %q ran %v, want %v", tt.spec, ran, tt.want)
		}
	}
}

func TestFleetConcurrencyLimit(t *testing.T) {
	cfg := writeConfig(t, `{"targets": {"t1": {}, "t2": {}, "t3": {}, "t4": {}, "t5": {}, "t6": {}}}`)
	for _, tt := range []struct {
		conc string
		peak int
	}{{"1", 1}, {"2", 2}, {"3", 3}, {"6", 6}, {"50", 6}} {
		ft := newFleetTool()
		// Each target waits until the others that may be running are, so a
		// limit that is too low is seen as a peak, and one that is too high
		// as a peak above it.
		want := tt.peak
		var arrived sync.WaitGroup
		arrived.Add(want)
		var once sync.Once
		release := make(chan struct{})
		ft.apply = func(ctx context.Context, target string) error {
			if want > 1 {
				ft.mu.Lock()
				first := len(ft.started) <= want
				ft.mu.Unlock()
				if first {
					arrived.Done()
					go once.Do(func() { arrived.Wait(); close(release) })
					select {
					case <-release:
					case <-time.After(10 * time.Second):
						return errors.New("the others never came")
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
			return nil
		}
		_, errOut, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "t*", "--concurrency", tt.conc)
		if err != nil {
			t.Errorf("--concurrency %s: %v\n%s", tt.conc, err, errOut)
		}
		if ft.peak != tt.peak {
			t.Errorf("--concurrency %s: %d ran at once, want %d", tt.conc, ft.peak, tt.peak)
		}
		if ft.total() != 6 {
			t.Errorf("--concurrency %s: %d runs, want 6", tt.conc, ft.total())
		}
	}
	// One at a time are in name order.
	ft := newFleetTool()
	if _, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "t6,t1,t3"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"t1", "t3", "t6"}; !slices.Equal(ft.started, want) {
		t.Errorf("started %v, want %v", ft.started, want)
	}
}

func TestFleetOneFailingTargetDoesNotStopTheOthers(t *testing.T) {
	ft := newFleetTool()
	ft.apply = func(_ context.Context, target string) error {
		if target == "web-2" {
			return errors.New("the service didn't restart")
		}
		return nil
	}
	cfg := writeConfig(t, fleetTargets)
	out, errOut, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "web-*")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d, %v", ExitCode(err), err)
	}
	if ft.count("web-1") != 1 || ft.count("web-3") != 1 {
		t.Errorf("the targets after the failing one: %v", ft.applied)
	}
	rows := summaryRows(t, out)
	if rows["web-1"][0] != "ok" || rows["web-2"][0] != "failed" || !strings.Contains(rows["web-2"][1], "the service didn't restart") || rows["web-3"][0] != "ok" {
		t.Errorf("summary: %v", rows)
	}
	if !strings.Contains(out, "2 of 3 targets succeeded (1 failed)") {
		t.Errorf("summary line:\n%s", out)
	}
	if !strings.Contains(errOut, "web-2 | ") || !strings.Contains(errOut, "the service didn't restart") {
		t.Errorf("the failure isn't said under its target:\n%s", errOut)
	}
	if err == nil || !strings.Contains(err.Error(), "1 of 3 targets did not succeed") {
		t.Errorf("error: %v", err)
	}
}

// The targets keep their own rules: what one refuses, the fleet doesn't force.
func TestFleetTargetsKeepTheirOwnRules(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := now
	now = func() time.Time { return time.Date(2026, 3, 3, 12, 0, 0, 0, time.UTC) } // Tuesday noon
	t.Cleanup(func() { now = old })
	cfg := writeConfig(t, `{"targets": {
  "a-open": {},
  "b-rules": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}},
  "c-window": {"windows": `+berlinNights+`},
  "d-plan": {"require_plan": true},
  "e-reason": {"require_reason": true}
}}`)
	ft := newFleetTool()
	state := t.TempDir()
	out, errOut, err := fleetRun(t, ft, cfg, state, nil, "--targets", "*")
	if ExitCode(err) != ExitFleet {
		t.Fatalf("exit %d (%v), want %d\n%s", ExitCode(err), err, ExitFleet, errOut)
	}
	if ft.total() != 1 || ft.count("a-open") != 1 {
		t.Errorf("ran %v: only the target with no rules may run", ft.applied)
	}
	rows := summaryRows(t, out)
	for n, want := range map[string]string{"a-open": "ok", "b-rules": "not-allowed", "c-window": "outside-window", "d-plan": "plan-refused", "e-reason": "usage"} {
		if rows[n][0] != want {
			t.Errorf("%s: %q, want %q\n%s", n, rows[n][0], want, out)
		}
	}
	if !strings.Contains(out, "1 of 5 targets succeeded (3 refused, 1 usage)") {
		t.Errorf("summary line:\n%s", out)
	}
	// The rules' refusal is recorded in that target's history, with the fleet.
	var refused auditLine
	st := store.Local(state)
	st.Dir(actionKey([]string{"s", "r", "ship"}, &target{name: "b-rules"}, nil)).Audit().Read(t.Context(), func(l store.Line) bool {
		var al auditLine
		if json.Unmarshal(l.Data, &al) == nil && al.Run == "refused" {
			refused = al
		}
		return true
	})
	if refused.User != "alice" || refused.Fleet == "" {
		t.Errorf("the refusal on b-rules: %+v", refused)
	}
	// The same refusals with the window overridden and a reason: each target
	// still needs its own permission.
	_, _, err = fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "c-window", "--outside-window", "--reason", "CHG-2 fix")
	if err != nil || ft.count("c-window") != 1 {
		t.Errorf("--outside-window on the target whose window is closed: %v", err)
	}
}

func TestFleetExitCodes(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {
  "a": {}, "b": {}, "c": {},
  "x": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}},
  "y": {"rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}}
}}`)
	failB := func(_ context.Context, target string) error {
		if target == "b" {
			return errors.New("boom")
		}
		return nil
	}
	failAll := func(context.Context, string) error { return errors.New("boom") }
	for _, tt := range []struct {
		name  string
		apply func(context.Context, string) error
		spec  string
		code  int
	}{
		{"all succeed", nil, "a,b,c", ExitOK},
		{"39 ok and one failed: 1", failB, "a,b,c", ExitFailed},
		{"all failed the same way", failAll, "a,b,c", ExitFailed},
		{"a fleet of one is its run's code", failAll, "a", ExitFailed},
		{"a fleet of one that is refused", nil, "x", ExitNotAllowed},
		{"all refused the same way", nil, "x,y", ExitNotAllowed},
		{"some ok, the rest refused the same way", nil, "a,x,y", ExitNotAllowed},
		{"failed and refused: mixed", failB, "a,b,x", ExitFleet},
	} {
		ft := newFleetTool()
		ft.apply = tt.apply
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", tt.spec)
		if ExitCode(err) != tt.code {
			t.Errorf("%s: exit %d (%v), want %d", tt.name, ExitCode(err), err, tt.code)
		}
	}
	// A fleet of one exits as the run of that target does.
	ft := newFleetTool()
	ft.apply = failAll
	_, _, single := fleetRun(t, ft, cfg, t.TempDir(), nil, "--target", "a")
	_, _, one := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "a")
	if ExitCode(single) != ExitCode(one) {
		t.Errorf("--target exits %d, --targets with one target %d", ExitCode(single), ExitCode(one))
	}
}

func TestFleetLockedTargetIsTheOnlyOneRefusedByIt(t *testing.T) {
	ft := newFleetTool()
	cfg, state := writeConfig(t, fleetTargets), t.TempDir()
	// Another run of web-2 holds its lock.
	held, err := store.Local(state).Dir(actionKey([]string{"s", "r", "ship"}, &target{name: "web-2"}, nil)).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	out, _, err := fleetRun(t, ft, cfg, state, nil, "--targets", "web-*")
	if ExitCode(err) != ExitLocked {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
	rows := summaryRows(t, out)
	if rows["web-2"][0] != "locked" || rows["web-1"][0] != "ok" || rows["web-3"][0] != "ok" {
		t.Errorf("summary: %v", rows)
	}
}

func TestFleetRefusesWhatItCannotDoYet(t *testing.T) {
	cfg := writeConfig(t, fleetTargets)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--targets", "web-1", "--target", "db-1"}, "--targets and --target"},
		{[]string{"--targets", "web-1", "--plan", "p.json"}, "--plan"},
		{[]string{"--targets", "web-1", "--resume"}, "--resume"},
		{[]string{"--targets", "web-1", "--revert", "abc"}, "--revert"},
		{[]string{"--targets", "web-1", "--unlock", "--reason", "x"}, "--unlock"},
		{[]string{"--targets", "web-1", "--dry-run", "--exit-code"}, "--exit-code"},
		{[]string{"--concurrency", "2"}, "--concurrency is for --targets"},
		{[]string{"--targets", "web-1", "--concurrency", "0"}, "--concurrency must be at least 1"},
		{[]string{"--targets", ""}, "--targets"},
	} {
		ft := newFleetTool()
		_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, tt.args...)
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%v: exit %d, %v; want a usage error naming %q", tt.args, ExitCode(err), err, tt.want)
		}
		if ft.total() != 0 {
			t.Errorf("%v: something ran", tt.args)
		}
	}
	// No targets file at all.
	ft := newFleetTool()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	as(t, "alice")
	_, _, err := execute(t.Context(), t.TempDir(), ft.systems(), strings.NewReader(""), "s", "r", "ship", "--targets", "web-1")
	if ExitCode(err) != ExitUsage {
		t.Errorf("no targets file: exit %d, %v", ExitCode(err), err)
	}
}

func TestFleetDryRun(t *testing.T) {
	ft := newFleetTool()
	cfg := writeConfig(t, `{"targets": {"a": {"confirm": true}, "b": {}}}`)
	// Dry runs ask nothing and change nothing, so a confirm target and
	// several at once are fine.
	out, errOut, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "a,b", "--dry-run", "--concurrency", "2")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	if ft.total() != 0 {
		t.Errorf("a dry run applied %v", ft.applied)
	}
	if !strings.Contains(out, "a | ") || !strings.Contains(out, "b | ") || !strings.Contains(out, "2 of 2 targets succeeded") {
		t.Errorf("output:\n%s", out)
	}
	// There are no runs to show, so the table points at none.
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 3 && (f[0] == "a" || f[0] == "b") && f[1] == "ok" && f[2] != "-" {
			t.Errorf("a dry run's row gives a run: %q", l)
		}
	}
	jsonOut, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "a,b", "--dry-run", "--output", "json")
	_, fleetLine, _ := strings.Cut(jsonOut, `"event":"fleet"`)
	if err != nil || fleetLine == "" || strings.Contains(fleetLine, `"run_id"`) {
		t.Errorf("the fleet event of a dry run names runs: %v\n%s", err, jsonOut)
	}
}

// With several targets at once nobody can answer: what would ask is refused
// before any target starts, and what can't be known fails that target.
func TestFleetAsksOnlyOneTargetAtATime(t *testing.T) {
	cfg := writeConfig(t, `{"targets": {"a": {"confirm": true}, "b": {"confirm": true}}}`)

	// A confirm target and several at once: refused, nothing ran.
	ft := newFleetTool()
	_, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "a,b", "--concurrency", "2")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "a: the target asks for confirmation") || !strings.Contains(err.Error(), "b: the target asks") {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
	if ft.total() != 0 {
		t.Errorf("ran %v although it would have to ask", ft.applied)
	}
	// With --yes it goes.
	if _, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "a,b", "--concurrency", "2", "--yes"); err != nil {
		t.Errorf("--yes: %v", err)
	}
	// One at a time it asks each target in turn, on the terminal.
	ft = newFleetTool()
	in := iotest.OneByteReader(strings.NewReader("yes\nyes\n"))
	out, errOut, err := fleetRun(t, ft, cfg, t.TempDir(), in, "--targets", "a,b")
	if err != nil || ft.count("a") != 1 || ft.count("b") != 1 {
		t.Fatalf("%v, ran %v\n%s\n%s", err, ft.applied, out, errOut)
	}
	if !strings.Contains(errOut, "a | ") || !strings.Contains(errOut, "b | ") {
		t.Errorf("the questions don't say which target asks:\n%s", errOut)
	}
	// An answer of no for one target stops that target only.
	ft = newFleetTool()
	_, _, err = fleetRun(t, ft, cfg, t.TempDir(), iotest.OneByteReader(strings.NewReader("no\nyes\n")), "--targets", "a,b")
	if ExitCode(err) != ExitFailed || ft.count("a") != 0 || ft.count("b") != 1 {
		t.Errorf("exit %d (%v), ran %v", ExitCode(err), err, ft.applied)
	}

	// A step that is a gate, or a manual step nobody can say is done.
	plain := writeConfig(t, fleetTargets)
	for _, tt := range []struct {
		name string
		step engine.Step
		args []string
		want string // "" runs
	}{
		{"a gate", &engine.Gate{StepName: "go-live", Summary: "Go live"}, nil, "its step go-live asks for confirmation"},
		{"a gate with --yes", &engine.Gate{StepName: "go-live", Summary: "Go live"}, []string{"--yes"}, ""},
		{"a manual step", &engine.Manual{StepName: "tell-ops", Instruction: "Tell ops"}, []string{"--yes"}, "its step tell-ops is done by a person"},
		{"a manual step with Done", &engine.Manual{StepName: "tell-ops", Instruction: "Tell ops", Done: func(context.Context, *engine.Env) (bool, error) { return false, nil }}, nil, "ran"},
	} {
		ft := newFleetTool()
		ft.extra = []engine.Step{tt.step}
		_, _, err := fleetRun(t, ft, plain, t.TempDir(), nil, append([]string{"--targets", "web-1,web-2", "--concurrency", "2"}, tt.args...)...)
		switch tt.want {
		case "":
			if err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
		case "ran":
			// Per target: nobody can answer, so each fails at it with exit 3,
			// after the step before it ran.
			if ExitCode(err) != ExitNeedsPerson || ft.count("web-1") != 1 || ft.count("web-2") != 1 {
				t.Errorf("%s: exit %d (%v), ran %v", tt.name, ExitCode(err), err, ft.applied)
			}
		default:
			if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("%s: exit %d, %v; want %q", tt.name, ExitCode(err), err, tt.want)
			}
			if ft.total() != 0 {
				t.Errorf("%s: %v ran before the refusal", tt.name, ft.applied)
			}
		}
	}
}

// What the targets say at once stays in whole lines, each with its target.
func TestFleetOutputKeepsLinesApart(t *testing.T) {
	var names []string
	for i := range 12 {
		names = append(names, fmt.Sprintf("host-%02d", i))
	}
	cfgText := `{"targets": {"` + strings.Join(names, `": {}, "`) + `": {}}}`
	ft := newFleetTool()
	ft.apply = func(_ context.Context, target string) error {
		time.Sleep(time.Duration(len(target)) * time.Millisecond)
		if strings.HasSuffix(target, "3") {
			return errors.New("it broke\non two lines")
		}
		return nil
	}
	out, errOut, _ := fleetRun(t, ft, writeConfig(t, cfgText), t.TempDir(), nil, "--targets", "host-*", "--concurrency", "6")
	table := strings.Index(out, "\ntarget ")
	if table < 0 {
		t.Fatalf("no table:\n%s", out)
	}
	steps := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(out[:table]), "\n") {
		prefix, rest, ok := strings.Cut(l, " | ")
		if !ok || !slices.Contains(names, strings.TrimSpace(prefix)) || strings.Contains(rest, " | ") {
			t.Errorf("a line that isn't one target's whole line: %q", l)
			continue
		}
		if strings.HasPrefix(rest, "applied") {
			steps[prefix]++
		}
	}
	if len(steps) == 0 {
		t.Errorf("no step lines:\n%s", out)
	}
	for _, l := range strings.Split(strings.TrimSpace(errOut), "\n") {
		if strings.HasPrefix(l, "Error: ") {
			continue // the command's own, after the targets'
		}
		if prefix, _, ok := strings.Cut(l, " | "); !ok || !slices.Contains(names, strings.TrimSpace(prefix)) {
			t.Errorf("a line of the warnings and errors that isn't one target's: %q", l)
		}
	}
	// The names are padded to one width, so the lines align.
	if !strings.Contains(out, "host-00 | ") {
		t.Errorf("output:\n%s", out)
	}
}

func TestFleetJSON(t *testing.T) {
	ft := newFleetTool()
	ft.apply = func(_ context.Context, target string) error {
		if target == "web-2" {
			return errors.New("boom")
		}
		return nil
	}
	cfg := writeConfig(t, fleetTargets)
	out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "web-*", "--concurrency", "3", "--output", "json")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("exit %d, %v", ExitCode(err), err)
	}
	type event struct {
		Event    string `json:"event"`
		Target   string `json:"target"`
		RunID    string `json:"run_id"`
		Fleet    string `json:"fleet"`
		FleetID  string `json:"fleet_id"`
		Result   string `json:"result"`
		ExitCode *int   `json:"exit_code"`
		Error    string `json:"error"`
		Results  []struct {
			Target   string `json:"target"`
			Result   string `json:"result"`
			ExitCode *int   `json:"exit_code"`
			RunID    string `json:"run_id"`
		} `json:"results"`
		OK          int `json:"ok"`
		Failed      int `json:"failed"`
		Refused     int `json:"refused"`
		Interrupted int `json:"interrupted"`
		NotStarted  int `json:"not_started"`
	}
	var events []event
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var e event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("stdout holds more than events: %q", sc.Text())
		}
		events = append(events, e)
	}
	ends := map[string]event{}
	var fleet event
	for i, e := range events {
		switch e.Event {
		case "end":
			if e.Target == "" {
				if i != len(events)-1 {
					t.Errorf("the command's end event isn't last")
				}
				if e.ExitCode == nil || *e.ExitCode != ExitFailed || e.Result != "failed" {
					t.Errorf("end: %+v", e)
				}
				continue
			}
			ends[e.Target] = e
		case "fleet":
			fleet = e
		default:
			if e.Target == "" {
				t.Errorf("an event without its target: %+v", e)
			}
		}
	}
	if len(ends) != 3 || ends["web-2"].Result != "failed" || ends["web-1"].Result != "ok" {
		t.Errorf("per-target end events: %v", ends)
	}
	if fleet.FleetID == "" || len(fleet.Results) != 3 || fleet.OK != 2 || fleet.Failed != 1 {
		t.Fatalf("fleet event: %+v", fleet)
	}
	for _, r := range fleet.Results {
		if r.ExitCode == nil || r.RunID == "" {
			t.Errorf("result %+v", r)
		}
	}
	for _, e := range events {
		if e.Event == "start" && e.Fleet != fleet.FleetID {
			t.Errorf("a start event of fleet %q, want %q", e.Fleet, fleet.FleetID)
		}
	}
}

// Ctrl-C: no target starts after it, the ones running stop as a single run
// does, and the summary says which never started.
func TestFleetStoppedBeforeAllTargetsStart(t *testing.T) {
	ft := newFleetTool()
	cfg := writeConfig(t, fleetTargets)
	ctx, ctrlC := context.WithCancel(t.Context())
	defer ctrlC()
	ft.apply = func(ctx context.Context, target string) error {
		ctrlC()
		<-ctx.Done()
		return ctx.Err()
	}
	as(t, "alice")
	out, _, err := execute(ctx, t.TempDir(), ft.systems(), strings.NewReader(""), "--config", cfg, "s", "r", "ship", "--targets", "*")
	if ExitCode(err) != ExitInterrupted {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
	if ft.total() != 1 {
		t.Errorf("targets started after Ctrl-C: %v", ft.applied)
	}
	rows := summaryRows(t, out)
	if rows["db-1"][0] != "interrupted" || rows["web-1"][0] != "not-started" || rows["web-3"][0] != "not-started" {
		t.Errorf("summary: %v\n%s", rows, out)
	}
	if !strings.Contains(out, "(1 interrupted, 3 not started)") {
		t.Errorf("summary line:\n%s", out)
	}
}

// A signal to the tool: the same, through the real signal handling.
func TestFleetSignal(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "fleet" {
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{waitStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"), "s", "r", "a", "--targets", "*", "--concurrency", "2"})
		os.Exit(ExitCode(root.Execute()))
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}}}`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetSignal$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=fleet", "ZOIDBERG_STATE_DIR="+t.TempDir(), "ZOIDBERG_CONFIG="+cfg)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	sc := bufio.NewScanner(stdout)
	ready := 0
	var out strings.Builder
	for ready < 2 && sc.Scan() {
		out.WriteString(sc.Text() + "\n")
		if strings.HasSuffix(sc.Text(), "ready") {
			ready++
		}
	}
	if ready != 2 {
		t.Fatalf("two targets should be running: %q %s", out.String(), stderr.String())
	}
	cmd.Process.Signal(syscall.SIGINT)
	for sc.Scan() {
		out.WriteString(sc.Text() + "\n")
	}
	err = cmd.Wait()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != ExitInterrupted {
		t.Fatalf("tool ended with %v, want exit %d\n%s\n%s", err, ExitInterrupted, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), "(2 interrupted, 2 not started)") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// A step that ignores its context holds a fleet up after the first signal; the
// second ends the tool, as it does for one run.
func TestFleetSecondSignalKills(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "fleet-stuck" {
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{stuckStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"), "s", "r", "a", "--targets", "*", "--concurrency", "2"})
		root.Execute()
		os.Exit(0) // reached only if the signals were ignored
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}}}`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetSecondSignalKills$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=fleet-stuck", "ZOIDBERG_STATE_DIR="+t.TempDir(), "ZOIDBERG_CONFIG="+cfg)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	sc := bufio.NewScanner(stdout)
	for ready := 0; ready < 2; {
		if !sc.Scan() {
			t.Fatal("two targets should be running")
		}
		if strings.HasSuffix(sc.Text(), "ready") {
			ready++
		}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		t.Fatalf("the first signal ended the tool (%v); it should only stop the runs", err)
	case <-time.After(500 * time.Millisecond):
	}
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Fatalf("tool ended with %v, want killed by SIGINT", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second signal did not end the tool")
	}
}

// A signal reaches the runs' own handlers and the fleet's. If the runs ended
// before the fleet's heard it, the fleet would see free places and start more
// targets. Here the fleet's own handler never fires, so the runs always hear it
// first: no target may start after the signal all the same.
func TestFleetStartsNoTargetAfterASignalThatEndedTheRunsFirst(t *testing.T) {
	old := fleetSignals
	fleetSignals = func(ctx context.Context) (context.Context, func()) { return ctx, func() {} }
	t.Cleanup(func() { fleetSignals = old })
	ft := newFleetTool()
	running := make(chan struct{}, 4)
	ft.apply = func(ctx context.Context, _ string) error {
		running <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}}}`)
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--concurrency", "2")
		done <- result{out, err}
	}()
	for range 2 {
		select {
		case <-running:
		case <-time.After(30 * time.Second):
			t.Fatal("two targets should be running")
		}
	}
	syscall.Kill(os.Getpid(), syscall.SIGINT) // both runs have their handlers: they are in their steps
	var r result
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		ft.mu.Lock()
		started := slices.Clone(ft.started)
		ft.mu.Unlock()
		t.Fatalf("the fleet didn't end after the signal; targets that started: %v", started)
	}
	if ExitCode(r.err) != ExitInterrupted {
		t.Errorf("exit %d, %v", ExitCode(r.err), r.err)
	}
	if ft.total() != 2 {
		t.Errorf("targets started after the signal: %v", ft.applied)
	}
	rows := summaryRows(t, r.out)
	if rows["a"][0] != "interrupted" || rows["b"][0] != "interrupted" || rows["c"][0] != "not-started" || rows["d"][0] != "not-started" {
		t.Errorf("summary: %v\n%s", rows, r.out)
	}
}
