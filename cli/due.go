package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// The outcomes of `runs resume-due`, one for each parked run that was due.
const (
	dueResumed      = "resumed"            // the run went on and ended well
	dueParkedAgain  = "parked-again"       // it went on, and a step parked it again
	dueWindow       = "waiting-for-window" // due, but the target's window is closed: it stays parked
	dueRefused      = "refused"            // the rules, a plan, a reason or the process's changes stop it
	dueNeedsPerson  = "needs-person"       // it reached a step that a person must answer
	dueElsewhere    = "elsewhere"          // another process holds its lock: it is being resumed there
	dueNoLonger     = "no-longer-parked"   // another caller finished it, or ended it, since it was listed
	dueFailed       = "failed"             // a step failed
	dueNotResumable = "not-resumed"        // its target or action is gone, or its values can't be rebuilt
	dueStopped      = "interrupted"        // a signal stopped it
)

// dueBeforeResume, when set, is called before each due run is resumed: a test
// uses it to be the other caller that got there first.
var dueBeforeResume func(*runInfo)

// parkedRuns are the runs that are parked and are the run their state holds,
// soonest due first: those overdue come first, oldest due first.
func parkedRuns(ctx context.Context, g *globals, output string, warn io.Writer) ([]*runInfo, error) {
	runs, err := loadRuns(ctx, g, output, runQuery{keep: func(r *runInfo) bool {
		return r.Result == string(engine.Parked) && !r.ParkedUntil.IsZero()
	}}, warn)
	if err != nil {
		return nil, err
	}
	// A parked run that isn't the run its state holds: the state can't be read, or
	// is gone. It is listed with why, not left out, so a cron line doesn't say all is
	// well while a run is overdue.
	var st store.Store
	for _, r := range runs {
		if r.Resumable {
			continue
		}
		if st == nil {
			if st, err = g.openStore(ctx); err != nil {
				return nil, withCode(ExitUsage, err)
			}
		}
		r.unreadable = stateTrouble(ctx, st.Dir(r.log), r.ID)
	}
	slices.SortStableFunc(runs, func(a, b *runInfo) int { return a.ParkedUntil.Compare(b.ParkedUntil) })
	return runs, nil
}

// stateTrouble says why the state of dir doesn't hold run id as a parked run that
// can be resumed, without a path in it.
func stateTrouble(ctx context.Context, dir store.Dir, id string) string {
	data, err := dir.LoadState(ctx)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, store.ErrNotExist):
		return "its state is gone"
	case err != nil:
		return "its state couldn't be read"
	}
	var st struct {
		RunID string `json:"run_id"`
	}
	switch {
	case json.Unmarshal(data, &st) != nil:
		return "its state isn't readable: it is damaged"
	case st.RunID != id:
		return "its state holds another run"
	}
	return "its state doesn't say it is resumable"
}

// dueEntry is a parked run, in `runs due`.
type dueEntry struct {
	Type    string    `json:"type"` // "parked"
	RunID   string    `json:"run_id"`
	Action  string    `json:"action"`
	Target  string    `json:"target,omitempty"`
	Step    string    `json:"step"`
	Due     time.Time `json:"due"`
	Overdue bool      `json:"overdue"`
	// Unreadable says why the run can't be resumed, when its state can't be read.
	Unreadable string `json:"unreadable,omitempty"`
}

