package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"uuid"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// A fleet run is one command that runs an action on many targets: --targets
// picks them, --concurrency says how many run at once. Each target's run is
// the run `--target T` makes, by the same code (runAction): its own lock,
// state, audit lines, history, rules, window, plan requirement, confirmation
// and secrets, so nothing a target refuses is bypassed because it is part of a
// fleet. This file only chooses the targets, starts the runs, keeps their
// output apart and says how they ended.

// ExitFleet is the exit code of a fleet run whose targets that didn't succeed
// ended in different ways. See fleetCode.

// fleetSignals gives the fleet its context, which a signal cancels. A test
// replaces it to make the runs, which have their own, hear a signal first.
var fleetSignals = cancelOnSignal

// fleetOpts are what --targets and --concurrency ask.
type fleetOpts struct {
	targets     string
	concurrency int
	// canary, maxFailures and fleetID are --canary, --max-failures and --fleet.
	canary, maxFailures, fleetID string
	// ...Given say the flag was on the command line.
	concurrencyGiven, canaryGiven, maxFailuresGiven, fleetGiven bool
}

// fleetResult is how one target's run ended.
type fleetResult struct {
	Target string
	// Code is the exit code of its run; -1 for a target that never started.
	Code  int
	RunID string
	Err   error
	// Note says why a target didn't start, or why it didn't run again.
	Note string
}

func (r fleetResult) word() string {
	if r.Code < 0 {
		return "not-started"
	}
	return endResults[r.Code]
}

// stoppedCode says a run was stopped by a signal.
func stoppedCode(code int) bool {
	return code == ExitInterrupted || code == ExitTerminated || code == ExitHangup
}

// refusedCodes are the codes of a run that the target's rules, window or plan
// requirement refused to start.
func refusedCode(code int) bool {
	return code == ExitOutsideWindow || code == ExitPlanRefused || code == ExitNotAllowed
}

