package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// revert is what a revert of one run needs: its full ID, the steps that
// undo it, and the steps that failed in it, which it can't undo.
type revert struct {
	id     string
	steps  []engine.Step
	failed []string
	// unfinished is set when the run didn't end well: it failed, or was killed.
	unfinished bool
}

// resolveRun gives the ID of the run in an audit log that run is the ID or the
// start of.
func resolveRun(auditPath, run string) (string, error) {
	f, err := os.Open(auditPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no run %q", run)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	var ids []string
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var l struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal(line, &l) == nil && strings.HasPrefix(l.RunID, run) && !slices.Contains(ids, l.RunID) {
			ids = append(ids, l.RunID)
		}
		if err != nil {
			if err != io.EOF {
				return "", err
			}
			break
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no run %q", run)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%q is the start of %d runs' IDs; give more of it", run, len(ids))
}

// revertOf finds what run changed in the action's audit log and returns the
// steps that undo it, from the action's own steps. It returns nil steps when
// the run changed nothing.
func revertOf(auditPath, run string, steps []engine.Step) (*revert, error) {
	id, err := resolveRun(auditPath, run)
	if err != nil {
		return nil, fmt.Errorf("%w in this action's history for this target and these values (runs lists them)", err)
	}
	changes, err := engine.ChangesOf(auditPath, id)
	if err != nil {
		return nil, err
	}
	if changes.Reverts != "" {
		return nil, fmt.Errorf("run %s was itself a revert of run %s: to do it again, run the action", id, changes.Reverts)
	}
	if len(changes.Later) > 0 {
		l := changes.Later[0]
		return nil, fmt.Errorf("run %s changed %s after run %s, so undoing run %s now would undo that change; revert run %s instead",
			short(l.ID), strings.Join(l.Steps, ", "), short(id), short(id), short(l.ID))
	}
	return &revert{id: id, steps: engine.Revert(steps, changes.Changed), failed: changes.Failed, unfinished: changes.Result != "ok"}, nil
}

// notUndone lists the revert steps a run found to have no undo, from the
// events of the run.
func notUndone(events []engine.Event) []string {
	var steps []string
	for _, e := range events {
		if e.Event == "step" && e.Result == engine.NotUndone {
			steps = append(steps, strings.TrimPrefix(e.Step, engine.RevertPrefix))
		}
	}
	return steps
}

// undoFailedRun undoes what a run that failed had changed, when its action was
// started with --undo-on-failure: the steps that run changed, in reverse order,
// as a revert of it, which runs after the failed run ended and is a run of its
// own. It returns the failure, with what went wrong undoing it if something did.
func undoFailedRun(ctx context.Context, env *engine.Env, steps []engine.Step, id string, o engine.Options, failure error, hook func() *webhook) error {
	rv, err := revertOf(o.AuditPath, id, steps)
	if err != nil {
		return errors.Join(failure, fmt.Errorf("couldn't undo it: %w", err))
	}
	if len(rv.steps) == 0 {
		return failure // it changed nothing
	}
	fmt.Fprintf(env.Prompt, "run %s failed; undoing the steps it changed\n", id)
	o.Resume, o.AllowChanged, o.Reverts = false, false, id
	o.Plan, o.NoChange, o.Started = nil, nil, nil
	before := env.NotUndone
	// The undo is a run like any other: the target's webhook hears of it.
	wh := hook()
	o.Started = func() { wh.start(ctx) }
	err = (&engine.Runner{Steps: rv.steps, Options: o}).Run(ctx, env)
	wh.end(ctx, withCode(runCode(ctx, err), err))
	if err != nil {
		return errors.Join(failure, fmt.Errorf("undoing it failed: %w; continue the undo with --revert %s --resume", err, id))
	}
	if left := env.NotUndone - before; left > 0 {
		return errors.Join(failure, fmt.Errorf("%s it changed can't be undone: no undo is declared for them", plural(left, "step")))
	}
	return failure
}

// short is the start of a run's ID that runs shows.
func short(id string) string { return id[:min(8, len(id))] }

// undoneBy gives the run that undid the run with this ID, from the start lines
// of an audit log, or "" when none did.
func undoneBy(auditPath, id string) string {
	f, err := os.Open(auditPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var l struct {
			RunID   string `json:"run_id"`
			Run     string `json:"run"`
			Reverts string `json:"reverts"`
		}
		if json.Unmarshal(line, &l) == nil && l.Run == "start" && l.Reverts == id {
			return l.RunID
		}
		if err != nil {
			return ""
		}
	}
}
