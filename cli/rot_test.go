package cli

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// rotNow is the time the rot tests say it is.
var rotNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// rotBeta is the action s r beta: its steps, and a Build that can fail.
var (
	rotBetaVersion = "1"
	rotBetaFails   = false
)

func rotSystems() []System {
	inner := Use{Path: "s r inner", Action: rotInner}
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "alpha", Steps: []engine.Step{&fakeStep{name: "x"}}},
		{Name: "beta", Version: rotBetaVersion, Params: []Param{{Name: "host"}}, Build: func(Values) ([]engine.Step, error) {
			if rotBetaFails {
				return nil, fmt.Errorf("no")
			}
			return []engine.Step{&fakeStep{name: "x"}}, nil
		}},
		rotInner(),
		{Name: "outer", Uses: []Use{inner}, Build: func(v Values) ([]engine.Step, error) { return inner.Steps(v, "in", Values{}) }},
	}}}}}
}

func rotInner() Action { return Action{Name: "inner", Steps: []engine.Step{&fakeStep{name: "x"}}} }

// rotFP is the fingerprint of beta's steps at version 1.
func rotFP() string { return engine.Fingerprint("1", []engine.Step{&fakeStep{name: "x"}}) }

// rotHistory collects audit lines by the directory of the log.
type rotHistory map[string][]string

// at is a time the number of days before rotNow, plus secs seconds.
func rat(days float64, secs int) string {
	return rotNow.Add(-time.Duration(days*24*float64(time.Hour)) + time.Duration(secs)*time.Second).Format(time.RFC3339)
}

// run adds a run of the action started days ago on target (empty for none)
// that ended as result: ok, failed or unfinished. process is the fingerprint
// its lines carry.
func (h rotHistory) run(action, target string, days float64, id, result, process string) {
	h.lines(action, target, days, id, result, process, "")
}

// lines is run with extra fields on the step line, such as a scope.
func (h rotHistory) lines(action, target string, days float64, id, result, process, extra string) {
	dir := strings.ReplaceAll(action, " ", "/")
	tgt := ""
	if target != "" {
		dir += "/target-" + target
		tgt = fmt.Sprintf(`,"target":%q`, target)
	}
	proc := ""
	if process != "" {
		proc = fmt.Sprintf(`,"process":%q`, process)
	}
	line := func(secs int, rest string) string {
		return fmt.Sprintf(`{"time":%q,"run_id":%q,%s%s%s}`, rat(days, secs), id, rest, tgt, proc)
	}
	h[dir] = append(h[dir], line(0, `"run":"start","user":"ann"`))
	stepResult := "applied"
	if result == "failed" {
		stepResult = "failed"
	}
	h[dir] = append(h[dir], line(1, fmt.Sprintf(`"step":"x","result":%q%s`, stepResult, extra)))
	if result != "unfinished" {
		h[dir] = append(h[dir], line(2, fmt.Sprintf(`"run":"end","result":%q`, map[string]string{"ok": "ok", "failed": "failed"}[result])))
	}
}

// revert adds a revert of the run id that ended ok.
func (h rotHistory) revert(action, target string, days float64, id, of string) {
	dir := strings.ReplaceAll(action, " ", "/")
	tgt := ""
	if target != "" {
		dir += "/target-" + target
		tgt = fmt.Sprintf(`,"target":%q`, target)
	}
	h[dir] = append(h[dir],
		fmt.Sprintf(`{"time":%q,"run_id":%q,"run":"start","user":"ann","reverts":%q%s}`, rat(days, 0), id, of, tgt),
		fmt.Sprintf(`{"time":%q,"run_id":%q,"run":"end","result":"ok"%s}`, rat(days, 2), id, tgt))
}

func (h rotHistory) write(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	for dir, lines := range h {
		writeLog(t, base, dir, rotNow, lines...)
	}
	return base
}

const rotConfig = `{"targets": {"prod": {"production": true}, "prod-2": {"production": true}, "staging": {}, "qa": {}}}`

type rotOut struct {
	rows   map[string]RotRow
	order  []string
	sum    rotSummary
	stderr string
	err    error
}

