package cli

import (
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// exportRow is one run in `runs export`: what an audit asks of a change, from the
// record as it is. A run's values are left out, as runs show has them.
type exportRow struct {
	RunID  string `json:"run_id"`
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
	// RunBy are the people who started or resumed it, in order; the first started it.
	RunBy   []string  `json:"run_by,omitempty"`
	Started time.Time `json:"started"`
	// Ended is the last record of the run: empty for a run with no end.
	Ended   time.Time `json:"ended,omitzero"`
	Result  string    `json:"result"`
	Reason  string    `json:"reason,omitempty"`
	Changes []string  `json:"changes,omitempty"`
	// Standard is set for a standard change, made without a plan.
	Standard    bool      `json:"standard,omitzero"`
	PlanID      string    `json:"plan_id,omitempty"`
	PlannedBy   string    `json:"planned_by,omitempty"`
	ApprovedBy  string    `json:"approved_by,omitempty"`
	ApprovedAt  time.Time `json:"approved_at,omitzero"`
	ConfirmedBy []string  `json:"confirmed_by,omitempty"`
	// OutsideWindow is set for a run begun outside the maintenance window.
	OutsideWindow  bool    `json:"outside_window,omitzero"`
	RecoveryTime   string  `json:"recovery_time,omitempty"`
	ElapsedSeconds float64 `json:"elapsed_seconds,omitzero"`
	Recovery       string  `json:"recovery,omitempty"`
	Fleet          string  `json:"fleet,omitempty"`
	// Reverts is the run this run undid.
	Reverts string `json:"reverts,omitempty"`
}

// exportColumns are the CSV's header, in the order cells gives them.
var exportColumns = []string{"run_id", "action", "target", "run_by", "started", "ended", "result", "reason", "change", "standard",
	"plan_id", "planned_by", "approved_by", "approved_at", "confirmed_by", "outside_window", "recovery_time", "elapsed_seconds",
	"recovery", "fleet", "reverts"}

func exportOf(r *runInfo) exportRow {
	row := exportRow{RunID: r.ID, Action: r.Action, Target: r.Target, RunBy: r.users, Started: r.Started.UTC(), Result: r.Result,
		Reason: r.Reason, Changes: r.changeIDs, Standard: r.Standard, ConfirmedBy: r.ConfirmedBy, OutsideWindow: r.OutsideWindow,
		RecoveryTime: r.RecoveryTime, ElapsedSeconds: r.ElapsedSeconds, Recovery: r.Recovery, Fleet: r.Fleet, Reverts: r.Reverts}
	if r.Result != "unfinished" {
		row.Ended = r.Ended.UTC()
	}
	if p := r.Plan; p != nil {
		row.PlanID, row.PlannedBy, row.ApprovedBy, row.ApprovedAt = p.ID, p.PlannedBy, p.ApprovedBy, p.ApprovedAt.UTC()
	}
	return row
}

// cells are the row as the CSV's cells, in the order of exportColumns.
func (e exportRow) cells() []string {
	at := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	flag := func(b bool) string {
		if b {
			return "true"
		}
		return ""
	}
	elapsed := ""
	if e.ElapsedSeconds != 0 {
		elapsed = strconv.FormatFloat(e.ElapsedSeconds, 'f', -1, 64)
	}
	cells := []string{e.RunID, e.Action, e.Target, strings.Join(e.RunBy, "; "), at(e.Started), at(e.Ended), e.Result, e.Reason,
		strings.Join(e.Changes, "; "), flag(e.Standard), e.PlanID, e.PlannedBy, e.ApprovedBy, at(e.ApprovedAt),
		strings.Join(e.ConfirmedBy, "; "), flag(e.OutsideWindow), e.RecoveryTime, elapsed, e.Recovery, e.Fleet, e.Reverts}
	for i, c := range cells {
		cells[i] = csvCell(c)
	}
	return cells
}

// csvCell is s as a cell a spreadsheet shows as text: invisible, bidirectional and control characters
// are escapes, as in every other output, and a cell that begins with a character a spreadsheet takes for a formula
// (= + - @) gets a ' before it. It is the final text that is looked at, so a tab or a carriage return, which
// printable.Line has already written as an escape, can't begin one.
func csvCell(s string) string {
	s = printable.Line(s)
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// exportResults are the results a run can have: how its last invocation ended, or one of the
// records that stand for themselves (refused, unlocked) or have no end (unfinished).
var exportResults = []string{"ok", "failed", "parked", "abandoned", "unfinished", "refused", "unlocked"}

// logTarget is the target of the audit log whose key in the store this is, or "".
func logTarget(key string) string {
	_, target, _ := keyParts(key)
	return target
}

func runsExportCmd(g *globals) *cobra.Command {
	var since, until, action, target, result, change, output string
	cmd := &cobra.Command{
		Use:   "export --since TIME",
		Short: "Write every run of a period as CSV or JSON, for an auditor",
		Long: `Write one row for every run in a period, from the audit logs, for an audit: who ran it, when,
under which ticket, with whom confirming, and how it ended. It reads one audit log at a time and
writes its rows before it reads the next, so a period of many runs isn't held in memory at once.

A run is in the period when any of its records falls in it: from --since up to, and not including,
--until. A run begun before the period and resumed in it is in it, and a run can be in two periods. --since
is needed: a date (read as midnight in your time zone), an RFC 3339 time, how long before --until
(90d, 2w), or "all". --until is a date, a time, how long ago, or now (the default). The window is printed
on stderr in UTC. The times in the file are UTC.

The rows are in no global order: they go log by log, newest run first within one; sort by started.
--output csv (the default) writes a header row and RFC 4180 rows, with several tickets, people or
confirmers in one cell, joined by "; ". A cell that begins with = + - @ gets a ' before it, so
a spreadsheet shows it as text and doesn't run it. --output json writes one object a line.
The runs' values are not written; runs show has them. A refusal or a broken lock is a row too: the
history keeps attempts.`,
		Example: `  # Everything of the last quarter
  mytool runs export --since 2026-10-01 --until 2027-01-01 > q4.csv
  # What happened under one ticket
  mytool runs export --since all --change CHG-1234 --output json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "csv" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be csv or json, not %q", output))
			}
			if strings.TrimSpace(since) == "" {
				return withCode(ExitUsage, errors.New(`--since is needed: the start of the period, such as --since 2026-10-01 (with --until 2027-01-01 to end it), or "all"`))
			}
			if result != "" && !slices.Contains(exportResults, result) {
				return withCode(ExitUsage, fmt.Errorf("--result must be one of %s, not %q", strings.Join(exportResults, ", "), result))
			}
			if cmd.Flags().Changed("change") && strings.TrimSpace(change) == "" {
				return withCode(ExitUsage, errors.New("--change needs the ID of a change ticket, such as CHG-1234"))
			}
			to, err := parseWhen(until, now())
			if err != nil {
				return withCode(ExitUsage, fmt.Errorf("--until: %w", err))
			}
			from, err := parseWhen(since, to)
			if err != nil {
				return withCode(ExitUsage, fmt.Errorf("--since: %w", err))
			}
			if !from.IsZero() && !from.Before(to) {
				return withCode(ExitUsage, fmt.Errorf("--since %s is not before --until %s", since, until))
			}
			errOut := cmd.ErrOrStderr()
			if from.IsZero() {
				fmt.Fprintf(errOut, "runs with a record from the beginning up to %s (not included)\n", utc(to))
			} else {
				fmt.Fprintf(errOut, "runs with a record from %s up to %s (not included)\n", utc(from), utc(to))
			}
			filter := runFilter(result, "", strings.TrimSpace(change))
			q := runQuery{action: action, target: target, since: from, unread: true}
			q.keep = func(r *runInfo) bool {
				// Any record of the run in the period: the lines are still here, since keep judges the run whole.
				if !slices.ContainsFunc(r.Lines, func(l auditLine) bool { return !l.Time.Before(from) && l.Time.Before(to) }) {
					return false
				}
				return filter == nil || filter(r)
			}
			st, err := g.openStore(cmd.Context())
			if err != nil {
				return withCode(ExitUsage, err)
			}
			logs, err := windowLogs(cmd.Context(), st, q, errOut)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			var w *csv.Writer
			if output == "csv" {
				w = csv.NewWriter(out)
				w.UseCRLF = true
				if err := w.Write(exportColumns); err != nil {
					return err
				}
			}
			var skipped []string
			err = eachLog(cmd.Context(), st, logs, q, errOut, &skipped, func(runs []*runInfo) error {
				for _, r := range runs {
					row := exportOf(r)
					if w == nil {
						writeJSON(out, row)
						continue
					}
					if err := w.Write(row.cells()); err != nil {
						return err
					}
				}
				if w != nil {
					w.Flush()
					return w.Error()
				}
				return nil
			})
			if w != nil { // a period of no run still has its header
				w.Flush()
				err = errors.Join(err, w.Error())
			}
			if err == nil && len(skipped) > 0 {
				// What could be read is written; the file must not look whole when it isn't.
				fmt.Fprintf(errOut, "error: this file is not complete: %s couldn't be read in full, so runs of it are not in this file: %s\n",
					plural(len(skipped), "audit log"), strings.Join(skipped, ", "))
				return withCode(ExitFailed, fmt.Errorf("%s couldn't be read in full", plural(len(skipped), "audit log")))
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&since, "since", "", `the start of the period (needed): a date, an RFC 3339 time, how long before --until (90d, 2w), or "all"`)
	f.StringVar(&until, "until", "now", "the end of the period, not included: a date, an RFC 3339 time, how long ago, or now")
	f.StringVar(&action, "action", "", `only runs of this action, such as "site release deploy", or of all actions under "site release"`)
	f.StringVar(&target, "target", "", "only runs against this target")
	f.StringVar(&result, "result", "", "only runs with this result: ok, failed, parked, abandoned, unfinished, refused or unlocked")
	f.StringVar(&change, "change", "", "only the runs made under this change ticket, exactly as it was given: any invocation of a run counts")
	f.StringVar(&output, "output", "csv", "csv, or json for one JSON object per run")
	return cmd
}

// eachLog reads the audit logs one at a time, and gives emit each log's runs, newest first, before it reads
// the next: the runs of every log are never held at once.
// A log that can't be read is named in skipped, and the others are still read.
func eachLog(ctx context.Context, st store.Store, logs []auditLog, q runQuery, warn io.Writer, skipped *[]string, emit func([]*runInfo) error) error {
	for _, l := range logs {
		if err := ctx.Err(); err != nil {
			return err
		}
		damaged, name := 0, strings.Join(l.action, " ")+" on "+cmp.Or(logTarget(l.key), "no target")
		lq := q
		lq.skipped = func() { damaged++ }
		runs, err := readAudit(ctx, st, l, lq, stateRunID(ctx, st.Dir(l.key)), warn)
		switch {
		case err != nil && !errors.Is(err, fs.ErrNotExist): // a log removed since it was found has no runs
			warnUnreadable(warn, err) // one unreadable file hides only its own runs
			*skipped = append(*skipped, name)
		case damaged > 0:
			*skipped = append(*skipped, fmt.Sprintf("%s (%s)", name, plural(damaged, "line that isn't a record")))
		}
		slices.SortStableFunc(runs, func(a, b *runInfo) int { return b.Started.Compare(a.Started) })
		if err := emit(runs); err != nil {
			return err
		}
	}
	return nil
}
