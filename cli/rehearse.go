package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// The statuses of an action in a rehearsal.
const (
	rehearsedOK      = "ok"
	rehearsedBroke   = "broke"
	rehearsedNeeds   = "needs-person"
	rehearsedSkipped = "skipped"
)

// rehearsalReason is the reason every rehearsal run is started with, which
// `runs` shows.
const rehearsalReason = "rehearsal"

// RehearseResult is what `rehearse` says about one action, and one line of its
// --output json.
type RehearseResult struct {
	Type   string `json:"type"` // "rehearsal"
	Action string `json:"action"`
	Target string `json:"target"`
	Status string `json:"status"`
	// Step is the step a rehearsal broke at, or stopped at because it needed a
	// person.
	Step string `json:"step,omitempty"`
	// Error is what broke, or why the action was skipped.
	Error string `json:"error,omitempty"`
	RunID string `json:"run_id,omitempty"`
	// Reverted says the run was undone afterwards (Rehearsal.Undo). NothingToDo
	// says every step was in place already, so the run changed nothing.
	Reverted    bool `json:"reverted,omitzero"`
	NothingToDo bool `json:"nothing_to_do,omitzero"`
	// Output is the tail of what a broken run printed, for text output.
	output string
}

// rehearseSummary is the last line of `rehearse --output json`.
type rehearseSummary struct {
	Type        string `json:"type"` // "summary"
	Target      string `json:"target"`
	Actions     int    `json:"actions"`
	OK          int    `json:"ok"`
	Broke       int    `json:"broke"`
	NeedsPerson int    `json:"needs_person"`
	Skipped     int    `json:"skipped"`
}

var (
	errRehearsalBroke   = errors.New("some rehearsals broke")
	errNothingRehearsed = errors.New("nothing was rehearsed")
)

func rehearseCmd(g *globals) *cobra.Command {
	var action, output string
	cmd := &cobra.Command{
		Use:   "rehearse",
		Short: "Run the actions that opt in on a target that isn't production, and say which broke",
		Long: `Run, for real and with nobody there, each action that sets Rehearse, one after
another, against the target (--target, or the targets file's default), and say for
each whether it worked, broke (and at which step), needed a person, or was
skipped. It is for a cron job on staging, so that a process that has drifted from
the systems it touches breaks there, on a quiet night. To only look, change
nothing, use check.

It refuses a target marked "production": true in the targets file, a target the
file doesn't name, and a file in which no target is marked production, since it
couldn't tell staging from production.

A rehearsal is an ordinary run, started with the reason "rehearsal": runs lists it,
rot counts it, and the target's rules, window, plan requirement and locks all apply
as to any run. An action they refuse, or whose lock a person's run holds, is skipped,
not forced. Gates are passed as --yes does. A manual step can't be done by nobody: the
action is reported as needing a person at that step, which is not a break.

An action that sets Rehearse.Undo is undone afterwards with its own undos, when it
worked or needed a person, so the next rehearsal starts from the same place; an undo that
fails, or a step with no undo, is a break (the missing undo is seen before anything runs).
A run that broke is left as it is: the unfinished run is what a person reads (runs show),
then resumes or reverts. Until then the action isn't started again, and each night it is
reported as still broken, which is exit 1; one that stopped at a manual step is reported as
still waiting for a person, which is not. A person's own
unfinished run is skipped, and doesn't change the exit code.

The exit code is 0 when something
was rehearsed and nothing broke, 1 when any action broke, 6 when every action was
skipped, so a job can't pass having rehearsed nothing, and 2 when the rehearsal wasn't
allowed to start.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			cfg, err := loadConfig(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			tgt, err := rehearsalTarget(cmd, g, cfg)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			var items []checkItem
			matched := false
			for _, it := range g.all {
				name := strings.Join(it.path, " ")
				if action != "" && name != action && !strings.HasPrefix(name, action+" ") {
					continue
				}
				matched = true
				if it.act.Rehearse != nil {
					items = append(items, it)
				}
			}
			if len(items) == 0 {
				switch {
				case !matched && action != "":
					return withCode(ExitUsage, fmt.Errorf("--action %q matches no action; it is a system, a resource or an action, such as \"site release deploy\" or \"site release\"", action))
				case matched && action != "":
					return withCode(ExitUsage, fmt.Errorf("no action under --action %q sets Rehearse, so none is rehearsed", action))
				}
				return withCode(ExitUsage, errors.New("no action sets Rehearse, so none is rehearsed: set it on the actions that are safe to run unattended on staging"))
			}
			st, err := g.openStore(cmd.Context())
			if err != nil {
				return withCode(ExitUsage, err)
			}

			ctx, stop := cancelOnSignal(cmd.Context())
			defer stop()
			var results []RehearseResult
			report := func() rehearseSummary {
				sum := rehearseSummary{Type: "summary", Target: tgt.name, Actions: len(results)}
				for _, r := range results {
					switch r.Status {
					case rehearsedOK:
						sum.OK++
					case rehearsedBroke:
						sum.Broke++
					case rehearsedNeeds:
						sum.NeedsPerson++
					default:
						sum.Skipped++
					}
				}
				out := cmd.OutOrStdout()
				if output == "json" {
					for _, r := range results {
						writeJSON(out, r)
					}
					writeJSON(out, sum)
				} else {
					writeRehearseText(out, results, sum)
				}
				return sum
			}
			for _, it := range items {
				if ctx.Err() != nil {
					break
				}
				results = append(results, rehearseOne(ctx, cmd, g, st, cfg, tgt, it))
			}
			if ctx.Err() != nil {
				// Stopped: say what was done, so the actions already rehearsed aren't lost.
				if len(results) > 0 {
					report()
				}
				return withCode(runCode(ctx, ctx.Err()), ctx.Err())
			}
			sum := report()
			switch {
			case sum.Broke > 0:
				cmd.SilenceErrors = true
				return withCode(ExitFailed, errRehearsalBroke)
			case sum.OK+sum.NeedsPerson == 0:
				// Nothing ran: a job mustn't pass on that, night after night.
				cmd.SilenceErrors = true
				fmt.Fprintln(cmd.ErrOrStderr(), "nothing was rehearsed: every action was skipped")
				return withCode(ExitCouldntCheck, errNothingRehearsed)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only this action, such as "site release deploy", or all actions under "site release" or "site"`)
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per action and a summary")
	return cmd
}