// rot runs the command against the history and reads its JSON.
func rot(t *testing.T, base, config string, args ...string) rotOut {
	t.Helper()
	setClock(t, rotNow, "UTC")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, config)
	out, errOut, err := execute(t.Context(), base, rotSystems(), strings.NewReader(""), append([]string{"--config", cfg, "rot", "--output", "json", "--all"}, args...)...)
	res := rotOut{rows: map[string]RotRow{}, stderr: errOut, err: err}
	for line := range strings.Lines(out) {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &head) != nil {
			t.Fatalf("not JSON: %q", line)
		}
		switch head.Type {
		case "process":
			var r RotRow
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatal(err)
			}
			res.rows[r.Action] = r
			res.order = append(res.order, r.Action)
		case "summary":
			if err := json.Unmarshal([]byte(line), &res.sum); err != nil {
				t.Fatal(err)
			}
		}
	}
	return res
}

func (o rotOut) codes(action string) []string {
	var codes []string
	for _, r := range o.rows[action].Reasons {
		codes = append(codes, r.Code)
	}
	return codes
}

func wantCodes(t *testing.T, o rotOut, action string, want ...string) {
	t.Helper()
	got := o.codes(action)
	if len(want) == 0 {
		want = nil
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: reasons %v, want %v\n%v", action, got, want, o.rows[action].Reasons)
	}
}

func TestRotNeverRunAndNeverSucceeded(t *testing.T) {
	h := rotHistory{}
	h.run("s r beta", "", 3, "b1", "failed", "")
	h.revert("s r inner", "", 2, "i-rev", "i-gone") // a revert is not a run of the process
	o := rot(t, h.write(t), rotConfig)
	if o.err != nil {
		t.Fatal(o.err, o.stderr)
	}
	wantCodes(t, o, "s r alpha", "never-run")
	wantCodes(t, o, "s r inner", "never-run")
	// failed once, nothing else: never succeeded, and the last run failed too.
	wantCodes(t, o, "s r beta", "never-succeeded", "last-failed")
	if o.sum.Actions != 4 || o.sum.Rotted != 4 || !o.sum.NoProduction == false {
		t.Errorf("summary %+v", o.sum)
	}
	if o.rows["s r alpha"].Reasons == nil {
		t.Error("a process with reasons has a list in JSON; a healthy one has an empty list, not null")
	}
}

func TestRotStale(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 40, "a1", "ok", "")
	h.run("s r beta", "prod", 10, "b1", "ok", rotFP())
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "stale")
	wantCodes(t, o, "s r beta")
	if got := o.rows["s r alpha"].Reasons[0].Text; !strings.Contains(got, "last succeeded 40 days ago, more than 30 days") {
		t.Errorf("text %q", got)
	}
	// --older-than moves the line.
	o = rot(t, h.write(t), rotConfig, "--older-than", "7d")
	wantCodes(t, o, "s r beta", "stale")
	o = rot(t, h.write(t), rotConfig, "--older-than", "60d")
	wantCodes(t, o, "s r alpha")
}

func TestRotLastFailedIsPerTargetAndNamesTheRuns(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
	h.run("s r alpha", "staging", 4, "a-st", "ok", "")
	h.run("s r alpha", "prod-2", 1, "a-failed-with-a-long-id", "failed", "")
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "last-failed")
	r := o.rows["s r alpha"].Reasons[0]
	if !strings.Contains(r.Text, "failed on prod-2 (run a-failed, 1 day ago)") || !slices.Equal(r.RunIDs, []string{"a-failed-with-a-long-id"}) {
		t.Errorf("reason %+v", r)
	}
	// A later success on that target clears it, and an older failure does not matter.
	h.run("s r alpha", "prod-2", 0.5, "a-fixed", "ok", "")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha")
}