// selectTargets returns the targets --targets names, in name order, each
// once: a list of names and patterns (*, ? and [a-z], as a shell's) separated
// by commas. A name or pattern that matches no target is an error, so a typo
// doesn't leave a target out without a word.
func (c *config) selectTargets(ctx context.Context, spec string) ([]*target, error) {
	// The inventories are run when an item may name one of their targets: a
	// pattern, or a name the file doesn't have.
	for item := range strings.SplitSeq(spec, ",") {
		if item = strings.TrimSpace(item); strings.ContainsAny(item, `*?[\`) || c.Targets[item] == nil && item != "" {
			if err := c.resolve(ctx); err != nil {
				return nil, err
			}
			break
		}
	}
	chosen := map[string]*target{}
	for item := range strings.SplitSeq(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, errors.New("--targets: give target names or patterns separated by commas, such as web-1,web-2 or 'web-*'")
		}
		if !strings.ContainsAny(item, `*?[\`) {
			t, err := c.selectTarget(ctx, item)
			if err != nil {
				return nil, fmt.Errorf("--targets: %w", err)
			}
			chosen[item] = t
			continue
		}
		matched := false
		for name, t := range c.Targets {
			ok, err := path.Match(item, name)
			if err != nil {
				return nil, fmt.Errorf("--targets: %q isn't a pattern: %v", item, err)
			}
			if ok {
				chosen[name], matched = t, true
			}
		}
		if !matched {
			return nil, fmt.Errorf("--targets: nothing matches %q; the targets are %s", item, strings.Join(slices.Sorted(maps.Keys(c.Targets)), ", "))
		}
	}
	out := make([]*target, 0, len(chosen))
	for _, name := range slices.Sorted(maps.Keys(chosen)) {
		out = append(out, chosen[name])
	}
	return out, nil
}

// needsPerson says why a run of the action on t would stop to ask a person,
// whatever else happens, or "": a confirm target, a Gate, or a Manual step
// that can't tell it is done. With several targets at once nobody can answer,
// and the run would fail at that step after the ones before it changed things.
func needsPerson(tgt *target, steps []engine.Step, yes bool) string {
	for _, s := range steps {
		switch s := s.(type) {
		case *engine.Gate:
			if !yes {
				return "its step " + printable.Line(s.StepName) + " asks for confirmation"
			}
		case *engine.Manual:
			if s.Done == nil {
				return "its step " + printable.Line(s.StepName) + " is done by a person"
			}
		}
	}
	if tgt.Confirm && !yes {
		return "the target asks for confirmation"
	}
	return ""
}

// runFleet runs act on each target --targets names.
func runFleet(cmd *cobra.Command, g *globals, path []string, act Action, o *runOpts, f fleetOpts) (err error) {
	stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	switch o.output {
	case "text":
	case "json":
		defer func() { writeJSON(stdout, newEndEvent(err)) }()
	default:
		return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", o.output))
	}
	if f.targets == "" {
		return withCode(ExitUsage, errors.New("--targets: give target names or patterns separated by commas, such as web-1,web-2 or 'web-*'"))
	}
	if f.concurrency < 1 {
		return withCode(ExitUsage, fmt.Errorf("--concurrency must be at least 1, not %d", f.concurrency))
	}
	if *g.target != "" {
		return withCode(ExitUsage, errors.New("--targets and --target are two ways to pick targets: give one"))
	}
	for _, no := range []struct {
		on   bool
		flag string
		why  string
	}{
		{o.plan != "", "--plan", "a plan is for one target's values, approved by someone else"},
		{o.revert != "", "--revert", "undoing a run is done target by target, with --target"},
		{o.unlock, "--unlock", "break a lock on one target, with --target"},
		{o.abandon, "--abandon", "end a parked run on one target, with --target"},
		{o.exitCode, "--exit-code", "its code is for one dry run"},
		{o.allowChanged, "--allow-changed", "a fleet resumes only runs whose steps haven't changed"},
	} {
		if no.on {
			return withCode(ExitUsage, fmt.Errorf("--targets can't be used with %s yet: %s", no.flag, no.why))
		}
	}
	switch {
	case o.resume && f.fleetID == "":
		return withCode(ExitUsage, errors.New("--resume with --targets continues a fleet run: name it with --fleet ID (from its summary, or `runs --fleet`), and give the same --targets"))
	case !o.resume && f.fleetGiven:
		return withCode(ExitUsage, errors.New("--fleet is for --resume with --targets: it names the fleet run to continue"))
	}
	reason := strings.TrimSpace(o.reason)
	if !oneLine(reason) || len(reason) > maxReason {
		return withCode(ExitUsage, fmt.Errorf("--reason must be one line of text, at most %d bytes", maxReason))
	}
	cfg, err := loadConfig(g)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	if o.resume {
		// What exists must be known to tell whether the selection is the fleet's.
		if err := cfg.resolve(cmd.Context()); err != nil {
			return withCode(ExitUsage, err)
		}
	}
	targets, err := cfg.selectTargets(cmd.Context(), f.targets)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	names := make([]string, len(targets))
	for i, t := range targets {
		names[i] = t.name
	}
	canary, err := parseCanary(f.canary, names)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	limit, err := parseMaxFailures(f.maxFailures, len(targets))
	if err != nil {
		return withCode(ExitUsage, err)
	}
	// One open of the store, to say once what is wrong with it and to give the
	// --state-dir warning once. Each target opens its own after that: a store
	// keeps what it has learned of how well the shared one answers, and one
	// target's trouble is not another's.
	if _, err := g.openStore(cmd.Context()); err != nil {
		return withCode(ExitUsage, err)
	}
	id := uuid.New().String()
	var plan map[string]fleetTargetPlan // by target, for a resumed fleet
	if o.resume {
		if id, plan, err = resolveFleet(cmd.Context(), g, path, act, cfg, targets, o, f.fleetID, stderr); err != nil {
			return err
		}
	}
	if f.concurrency > 1 && !o.dryRun {
		if err := fleetNeedsPerson(g, path, act, cfg, targets, o); err != nil {
			return err
		}
	}

	signalCtx, stop := fleetSignals(cmd.Context())
	defer stop()
	// The signal reaches each running target's own handler as well as the
	// fleet's, and a target can end, and free its place, before the fleet's
	// handler has run. So a target that ends because its context was cancelled
	// stops the fleet itself, with the same cause, before its place is freed.
	ctx, stopFleet := context.WithCancelCause(signalCtx)
	defer stopFleet(nil)
	width := 0
	for _, n := range names {
		width = max(width, utf8.RuneCountInString(n))
	}
	var mu sync.Mutex // one line at a time, from every target, to the terminal or the pipe
	results := make([]fleetResult, len(targets))
	for i, n := range names {
		results[i] = fleetResult{Target: n, Code: -1}
		if p, ok := plan[n]; ok && p.left != nil {
			results[i] = fleetResult{Target: n, Code: ExitOK, RunID: p.left.ID, Note: "succeeded in this fleet already"}
		}
	}

	// A stopping rule (a failed canary, too many failures, a store that didn't
	// answer) is recorded, under stopMu, by the target that triggered it before
	// that target's place is freed, and the loop decides whether to start another
	// target only after it has taken a place. So a target that ends can't free a
	// place for one more to start before the rule it set is in force: the same
	// order as a signal's (see stopFleet). A rule fires only after a target did
	// not succeed, so a fleet that was stopped never ends with exit code 0.
	var (
		stopMu     sync.Mutex
		stopReason string
		failures   int
		stopCh     = make(chan struct{})
	)
	stopWith := func(reason string) {
		stopMu.Lock()
		defer stopMu.Unlock()
		if stopReason == "" {
			stopReason = reason
			close(stopCh)
		}
	}
	halted := func() bool {
		if ctx.Err() != nil {
			return true
		}
		select {
		case <-stopCh:
			return true
		default:
			return false
		}
	}
	isCanary := map[int]bool{}
	for _, i := range canary {
		isCanary[i] = true
	}
	// record notes how target i ended, and sets the rules it triggers.
	record := func(i int, res fleetResult, runErr error) {
		results[i] = res
		if _, ok := errors.AsType[*storeError](runErr); ok {
			first, _, _ := strings.Cut(printable.Line(runErr.Error()), "\n")
			stopWith(fmt.Sprintf("the state store failed for %s (%s), and the other targets use it", res.Target, first))
		}
		if isCanary[i] && res.Code != ExitOK && !stoppedCode(res.Code) {
			stopWith(fmt.Sprintf("canary %s did not succeed", res.Target))
		}
		if countsAsFailure(res.Code) {
			stopMu.Lock()
			failures++
			over := limit >= 0 && failures > limit
			n := failures
			stopMu.Unlock()
			if over {
				stopWith(fmt.Sprintf("%s failed, more than --max-failures %s allows", plural(n, "target"), strings.TrimSpace(f.maxFailures)))
			}
		}
	}

	runOne := func(i int) {
		if halted() {
			return // stopped while this target waited for its place: it never starts
		}
		name := names[i]
		prefix := fmt.Sprintf("%-*s | ", width, name)
		errw := &prefixWriter{mu: &mu, w: stderr, prefix: prefix, buffered: f.concurrency > 1}
		var outw io.Writer = &prefixWriter{mu: &mu, w: stdout, prefix: prefix, buffered: f.concurrency > 1}
		if o.output == "json" {
			outw = &lockedWriter{mu: &mu, w: stdout} // the events carry their target
		}
		sub := &cobra.Command{Use: cmd.Use}
		sub.SetOut(outw)
		sub.SetErr(errw)
		sub.SetIn(cmd.InOrStdin())
		sub.SetContext(ctx)
		gt := *g
		gt.target = &name
		ot := *o
		ot.fleet = id
		ot.fleetTargets = names
		ot.cfg = cfg
		ot.runID = new(string)
		ot.stopped = stopFleet
		ot.resume = plan[name].resume
		if f.concurrency > 1 {
			ot.nonInteractive = true // nobody can answer two runs at once
		}
		runErr := runAction(sub, &gt, path, act, &ot)
		if runErr != nil {
			fmt.Fprintf(errw, "Error: %s\n", runErr)
		}
		for _, w := range []io.Writer{outw, errw} {
			if pw, ok := w.(*prefixWriter); ok {
				pw.flush()
			}
		}
		runID := *ot.runID
		if o.dryRun {
			runID = "" // a dry run writes no history, so there is no run to show
		}
		fleetBeforeRecord()
		record(i, fleetResult{Target: name, Code: ExitCode(runErr), RunID: runID, Err: runErr}, runErr)
		fleetAfterRecord()
	}

	// runPhase starts the targets at idx in name order, as many at a time as
	// --concurrency says, none once the fleet has been stopped, and waits for
	// them all to end.
	sem := make(chan struct{}, f.concurrency)
	runPhase := func(idx []int) {
		var wg sync.WaitGroup
	start:
		for _, i := range idx {
			if p, ok := plan[names[i]]; ok && p.left != nil {
				continue // succeeded already
			}
			if halted() {
				break
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break start
			case <-stopCh:
				break start
			}
			if halted() { // stopped while waiting for a place
				<-sem
				break
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				runOne(i)
			}()
		}
		wg.Wait()
	}
	all := make([]int, len(targets))
	for i := range all {
		all[i] = i
	}
	if len(canary) > 0 {
		// The canary targets first; the rest only if every one succeeded.
		runPhase(canary)
		for _, i := range canary {
			if results[i].Code != ExitOK && !halted() {
				stopWith(fmt.Sprintf("canary %s did not succeed", results[i].Target))
			}
		}
		all = slices.DeleteFunc(all, func(i int) bool { return isCanary[i] })
	}
	runPhase(all)

	stopMu.Lock()
	why := stopReason
	stopMu.Unlock()
	for i := range results {
		if results[i].Code < 0 && results[i].Note == "" {
			results[i].Note = cmp.Or(why, "the fleet was stopped first")
		}
	}
	code := fleetCode(ctx, results)
	var counts fleetCounts
	for _, r := range results {
		counts.add(r)
	}
	if o.output == "json" {
		writeJSON(&lockedWriter{mu: &mu, w: stdout}, newFleetEvent(id, results, counts, why))
	} else {
		mu.Lock()
		writeFleetTable(stdout, id, results, counts, why)
		mu.Unlock()
	}
	if code == ExitOK {
		return nil
	}
	if counts.parked == len(results)-counts.ok {
		return withCode(code, fmt.Errorf("%d of %d targets are parked, waiting for a time: --fleet %s --resume goes on once they are due", counts.parked, len(results), id))
	}
	return withCode(code, fmt.Errorf("%d of %d targets did not succeed", len(results)-counts.ok, len(results)))
}

// fleetBeforeRecord is called as a target that ended is about to record how it
// ended and any stopping rule it triggers, before its place is freed. A test
// uses it to give a loop that wrongly runs ahead of the record time to show it.
var fleetBeforeRecord = func() {}

// fleetAfterRecord is called once a target that ended has recorded how it ended
// and any stopping rule it triggers, still before its place is freed. A test uses
// it to hold other targets until the rule is in force, so that what they do
// after it doesn't depend on timing.
var fleetAfterRecord = func() {}

// fleetNeedsPerson refuses, before any target starts, a fleet whose runs would
// stop to ask a person: with several at once nobody can answer them.
func fleetNeedsPerson(g *globals, path []string, act Action, cfg *config, targets []*target, o *runOpts) error {
	var why []string
	for _, t := range targets {
		steps := act.Steps
		if act.Build != nil {
			values, _, err := actionValues(strings.Join(path, " "), act.Params, t, o.flagValues)
			if err != nil {
				continue // that target says so when it runs
			}
			if steps, err = act.Build(maps.Clone(values)); err != nil {
				continue
			}
		}
		if w := needsPerson(t, steps, o.yes); w != "" {
			why = append(why, t.name+": "+w)
		}
	}
	if len(why) == 0 {
		return nil
	}
	return withCode(ExitUsage, fmt.Errorf("with --concurrency above 1 no run can ask a person, and these would: %s; "+
		"give --yes for confirmations, or run them one at a time with --concurrency 1 (a step that is done by a person needs a Done check to run with several at once)", strings.Join(why, "; ")))
}

// fleetCode is the exit code of a fleet run. It says how the targets that
// didn't succeed ended; who ran and who didn't is in the summary:
//   - 0 when every target succeeded;
//   - the signal's code when a signal stopped the fleet, as for a single run;
//   - otherwise the code that every target that didn't succeed ended with, when
//     they all ended the same way, so a fleet of one exits as its run does, and
//     39 successes and one failure exit 1;
//   - otherwise ExitFleet.
//
// A target that wasn't started because the fleet was stopped by a rule (a failed
// canary, too many failures, a store that didn't answer) isn't counted: the
// targets that did not succeed, which stopped it, are.
func fleetCode(ctx context.Context, results []fleetResult) int {
	code := ExitOK
	for _, r := range results {
		switch {
		case r.Code == ExitOK:
		case r.Code < 0 && ctx.Err() == nil:
			// Never started because a stopping rule fired, after targets that did
			// not succeed: they set the code, and this one ended in no way.
		case code == ExitOK:
			code = r.Code
		case code != r.Code:
			code = ExitFleet
		}
	}
	if code != ExitOK && ctx.Err() != nil {
		return runCode(ctx, errors.New("stopped")) // a target that never started ended with this too
	}
	return code
}

// fleetCounts groups how the targets ended.
type fleetCounts struct{ ok, failed, refused, usage, stopped, notStarted, parked int }

func (c *fleetCounts) add(r fleetResult) {
	switch {
	case r.Code == ExitOK:
		c.ok++
	case r.Code < 0:
		c.notStarted++
	case r.Code == ExitParked:
		c.parked++ // waiting for a time, not failed
	case refusedCode(r.Code):
		c.refused++
	case r.Code == ExitUsage:
		c.usage++ // the run was refused for what it was given, or couldn't start
	case stoppedCode(r.Code):
		c.stopped++
	default:
		c.failed++
	}
}

// summary is "3 of 5 targets succeeded (1 failed, 1 refused, 1 usage)".
func (c fleetCounts) summary() string {
	n := c.ok + c.failed + c.refused + c.usage + c.stopped + c.notStarted + c.parked
	var parts []string
	for _, p := range []struct {
		n    int
		word string
	}{{c.failed, "failed"}, {c.parked, "parked"}, {c.refused, "refused"}, {c.usage, "usage"}, {c.stopped, "interrupted"}, {c.notStarted, "not started"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.word))
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d of %d targets succeeded", c.ok, n)
	}
	return fmt.Sprintf("%d of %d targets succeeded (%s)", c.ok, n, strings.Join(parts, ", "))
}

// detail is the first line of why a target didn't succeed, cut to fit a table.
func (r fleetResult) detail() string {
	switch {
	case r.Code < 0:
		return "not started: " + r.Note
	case r.Err == nil:
		return r.Note // a target left alone says why
	}
	text, _, _ := strings.Cut(printable.Line(r.Err.Error()), "\n")
	if utf8.RuneCountInString(text) > 90 {
		text = string([]rune(text)[:89]) + "…"
	}
	return text
}

func writeFleetTable(w io.Writer, id string, results []fleetResult, c fleetCounts, stopped string) {
	tw, rw := len("target"), len("result")
	for _, r := range results {
		tw = max(tw, utf8.RuneCountInString(r.Target))
		rw = max(rw, len(r.word()))
	}
	fmt.Fprintf(w, "\n%-*s  %-*s  %-8s  %s\n", tw, "target", rw, "result", "run", "detail")
	for _, r := range results {
		run := "-"
		if r.RunID != "" {
			run = short(r.RunID)
		}
		row := fmt.Sprintf("%-*s  %-*s  %-8s", tw, r.Target, rw, r.word(), run)
		if d := r.detail(); d != "" {
			row += "  " + d
		}
		fmt.Fprintln(w, strings.TrimRight(row, " "))
	}
	fmt.Fprintf(w, "%s\n", c.summary())
	if stopped != "" {
		fmt.Fprintf(w, "the rest weren't started: %s\n", printable.Line(stopped))
	}
	fmt.Fprintf(w, "fleet %s\n", id)
}

// fleetEvent is the line --output json writes after the targets' own events and
// before the command's end event.
type fleetEvent struct {
	V           int                `json:"v"`
	Event       string             `json:"event"`
	FleetID     string             `json:"fleet_id"`
	Results     []fleetEventResult `json:"results"`
	OK          int                `json:"ok"`
	Failed      int                `json:"failed"`
	Parked      int                `json:"parked"`
	Refused     int                `json:"refused"`
	Usage       int                `json:"usage"`
	Interrupted int                `json:"interrupted"`
	NotStarted  int                `json:"not_started"`
	// Stopped says why the rest of the targets weren't started, when a rule
	// (a failed canary, too many failures, a store that didn't answer) stopped
	// the fleet.
	Stopped string `json:"stopped,omitempty"`
}

type fleetEventResult struct {
	Target   string `json:"target"`
	Result   string `json:"result"`
	ExitCode *int   `json:"exit_code,omitempty"` // none for a target that never started
	RunID    string `json:"run_id,omitempty"`
	Error    string `json:"error,omitempty"`
	// Note says why a target didn't start, or why it didn't run again.
	Note string `json:"note,omitempty"`
}

func newFleetEvent(id string, results []fleetResult, c fleetCounts, stopped string) fleetEvent {
	e := fleetEvent{V: engine.EventVersion, Event: "fleet", FleetID: id, OK: c.ok, Failed: c.failed, Parked: c.parked, Refused: c.refused, Usage: c.usage, Interrupted: c.stopped, NotStarted: c.notStarted, Stopped: stopped}
	for _, r := range results {
		er := fleetEventResult{Target: r.Target, Result: r.word(), RunID: r.RunID, Note: r.Note}
		if r.Code >= 0 {
			code := r.Code
			er.ExitCode = &code
		}
		if r.Err != nil {
			er.Error = r.Err.Error()
			if ee, ok := r.Err.(*exitError); ok {
				er.Error = ee.raw()
			}
		}
		e.Results = append(e.Results, er)
	}
	return e
}

// lockedWriter writes whole writes one at a time: the events of runs that go
// at once are each one write, so they never meet in the middle of a line.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// prefixWriter starts each line of what it is given with prefix. A buffered one
// writes a line only when it is complete, so runs at once don't mix their
// lines; one that isn't writes through, as soon as it can, so a question that
// waits for an answer shows before it.
type prefixWriter struct {
	mu       *sync.Mutex
	w        io.Writer
	prefix   string
	buffered bool

	buf []byte // buffered: the part of a line so far
	mid bool   // write-through: the line has its prefix
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.buffered {
		for rest := b; len(rest) > 0; {
			if !p.mid {
				io.WriteString(p.w, p.prefix)
				p.mid = true
			}
			line, tail, nl := cutLine(rest)
			p.w.Write(line)
			if nl {
				p.mid = false
			}
			rest = tail
		}
		return len(b), nil
	}
	p.buf = append(p.buf, b...)
	for {
		i := slices.Index(p.buf, '\n')
		if i < 0 {
			break
		}
		p.w.Write(append([]byte(p.prefix), p.buf[:i+1]...))
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}

// flush writes what is left of a last line that has no newline.
func (p *prefixWriter) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.buf) > 0 {
		p.w.Write(append(append([]byte(p.prefix), p.buf...), '\n'))
		p.buf = nil
	}
	if p.mid {
		io.WriteString(p.w, "\n")
		p.mid = false
	}
}

// cutLine returns the first line of b with its newline, the rest, and whether
// the line ended.
func cutLine(b []byte) (line, rest []byte, nl bool) {
	if i := slices.Index(b, '\n'); i >= 0 {
		return b[:i+1], b[i+1:], true
	}
	return b, nil, false
}
