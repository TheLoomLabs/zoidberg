package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// checkItem is one action and its path, such as "site release deploy".
type checkItem struct {
	path []string
	act  Action
}

// missingValueError is a required parameter with no value. A run refuses
// it; check reports the action as not checked.
type missingValueError struct{ text string }

func (e *missingValueError) Error() string { return e.text }

// actionValues gives the values an action runs with: a value the target sets
// is the target's, a flag fills the rest, and Default what is left. run is
// the values that decide which run this is. name is the action's, for the
// error that says what is missing.
func actionValues(name string, params []Param, tgt *target, flags map[string]*paramValue) (values, run Values, err error) {
	values = make(Values, len(params))
	run = Values{}
	for _, p := range params {
		// A value the target sets is the target's: a flag can't change it,
		// so --target staging can't run with prod's host.
		f := *flags[p.Name]
		fromTarget := false
		if v, ok := tgt.value(p.Name); ok {
			if f.given {
				return nil, nil, fmt.Errorf("--%s: target %s sets %s; leave the flag out, or use another target", p.Name, tgt.name, p.Name)
			}
			f.value, f.given, fromTarget = v, true, true
		}
		if p.Env != "" {
			// The flag wins, even an empty one (it says there is no value, which a
			// default would contradict); then the variable, when it has a value; then the default.
			if f.given && f.value == "" && p.Default != "" && !fromTarget {
				return nil, nil, fmt.Errorf("--%s: an empty value is not allowed, since the default is %s: leave the flag out to get it", p.Name, printable.Line(p.Default))
			}
			if v := os.Getenv(p.Env); !f.given && v != "" {
				f.value = v
			}
		}
		if p.Required && f.value == "" {
			if tgt != nil {
				return nil, nil, &missingValueError{fmt.Sprintf("%s needs --%s, or %s in target %s", name, p.Name, p.Name, tgt.name)}
			}
			return nil, nil, &missingValueError{fmt.Sprintf("%s needs --%s", name, p.Name)}
		}
		if values[p.Name], err = f.check(); err != nil {
			if fromTarget {
				err = fmt.Errorf("target %s: %w", tgt.name, err)
			}
			return nil, nil, err
		}
		if !p.SameRun {
			run[p.Name] = values[p.Name]
		}
	}
	return values, run, nil
}

// The statuses of an action in a check.
const (
	checkInPlace     = "in-place"
	checkWouldChange = "would-change"
	checkCouldNot    = "could-not-check"
	checkNotChecked  = "not-checked"
)

// checkStep is a step of a checked action that isn't in place.
type checkStep struct {
	Step    string        `json:"step"`
	Result  engine.Result `json:"result"`
	Changes string        `json:"changes,omitempty"`
	Text    string        `json:"text,omitempty"`
	Error   string        `json:"error,omitempty"`
}

// checkResult is what check says about one action, and one line of its
// --output json.
type checkResult struct {
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
	Status string `json:"status"`
	// Steps are the steps that would change something, or would ask a
	// person, or couldn't be checked. The ones in place are left out.
	Steps []checkStep `json:"steps,omitempty"`
	Error string      `json:"error,omitempty"`
	// Notes are what the check found that doesn't stop it, such as a rule
	// that names a step this action may not have.
	Notes []string `json:"notes,omitempty"`
}

var (
	errCouldntCheck   = errors.New("some actions couldn't be checked")
	errNothingChecked = errors.New("nothing was checked")
)

func checkCmd(g *globals) *cobra.Command {
	var action, output string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check that every action's steps are still in place, changing nothing",
		Long: `Run the checks of every action, as --dry-run does, and say for each one whether
it is in place, would change something (and which steps), or couldn't be
checked (and why). Nothing is applied and nothing asks. The exit code tells
scripts the outcome: 0 when every action is in place, 5 when any would change
something, and 6 when any couldn't be checked, which takes precedence, since
the report is incomplete. It is also 6 when every action was only "not
checked", so a job can't pass having verified nothing.

An action with parameters is checked with the values a run would get from the
target (--target, or the targets file's default), and from the parameters'
defaults. One that needs a value neither gives is reported as not checked,
which doesn't change the exit code unless nothing else was checked. A manual
step or gate is reported as one a person would do; it isn't a change. A step
that waits and isn't done counts as in place, as in --dry-run.

A check writes no state, audit log or run history, so runs doesn't list it,
and its checks hold no lock. To see whether a run holds an action's lock it
takes a shared lock for an instant, which another check doesn't conflict with,
and a run that starts then waits a few milliseconds for it. An action whose
run is in progress can't be checked, because its steps are half done.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			cfg, err := loadConfig(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			tgt, err := cfg.selectTarget(cmd.Context(), *g.target)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			st, err := g.openStore(cmd.Context())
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
				return withCode(ExitUsage, errors.New("this tool has no actions to check"))
			}

			ctx, stop := cancelOnSignal(cmd.Context())
			defer stop()
			var results []checkResult
			for _, it := range items {
				if ctx.Err() != nil {
					return withCode(runCode(ctx, ctx.Err()), ctx.Err())
				}
				results = append(results, checkOne(ctx, g, st, tgt, it))
			}
			if ctx.Err() != nil {
				return withCode(runCode(ctx, ctx.Err()), ctx.Err())
			}

			out := cmd.OutOrStdout()
			var counts [4]int
			for _, r := range results {
				switch r.Status {
				case checkInPlace:
					counts[0]++
				case checkWouldChange:
					counts[1]++
				case checkCouldNot:
					counts[2]++
				default:
					counts[3]++
				}
			}
			if output == "json" {
				for _, r := range results {
					writeJSON(out, r)
				}
			} else {
				writeCheckText(out, tgt, results, counts)
			}
			switch {
			case counts[3] == len(results):
				// Nothing was verified: a cron job mustn't pass on that.
				cmd.SilenceErrors = true
				hint := "give --target, or set a default target in the targets file"
				if tgt != nil {
					hint = "set them in target " + printable.Line(tgt.name)
				}
				fmt.Fprintln(cmd.ErrOrStderr(), "nothing was checked: every action needs a value; "+hint)
				return withCode(ExitCouldntCheck, errNothingChecked)
			case counts[2] > 0:
				cmd.SilenceErrors = true
				fmt.Fprintf(cmd.ErrOrStderr(), "%s couldn't be checked\n", plural(counts[2], "action"))
				return withCode(ExitCouldntCheck, errCouldntCheck)
			case counts[1] > 0:
				cmd.SilenceErrors = true
				fmt.Fprintf(cmd.ErrOrStderr(), "%s would change something\n", plural(counts[1], "action"))
				return withCode(ExitWouldChange, errWouldChange)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only this action, such as "site release deploy", or all actions under "site release" or "site"`)
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per action")
	return cmd
}

