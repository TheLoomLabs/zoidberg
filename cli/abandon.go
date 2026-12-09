package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// abandonAction ends the parked run of an action's directory, for --abandon:
// nobody wants it any more. The run can't be resumed, a new one may start,
// and the history says who ended it and why, on the run's own lines.
func abandonAction(cmd *cobra.Command, dir store.Dir, path []string, tgt *target, values Values, reason, change string) error {
	ctx := cmd.Context()
	name := strings.Join(path, " ")
	if tgt != nil {
		name += " on " + tgt.name
	}
	done, err := endPark(ctx, dir, tgt, values, reason, change, "")
	switch {
	case errors.Is(err, engine.ErrLocked):
		return withCode(ExitLocked, fmt.Errorf("a process holds the lock of %s: it is not parked, and --abandon waits for it to end", name))
	case errors.Is(err, engine.ErrNoPreviousRun), errors.Is(err, engine.ErrNotParked):
		return withCode(ExitUsage, fmt.Errorf("%s has no parked run to abandon", name))
	case err != nil:
		return withCode(ExitFailed, fmt.Errorf("abandon %s: %w", name, err))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "abandoned the run of %s, parked at step %s until %s\n", printable.Line(name), printable.Line(done.Step), utc(done.Due))
	return nil
}

// endPark ends the parked run of dir and records it on the run's own lines:
// who, why, and how (by is "" for --abandon, "--revert" for the revert that
// undoes the run).
func endPark(ctx context.Context, dir store.Dir, tgt *target, values Values, reason, change, by string) (*engine.Abandoned, error) {
	done, err := engine.Abandon(ctx, dir)
	if err != nil {
		return nil, err
	}
	return done, recordParkEnd(ctx, dir, tgt, values, reason, change, by, *done)
}

// recordParkEnd writes the end of a parked run on its own lines.
func recordParkEnd(ctx context.Context, dir store.Dir, tgt *target, values Values, reason, change, by string, done engine.Abandoned) error {
	what := "abandoned the run"
	if by != "" {
		what = "ended the park of the run by " + by
	}
	line := auditLine{
		User: operator(), Params: values, Reason: reason, Change: change, RunID: done.RunID, Note: by,
		Error: fmt.Sprintf("%s %s, parked at step %q until %s", operator(), what, done.Step, utc(done.Due)),
	}
	if tgt != nil {
		line.Target = tgt.name
	}
	if err := writeAbandon(ctx, dir, line); err != nil {
		return fmt.Errorf("the parked run was ended, but that couldn't be recorded in the history: %w", err)
	}
	return nil
}

// writeAbandon records the end of a parked run on the run's own lines: the
// result is "abandoned".
func writeAbandon(ctx context.Context, dir store.Dir, line auditLine) error {
	line.Time = now().UTC()
	line.Run, line.Result = "end", "abandoned"
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	a, err := dir.Audit().Appender(ctx, line.RunID)
	if err != nil {
		return err
	}
	return errors.Join(a.Append(data), a.Close())
}

// parkedRunID is the ID of the run the state of dir holds, when it is parked,
// and "" when it isn't.
func parkedRunID(ctx context.Context, dir store.Dir) string {
	data, err := dir.LoadState(ctx)
	if err != nil {
		return ""
	}
	var st struct {
		RunID  string `json:"run_id"`
		Parked *struct {
			Step string `json:"step"`
		} `json:"parked"`
	}
	if json.Unmarshal(data, &st) != nil || st.Parked == nil {
		return ""
	}
	return st.RunID
}