// rehearsalTarget is the target to rehearse on, or why none is allowed.
func rehearsalTarget(cmd *cobra.Command, g *globals, cfg *config) (*target, error) {
	production := false
	for _, t := range cfg.Targets {
		production = production || t.Production
	}
	if !production {
		return nil, errors.New(`no target in the targets file is marked production, so rehearse can't tell staging from production: add "production": true to each target where it matters (see the targets file reference), so that a mistyped --target can't be one`)
	}
	tgt, err := cfg.selectTarget(cmd.Context(), *g.target)
	if err != nil {
		return nil, err
	}
	if tgt == nil {
		return nil, errors.New("rehearse needs a target: give --target, or set a default target in the targets file")
	}
	if cfg.inventoryOf(tgt.name) != "" {
		return nil, fmt.Errorf("target %s isn't one the targets file names (an inventory's targets can't be marked production), so rehearse won't run on it", printable.Line(tgt.name))
	}
	if tgt.Production {
		return nil, fmt.Errorf("target %s is marked production; rehearse runs only on a target that isn't", printable.Line(tgt.name))
	}
	return tgt, nil
}

// rehearseOne rehearses one action on the target, and undoes it when it asks.
func rehearseOne(ctx context.Context, parent *cobra.Command, g *globals, st store.Store, cfg *config, tgt *target, it checkItem) RehearseResult {
	name := strings.Join(it.path, " ")
	res := RehearseResult{Type: "rehearsal", Action: name, Target: tgt.name}
	flags := make(map[string]*paramValue, len(it.act.Params))
	for _, p := range it.act.Params {
		flags[p.Name] = &paramValue{p: p, value: p.Default}
	}
	values, run, err := actionValues(name, it.act.Params, tgt, flags)
	if err != nil {
		res.Status, res.Error = rehearsedSkipped, strings.TrimPrefix(err.Error(), name+" ")
		return res
	}
	if it.act.Rehearse.Undo {
		// Undo says the process can be undone, and that can be seen without a run: a
		// step with no undo is a break every night, not once.
		steps := it.act.Steps
		if it.act.Build != nil {
			var berr error
			if steps, berr = it.act.Build(maps.Clone(values)); berr != nil {
				res.Status, res.Error = rehearsedSkipped, berr.Error()
				return res
			}
		}
		for _, st := range steps {
			switch st.(type) {
			case *engine.Gate, *engine.Manual:
				continue // not a change a run makes
			}
			if engine.UndoOf(st) == nil {
				res.Status, res.Step = rehearsedBroke, st.Name()
				res.Error = fmt.Sprintf("Rehearse.Undo is set, but step %s has no undo, so the process can't be undone: give it one, or leave Undo off", st.Name())
				return res
			}
		}
	}
	// A run waiting to be resumed is somebody's: a person's, or a rehearsal that
	// broke and is yet to be read. A new run would replace its state.
	key := actionKey(it.path, tgt, run)
	if errors.Is(st.Dir(key).Held(ctx), store.ErrLocked) {
		res.Status, res.Error = rehearsedSkipped, skipReason(ExitLocked, nil)
		return res
	}
	waiting, rerr := readRuns(ctx, st, runQuery{action: name, target: tgt.name, limit: 1, lines: true, keep: func(r *runInfo) bool {
		return r.log == key && r.Resumable
	}}, io.Discard)
	if rerr != nil {
		// Without the history it can't be known that no run is waiting.
		res.Status, res.Error = rehearsedSkipped, "its history couldn't be read: "+rerr.Error()
		return res
	}
	if len(waiting) > 0 {
		w := waiting[0]
		res.RunID, res.Step = w.ID, w.FailedStep
		if w.Result == string(engine.Parked) {
			// Parked is waiting for a time, which is neither a pass nor a break.
			res.Status, res.Error = rehearsedSkipped, fmt.Sprintf("parked at step %s until %s, run %s: resume it or abandon it first (runs show %s)", w.ParkedAt, w.ParkedUntil.UTC().Format("Mon 2006-01-02 15:04 UTC"), short(w.ID), short(w.ID))
			return res
		}
		if w.Reason == rehearsalReason && stoppedAtManualStep(w) {
			// It asked for a person, as on the first night: still waiting, not broken.
			res.Status = rehearsedNeeds
			res.Error = fmt.Sprintf("still waiting for a person at step %s since %s, run %s (runs show %s)", w.FailedStep, w.Ended.UTC().Format("2006-01-02 15:04 MST"), short(w.ID), short(w.ID))
			return res
		}
		if w.Reason == rehearsalReason {
			// A rehearsal's own run that nobody has settled: it is still broken.
			res.Status = rehearsedBroke
			res.Error = fmt.Sprintf("still broken since %s, run %s: resume it or undo it first (runs show %s)", w.Ended.UTC().Format("2006-01-02 15:04 MST"), short(w.ID), short(w.ID))
			return res
		}
		res.Status, res.Error = rehearsedSkipped, fmt.Sprintf("unfinished run %s, not replaced: resume it or undo it first (runs show %s)", short(w.ID), short(w.ID))
		return res
	}
	var buf bytes.Buffer
	runIt := func(revert string) (string, error) {
		sub := &cobra.Command{Use: parent.Use}
		sub.SetOut(&buf)
		sub.SetErr(&buf)
		sub.SetIn(strings.NewReader(""))
		sub.SetContext(ctx)
		fl := make(map[string]*paramValue, len(flags))
		for k, v := range flags {
			c := *v
			fl[k] = &c
		}
		gt := *g
		gt.target = &tgt.name
		id := new(string)
		err := runAction(sub, &gt, it.path, it.act, &runOpts{
			yes: true, nonInteractive: true, output: "text", reason: rehearsalReason,
			flagValues: fl, cfg: cfg, runID: id, revert: revert,
		})
		return *id, err
	}
	id, err := runIt("")
	res.RunID = id
	switch code := ExitCode(err); {
	case err == nil:
		res.Status = rehearsedOK
	case code == ExitNeedsPerson:
		res.Status = rehearsedNeeds
		if se, ok := errors.AsType[*engine.StepError](err); ok {
			res.Step = se.Step
		}
	case code == ExitFailed:
		res.Status, res.Error = rehearsedBroke, err.Error()
		if se, ok := errors.AsType[*engine.StepError](err); ok {
			res.Step = se.Step
		}
		res.output = tailLines(buf.String(), 8)
		return res
	default:
		res.Status, res.Error = rehearsedSkipped, skipReason(code, err)
		return res
	}
	changed := changedSomething(ctx, st, name, tgt.name, id)
	res.NothingToDo = !changed && res.Status == rehearsedOK
	if it.act.Rehearse.Undo && id != "" && changed {
		buf.Reset()
		if undoID, rerr := runIt(id); rerr != nil {
			// The undo is part of the process, and it failed: staging is half
			// undone, or a step has no undo. The undo's own run is what a person reads.
			res.Status, res.RunID = rehearsedBroke, undoID
			if se, ok := errors.AsType[*engine.StepError](rerr); ok {
				res.Step = se.Step
			}
			res.Error = fmt.Sprintf("the undo of run %s failed: %v", short(id), rerr)
			res.output = tailLines(buf.String(), 8)
		} else {
			res.Reverted = true
		}
	}
	return res
}