func runsDueCmd(g *globals) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "due",
		Short: "List the parked runs and when each is due, those overdue first",
		Long: `List the runs that are parked: a step waits for a time, and the process that ran it
has ended. Each line says the run, its action and target, the step it waits at and when it
is due; those that are due now come first, oldest first, then those not yet due.

'runs resume-due' goes on with the ones that are due. This command changes nothing. It lists what the state holds, which may include runs of targets
that are no longer in the targets file.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			runs, err := parkedRuns(cmd.Context(), g, output, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			at := now()
			out := cmd.OutOrStdout()
			if output == "json" {
				for _, r := range runs {
					writeJSON(out, dueEntry{Type: "parked", RunID: r.ID, Action: r.Action, Target: r.Target, Step: r.ParkedAt, Due: r.ParkedUntil.UTC(), Overdue: !r.ParkedUntil.After(at), Unreadable: r.unreadable})
				}
				return nil
			}
			if len(runs) == 0 {
				fmt.Fprintln(out, "no run is parked")
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "RUN\tACTION\tTARGET\tSTEP\tDUE")
			for _, r := range runs {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", short(r.ID), printable.Line(r.Action), printable.Line(dash(r.Target)), printable.Line(r.ParkedAt), dueText(r.ParkedUntil, at)+unreadableNote(r))
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&output, "output", "text", "text, or json for one JSON object per run")
	return cmd
}

func unreadableNote(r *runInfo) string {
	if r.unreadable == "" {
		return ""
	}
	return " could not read: " + r.unreadable
}

// dueText says when a run is due, and how long ago or from now.
func dueText(due, at time.Time) string {
	when := utc(due)
	if d := at.Sub(due); d >= 0 {
		return fmt.Sprintf("%s (overdue by %s)", when, spanText(d))
	}
	return fmt.Sprintf("%s (in %s)", when, spanText(due.Sub(at)))
}

// resumeResult is how one due run ended in `runs resume-due`.
type resumeResult struct {
	Type     string    `json:"type"` // "resume"
	RunID    string    `json:"run_id"`
	Action   string    `json:"action"`
	Target   string    `json:"target,omitempty"`
	Outcome  string    `json:"outcome"`
	ExitCode int       `json:"exit_code"`
	Due      time.Time `json:"due"`
	// Until is when the run is due again, when it parked again.
	Until time.Time `json:"until,omitzero"`
	Error string    `json:"error,omitempty"`
	// output is the run's own words, for a person to read when it went wrong.
	output string
}

// problem is the exit code of an outcome that needs someone, 0 for one that doesn't.
func (r resumeResult) problem() int {
	switch r.Outcome {
	case dueNeedsPerson:
		return ExitNeedsPerson
	case dueRefused, dueNotResumable, dueStopped:
		return r.ExitCode
	case dueFailed:
		return ExitFailed
	}
	return ExitOK
}

type resumeSummary struct {
	Type         string `json:"type"` // "summary"
	Due          int    `json:"due"`
	Resumed      int    `json:"resumed"`
	ParkedAgain  int    `json:"parked_again"`
	Waiting      int    `json:"waiting_for_window"`
	Refused      int    `json:"refused"`
	NeedsPerson  int    `json:"needs_person"`
	Elsewhere    int    `json:"elsewhere"`
	NoLongerPark int    `json:"no_longer_parked"`
	Failed       int    `json:"failed"`
	NotResumed   int    `json:"not_resumed"`
	Interrupted  int    `json:"interrupted,omitempty"`
	// Left is how many due runs a signal stopped it from starting.
	Left int `json:"left,omitempty"`
}

func (s *resumeSummary) add(r resumeResult) {
	s.Due++
	switch r.Outcome {
	case dueResumed:
		s.Resumed++
	case dueParkedAgain:
		s.ParkedAgain++
	case dueWindow:
		s.Waiting++
	case dueRefused:
		s.Refused++
	case dueNeedsPerson:
		s.NeedsPerson++
	case dueElsewhere:
		s.Elsewhere++
	case dueNoLonger:
		s.NoLongerPark++
	case dueFailed:
		s.Failed++
	case dueStopped:
		s.Interrupted++
	default:
		s.NotResumed++
	}
}

func (s resumeSummary) text() string {
	if s.Due == 0 {
		return "nothing is due"
	}
	var parts []string
	for _, p := range []struct {
		n    int
		word string
	}{{s.Resumed, "resumed"}, {s.ParkedAgain, "parked again"}, {s.Waiting, "waiting for the window"}, {s.Refused, "refused"}, {s.NeedsPerson, "need a person"},
		{s.Elsewhere, "being resumed elsewhere"}, {s.NoLongerPark, "no longer parked"}, {s.Failed, "failed"}, {s.NotResumed, "not resumed"}, {s.Interrupted, "interrupted"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.word))
		}
	}
	text := fmt.Sprintf("%d due: %s", s.Due, strings.Join(parts, ", "))
	if s.Left > 0 {
		text += fmt.Sprintf("; %d left for the next call", s.Left)
	}
	return text
}

func runsResumeDueCmd(g *globals) *cobra.Command {
	var output, reason, change string
	cmd := &cobra.Command{
		Use:   "resume-due",
		Short: "Go on with every parked run that is due: one cron line for all of them",
		Long: `Go on with every parked run whose due time has passed, as '--resume' of its action would:
the same values, the target's rules, window and reason, the check that the process didn't
change, the run's lock, and the history names who resumed it. It is meant for one cron or CI
schedule line, such as:

  */5 * * * *  mytool runs resume-due --reason "CHG-1234 scheduled cut-over"

Runs not yet due are left alone and write nothing. Only parked runs are resumed: a run that
stopped for another reason waits for a person to decide. It runs one at a time, oldest due
first, without a terminal, so a step that needs a person stops that run (exit 3).

Each run gets a line: resumed; parked again (a step parked it again); waiting for the window
(the target's maintenance window is closed: it stays parked, and --outside-window is for a
person); refused (the rules, a plan, a reason or a change of the process stop it); needs a
person; being resumed elsewhere (another process holds the run's lock); no longer parked (it
was finished or ended since it was listed); failed; or not resumed (its target or action is
gone, its values can't be rebuilt or changed in the target, or it is the apply of a plan or a rehearsal,
which 'apply FILE --resume' and 'rehearse' own). --reason is given to every resume, for targets that
require one; there is no default. --change does the same for a change ticket.

The exit code is 0 when nothing needs a person: nothing due, runs resumed or parked again,
waiting for the window, or resumed elsewhere. Otherwise it is the code of the problem, and 10
when the problems are of different kinds. A signal stops the
command: the run in hand stops as any run does, no other is started, and the exit code is the
signal's. A parked run whose state can't be read is a line of its own ("could not read") and a problem. --output json writes a line for each run and a
summary line.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			if *g.target != "" {
				return withCode(ExitUsage, errors.New("resume-due goes on with the runs that are due, on every target: leave --target out"))
			}
			runs, err := parkedRuns(cmd.Context(), g, output, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			at := now()
			var due []*runInfo
			for _, r := range runs {
				if !r.ParkedUntil.After(at) {
					due = append(due, r)
				}
			}
			// A signal stops the whole command: the run in hand stops as any run does,
			// and no other is started.
			ctx, stop := cancelOnSignal(cmd.Context())
			defer stop()
			cmd.SetContext(ctx)
			var cfg *config
			var inventoryErr error
			if len(due) > 0 {
				if cfg, err = loadConfig(g); err != nil {
					return withCode(ExitUsage, err)
				}
				inventoryErr = cfg.resolve(cmd.Context())
			}
			out := cmd.OutOrStdout()
			var sum resumeSummary
			sum.Type = "summary"
			var results []resumeResult
			stopped := ExitOK // the signal's code, when one stopped it
			for i, r := range due {
				if ctx.Err() != nil {
					stopped, sum.Left = runCode(ctx, errors.New("stopped")), len(due)-i
					break // a signal: the runs left are due next time
				}
				if dueBeforeResume != nil {
					dueBeforeResume(r)
				}
				var res resumeResult
				if r.unreadable != "" {
					res = resumeResult{Type: "resume", RunID: r.ID, Action: r.Action, Target: r.Target, Due: r.ParkedUntil.UTC(),
						Outcome: dueNotResumable, ExitCode: ExitUsage, Error: "could not read: " + r.unreadable}
				} else {
					res = resumeDueRun(cmd, g, cfg, r, strings.TrimSpace(reason), strings.TrimSpace(change))
				}
				results = append(results, res)
				sum.add(res)
				if output == "json" {
					writeJSON(out, res)
				} else {
					writeResume(out, res)
				}
				if stoppedCode(res.ExitCode) {
					stopped, sum.Left = res.ExitCode, len(due)-i-1
					break
				}
			}
			if output == "json" {
				writeJSON(out, sum)
			} else {
				fmt.Fprintln(out, sum.text())
			}
			if inventoryErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", inventoryErr)
			}
			if stopped != ExitOK {
				return withCode(stopped, fmt.Errorf("stopped by a signal, with %d due runs left for the next call", sum.Left))
			}
			return dueExit(results)
		},
	}
	f := cmd.Flags()
	f.StringVar(&reason, "reason", "", "why these runs are resumed, such as \"CHG-1234 scheduled cut-over\": given to each resume, for targets that require a reason; there is no default")
	f.StringVar(&change, "change", "", "the change ticket the resumes are made under, such as CHG-1234: given to each resume, for targets that require one; there is no default")
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per run and a summary")
	return cmd
}

