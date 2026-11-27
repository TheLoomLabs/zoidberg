package cli

import (
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// The rollout flags of a fleet run: --canary, --max-failures, and --resume with
// --fleet. They only decide which targets start, and when; each target's run is
// still the run `--target T` makes (see fleet.go).

// storeError is what a run says when the state store didn't answer: the other
// targets of a fleet share it, so they would fail the same way.
type storeError struct{ error }

func (e *storeError) Unwrap() error { return e.error }

// countsAsFailure says whether a target that ended with code counts toward
// --max-failures: every target that did not succeed, but one that the target's
// own rules, window or plan requirement refused before anything began (nothing
// ran there, and it can't hurt the others), and one a signal stopped (the fleet
// is stopped anyway).
func countsAsFailure(code int) bool {
	return code != ExitOK && code >= 0 && !refusedCode(code) && !stoppedCode(code)
}

// parseMaxFailures is how many failed targets --max-failures tolerates in a
// fleet of n targets, or -1 for no limit: a number, or a percentage of n
// rounded down, so 10% of fewer than ten targets is none, and the first failure
// stops the fleet.
func parseMaxFailures(spec string, n int) (int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return -1, nil
	}
	num, percent := strings.CutSuffix(spec, "%")
	v, err := strconv.Atoi(num)
	if err != nil || v < 0 || percent && v > 100 {
		return 0, fmt.Errorf("--max-failures %q: give a number of targets, such as 3, or a percentage from 0 to 100, such as 10%%", spec)
	}
	if percent {
		return n * v / 100, nil
	}
	return v, nil
}

// matchNames returns the positions in names of the names and patterns in spec,
// separated by commas, each of which must match at least one.
func matchNames(flag, spec string, names []string) ([]int, error) {
	var out []int
	for item := range strings.SplitSeq(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, fmt.Errorf("%s: give target names or patterns separated by commas, such as web-1,web-2", flag)
		}
		matched := false
		for i, n := range names {
			ok, err := path.Match(item, n)
			if err != nil {
				return nil, fmt.Errorf("%s: %q isn't a pattern: %v", flag, item, err)
			}
			if ok {
				matched = true
				if !slices.Contains(out, i) {
					out = append(out, i)
				}
			}
		}
		if !matched {
			return nil, fmt.Errorf("%s: %q matches none of the selected targets (%s)", flag, item, strings.Join(names, ", "))
		}
	}
	slices.Sort(out)
	return out, nil
}

// parseCanary returns the positions of the canary targets among names, which
// are in name order: a number is always a count, the first that many; anything
// else is a list of names and patterns from the selection. (A target called 2
// is named as a pattern, [2].)
func parseCanary(spec string, names []string) ([]int, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	if n, err := strconv.Atoi(spec); err == nil {
		if n < 1 || n > len(names) {
			return nil, fmt.Errorf("--canary %d: the fleet has %d targets; give a number from 1 to %d, or the names of the canary targets", n, len(names), len(names))
		}
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out, nil
	}
	return matchNames("--canary", spec, names)
}

// fleetTargetPlan is what a resumed fleet does for one target.
type fleetTargetPlan struct {
	// left is the fleet's run of the target that succeeded, which is left alone.
	left *runInfo
	// resume continues the fleet's run of the target.
	resume bool
}

