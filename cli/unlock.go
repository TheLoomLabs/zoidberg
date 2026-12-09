package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// unlockAction breaks the lock held on an action's directory, for --unlock: a
// run that crashed in a store whose locks outlive their holders, or a holder
// that is known to be gone and whose lease hasn't run out. The break is
// recorded in the history, with who did it, whose lock it was and why.
func unlockAction(cmd *cobra.Command, dir store.Dir, path []string, tgt *target, values Values, reason, change string) error {
	ctx := cmd.Context()
	u, ok := dir.(store.Unlocker)
	if !ok {
		return withCode(ExitUsage, errors.New("this tool keeps its state in a local directory, where a lock ends with the run that holds it: there is nothing to unlock. A run that seems stuck is a process still running; stop it"))
	}
	held, err := u.Unlock(ctx)
	if err != nil {
		return withCode(ExitFailed, fmt.Errorf("unlock %s: %w", dir, err))
	}
	name := strings.Join(path, " ")
	if tgt != nil {
		name += " on " + tgt.name
	}
	out := cmd.OutOrStdout()
	if held == "" {
		fmt.Fprintf(out, "%s isn't locked\n", printable.Line(name))
		return nil
	}
	line := auditLine{
		User: operator(), Params: values, Reason: reason, Change: change,
		Error: fmt.Sprintf("%s broke the lock held by %s", operator(), held),
	}
	if tgt != nil {
		line.Target = tgt.name
	}
	if err := writeUnlock(ctx, dir, line); err != nil {
		return withCode(ExitFailed, fmt.Errorf("the lock of %s was broken, but that couldn't be recorded in the history: %w", dir, err))
	}
	fmt.Fprintf(out, "unlocked %s: it was held by %s\n", printable.Line(name), printable.Line(held))
	return nil
}

// writeUnlock records a broken lock as a run of its own, with the result
// "unlocked".
func writeUnlock(ctx context.Context, dir store.Dir, line auditLine) error {
	line.Time = now().UTC().Truncate(time.Second)
	line.RunID = uuid.New().String()
	line.Run, line.Result = "unlocked", "unlocked"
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