// stoppedAtManualStep says the run stopped because a manual step needed a person,
// not because a step failed: a manual step, or a step, a gate too, that the
// target's rules handed to another person, which the run says by awaiting it.
func stoppedAtManualStep(r *runInfo) bool {
	handedOff := false
	for _, l := range r.Lines {
		if l.Step != "" && l.Step == r.FailedStep && l.Result == string(engine.Awaiting) {
			handedOff = true
		}
	}
	for _, l := range r.Lines {
		if l.Step != "" && l.Step == r.FailedStep && (l.Kind == "manual" || handedOff && l.Kind == "gate") {
			return true
		}
	}
	return false
}

// changedSomething says whether the run applied any step: a run that found
// everything in place changed nothing, and has nothing to undo.
func changedSomething(ctx context.Context, st store.Store, name, target, id string) bool {
	runs, err := readRuns(ctx, st, runQuery{action: name, target: target, lines: true, limit: 1, keep: func(r *runInfo) bool { return r.ID == id }}, io.Discard)
	if err != nil || len(runs) == 0 {
		return true // can't tell: undo it
	}
	for _, l := range runs[0].Lines {
		if l.Step != "" && l.Result == string(engine.Applied) {
			return true
		}
	}
	return false
}

// skipReason says why an action wasn't run, in words for the report.
func skipReason(code int, err error) string {
	switch code {
	case ExitLocked:
		return "busy: a run of it is in progress, so it is left alone"
	case ExitOutsideWindow:
		return "the target's maintenance window is closed"
	case ExitPlanRefused:
		return "the target needs an approved plan, or a plan can't be used: " + err.Error()
	case ExitNotAllowed:
		return "the target's rules don't let this user run it: " + err.Error()
	case ExitParked:
		return "parked: a rehearsal doesn't wait for a time, so it stopped at the park and left the run parked, neither passed nor broken (" + err.Error() + ")"
	}
	return err.Error()
}

