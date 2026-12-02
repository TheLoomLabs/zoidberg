package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// The reasons `rot` gives for listing a process.
const (
	rotNeverRun       = "never-run"
	rotNeverSucceeded = "never-succeeded"
	rotStale          = "stale"
	rotLastFailed     = "last-failed"
	rotParkedOverdue  = "parked-overdue"
	rotStagingOnly    = "staging-only"
	rotChanged        = "changed"
)

// RotRow is one process in `rot`: its reasons for being listed (none for a
// process the report found fine, shown with --all) and the newest successful
// run on each target, which another report can use as the last good run.
type RotRow struct {
	Type    string      `json:"type"` // "process"
	Action  string      `json:"action"`
	Reasons []RotReason `json:"reasons"`
	// Runs is how many runs of the process the history has: its own and its uses
	// inside others.
	Runs int `json:"runs"`
	// LastOK is the newest successful run on each target, newest first.
	LastOK []RotRun `json:"last_ok"`
}

// RotReason is why a process is listed: a code and the sentence for a person.
type RotReason struct {
	Code string `json:"code"`
	Text string `json:"text"`
	// RunIDs are the runs the reason is about, in full, for `runs show` and
	// `--revert`: the failed runs, or the last successful one.
	RunIDs []string `json:"run_ids,omitempty"`
}

// RotRun is one run of a process, as `rot` counts it.
type RotRun struct {
	RunID  string    `json:"run_id"`
	Target string    `json:"target,omitempty"`
	Ended  time.Time `json:"ended"`
	// Via is the action whose run this was a use in, when the process ran as a
	// part of another.
	Via string `json:"via,omitempty"`
}

// rotSummary is the last line of `rot --output json`.
type rotSummary struct {
	Type       string `json:"type"` // "summary"
	Actions    int    `json:"actions"`
	Rotted     int    `json:"rotted"`
	Incomplete bool   `json:"incomplete,omitzero"` // some history couldn't be read
	// NoProduction is set when no target is marked production, so that
	// staging-only isn't reported.
	NoProduction bool `json:"no_production_target,omitzero"`
}

// rotOptions are what a report is asked for.
type rotOptions struct {
	// olderThan is how long a process may go without a successful run.
	olderThan time.Duration
	now       time.Time
}

// rotRunInfo is a run of a process, from the history.
type rotRunInfo struct {
	RotRun
	started time.Time
	result  string
	revert  bool // it undid another run
	reverts string
	process string
	params  map[string]string
	log     string // the audit log's key, to ask whether a run still holds its lock
	// parkedUntil and parkedAt are when a parked run is due and the step it waits at.
	parkedUntil time.Time
	parkedAt    string
	outerRun    string // for a use, the run it was a part of
}

