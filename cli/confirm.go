package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// runsConfirmCmd and runsDeclineCmd are how another person answers a manual
// step or gate that a target's rules (rules.confirm) hand to them: from their
// own terminal, against a store they share with the run. They append one line
// to the run's audit log, which takes no lock; the run, waiting or stopped,
// finds it.
func runsConfirmCmd(g *globals) *cobra.Command { return runsAnswerCmd(g, false) }
func runsDeclineCmd(g *globals) *cobra.Command { return runsAnswerCmd(g, true) }

func runsAnswerCmd(g *globals, decline bool) *cobra.Command {
	var yes bool
	var reason string
	verb, short := "confirm", "Confirm a step that the target's rules hand to another person: <run> is its ID or the start of it"
	long := `Confirm the manual step or gate of a run that waits for someone else, which the
target's rules (rules.confirm) hand to another person than the one running it. It
shows what the step is, who runs it and with which values, checks that you are
who the rule allows (and not the person running it, when the rule says so) and
that this tool's action is the very one that is waiting, and asks you to type
yes. The line it writes goes into the run's history, which you share with it:
the run goes on, or, if it has stopped, --resume does.`
	if decline {
		verb, short = "decline", "Decline a step that the target's rules hand to another person, and stop its run: <run> is its ID or the start of it"
		long = `Decline the manual step or gate of a run that waits for someone else, with --reason:
the run stops as failed, saying who declined and why, and --resume asks again. The same
checks as for confirm apply.`
	}
	cmd := &cobra.Command{
		Use:   verb + " <run> <step>",
		Short: short,
		Long:  long,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if decline && strings.TrimSpace(reason) == "" {
				return withCode(ExitUsage, errors.New("--reason is needed: say why the step is declined, since the run stops with it"))
			}
			if reason != "" && (!oneLine(reason) || len(reason) > maxReason) {
				return withCode(ExitUsage, fmt.Errorf("--reason must be one line of text, at most %d bytes", maxReason))
			}
			return answerRun(cmd, g, args[0], args[1], decline, yes, reason)
		},
	}
	if decline {
		cmd.Flags().StringVar(&reason, "reason", "", "why the step is declined: one line, shown to the person running it (required)")
	} else {
		cmd.Flags().StringVar(&reason, "reason", "", "a note for the history, such as a ticket: one line")
		cmd.Flags().BoolVar(&yes, "yes", false, "don't ask for the yes: the checks still apply")
	}
	return cmd
}

// awaitingStep finds the awaiting line of the step in the run's lines that no
// answer has followed: the newest one, unless the run took an answer for it
// after, or a line after it answers the step by someone accepted returns true
// for (nobody, when it is nil: the lines that people wrote with confirm don't
// count, since the rule isn't known yet, and a line by someone it doesn't allow
// is no answer, as the run itself ignores it).
func awaitingStep(lines []auditLine, step string, accepted func(l auditLine) bool) *auditLine {
	var aw *auditLine
	for i := range lines {
		l := lines[i]
		if l.Step != step {
			continue
		}
		switch l.Result {
		case "awaiting":
			aw = &lines[i]
		case "confirmed", "refused":
			if l.Via != "confirm" || (accepted != nil && accepted(l)) {
				aw = nil
			}
		}
	}
	return aw
}