// tailLines is the last n non-empty lines of text.
func tailLines(text string, n int) string {
	lines := slices.DeleteFunc(strings.Split(text, "\n"), func(l string) bool { return strings.TrimSpace(l) == "" })
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func writeRehearseText(out io.Writer, results []RehearseResult, sum rehearseSummary) {
	fmt.Fprintf(out, "rehearsed on target %s\n", printable.Line(sum.Target))
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, r := range results {
		var line string
		switch r.Status {
		case rehearsedOK:
			line = "ok" + undone(r)
		case rehearsedBroke:
			line = "BROKE"
			if r.Step != "" {
				line += " at step " + r.Step
			}
			line += ": " + r.Error
			if r.RunID != "" && !strings.Contains(r.Error, short(r.RunID)) {
				line += " (run " + short(r.RunID) + ", left as it stopped; see runs show)"
			}
		case rehearsedNeeds:
			if r.Error != "" {
				line = r.Error // still waiting, from an earlier night
				break
			}
			line = "needs a person at step " + r.Step + undone(r)
			if !r.Reverted {
				line += "; the target is left as the run stopped"
			}
		default:
			line = "skipped: " + r.Error
		}
		fmt.Fprintf(w, "%s\t%s\n", printable.Line(r.Action), printable.Line(line))
	}
	w.Flush()
	for _, r := range results {
		if r.Status == rehearsedBroke && r.output != "" {
			fmt.Fprintf(out, "\noutput of %s before it broke:\n", printable.Line(r.Action))
			for l := range strings.SplitSeq(r.output, "\n") {
				fmt.Fprintf(out, "  %s\n", printable.Line(l))
			}
		}
	}
	fmt.Fprintf(out, "%s: %d ok, %d broke, %d needed a person, %d skipped\n", plural(sum.Actions, "action"), sum.OK, sum.Broke, sum.NeedsPerson, sum.Skipped)
}

// undone says what became of a rehearsal that worked, for the text.
func undone(r RehearseResult) string {
	switch {
	case r.NothingToDo:
		return ", nothing to do"
	case r.Reverted:
		return ", undone"
	}
	return ""
}