// rotReport answers, for each of items, whether the history proves it still
// works. cfg says which targets are production. The history is read through
// readRuns, a run at a time; what it couldn't read is warned on warn and
// reported as incomplete.
func rotReport(ctx context.Context, st store.Store, cfg *config, items []checkItem, opts rotOptions, warn io.Writer) ([]RotRow, rotSummary, error) {
	cw := &countingWriter{w: warn}
	runs := map[string][]*rotRunInfo{} // by action
	reverted := map[string]bool{}      // IDs of runs that a revert undid
	collect := func(r *runInfo) bool {
		switch r.Result {
		case "refused", "unlocked", "dry-run", "":
			return false // not a run of the process (a dry run that made a credential has a history, and changed nothing)
		}
		// A dry run that made a credential and was killed has no end line, so its
		// result isn't dry-run: its start line says what it was.
		if slices.ContainsFunc(r.Lines, func(l auditLine) bool { return l.DryRun }) {
			return false
		}
		if r.Reverts != "" {
			if r.Result == "ok" {
				reverted[r.Reverts] = true
			}
			return false // a revert proves nothing about the process
		}
		runs[r.Action] = append(runs[r.Action], &rotRunInfo{
			RotRun:  RotRun{RunID: r.ID, Target: r.Target, Ended: r.Ended},
			started: r.Started, result: r.Result, process: processOf(r), params: r.Params, log: r.log,
			parkedUntil: r.ParkedUntil, parkedAt: r.ParkedAt,
		})
		// A run of an action that uses others is a run of each of them too. Its
		// result follows the run's last invocation: ok when the run ended ok,
		// even if the use failed in an earlier invocation that was resumed;
		// failed or unfinished when that is where the run stopped; and nothing
		// when the run stopped somewhere else, which says nothing about it.
		scopeKey := func(l auditLine) string { return l.ScopePath + "\x00" + l.Scope }
		stoppedIn := ""
		for _, l := range r.Lines { // the run's last failed step, or when it didn't end, its last step
			if l.Step != "" && (r.Result == "failed" && l.Result == "failed" || r.Result == "unfinished") {
				stoppedIn = scopeKey(l)
			}
		}
		scopes := map[string]*rotRunInfo{}
		for _, l := range r.Lines {
			if l.ScopePath == "" || l.Scope == "" {
				continue
			}
			key := scopeKey(l)
			u := scopes[key]
			if u == nil {
				u = &rotRunInfo{RotRun: RotRun{RunID: r.ID, Target: r.Target, Via: r.Action}, started: l.Time, outerRun: r.ID, log: r.log}
				scopes[key] = u
				runs[l.ScopePath] = append(runs[l.ScopePath], u)
			}
			u.Ended = l.Time
		}
		for key, u := range scopes {
			switch {
			case r.Result == "ok":
				u.result = "ok"
			case key == stoppedIn:
				u.result = r.Result
			}
		}
		return false
	}
	_, err := readRuns(ctx, st, runQuery{lines: true, keep: collect}, cw)
	if err != nil {
		return nil, rotSummary{}, err
	}

	production := false
	for _, t := range cfg.Targets {
		production = production || t.Production
	}
	var rows []RotRow
	rotted := 0
	for _, it := range items {
		name := strings.Join(it.path, " ")
		row := rotRow(ctx, st, cfg, it, name, runs[name], reverted, production, opts)
		if len(row.Reasons) > 0 {
			rotted++
		}
		rows = append(rows, row)
	}
	return rows, rotSummary{Type: "summary", Actions: len(items), Rotted: rotted, Incomplete: cw.n > 0, NoProduction: !production}, nil
}

// processOf is the fingerprint the run's lines recorded, "" for a log from
// before they were.
func processOf(r *runInfo) string {
	for _, l := range r.Lines {
		if l.Process != "" {
			return l.Process
		}
	}
	return ""
}