// resolveFleet finds the fleet run id in the history and says, for each
// selected target, what resuming it does: leave the target alone, continue its
// run, or start it (a target that never started, or that was refused). It
// refuses, before anything starts, what it can't resume safely: a fleet that
// isn't in the history, or is the start of several; a run of the fleet on a
// target that the selection leaves out, or with other values than this
// command's; a run whose state no longer holds it (a later run was made, or it
// was undone); and a target that would start while its state holds an unfinished
// run that isn't the fleet's, which starting would destroy, or that was run after
// the fleet began.
//
// It reads the history of the action (every target's, with the shared store a
// listing and a read per log), and, for each target to start, the newest run
// there.
func resolveFleet(ctx context.Context, g *globals, path []string, act Action, cfg *config, selected []*target, o *runOpts, id string, warn io.Writer) (string, map[string]fleetTargetPlan, error) {
	st, err := g.openStore(ctx)
	if err != nil {
		return "", nil, withCode(ExitUsage, err)
	}
	action := strings.Join(path, " ")
	runs, err := readRuns(ctx, st, runQuery{
		action: action,
		keep:   func(r *runInfo) bool { return r.Fleet != "" && strings.HasPrefix(r.Fleet, id) },
		limit:  3 * max(len(cfg.Targets), len(selected)),
	}, warn)
	if err != nil {
		return "", nil, err
	}
	fleets := map[string]bool{}
	for _, r := range runs {
		fleets[r.Fleet] = true
	}
	switch len(fleets) {
	case 0:
		return "", nil, withCode(ExitUsage, fmt.Errorf("no fleet %q in the history of %s: check the ID, which the summary of the run gives and `runs --fleet` finds; "+
			"a fleet is found under the values it was run with, so give the same values as for the first run", id, action))
	case 1:
	default:
		return "", nil, withCode(ExitUsage, fmt.Errorf("%q is the start of %d fleets' IDs; give more of it", id, len(fleets)))
	}
	var fleet string
	for f := range fleets {
		fleet = f
	}
	began := runs[0].Started // when the fleet's first run, or refusal, began
	for _, r := range runs {
		if r.Started.Before(began) {
			began = r.Started
		}
	}
	byTarget := map[string][]*runInfo{} // newest first, the runs that began
	selectedName := map[string]bool{}
	for _, t := range selected {
		selectedName[t.name] = true
	}
	var problems []string
	// leftOut says a target of the fleet isn't in --targets: to be given, or, when
	// the targets file no longer has it, gone, so the fleet can't be resumed.
	leftOut := func(n, how string) string {
		if _, ok := cfg.Targets[n]; !ok {
			return fmt.Sprintf("the fleet %s %s, which is no longer in the targets file%s, so this fleet can't be resumed: put %s back, "+
				"or start a new fleet run over the remaining targets, without --resume (targets that already succeeded check as done)", how, n, cfg.inventoryNote(), n)
		}
		return fmt.Sprintf("the fleet %s %s, which --targets leaves out: give the same --targets, so the whole fleet is resumed", how, n)
	}
	for _, r := range runs {
		if r.Result == "refused" {
			continue
		}
		byTarget[r.Target] = append(byTarget[r.Target], r)
		if !selectedName[r.Target] {
			problems = append(problems, leftOut(r.Target, "also ran on"))
			selectedName[r.Target] = true // said once
		}
	}
	// The selection the fleet recorded, when its lines say (an older log's don't).
	var chose []string
	for _, r := range runs {
		if r.fleetTargets != nil {
			chose = r.fleetTargets
			break
		}
	}
	if chose != nil {
		for _, n := range chose {
			if selectedName[n] {
				continue
			}
			selectedName[n] = true
			problems = append(problems, leftOut(n, "also selected"))
		}
		for _, t := range selected {
			if !slices.Contains(chose, t.name) {
				if from := cfg.inventoryOf(t.name); from != "" {
					problems = append(problems, fmt.Sprintf("fleet %s didn't select %s, which is new in inventory %s: name the fleet's targets, such as --targets %s, to resume it, or start a new fleet run", short(fleet), t.name, from, nameList(chose, 20)))
					continue
				}
				problems = append(problems, fmt.Sprintf("fleet %s didn't select %s: give the same --targets", short(fleet), t.name))
			}
		}
	}
	plan := map[string]fleetTargetPlan{}
	for _, t := range selected {
		values, run, err := actionValues(action, act.Params, t, o.flagValues)
		if err != nil {
			continue // that target says so when it runs
		}
		key := actionKey(path, t, run)
		var mine, other []*runInfo
		for _, r := range byTarget[t.name] {
			if r.log == key {
				mine = append(mine, r)
			} else {
				other = append(other, r)
			}
		}
		switch {
		case len(mine) > 0 && mine[0].Result == "ok":
			plan[t.name] = fleetTargetPlan{left: mine[0]}
		case len(mine) > 0 && mine[0].Resumable:
			if keys := changedKeys(mine[0].Params, values); len(keys) > 0 {
				// A value that doesn't decide which run it is (SameRun) can differ, and
				// a resume would use the new one for the steps still to run.
				problems = append(problems, fmt.Sprintf("%s: %s changed since its run started, so the rest of it would run with the new value, not the one the first steps ran with: start a new fleet run, or --target %s without --resume", t.name, strings.Join(keys, ", "), t.name))
				break
			}
			plan[t.name] = fleetTargetPlan{resume: true}
		case len(mine) > 0:
			problems = append(problems, fmt.Sprintf("%s: its run %s can't be continued, since its state no longer holds that run (a later run was made, or it was undone)", t.name, short(mine[0].ID)))
		case len(other) > 0:
			if keys := changedKeys(other[0].Params, values); len(keys) > 0 {
				problems = append(problems, fmt.Sprintf("%s: %s changed since the fleet ran it, so a run now is another run than the fleet's: start a new fleet run, or --target %s without --resume", t.name, strings.Join(keys, ", "), t.name))
			} else {
				problems = append(problems, fmt.Sprintf("%s: the fleet ran it with other values than these: give the values it had", t.name))
			}
		default:
			// It starts. Not over a run that isn't the fleet's: one made since the
			// fleet began, or one that is unfinished, which starting would replace.
			// The fleet's own lines (an earlier resume's refusal of this target) are
			// not another run.
			newest, err := readRuns(ctx, st, runQuery{action: action, target: t.name, limit: 1, keep: func(r *runInfo) bool { return r.log == key && r.Fleet != fleet }}, warn)
			if err != nil {
				return "", nil, err
			}
			switch {
			case len(newest) == 0:
			case newest[0].Started.After(began):
				problems = append(problems, fmt.Sprintf("%s: run %s was made since the fleet started, so starting it here would be a second run, not the fleet's", t.name, short(newest[0].ID)))
			case newest[0].Resumable:
				problems = append(problems, fmt.Sprintf("%s: its state holds the unfinished run %s, which isn't the fleet's, and starting would replace it: resume it with --target %s --resume, or leave the target out", t.name, short(newest[0].ID), t.name))
			}
			plan[t.name] = fleetTargetPlan{}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return "", nil, withCode(ExitUsage, fmt.Errorf("fleet %s can't be resumed, and nothing was started: %s", short(fleet), printable.Line(strings.Join(problems, "; "))))
	}
	return fleet, plan, nil
}

// changedKeys are the parameters that a run recorded with one value and that
// now have another, sorted: names only, since a value may be a secret
// reference or a host that isn't for the screen.
func changedKeys(recorded map[string]string, now Values) []string {
	var keys []string
	for k, v := range recorded {
		if cur, ok := now[k]; ok && cur != v {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// nameList is up to n names, comma separated, with "..." when there are more.
func nameList(names []string, n int) string {
	if len(names) > n {
		return strings.Join(names[:n], ",") + ",..."
	}
	return strings.Join(names, ",")
}
