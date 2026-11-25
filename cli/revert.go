package cli

import (
	"bufio"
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
	undo, err := engine.Revert(steps, changes.Changed)
	if err != nil {
		return nil, fmt.Errorf("run %s: %w", id, err)
	}
	return &revert{id: id, steps: undo, failed: changes.Failed}, nil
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