func TestRotAFailedRunThatWasResumedIsFine(t *testing.T) {
	h := rotHistory{}
	// One run, resumed: its last invocation ended ok.
	h["s/r/alpha/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"r1","run":"start","user":"ann","target":"prod"}`, rat(3, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"r1","step":"x","result":"failed","target":"prod"}`, rat(3, 1)),
		fmt.Sprintf(`{"time":%q,"run_id":"r1","run":"end","result":"failed","target":"prod"}`, rat(3, 2)),
		fmt.Sprintf(`{"time":%q,"run_id":"r1","run":"start","resume":true,"user":"ann","target":"prod"}`, rat(2, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"r1","step":"x","result":"applied","target":"prod"}`, rat(2, 1)),
		fmt.Sprintf(`{"time":%q,"run_id":"r1","run":"end","result":"ok","target":"prod"}`, rat(2, 2)),
	}
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha")
}

func TestRotAFailedRunThatWasRevertedIsNotListed(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
	h.run("s r alpha", "prod", 3, "a-bad", "failed", "")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha", "last-failed")
	h.revert("s r alpha", "prod", 2, "a-undo", "a-bad")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha")
}

func TestRotAStoppedRunIsListedUnlessItIsRunning(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
	h.run("s r alpha", "prod", 1, "a-stopped", "unfinished", "")
	base := h.write(t)
	o := rot(t, base, rotConfig)
	wantCodes(t, o, "s r alpha", "last-failed")
	if got := o.rows["s r alpha"].Reasons[0].Text; !strings.Contains(got, "was stopped and never resumed or reverted") {
		t.Errorf("text %q", got)
	}
	// While a run holds the action's lock it is running, not stopped.
	lease, err := store.Local(base).Dir("s/r/alpha/target-prod").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	wantCodes(t, rot(t, base, rotConfig), "s r alpha")
}

func TestRotStagingOnly(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "staging", 2, "a1", "ok", "")
	h.run("s r alpha", "qa", 2, "a2", "ok", "")
	h.run("s r beta", "staging", 2, "b1", "ok", rotFP())
	h.run("s r beta", "prod", 2, "b2", "ok", rotFP())
	h.run("s r inner", "ghost", 2, "i1", "ok", "") // a target the file doesn't know
	h.run("s r outer", "", 2, "o1", "ok", "")      // a run with no target
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "staging-only")
	if got := o.rows["s r alpha"].Reasons[0].Text; got != "only ever succeeded on qa, staging, never on a production target" {
		t.Errorf("text %q", got)
	}
	wantCodes(t, o, "s r beta")
	wantCodes(t, o, "s r inner") // an unknown target is not shown to be staging
	wantCodes(t, o, "s r outer") // nor is a run with no target
	if o.sum.NoProduction {
		t.Error("a target is marked production")
	}
	// With no target marked production, the reason is never given, and the report says so.
	o = rot(t, h.write(t), `{"targets": {"prod": {}, "staging": {}, "qa": {}}}`)
	wantCodes(t, o, "s r alpha")
	if !o.sum.NoProduction {
		t.Error("the summary doesn't say no target is marked production")
	}
	// Nor from a missing targets file.
	wantCodes(t, rot(t, h.write(t), `{}`), "s r alpha")
}

func TestRotChanged(t *testing.T) {
	h := rotHistory{}
	h.run("s r beta", "prod", 2, "b1", "ok", rotFP())
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r beta")
	// The steps are not the ones that ran.
	h = rotHistory{}
	h.run("s r beta", "prod", 2, "b1", "ok", "0123456789abcdef")
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r beta", "changed")
	if r := o.rows["s r beta"].Reasons[0]; !strings.Contains(r.Text, "changed since the last successful run (run b1, 2 days ago)") || !slices.Equal(r.RunIDs, []string{"b1"}) {
		t.Errorf("reason %+v", r)
	}
	// Its Version changed.
	h = rotHistory{}
	h.run("s r beta", "prod", 2, "b1", "ok", rotFP())
	old := rotBetaVersion
	rotBetaVersion = "2"
	t.Cleanup(func() { rotBetaVersion = old })
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r beta", "changed")
	rotBetaVersion = old
	// A Build that fails says nothing, and neither does a log from before fingerprints.
	rotBetaFails = true
	t.Cleanup(func() { rotBetaFails = false })
	h = rotHistory{}
	h.run("s r beta", "prod", 2, "b1", "ok", "0123456789abcdef")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r beta")
	rotBetaFails = false
	h = rotHistory{}
	h.run("s r beta", "prod", 2, "b1", "ok", "")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r beta")
}

// scoped is the extra field of a step line of a used action.
const scoped = `,"scope":"in","scope_path":"s r inner"`

func TestRotAUsedActionCountsThroughItsOuterRun(t *testing.T) {
	h := rotHistory{}
	h.lines("s r outer", "prod", 2, "o1", "ok", rotFP(), scoped)
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r inner") // it ran, inside outer: not "never run", and fresh
	if l := o.rows["s r inner"].LastOK; len(l) != 1 || l[0].Via != "s r outer" || l[0].RunID != "o1" || l[0].Target != "prod" {
		t.Errorf("last ok %+v", l)
	}
	if o.rows["s r inner"].Runs != 1 {
		t.Errorf("runs %d", o.rows["s r inner"].Runs)
	}
	// And in the text.
	setClock(t, rotNow, "UTC")
	cfg := writeConfig(t, rotConfig)
	out, _, err := execute(t.Context(), h.write(t), rotSystems(), strings.NewReader(""), "--config", cfg, "rot", "--all", "--action", "s r inner")
	if err != nil || !strings.Contains(out, "2026-05-30 on prod, via s r outer") {
		t.Errorf("%v\n%s", err, out)
	}

	// The use failed and the outer run stopped there: the use failed.
	h = rotHistory{}
	h.lines("s r outer", "prod", 2, "o1", "failed", "", scoped)
	o = rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r inner", "never-succeeded", "last-failed")
	// The use failed and the outer run was resumed to ok: ok.
	h = rotHistory{}
	h["s/r/outer/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"start","user":"ann","target":"prod"}`, rat(3, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","step":"in/x","result":"failed","target":"prod"%s}`, rat(3, 1), scoped),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"end","result":"failed","target":"prod"}`, rat(3, 2)),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"start","resume":true,"user":"ann","target":"prod"}`, rat(2, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","step":"in/x","result":"applied","target":"prod"%s}`, rat(2, 1), scoped),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"end","result":"ok","target":"prod"}`, rat(2, 2)),
	}
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r inner")
	// The outer run stopped somewhere else: the use proves nothing, either way.
	h = rotHistory{}
	h["s/r/outer/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"start","user":"ann","target":"prod"}`, rat(3, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","step":"in/x","result":"applied","target":"prod"%s}`, rat(3, 1), scoped),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","step":"after","result":"failed","target":"prod"}`, rat(3, 2)),
		fmt.Sprintf(`{"time":%q,"run_id":"o1","run":"end","result":"failed","target":"prod"}`, rat(3, 3)),
	}
	o = rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r inner", "never-run")
	wantCodes(t, o, "s r outer", "never-succeeded", "last-failed")
	// A revert of the outer run undoes its use.
	h = rotHistory{}
	h.lines("s r outer", "prod", 2, "o1", "failed", "", scoped)
	h.revert("s r outer", "prod", 1, "o-undo", "o1")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r inner", "never-succeeded")
}