// writeResume prints the line of one run, and what it said when it went wrong.
func writeResume(out io.Writer, r resumeResult) {
	where := ""
	if r.Target != "" {
		where = " on " + printable.Line(r.Target)
	}
	line := fmt.Sprintf("%-18s %s%s (run %s)", strings.ReplaceAll(r.Outcome, "-", " "), printable.Line(r.Action), where, short(r.RunID))
	switch {
	case r.Outcome == dueParkedAgain && !r.Until.IsZero():
		line += ": parked again until " + utc(r.Until)
	case r.Error != "":
		line += ": " + printable.Line(r.Error)
	}
	fmt.Fprintln(out, line)
	if r.output != "" {
		for l := range strings.Lines(r.output) {
			fmt.Fprintln(out, "    "+printable.Line(strings.TrimRight(l, "\n")))
		}
	}
}

// dueExit is the exit code of resume-due: 0 when nothing needs someone, the code
// of the problem when all are of one kind, and 10 when they differ.
func dueExit(results []resumeResult) error {
	code, n := ExitOK, 0
	for _, r := range results {
		p := r.problem()
		if p == ExitOK {
			continue
		}
		n++
		switch {
		case code == ExitOK:
			code = p
		case code != p:
			code = ExitFleet
		}
	}
	if code == ExitOK {
		return nil
	}
	return withCode(code, fmt.Errorf("%d of %d runs that were due need attention", n, len(results)))
}