func rotRow(ctx context.Context, st store.Store, cfg *config, it checkItem, name string, all []*rotRunInfo, reverted map[string]bool, production bool, opts rotOptions) RotRow {
	row := RotRow{Type: "process", Action: name, Reasons: []RotReason{}, LastOK: []RotRun{}}
	var counted []*rotRunInfo // the runs that prove or disprove: a use that stopped elsewhere proves nothing
	for _, r := range all {
		if r.result != "" {
			counted = append(counted, r)
		}
	}
	slices.SortStableFunc(counted, func(a, b *rotRunInfo) int { return b.started.Compare(a.started) })
	row.Runs = len(counted)
	add := func(code, text string, runIDs ...string) {
		row.Reasons = append(row.Reasons, RotReason{Code: code, Text: text, RunIDs: runIDs})
	}
	if len(counted) == 0 {
		add(rotNeverRun, "never run")
		return row
	}

	// The newest successful run on each target.
	seen := map[string]bool{}
	var oks []*rotRunInfo
	for _, r := range counted {
		if r.result != "ok" {
			continue
		}
		oks = append(oks, r)
		if !seen[r.Target] {
			seen[r.Target] = true
			row.LastOK = append(row.LastOK, r.RotRun)
		}
	}
	slices.SortStableFunc(row.LastOK, func(a, b RotRun) int { return b.Ended.Compare(a.Ended) })
	if len(oks) == 0 {
		add(rotNeverSucceeded, fmt.Sprintf("never succeeded (%s, none ok)", plural(len(counted), "run")))
	} else {
		newest := oks[0]
		for _, r := range oks {
			if r.Ended.After(newest.Ended) {
				newest = r
			}
		}
		if age := opts.now.Sub(newest.Ended); age > opts.olderThan {
			add(rotStale, fmt.Sprintf("last succeeded %s ago, more than %s", spanText(age), spanText(opts.olderThan)))
		}
	}

	// The newest run on each target, when it failed or was stopped and nobody
	// resumed or reverted it.
	newestOn := map[string]*rotRunInfo{}
	var targets []string
	for _, r := range counted { // newest first
		if _, ok := newestOn[r.Target]; !ok {
			newestOn[r.Target] = r
			targets = append(targets, r.Target)
		}
	}
	var bad, badIDs, overdue, overdueIDs []string
	for _, t := range targets {
		r := newestOn[t]
		id := r.RunID
		if reverted[id] {
			continue
		}
		switch r.result {
		case "failed":
		case "parked":
			// Waiting is not rot; a park nobody resumed after it was due is: the
			// cron line that should have gone on with it never ran.
			if r.parkedUntil.IsZero() || r.parkedUntil.After(opts.now) {
				continue
			}
			where := ""
			if t != "" {
				where = " on " + t
			}
			overdue = append(overdue, fmt.Sprintf("parked%s at step %s, due %s, not resumed (run %s)", where, r.parkedAt, r.parkedUntil.UTC().Format("Mon 2006-01-02 15:04 UTC"), short(id)))
			overdueIDs = append(overdueIDs, id)
			continue
		case "unfinished":
			if r.log != "" && errors.Is(st.Dir(r.log).Held(ctx), store.ErrLocked) {
				continue // it holds its lock: it is running now
			}
		default:
			continue
		}
		verb := "failed"
		if r.result == "unfinished" {
			verb = "was stopped and never resumed or reverted"
		}
		where := ""
		if t != "" {
			where = " on " + t
		}
		bad = append(bad, fmt.Sprintf("%s (run %s, %s ago)", verb+where, short(id), spanText(opts.now.Sub(r.Ended))))
		badIDs = append(badIDs, id)
	}
	if len(bad) > 0 {
		text := "the last run " + bad[0]
		if len(bad) > 1 {
			text = "the last runs failed or were stopped: " + strings.Join(bad[:min(len(bad), 3)], "; ")
			if len(bad) > 3 {
				text += fmt.Sprintf("; and %d more", len(bad)-3)
			}
		}
		add(rotLastFailed, text, badIDs...)
	}

	if len(overdue) > 0 {
		add(rotParkedOverdue, "the last run was "+strings.Join(overdue[:min(len(overdue), 3)], "; "), overdueIDs...)
	}

	// Never shown to work where it matters.
	if production && len(oks) > 0 {
		onProd, unknown := false, false
		var names []string
		for _, r := range oks {
			t, known := cfg.Targets[r.Target]
			switch {
			case !known:
				unknown = true
			case t.Production:
				onProd = true
			}
			if !slices.Contains(names, r.Target) {
				names = append(names, r.Target)
			}
		}
		if !onProd && !unknown {
			slices.Sort(names)
			add(rotStagingOnly, "only ever succeeded on "+strings.Join(names, ", ")+", never on a production target")
		}
	}

	// The process now isn't the one the last successful run ran.
	for _, r := range oks {
		if r.Via != "" {
			continue // a use records the outer process's fingerprint
		}
		if r.process != "" {
			steps, ok := builtWith(it.act, r.params)
			if ok && engine.Fingerprint(it.act.Version, steps) != r.process {
				add(rotChanged, fmt.Sprintf("its steps or Version changed since the last successful run (run %s, %s ago)", short(r.RunID), spanText(opts.now.Sub(r.Ended))), r.RunID)
			}
		}
		break // the newest direct run only
	}
	return row
}

// builtWith builds the action's steps with the values a run recorded, which
// Build, like docs and lint's builds, does without touching anything. It
// reports false when it can't.
func builtWith(act Action, params map[string]string) ([]engine.Step, bool) {
	if act.Build == nil {
		return act.Steps, true
	}
	steps, err := act.Build(maps.Clone(Values(params)))
	return steps, err == nil
}

// rotCount is a number of processes, with the right plural.
func rotCount(n int) string {
	if n == 1 {
		return "1 process"
	}
	return fmt.Sprintf("%d processes", n)
}

func onTarget(t string) string {
	if t == "" {
		return "with no target"
	}
	return "on " + t
}

// spanText is a length of time in the unit a person would say it in.
func spanText(d time.Duration) string {
	if d >= time.Minute {
		d = d.Round(time.Minute)
	}
	switch {
	case d >= 24*time.Hour:
		return plural(int(d/(24*time.Hour)), "day")
	case d >= 2*time.Hour:
		return plural(int(d/time.Hour), "hour")
	case d >= time.Minute:
		return plural(int(d/time.Minute), "minute")
	}
	return plural(int(max(d, time.Second)/time.Second), "second")
}