func TestRotAFleetIsARunOnEachTarget(t *testing.T) {
	h := rotHistory{}
	for i, target := range []string{"prod", "prod-2", "staging"} {
		result := "ok"
		if target == "prod-2" {
			result = "failed"
		}
		// The fleet id plays no part: each target's run is a run on that target.
		h.run("s r alpha", target, 1+float64(i)/100, fmt.Sprintf("f%d", i), result, "")
	}
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "last-failed")
	if got := o.rows["s r alpha"].Reasons[0].Text; !strings.Contains(got, "failed on prod-2") || strings.Contains(got, "on prod ") {
		t.Errorf("text %q", got)
	}
	if len(o.rows["s r alpha"].LastOK) != 2 {
		t.Errorf("last ok %+v", o.rows["s r alpha"].LastOK)
	}
}

func TestRotAnUnreadableLogIsWarnedAndTheReportGoesOn(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 2, "a1", "ok", "")
	base := h.write(t)
	// A line that isn't an audit record, and a log that can't be read at all.
	f, err := os.OpenFile(filepath.Join(base, "s/r/alpha/target-prod/audit.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not json\n")
	f.Close()
	o := rot(t, base, rotConfig)
	if o.err != nil || !strings.Contains(o.stderr, "warning") || !o.sum.Incomplete {
		t.Errorf("err %v, stderr %q, summary %+v", o.err, o.stderr, o.sum)
	}
	wantCodes(t, o, "s r alpha")
	// The text says the report may be incomplete.
	setClock(t, rotNow, "UTC")
	cfg := writeConfig(t, rotConfig)
	out, _, _ := execute(t.Context(), base, rotSystems(), strings.NewReader(""), "--config", cfg, "rot")
	if !strings.Contains(out, "this report may be incomplete") {
		t.Errorf("text:\n%s", out)
	}
}

