package cli

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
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
			base, err := defaultStateDir(g.tool, *g.stateDir)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			warn := cmd.ErrOrStderr()
			runs, err := readRuns(base, runQuery{action: action, target: target}, warn)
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
					gone, kept, err := cleanLog(base, log, byLog[log], includeResumable)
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

// cleanLog removes runs from the audit log at path and its directory's
// state, and returns the runs removed and how many were kept because
// --resume could continue them.
//
// It holds the directory's lock, which a run holds while it writes, so no
// run writes the log while it is replaced, and a run started meanwhile
// fails with engine.ErrLocked, which is what cleanLog returns when a run
// holds the lock. The log is rewritten to a new file that replaces it, so
// it is never seen half written. Under the lock the log is read again: the
// runs it says --resume can continue now are kept unless includeResumable.
// A directory left with no runs is removed, and its parents up to the
// action's, if they are empty; so is one whose log another clean removed
// after this one listed it.
func cleanLog(base, path string, runs []*runInfo, includeResumable bool) (removed []*runInfo, resumable int, err error) {
	dir := filepath.Dir(path)
	statePath := filepath.Join(dir, "state.json")
	lock, err := engine.LockState(statePath)
	if err != nil {
		return nil, 0, fmt.Errorf("clean %s: %w", homeRelative(dir), err)
	}
	defer lock.Close()
	// With the lock held nothing else writes here: a new log a clean was
	// writing when it was killed is only taking space.
	removeTemps(dir, "audit.jsonl.tmp")
	action := filepath.Join(append([]string{base}, runs[0].path...)...)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		sweep(dir, action) // another clean was here first
		return nil, 0, nil
	}
	current := stateRunID(dir)
	now, err := readAudit(auditLog{path: path, action: runs[0].path}, runQuery{}, current, io.Discard)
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
	left, err := rewriteAudit(path, drop)
	if err != nil {
		return nil, 0, fmt.Errorf("clean %s: %w", homeRelative(path), err)
	}
	if current != "" && drop[current] {
		if err := os.Remove(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, resumable, err
		}
	}
	if !left {
		sweep(dir, action)
	}
	return removed, resumable, nil
}

// sweep removes the run directory dir, whose lock the caller holds, when it
// has no audit log and no state left, and then its parents up to the action
// directory, when they are empty. The lock file goes last: a run that opens
// it afterwards makes a new one and holds that, and the directory then
// isn't empty to remove.
func sweep(dir, action string) {
	for _, name := range []string{"audit.jsonl", "state.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return
		}
	}
	removeTemps(dir, "state.json.tmp") // left by a run that crashed
	os.Remove(filepath.Join(dir, "state.json.lock"))
	for d := dir; d != action && strings.HasPrefix(d, action); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break // not empty
		}
	}
}

// removeTemps removes the files in dir whose names start with prefix.
func removeTemps(dir, prefix string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// rewriteAudit replaces the audit log at path with one without the lines of
// the runs in drop, or removes it when no line is left, and reports whether
// any is. A line that isn't an audit record stays.
func rewriteAudit(path string, drop map[string]bool) (left bool, err error) {
	in, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "audit.jsonl.tmp*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	w := bufio.NewWriter(tmp)
	r := bufio.NewReader(in)
	for {
		line, rerr := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var rec struct {
				RunID string `json:"run_id"`
			}
			if json.Unmarshal(line, &rec) != nil || !drop[rec.RunID] {
				left = true
				if _, err := w.Write(line); err != nil {
					return false, err
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return false, rerr
		}
	}
	if !left {
		return false, os.Remove(path)
	}
	if err := w.Flush(); err != nil {
		return false, err
	}
	// The log stays its owner's and group's, so the runs that write it can
	// go on doing so whoever cleans it.
	if err := keepOwner(tmp, info); err != nil {
		return false, err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return true, err
	}
	defer d.Close()
	return true, d.Sync()
}
