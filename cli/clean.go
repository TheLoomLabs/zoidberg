package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

func runsCleanCmd(g *globals) *cobra.Command {
	var action, target, olderThan string
	var keep int
	var dryRun, includeResumable bool
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Remove old runs from the history",
		Long: `Remove old runs from the history: their audit lines, and their state.

--older-than removes the runs that ended longer ago than that; --keep keeps
the newest runs, that many, and removes the rest. With both, a run goes when
it is old and not among the newest. --action and --target pick the runs
looked at, and --keep counts only those.

A run that --resume could still continue is kept, unless --include-resumable
is given. An action that is running is left alone. A run started while its
history is being cleaned fails at once, changing nothing, as when another
run is in progress; start it again. A log keeps its owner, group and mode.
A directory that can't be cleaned is reported, and the exit code is 1.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if olderThan == "" && !cmd.Flags().Changed("keep") {
				return withCode(ExitUsage, errors.New("say which runs to remove: --older-than, --keep or both"))
			}
			if keep < 0 {
				return withCode(ExitUsage, fmt.Errorf("--keep must be 0 or more, not %d", keep))
			}
			var cutoff time.Time
			if olderThan != "" {
				age, err := parseAge(olderThan)
				if err != nil {
					return withCode(ExitUsage, err)
				}
				cutoff = time.Now().Add(-age)
			}
			ctx := cmd.Context()
			st, err := g.openStore(ctx)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			warn := cmd.ErrOrStderr()
			runs, err := readRuns(ctx, st, runQuery{action: action, target: target}, warn)
			if err != nil {
				return err
			}
			var old []*runInfo
			resumable := 0
			for i, r := range runs {
				switch {
				case i < keep, !cutoff.IsZero() && !r.Ended.Before(cutoff):
				case r.Resumable && !includeResumable:
					resumable++
				default:
					old = append(old, r)
				}
			}
			var removed []*runInfo
			inUse, failed := 0, 0
			if dryRun {
				removed = old
			} else {
				byLog := map[string][]*runInfo{}
				for _, r := range old {
					byLog[r.log] = append(byLog[r.log], r)
				}
				for _, log := range slices.Sorted(maps.Keys(byLog)) {
					gone, kept, err := cleanLog(ctx, st, log, byLog[log], includeResumable)
					switch {
					case errors.Is(err, engine.ErrLocked):
						inUse += len(byLog[log])
						fmt.Fprintf(warn, "warning: %s is in use, by a run or another clean; its runs are left\n", strings.Join(byLog[log][0].path, " "))
						continue
					case err != nil:
						// One directory that can't be cleaned doesn't stop the others.
						failed += len(byLog[log])
						fmt.Fprintf(warn, "warning: %v; its runs are left\n", err)
						continue
					}
					removed = append(removed, gone...)
					resumable += kept
				}
				slices.SortStableFunc(removed, func(a, b *runInfo) int { return b.Started.Compare(a.Started) })
			}
			out := cmd.OutOrStdout()
			verb := "removed"
			if dryRun {
				verb = "would remove"
			}
			if len(removed) > 0 {
				w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "STARTED\tACTION\tTARGET\tRESULT\tRUN")
				for _, r := range removed {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Started.Local().Format(time.DateTime), printable.Line(r.Action),
						printable.Line(dash(r.Target)), printable.Line(r.resultText()), printable.Line(r.ID[:min(8, len(r.ID))]))
				}
				w.Flush()
			}
			fmt.Fprintf(out, "%s %s\n", verb, plural(len(removed), "run"))
			if resumable > 0 {
				fmt.Fprintf(out, "kept %s that --resume can continue; --include-resumable removes them too\n", plural(resumable, "run"))
			}
			if inUse > 0 {
				fmt.Fprintf(out, "left %s of actions in use\n", plural(inUse, "run"))
			}
			if failed > 0 {
				fmt.Fprintf(out, "left %s that couldn't be removed\n", plural(failed, "run"))
				return withCode(ExitFailed, fmt.Errorf("couldn't remove %s; see the warnings", plural(failed, "run")))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&olderThan, "older-than", "", `remove the runs that ended longer ago than this, such as "90d" or "12h"`)
	f.IntVar(&keep, "keep", 0, "keep the newest runs, this many, and remove the others")
	f.StringVar(&action, "action", "", `only runs of this action, such as "site release deploy", or of all actions under "site release"`)
	f.StringVar(&target, "target", "", "only runs against this target")
	f.BoolVar(&dryRun, "dry-run", false, "show the runs that would be removed; change nothing")
	f.BoolVar(&includeResumable, "include-resumable", false, "also remove runs that --resume could continue")
	return cmd
}

// parseAge reads an age: a number of days, such as 90d, or a duration,
// such as 12h.
func parseAge(s string) (time.Duration, error) {
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		n, err = strconv.Atoi(days)
		d = time.Duration(n) * 24 * time.Hour
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf(`--older-than must be a number of days, such as "90d", or a duration, such as "12h", not %q`, s)
	}
	return d, nil
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// cleanLog removes runs from the audit log at key and its directory's
// state, and returns the runs removed and how many were kept because
// --resume could continue them.
//
// It holds the directory's lock, which a run holds while it writes, so no
// run writes the log while it is replaced, and a run started meanwhile
// fails with store.ErrLocked, which is what cleanLog returns when a run
// holds the lock. The log is replaced whole, so it is never seen half written.
// Under the lock the log is read again: the runs it says --resume can
// continue now are kept unless includeResumable. A directory left with no
// runs is removed, and its parents up to the action's, if they are empty; so
// is one whose log another clean removed after this one listed it.
func cleanLog(ctx context.Context, st store.Store, key string, runs []*runInfo, includeResumable bool) (removed []*runInfo, resumable int, err error) {
	dir := st.Dir(key)
	lock, err := dir.Lock(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("clean %s: %w", homeRelative(key), err)
	}
	defer lock.Close()
	if err := dir.Audit().Read(ctx, func(store.Line) bool { return false }); errors.Is(err, store.ErrNotExist) {
		lock.Tidy(ctx) // another clean was here first
		return nil, 0, nil
	}
	current := stateRunID(ctx, dir)
	now, err := readAudit(ctx, st, auditLog{key: key, action: runs[0].path}, runQuery{}, current, io.Discard)
	if err != nil {
		return nil, 0, err
	}
	isResumable := map[string]bool{}
	for _, r := range now {
		isResumable[r.ID] = r.Resumable
	}
	drop := map[string]bool{}
	for _, r := range runs {
		if isResumable[r.ID] && !includeResumable {
			resumable++
			continue
		}
		drop[r.ID] = true
		removed = append(removed, r)
	}
	if len(drop) == 0 {
		return nil, resumable, nil
	}
	// A line that isn't an audit record stays.
	left, err := lock.RewriteAudit(ctx, func(line []byte) bool {
		var rec struct {
			RunID string `json:"run_id"`
		}
		return json.Unmarshal(line, &rec) != nil || !drop[rec.RunID]
	})
	if err != nil {
		return nil, 0, fmt.Errorf("clean %s: %w", homeRelative(key), err)
	}
	if current != "" && drop[current] {
		if err := lock.RemoveState(ctx); err != nil {
			return removed, resumable, err
		}
	}
	if !left {
		lock.Tidy(ctx)
	}
	return removed, resumable, nil
}