func TestRotExitCodeAndFlags(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 40, "a1", "ok", "")
	base := h.write(t)
	// Without the flag, a report that lists something exits 0.
	if o := rot(t, base, rotConfig); o.err != nil {
		t.Errorf("err %v", o.err)
	}
	if o := rot(t, base, rotConfig, "--exit-code"); ExitCode(o.err) != ExitRotted {
		t.Errorf("exit %d (%v), want %d", ExitCode(o.err), o.err, ExitRotted)
	}
	// Nothing listed: 0 with the flag.
	if o := rot(t, base, rotConfig, "--exit-code", "--action", "s r nothing-matches"); ExitCode(o.err) != ExitUsage {
		t.Errorf("unknown action: exit %d", ExitCode(o.err))
	}
	good := rotHistory{}
	for _, a := range []string{"s r alpha", "s r beta", "s r inner", "s r outer"} {
		good.run(a, "prod", 1, "x-"+strings.ReplaceAll(a, " ", "-"), "ok", map[bool]string{true: rotFP()}[a == "s r beta"])
	}
	if o := rot(t, good.write(t), rotConfig, "--exit-code"); o.err != nil || o.sum.Rotted != 0 {
		t.Errorf("a healthy tool: %v, %+v", o.err, o.sum)
	}
	// Bad values are usage errors.
	for _, args := range [][]string{{"--older-than", "soon"}, {"--output", "xml"}, {"--older-than", "0d"}} {
		setClock(t, rotNow, "UTC")
		cfg := writeConfig(t, rotConfig)
		_, _, err := execute(t.Context(), base, rotSystems(), strings.NewReader(""), append([]string{"--config", cfg, "rot"}, args...)...)
		if ExitCode(err) != ExitUsage {
			t.Errorf("%v: exit %d", args, ExitCode(err))
		}
	}
	// A targets file that is wrong can't be reported with.
	setClock(t, rotNow, "UTC")
	bad := writeConfig(t, `{"targets": {"prod": {"production": "yes"}}}`)
	if _, _, err := execute(t.Context(), base, rotSystems(), strings.NewReader(""), "--config", bad, "rot"); ExitCode(err) != ExitUsage {
		t.Errorf("a bad targets file: exit %d", ExitCode(err))
	}
}

func TestRotActionFilterAndText(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "staging", 40, "a1", "ok", "")
	base := h.write(t)
	setClock(t, rotNow, "UTC")
	cfg := writeConfig(t, rotConfig)
	out, _, err := execute(t.Context(), base, rotSystems(), strings.NewReader(""), "--config", cfg, "rot", "--action", "s r alpha")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ACTION", "LAST OK", "WHY", "s r alpha", "2026-04-22 on staging", "last succeeded 40 days ago, more than 30 days; only ever succeeded on staging, never on a production target", "1 of 1 process may have rotted"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "s r beta") {
		t.Errorf("--action left another process in:\n%s", out)
	}
	// Healthy processes are not listed without --all.
	good := rotHistory{}
	good.run("s r alpha", "prod", 1, "a1", "ok", "")
	out, _, _ = execute(t.Context(), good.write(t), rotSystems(), strings.NewReader(""), "--config", cfg, "rot", "--action", "s r alpha")
	if strings.Contains(out, "ACTION") || !strings.Contains(out, "no process may have rotted (1 process checked)") {
		t.Errorf("a healthy report:\n%s", out)
	}
}

// rotReport can be called by another report, and says the last good run on a
// target.
func TestRotReportIsCallable(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "staging", 3, "a-old", "ok", "")
	h.run("s r alpha", "staging", 1, "a-new", "ok", "")
	h.run("s r alpha", "prod", 2, "a-prod", "ok", "")
	h.run("s r alpha", "qa", 0.5, "a-failed", "failed", "")
	base := h.write(t)
	cfg := &config{Targets: map[string]*target{"prod": {Production: true}, "staging": {}, "qa": {}}}
	items := []checkItem{{path: []string{"s", "r", "alpha"}, act: rotSystems()[0].Resources[0].Actions[0]}}
	rows, sum, err := rotReport(t.Context(), store.Local(base), cfg, items, rotOptions{olderThan: 30 * 24 * time.Hour, now: rotNow}, os.Stderr)
	if err != nil || len(rows) != 1 || sum.Actions != 1 {
		t.Fatalf("%v %v %+v", err, rows, sum)
	}
	var onStaging []string
	for _, r := range rows[0].LastOK {
		if r.Target == "staging" {
			onStaging = append(onStaging, r.RunID)
		}
	}
	if !slices.Equal(onStaging, []string{"a-new"}) || len(rows[0].LastOK) != 2 {
		t.Errorf("last ok %+v", rows[0].LastOK)
	}
}