// resumeDueRun goes on with one parked run that is due, as its action's --resume
// does, with the values the run recorded.
func resumeDueRun(cmd *cobra.Command, g *globals, cfg *config, r *runInfo, reason, change string) resumeResult {
	res := resumeResult{Type: "resume", RunID: r.ID, Action: r.Action, Target: r.Target, Due: r.ParkedUntil.UTC()}
	notResumed := func(format string, a ...any) resumeResult {
		res.Outcome, res.ExitCode, res.Error = dueNotResumable, ExitUsage, fmt.Sprintf(format, a...)
		return res
	}
	it, ok := findAction(g, r.Action)
	if !ok {
		return notResumed("the tool has no action %s any more", r.Action)
	}
	switch {
	case r.Plan != nil:
		// The plan file is a path on someone's machine that the history doesn't
		// give: the run is not resumed as a plain run of the action.
		return notResumed("it is the apply of plan %s, and the plan file isn't recorded: resume it with %s apply FILE --resume", r.Plan.ID, g.tool)
	case r.Reason == rehearsalReason:
		return notResumed("it is a rehearsal, and rehearse owns it: its undo is rehearse's to run")
	}
	tgt, name := (*target)(nil), ""
	if r.Target != "" {
		var err error
		if tgt, err = cfg.selectTarget(cmd.Context(), r.Target); err != nil || tgt == nil {
			return notResumed("target %s is not in the targets file, so the run can't be resumed here: resume it where the target is known, or end it with --abandon", r.Target)
		}
		name = tgt.name
	}
	// A value the target sets is today's, and the run's state is keyed by its
	// values: one that changed since the park would find no run.
	var changed []string
	for _, p := range it.act.Params {
		if now, fromTarget := tgt.value(p.Name); fromTarget {
			if was, recorded := r.Params[p.Name]; recorded && was != now {
				changed = append(changed, fmt.Sprintf("%s: was %s, now %s", p.Name, printable.Line(was), printable.Line(now)))
			}
		}
	}
	if len(changed) > 0 {
		return notResumed("the target's values changed since the run parked (%s): resume it by hand", strings.Join(changed, "; "))
	}
	// The values the run recorded, except those the target sets itself, which it
	// refuses as flags: what resumeCommand writes as flags.
	flags := make(map[string]*paramValue, len(it.act.Params))
	for _, p := range it.act.Params {
		flags[p.Name] = &paramValue{p: p, value: p.Default}
		v, recorded := r.Params[p.Name]
		if _, fromTarget := tgt.value(p.Name); fromTarget || !recorded || v == "" && p.Default == "" && p.Env == "" {
			continue
		}
		flags[p.Name].value, flags[p.Name].given = v, true
	}
	var buf bytes.Buffer
	sub := &cobra.Command{Use: cmd.Use}
	sub.SetOut(&buf)
	sub.SetErr(&buf)
	sub.SetIn(strings.NewReader(""))
	sub.SetContext(cmd.Context())
	gt := *g
	gt.target = &name
	err := runAction(sub, &gt, it.path, it.act, &runOpts{
		resume: true, resumeParked: true, nonInteractive: true, output: "text", reason: reason, change: change, flagValues: flags, cfg: cfg,
	})
	res.ExitCode = ExitCode(err)
	switch parked, isParked := errors.AsType[*engine.ParkedError](err); {
	case err == nil:
		res.Outcome = dueResumed
	case isParked && !parked.Still && !parked.Fresh:
		res.Outcome, res.Until = dueParkedAgain, parked.Due.UTC()
	case isParked && parked.Still:
		// Due by the list's clock, and not by the run's: clocks that differ a little.
		res.Outcome, res.Until = dueParkedAgain, parked.Due.UTC()
	case errors.Is(err, engine.ErrNotParked):
		res.Outcome, res.Error = dueNoLonger, "it was finished or ended since it was listed"
	case stoppedCode(res.ExitCode):
		res.Outcome, res.Error = dueStopped, "stopped by a signal"
	case res.ExitCode == ExitLocked:
		res.Outcome, res.Error = dueElsewhere, "another process holds its lock"
	case res.ExitCode == ExitOutsideWindow:
		text, _, _ := strings.Cut(err.Error(), "; to run now anyway")
		res.Outcome, res.Error = dueWindow, text
	case res.ExitCode == ExitNeedsPerson:
		res.Outcome, res.Error, res.output = dueNeedsPerson, err.Error(), tailLines(buf.String(), 8)
	case res.ExitCode == ExitNotAllowed, res.ExitCode == ExitPlanRefused, res.ExitCode == ExitUsage:
		res.Outcome, res.Error = dueRefused, err.Error()
	default:
		res.Outcome, res.Error, res.output = dueFailed, err.Error(), tailLines(buf.String(), 8)
	}
	return res
}

// findAction is the action the tool registers under the command path, as written
// in the history.
func findAction(g *globals, action string) (checkItem, bool) {
	for _, it := range g.all {
		if strings.Join(it.path, " ") == action {
			return it, true
		}
	}
	return checkItem{}, false
}