// countingWriter counts the warnings written through it.
type countingWriter struct {
	w io.Writer
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n++
	if c.w == nil {
		return len(p), nil
	}
	return c.w.Write(p)
}

var errRotted = errors.New("some process may have rotted")

func rotCmd(g *globals) *cobra.Command {
	var action, output, olderThan string
	var exitCode, all bool
	cmd := &cobra.Command{
		Use:   "rot",
		Short: "Say which processes may have rotted, from their history",
		Long: `Read the run history and say which processes you would hesitate to run tonight:
one never run, or not successfully in a while (--older-than, 30 days when left
out); one whose last run on a target failed, or was stopped and never resumed
or reverted; one that has only ever succeeded where no target is marked
"production": true in the targets file; one whose steps or Version changed
since its last successful run, so that run no longer proves it.

A process that another process uses counts through the runs of the one that
uses it, as "via". A revert is not a run of the process. A dry run leaves no
history, so it doesn't count. Nothing is guessed: a target the targets file
doesn't know is not shown to be staging, and with no target marked production
the staging-only reason isn't given, which the report says.

It reports on every target: --target, which every command takes, is not used.

The exit code is 0 when the report was made; with --exit-code it is 11 when
any process is listed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			age, err := parseAge(olderThan)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			var items []checkItem
			for _, it := range g.all {
				name := strings.Join(it.path, " ")
				if action == "" || name == action || strings.HasPrefix(name, action+" ") {
					items = append(items, it)
				}
			}
			if len(items) == 0 {
				if action != "" {
					return withCode(ExitUsage, fmt.Errorf("--action %q matches no action; it is a system, a resource or an action, such as \"site release deploy\" or \"site release\"", action))
				}
				return withCode(ExitUsage, errors.New("this tool has no actions to report on"))
			}
			cfg, err := loadConfig(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			st, err := g.openStore(cmd.Context())
			if err != nil {
				return withCode(ExitUsage, err)
			}
			rows, sum, err := rotReport(cmd.Context(), st, cfg, items, rotOptions{olderThan: age, now: now()}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			shown := rows
			if !all {
				shown = slices.DeleteFunc(slices.Clone(rows), func(r RotRow) bool { return len(r.Reasons) == 0 })
			}
			if output == "json" {
				for _, r := range shown {
					writeJSON(out, r)
				}
				writeJSON(out, sum)
			} else {
				writeRotText(out, shown, sum)
			}
			if exitCode && sum.Rotted > 0 {
				cmd.SilenceErrors = true
				return withCode(ExitRotted, errRotted)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only this action, such as "site release deploy", or all actions under "site release" or "site"`)
	f.StringVar(&olderThan, "older-than", "30d", `a process whose last successful run ended longer ago than this is listed, such as "30d", "2w" or "12h"`)
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per process and a summary")
	f.BoolVar(&exitCode, "exit-code", false, "exit 11 when any process is listed")
	f.BoolVar(&all, "all", false, "list the processes found fine too, with no reasons")
	return cmd
}

func writeRotText(out io.Writer, rows []RotRow, sum rotSummary) {
	if len(rows) > 0 {
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ACTION\tLAST OK\tWHY")
		for _, r := range rows {
			last := "never"
			if len(r.LastOK) > 0 {
				ok := r.LastOK[0]
				last = ok.Ended.Local().Format(time.DateOnly) + " " + onTarget(ok.Target)
				if ok.Via != "" {
					last += ", via " + ok.Via
				}
			}
			var why []string
			for _, reason := range r.Reasons {
				why = append(why, reason.Text)
			}
			if len(why) == 0 {
				why = []string{"-"}
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", printable.Line(r.Action), printable.Line(last), printable.Line(strings.Join(why, "; ")))
		}
		w.Flush()
	}
	if sum.Rotted == 0 {
		fmt.Fprintf(out, "no process may have rotted (%s checked)\n", rotCount(sum.Actions))
	} else {
		fmt.Fprintf(out, "%d of %s may have rotted\n", sum.Rotted, rotCount(sum.Actions))
	}
	if sum.NoProduction {
		fmt.Fprintln(out, `note: no target is marked "production": true, so a process that never succeeded on production isn't reported`)
	}
	if sum.Incomplete {
		fmt.Fprintln(out, "note: some history couldn't be read (see the warnings), so this report may be incomplete")
	}
}