func answerRun(cmd *cobra.Command, g *globals, runArg, step string, decline, yes bool, reason string) error {
	ctx := cmd.Context()
	errOut := cmd.ErrOrStderr()
	if strings.TrimSpace(runArg) == "" {
		return withCode(ExitUsage, errors.New("give the run's ID, or the start of it, as in the message of the run that waits"))
	}
	matches, err := loadRuns(ctx, g, "text", runQuery{
		keep:  func(r *runInfo) bool { return strings.HasPrefix(r.ID, runArg) },
		lines: true,
	}, errOut)
	if err != nil {
		return err
	}
	switch {
	case len(matches) == 0:
		return withCode(ExitUsage, fmt.Errorf("no run %q", runArg))
	case len(matches) > 1:
		return withCode(ExitUsage, fmt.Errorf("%q is the start of %d runs' IDs; give more of it", runArg, len(matches)))
	}
	r := matches[0]
	verb := "confirm"
	if decline {
		verb = "decline"
	}
	aw := awaitingStep(r.Lines, step, nil)
	if aw == nil {
		var waiting []string
		for _, l := range r.Lines {
			if l.Result == "awaiting" && awaitingStep(r.Lines, l.Step, nil) != nil && !slices.Contains(waiting, l.Step) {
				waiting = append(waiting, l.Step)
			}
		}
		msg := fmt.Sprintf("step %s of run %s isn't waiting for anyone: it was answered, or the run never handed it to another person", printable.Line(step), short(r.ID))
		if len(waiting) > 0 {
			msg += "; it waits at: " + printable.Line(strings.Join(waiting, ", "))
		}
		return withCode(ExitUsage, errors.New(msg))
	}

	// The action as this tool has it, built as the run built it, and the rule that
	// handed the step off.
	var item *checkItem
	for i := range g.all {
		if strings.Join(g.all[i].path, " ") == r.Action {
			item = &g.all[i]
		}
	}
	if item == nil {
		return withCode(ExitUsage, fmt.Errorf("this tool has no action %q, so it can't check the step is the one that is waiting", r.Action))
	}
	cfg, err := loadConfig(g)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	var tgt *target
	if r.Target != "" {
		if tgt, err = cfg.lookup(ctx, r.Target); err != nil {
			return withCode(ExitUsage, err)
		}
	}
	if tgt == nil {
		return withCode(ExitUsage, fmt.Errorf("target %q of the run isn't in this machine's targets file, so its rules can't be checked", r.Target))
	}
	steps := item.act.Steps
	if item.act.Build != nil {
		if steps, err = item.act.Build(maps.Clone(Values(r.Params))); err != nil {
			return withCode(ExitUsage, fmt.Errorf("can't check that this is the action that is waiting: building its steps with the run's values failed: %v", err))
		}
	}
	if tgt.Confirm {
		// The run begins with the gate that shows the target; only its name is in
		// the fingerprint.
		steps = append([]engine.Step{&engine.Gate{StepName: "target " + tgt.name}}, steps...)
	}
	if aw.Process == "" {
		return withCode(ExitUsage, errors.New("can't check that this is the action that is waiting: the run didn't record its process (it is from an older version)"))
	}
	if now := engine.Fingerprint(item.act.Version, steps); now != aw.Process {
		return withCode(ExitUsage, fmt.Errorf("this tool's %s is not the one that is waiting (fingerprint %s, the run's is %s): its steps changed, so it isn't confirmed blind; use the tool the run was started with", r.Action, now, aw.Process))
	}
	var s engine.Step
	for _, c := range steps {
		if c.Name() == step {
			s = c
		}
	}
	if s == nil {
		return withCode(ExitUsage, fmt.Errorf("this tool's %s has no step %q", r.Action, step))
	}
	rule := ruleOfStep(tgt, r.Action, s)
	if rule == nil {
		return withCode(ExitUsage, fmt.Errorf("no rule of target %s hands step %s to another person, so it isn't yours to %s", tgt.name, printable.Line(step), verb))
	}

	me := whoAmI()
	st, err := g.openStore(ctx)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	dir := st.Dir(r.log)
	if why := rule.refuses(tgt, me.name, aw.User, nil); why != "" {
		recordRefusal(ctx, dir, auditLine{
			User: me.name, Target: tgt.name, Params: r.Params,
			Error: fmt.Sprintf("%s tried to %s step %s of run %s: %s", me.name, verb, step, short(r.ID), why),
		}, errOut)
		return withCode(ExitNotAllowed, errors.New(why+me.unread(len(rule.Groups))+refusalNotes(tgt, "confirm")))
	}

	if awaitingStep(r.Lines, step, func(l auditLine) bool { return rule.refuses(tgt, l.User, aw.User, l.Groups) == "" }) == nil {
		return withCode(ExitUsage, fmt.Errorf("step %s of run %s was answered already: the run goes on with it, or --resume does", printable.Line(step), short(r.ID)))
	}

	// What the person answers, before they answer it.
	text, gate := "", false
	switch c := s.(type) {
	case *engine.Manual:
		text = c.Instruction
	case *engine.Gate:
		text, gate = c.Summary, true
	}
	kind := "manual step"
	if gate {
		kind = "gate"
	}
	fmt.Fprintf(errOut, "run         %s\naction      %s on target %s\n", printable.Line(r.ID), printable.Line(r.Action), printable.Line(tgt.name))
	if len(r.Params) > 0 {
		fmt.Fprintf(errOut, "values      %s\n", printable.Line(Values(r.Params).String()))
	}
	fmt.Fprintf(errOut, "run by      %s, waiting since %s\n", printable.Line(aw.User), aw.Time.Local().Format("15:04:05"))
	if r.Reason != "" {
		fmt.Fprintf(errOut, "reason      %s\n", printable.Line(r.Reason))
	}
	fmt.Fprintf(errOut, "%s   %s\n", kind, printable.Line(step))
	if strings.TrimSpace(text) != "" {
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			fmt.Fprintf(errOut, "    %s\n", printable.Text(line))
		}
	} else if gate {
		fmt.Fprintln(errOut, "    (the gate shows the plan of the steps after it to the person running it)")
	}
	if !decline && !yes {
		in := terminal(cmd.InOrStdin())
		if in == nil {
			return withCode(ExitNeedsPerson, errors.New("confirm needs you to type yes, and input is not a terminal; add --yes to confirm without being asked"))
		}
		fmt.Fprint(errOut, "Type yes to confirm; anything else leaves it waiting: ")
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			return withCode(ExitFailed, errors.New("no answer: input ended"))
		}
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return withCode(ExitFailed, errors.New("not confirmed; the step is still waiting"))
		}
	}

	line := auditLine{
		Time: now(), RunID: r.ID, Step: step, Result: "confirmed", User: me.name, Via: "confirm",
		Kind: aw.Kind, Params: r.Params, Target: tgt.name, Process: aw.Process, Reason: reason,
	}
	// The groups of the rule that this machine finds the person in, so a run on
	// a machine that doesn't know them can see it.
	for _, g := range rule.Groups {
		if slices.Contains(me.groups, g) {
			line.Groups = append(line.Groups, g)
		}
	}
	if decline {
		line.Result, line.Error, line.Reason = "refused", reason, ""
	}
	if err := appendLine(ctx, dir, r.ID, line); err != nil {
		return withCode(ExitFailed, fmt.Errorf("the answer couldn't be written to the run's history: %w", err))
	}
	done := "confirmed"
	if decline {
		done = "declined"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s step %s of run %s\n", done, printable.Line(step), short(r.ID))
	switch {
	case dir.Held(ctx) != nil && errors.Is(dir.Held(ctx), store.ErrLocked):
		if decline {
			fmt.Fprintln(cmd.OutOrStdout(), "the run holds its lock, so it is waiting for it and stops")
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), "the run holds its lock, so it is waiting for it and goes on; if its tool was killed, --resume continues it")
		}
	default:
		if !decline {
			fmt.Fprintf(cmd.OutOrStdout(), "the run has stopped: whoever runs it again continues it with: %s\n", resumeCommand(g, r))
		}
	}
	return nil
}

// appendLine writes one line to the audit log of dir, as the run's own.
func appendLine(ctx context.Context, dir store.Dir, runID string, line auditLine) error {
	data, err := json.Marshal(line, json.Deterministic(true))
	if err != nil {
		return err
	}
	a, err := dir.Audit().Appender(ctx, runID)
	if err != nil {
		return err
	}
	return errors.Join(a.Append(data), a.Close())
}