// A process is stale only when its last success ended MORE than --older-than ago.
func TestRotStaleBoundary(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a1", "ok", "")
	base := h.write(t)
	cfg := &config{Targets: map[string]*target{"prod": {Production: true}}}
	items := []checkItem{{path: []string{"s", "r", "alpha"}, act: rotSystems()[0].Resources[0].Actions[0]}}
	rows, _, err := rotReport(t.Context(), store.Local(base), cfg, items, rotOptions{olderThan: 30 * 24 * time.Hour, now: rotNow}, os.Stderr)
	if err != nil || len(rows[0].LastOK) != 1 {
		t.Fatal(err, rows)
	}
	ended := rows[0].LastOK[0].Ended
	for _, c := range []struct {
		after time.Duration
		stale bool
	}{{0, false}, {time.Second, true}} {
		rows, _, _ := rotReport(t.Context(), store.Local(base), cfg, items, rotOptions{olderThan: 30 * 24 * time.Hour, now: ended.Add(30*24*time.Hour + c.after)}, os.Stderr)
		if got := slices.ContainsFunc(rows[0].Reasons, func(r RotReason) bool { return r.Code == rotStale }); got != c.stale {
			t.Errorf("%s past the limit: stale %v, want %v", c.after, got, c.stale)
		}
	}
}

// A refused run and a broken lock are not runs of the process.
func TestRotARefusedRunIsNotARun(t *testing.T) {
	h := rotHistory{}
	h["s/r/alpha/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"r1","run":"refused","user":"ann","error":"not allowed","target":"prod"}`, rat(2, 0)),
	}
	h["s/r/beta/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"u1","run":"unlocked","user":"ann","reason":"crashed","target":"prod"}`, rat(2, 0)),
	}
	o := rot(t, h.write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "never-run")
	wantCodes(t, o, "s r beta", "never-run")
}

// The newest successful DIRECT run says whether the process changed, even when
// a use of it inside another process ended more recently.
func TestRotChangedLooksPastAUse(t *testing.T) {
	h := rotHistory{}
	h.run("s r inner", "prod", 5, "i1", "ok", "0123456789abcdef") // not the steps it has now
	h.lines("s r outer", "prod", 1, "o1", "ok", rotFP(), scoped)
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r inner", "changed")
}

func TestRotSummaryPlural(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 1, "a1", "ok", "")
	setClock(t, rotNow, "UTC")
	cfg := writeConfig(t, rotConfig)
	out, _, err := execute(t.Context(), h.write(t), rotSystems(), strings.NewReader(""), "--config", cfg, "rot")
	if err != nil || !strings.Contains(out, "3 of 4 processes may have rotted") {
		t.Errorf("%v\n%s", err, out)
	}
}

// The newest successful run says whether a process is stale, not the oldest.
func TestRotStaleUsesTheNewestSuccess(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 60, "a-old", "ok", "")
	h.run("s r alpha", "prod", 5, "a-new", "ok", "")
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha")
}