func writeCheckText(out io.Writer, tgt *target, results []checkResult, counts [4]int) {
	if tgt != nil {
		fmt.Fprintf(out, "on target %s\n", printable.Line(tgt.name))
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, r := range results {
		var drift, asks []string
		for _, s := range r.Steps {
			switch s.Result {
			case engine.WouldAsk:
				asks = append(asks, s.Step)
			case engine.WouldApply, engine.Unknown:
				drift = append(drift, s.Step)
			}
		}
		var line string
		switch r.Status {
		case checkInPlace:
			line = "in place"
		case checkWouldChange:
			line = "would change: " + strings.Join(drift, ", ")
		case checkCouldNot:
			line = "could not check: " + r.Error
		default:
			line = "not checked: " + r.Error
		}
		if len(asks) > 0 && (r.Status == checkInPlace || r.Status == checkWouldChange) {
			line += " (a person would do " + strings.Join(asks, ", ") + ")"
		}
		// Step names and errors come from the tool's steps and the systems
		// they check, which can hold escape sequences.
		fmt.Fprintf(w, "%s\t%s\n", printable.Line(r.Action), printable.Line(line))
	}
	w.Flush()
	for _, r := range results {
		for _, n := range r.Notes {
			fmt.Fprintf(out, "note: %s: %s\n", printable.Line(r.Action), printable.Line(n))
		}
	}
	fmt.Fprintf(out, "%s: %d in place, %d would change, %d couldn't be checked, %d not checked\n",
		plural(len(results), "action"), counts[0], counts[1], counts[2], counts[3])
}

// checkOne runs the checks of one action as a dry run does, and says
// what they found. The dry run takes no lock and writes no state or audit
// log, but a run in progress has changed some steps and not others, so it
// can't be checked until it ends: the lock is looked at, and let go at once.
func checkOne(ctx context.Context, g *globals, st store.Store, tgt *target, it checkItem) (res checkResult) {
	name := strings.Join(it.path, " ")
	res = checkResult{Action: name, Status: checkInPlace}
	if tgt != nil {
		res.Target = tgt.name
	}
	flags := make(map[string]*paramValue, len(it.act.Params))
	for _, p := range it.act.Params {
		flags[p.Name] = &paramValue{p: p, value: p.Default}
	}
	values, run, err := actionValues(name, it.act.Params, tgt, flags)
	if missing, ok := errors.AsType[*missingValueError](err); ok {
		res.Status = checkNotChecked
		res.Error = strings.TrimPrefix(missing.text, name+" ")
		return res
	}
	if err != nil {
		res.Status, res.Error = checkCouldNot, err.Error()
		return res
	}
	steps := it.act.Steps
	if it.act.Build != nil {
		if steps, err = it.act.Build(maps.Clone(values)); err != nil {
			res.Status, res.Error = checkCouldNot, err.Error()
			return res
		}
	}
	miss, warn := g.confirmMisses(tgt, name, steps)
	if len(miss) > 0 {
		res.Status, res.Error = checkCouldNot, printable.Line(miss[0])
		return res
	}
	res.Notes = append(res.Notes, warn...)
	if len(values) == 0 {
		values = nil
	}

	// A run holds the lock for its whole duration. Looking takes a shared
	// lock for an instant, which other checks don't collide with, and a run
	// that starts then waits for it. It makes no lock file.
	if err := st.Dir(actionKey(it.path, tgt, run)).Held(ctx); errors.Is(err, store.ErrLocked) {
		res.Status, res.Error = checkCouldNot, "a run is in progress; check again when it finishes"
		return res
	}

	var targetName string
	if tgt != nil {
		targetName = tgt.name
	}
	env := &engine.Env{Out: io.Discard, Prompt: io.Discard, DryRun: true}
	env.Events = func(e engine.Event) {
		if e.Event != "step" {
			return
		}
		switch e.Result {
		case engine.WouldApply, engine.Unknown, engine.WouldAsk, engine.WouldWait, engine.Failed:
			res.Steps = append(res.Steps, checkStep{Step: e.Step, Result: e.Result, Changes: e.Changes, Text: e.Text, Error: e.Error})
		}
	}
	// The Dir is for the history of a credential the check makes (a step that
	// connects to see whether it is done): a check writes nothing else.
	r := &engine.Runner{Steps: steps, Options: engine.Options{Params: values, Target: targetName, Version: it.act.Version, Dir: st.Dir(actionKey(it.path, tgt, run))}}
	if err := r.Run(ctx, env); err != nil {
		res.Status, res.Error = checkCouldNot, err.Error()
		return res
	}
	if env.WouldChange > 0 {
		res.Status = checkWouldChange
	}
	return res
}