// A revert that failed undid nothing: the failed run stays listed.
func TestRotAFailedRevertDoesNotClear(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
	h.run("s r alpha", "prod", 3, "a-bad", "failed", "")
	h["s/r/alpha/target-prod"] = append(h["s/r/alpha/target-prod"],
		fmt.Sprintf(`{"time":%q,"run_id":"a-undo","run":"start","user":"ann","reverts":"a-bad","target":"prod"}`, rat(2, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"a-undo","run":"end","result":"failed","target":"prod"}`, rat(2, 2)))
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha", "last-failed")
}

// Only the newest direct run says whether the process changed.
func TestRotChangedComparesTheNewestRunOnly(t *testing.T) {
	h := rotHistory{}
	h.run("s r beta", "prod", 6, "b-old", "ok", "0123456789abcdef")
	h.run("s r beta", "prod", 2, "b-new", "ok", rotFP())
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r beta")
}

// One process listed is enough for --exit-code.
func TestRotExitCodeForOneProcess(t *testing.T) {
	h := rotHistory{}
	for _, a := range []string{"s r beta", "s r inner", "s r outer"} {
		h.run(a, "prod", 1, "x-"+strings.ReplaceAll(a, " ", "-"), "ok", map[bool]string{true: rotFP()}[a == "s r beta"])
	}
	h.run("s r alpha", "prod", 40, "a1", "ok", "")
	if o := rot(t, h.write(t), rotConfig, "--exit-code"); ExitCode(o.err) != ExitRotted || o.sum.Rotted != 1 {
		t.Errorf("exit %d, summary %+v", ExitCode(o.err), o.sum)
	}
}

// --action names a system, a resource or an action, not the start of a word.
func TestRotActionIsNotAWordPrefix(t *testing.T) {
	setClock(t, rotNow, "UTC")
	cfg := writeConfig(t, rotConfig)
	_, _, err := execute(t.Context(), t.TempDir(), rotSystems(), strings.NewReader(""), "--config", cfg, "rot", "--action", "s r alph")
	if ExitCode(err) != ExitUsage {
		t.Errorf("exit %d (%v)", ExitCode(err), err)
	}
}

// last_ok is newest first by when a run ended, which a resumed run can change.
func TestRotLastOKIsNewestFirst(t *testing.T) {
	h := rotHistory{}
	// Started long ago on prod, resumed and ended ok a day ago.
	h["s/r/alpha/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"p1","run":"start","user":"ann","target":"prod"}`, rat(10, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"p1","step":"x","result":"failed","target":"prod"}`, rat(10, 1)),
		fmt.Sprintf(`{"time":%q,"run_id":"p1","run":"end","result":"failed","target":"prod"}`, rat(10, 2)),
		fmt.Sprintf(`{"time":%q,"run_id":"p1","run":"start","resume":true,"user":"ann","target":"prod"}`, rat(1, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"p1","step":"x","result":"applied","target":"prod"}`, rat(1, 1)),
		fmt.Sprintf(`{"time":%q,"run_id":"p1","run":"end","result":"ok","target":"prod"}`, rat(1, 2)),
	}
	h.run("s r alpha", "staging", 5, "s1", "ok", "")
	l := rot(t, h.write(t), rotConfig).rows["s r alpha"].LastOK
	if len(l) != 2 || l[0].Target != "prod" || l[1].Target != "staging" {
		t.Errorf("last ok %+v", l)
	}
}

func TestRotShortSpans(t *testing.T) {
	for d, want := range map[time.Duration]string{30 * time.Second: "30 seconds", time.Second: "1 second", 0: "1 second", 90 * time.Second: "2 minutes", 36 * time.Hour: "1 day"} {
		if got := spanText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// A park that isn't due yet is waiting, not rot; one nobody resumed after it was
// due is, in its own words.
func TestRotAParkNobodyResumedIsListed(t *testing.T) {
	parkedRun := func(due float64) rotHistory {
		h := rotHistory{}
		h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
		dir := "s/r/alpha/target-prod"
		dueAt := rotNow.Add(-time.Duration(due * 24 * float64(time.Hour))).Format(time.RFC3339)
		h[dir] = append(h[dir],
			fmt.Sprintf(`{"time":%q,"run_id":"a-parked","run":"start","user":"ann","target":"prod"}`, rat(2, 0)),
			fmt.Sprintf(`{"time":%q,"run_id":"a-parked","step":"x","result":"parked","due":%q,"target":"prod"}`, rat(2, 1), dueAt),
			fmt.Sprintf(`{"time":%q,"run_id":"a-parked","run":"end","result":"parked","target":"prod"}`, rat(2, 2)))
		return h
	}
	// Due in a day: waiting.
	wantCodes(t, rot(t, parkedRun(-1).write(t), rotConfig), "s r alpha")
	// Due a day ago: nobody resumed it.
	o := rot(t, parkedRun(1).write(t), rotConfig)
	wantCodes(t, o, "s r alpha", "parked-overdue")
	if got := o.rows["s r alpha"].Reasons[0].Text; !strings.Contains(got, "parked on prod at step x, due ") || !strings.Contains(got, "not resumed (run a-parked)") {
		t.Errorf("text %q", got)
	}
}
