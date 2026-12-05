package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// The rules lint checks that are about an action as a whole, not about one of
// its steps. The rules a step reports itself are the engine's (engine.RuleNoCheck
// and the others); every rule has a section of the linting guide.
const (
	ruleNoSteps     = "no-steps"
	ruleStepName    = "step-name"
	ruleGateLast    = "gate-last"
	ruleStaleIgnore = "stale-ignore"
	ruleUses        = "uses"
	ruleStubStep    = "stub-step"
)

// lintRules is every rule, in the order the guide gives them.
var lintRules = []string{
	engine.RuleNoCheck, engine.RuleCheckIsApply, engine.RuleCheckMethod,
	ruleNoSteps, ruleStepName, ruleGateLast, ruleStubStep, ruleUses, ruleStaleIgnore,
}

// isStubStep says a step is the one zoidberg new writes into an action (todoStep of the
// project's todo.go, named "todo"): its check never passes and applying it fails, so an action
// that still has it can't succeed. The type is the project's own, so it is known by its name.
func isStubStep(s engine.Step) bool {
	return s.Name() == "todo" && strings.HasSuffix(fmt.Sprintf("%T", s), ".todoStep")
}

// lintGuide is where each rule is explained; its anchor is the rule's name.
const lintGuide = "https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/linting.md"

// A LintIgnore silences one finding of lint, for one action, in the code that
// the finding is about, with the reason it is fine there: a step that is safe
// to repeat by nature and needs no check, for example. There is no way to
// silence a rule for every action, so a finding can't hide by accident.
// In an action with fixed Steps, a LintIgnore that silences nothing is a
// finding itself (stale-ignore), so the ones in a tool's code can't go out of
// date unseen. In one built from parameters it never is: what a step has can
// depend on a value, so lint can't say the ignore is not needed.
type LintIgnore struct {
	// Rule is the rule's name, as lint shows it: "no-check", for example.
	Rule string
	// Name is the step the finding is about; for what a step's undo says,
	// the step's name and " (undo)", as lint shows it. Leave it empty for a
	// finding about the action as a whole, such as no-steps.
	Name string
	// Reason says why this is fine: it is required, and shown in the
	// tool's docs by whoever reads the code, not by lint.
	Reason string
}

// checkIgnores panics on a LintIgnore that can't work, as checkAction does for
// the rest of a registration.
func checkIgnores(name string, ignores []LintIgnore) {
	for _, ig := range ignores {
		switch {
		case !slices.Contains(lintRules, ig.Rule):
			panic(fmt.Sprintf("cli: %s: LintIgnore: %q is not a lint rule (the rules are %s)", name, ig.Rule, strings.Join(lintRules, ", ")))
		case ig.Rule == ruleStaleIgnore:
			panic(fmt.Sprintf("cli: %s: LintIgnore: stale-ignore can't be silenced: remove the LintIgnore it names", name))
		case strings.TrimSpace(ig.Reason) == "":
			panic(fmt.Sprintf("cli: %s: LintIgnore %s: a Reason is required", name, ig.Rule))
		}
	}
}

// lintFinding is one thing lint found, and one line of its --output json.
type lintFinding struct {
	Type    string `json:"type"` // "finding"
	Action  string `json:"action"`
	Step    string `json:"step,omitempty"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
	Link    string `json:"link"`
}

// lintNotChecked is an action whose steps lint couldn't build, so it checked
// none of its rules that depend on them.
type lintNotChecked struct {
	Type   string `json:"type"` // "not-checked"
	Action string `json:"action"`
	Error  string `json:"error"`
}

// lintSummary is the last line of --output json.
type lintSummary struct {
	Type       string `json:"type"` // "summary"
	Actions    int    `json:"actions"`
	Findings   int    `json:"findings"`
	NotChecked int    `json:"not_checked"`
}

var errLintFindings = errors.New("lint found something")

// lintValues are the values lint builds an action's steps with: a distinct
// placeholder for every parameter, the optional ones too, so that two names
// built from two parameters can't both come out the same because both were
// left empty. Validate isn't called, as docs doesn't call it.
func lintValues(params []Param) Values {
	values := make(Values, len(params))
	for _, p := range params {
		switch {
		case p.Type == Bool:
			values[p.Name] = "false"
		case p.Type == Int:
			values[p.Name] = "1"
		case len(p.Choices) > 0:
			values[p.Name] = p.Choices[0]
		default:
			values[p.Name] = "<" + p.Name + ">"
		}
	}
	return values
}

// distinctValues reports whether lintValues gives every parameter a value of
// its own: a string with no choices does, while two numbers, two yes/no
// parameters or two with the same first choice share one.
func distinctValues(params []Param) bool {
	for _, p := range params {
		if p.Type == Bool || p.Type == Int || len(p.Choices) > 0 {
			return false
		}
	}
	return true
}

// lintAction says what is wrong with how one action is written. checked is
// false when its steps couldn't be built, and why is the reason.
func lintAction(it checkItem) (found []lintFinding, checked bool, why string) {
	name := strings.Join(it.path, " ")
	steps, fixed := it.act.Steps, it.act.Build == nil
	if !fixed {
		var err error
		values := maps.Clone(lintValues(it.act.Params))
		unmark := markPlaceholders(values)
		steps, err = it.act.Build(values)
		unmark()
		if err != nil {
			return nil, false, "Build needs real values: " + err.Error()
		}
	}
	// check-is-apply compares what a step does with what it checks, which
	// may be built from parameters that share a placeholder and differ for
	// real values, so a built action has it only when every placeholder is
	// its own.
	skipIsApply := !fixed && !distinctValues(it.act.Params)
	add := func(step, rule, message string) {
		if rule == engine.RuleCheckIsApply && skipIsApply {
			return
		}
		found = append(found, lintFinding{Type: "finding", Action: name, Step: step, Rule: rule, Message: message, Link: lintGuide + "#" + rule})
	}
	// Rules about the action as a whole. An action built from parameters may
	// have no steps, or end in a gate, for some values, so these are for a
	// fixed one.
	if fixed {
		if len(steps) == 0 {
			add("", ruleNoSteps, "the action has no steps, so a run does nothing")
		} else if g, ok := steps[len(steps)-1].(*engine.Gate); ok {
			add(g.Name(), ruleGateLast, "the gate is the last step, so it asks before nothing")
		}
	}
	// A duplicate name is for a fixed action: two names built from two Int or
	// Bool parameters, or two Choices, can get the same placeholder and be
	// different for every real value. An empty or invalid name is the same for
	// any value, so it is checked either way.
	seen := make(map[string]bool, len(steps)) // step names, for duplicates
	scoped := map[string]bool{}               // names of steps of used actions
	for _, s := range steps {
		if engine.ScopeOf(s) != "" {
			scoped[s.Name()] = true
		}
	}
	ranOn := map[string]bool{} // what a rule looked at, for a LintIgnore to name
	for _, s := range steps {
		n := s.Name()
		switch {
		case n == "":
			add("", ruleStepName, "a step has an empty name")
		case !utf8.ValidString(n):
			add(printable.Line(n), ruleStepName, "the step's name is not valid UTF-8")
		case seen[n] && fixed:
			add(n, ruleStepName, "another step has the same name, and a resume identifies steps by name")
		case seen[n] && scoped[n] && distinctValues(it.act.Params):
			// Two uses given one name, or a step named like a used one: the name of a
			// use is a constant of the code, so lint can say it.
			add(n, ruleStepName, "another step has the same name: two uses of an action need different names (the as of Steps), and a step of this action can't be named like a step of a used one")
		}
		seen[n], ranOn[n] = true, true
		if isStubStep(s) {
			add(n, ruleStubStep, "this is the stub step zoidberg new wrote: its check never passes and applying it fails, so the action can't succeed; replace it with the process's steps")
		}
		for _, f := range engine.LintOf(s) {
			add(n, f.Rule, f.Message)
		}
		// What --revert runs to undo the step is checked before it is applied,
		// as the step is, so it is written the same way.
		if u := engine.UndoOf(s); u != nil {
			label := n + " (undo)"
			ranOn[label] = true
			for _, f := range engine.LintOf(u) {
				add(label, f.Rule, f.Message)
			}
		}
	}

	// What the action says it uses and what its Build uses are the same set:
	// the rules of a target, the locks and the docs go by what it says.
	if !fixed {
		if built, err := builtUses(name, it.act, steps); err != nil {
			add("", ruleUses, err.Error())
		} else {
			for _, u := range it.act.Uses {
				if !slices.Contains(built, u.Path) {
					add("", ruleUses, "the action declares that it uses "+u.Path+", and the steps lint builds have none of its steps: use Steps to put them in, or remove it from Uses")
				}
			}
		}
	}
	// Silenced findings go; a LintIgnore that silenced nothing is a finding
	// in a fixed action. In one built from parameters it never is: whether a
	// step has the mistake, as whether it exists, may depend on a value, so
	// "found nothing under the placeholders" doesn't say the ignore is stale.
	used := make([]bool, len(it.act.LintIgnore))
	kept := found[:0]
	for _, f := range found {
		silenced := false
		for i, ig := range it.act.LintIgnore {
			if ig.Rule == f.Rule && ig.Name == f.Step {
				used[i], silenced = true, true
			}
		}
		if !silenced {
			kept = append(kept, f)
		}
	}
	found = kept
	for i, ig := range it.act.LintIgnore {
		if used[i] || !fixed {
			continue
		}
		ranHere := false // the rule ran on the step it names
		switch {
		case ig.Rule == ruleNoSteps || ig.Rule == ruleGateLast:
			ranHere = fixed && (ig.Rule == ruleNoSteps || ig.Name != "")
		case ig.Name != "":
			ranHere = ranOn[ig.Name]
		}
		// A step that isn't in the action at all is stale too.
		missing := ig.Name != "" && !ranOn[ig.Name] && ig.Rule != ruleNoSteps
		if ranHere || missing {
			target := "the action"
			if ig.Name != "" {
				target = "step " + printable.Line(ig.Name)
			}
			found = append(found, lintFinding{Type: "finding", Action: name, Step: ig.Name, Rule: ruleStaleIgnore,
				Message: "LintIgnore " + ig.Rule + " for " + target + " silences nothing: remove it", Link: lintGuide + "#" + ruleStaleIgnore})
		}
	}
	return found, true, ""
}

func lintCmd(g *globals) *cobra.Command {
	var action, output string
	cmd := &cobra.Command{
		Use:   "lint",
		Short: "Say what is wrong with how the actions are written, before any run",
		Long: `Read every action's steps and report the mistakes that the code already shows,
as go vet does for Go: a step with no check, a check that is the apply, a
duplicate step name, a gate that asks before nothing. Nothing runs and
nothing is read from the systems: it needs no targets file and takes no lock.

A finding is a fact about the code, never a guess: a rule that can't be sure,
such as one about a request whose URL is only known when it is sent, says
nothing. Each finding names the rule and links the guide that explains it. To
accept one, give the action a LintIgnore with a reason, in the code: there is
no way to silence a rule for every action.

An action with parameters is built with a placeholder for each; one that
can't be built that way is reported as not checked. The exit code is 0 when
nothing was found (also for a tool with no actions yet, which says so), 1 when something was, and 6 when no action could be linted.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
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
				// A tool just made has none: that is a fact, not a mistake, and the CI step that runs
				// lint is the first thing a new tool's first push meets.
				if output == "json" {
					writeJSON(cmd.OutOrStdout(), lintSummary{Type: "summary"})
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "no actions yet: add one with zoidberg new <system> <resource> <action>")
				}
				return nil
			}
			var all []lintFinding
			var skipped []lintNotChecked
			for _, it := range items {
				found, checked, why := lintAction(it)
				if !checked {
					skipped = append(skipped, lintNotChecked{Type: "not-checked", Action: strings.Join(it.path, " "), Error: why})
					continue
				}
				all = append(all, found...)
			}
			sum := lintSummary{Type: "summary", Actions: len(items), Findings: len(all), NotChecked: len(skipped)}
			out := cmd.OutOrStdout()
			if output == "json" {
				for _, f := range all {
					writeJSON(out, f)
				}
				for _, s := range skipped {
					writeJSON(out, s)
				}
				writeJSON(out, sum)
			} else {
				writeLintText(out, all, skipped, sum)
			}
			switch {
			case sum.NotChecked == sum.Actions:
				cmd.SilenceErrors = true
				fmt.Fprintln(cmd.ErrOrStderr(), "nothing was linted: every action needs real values to build its steps")
				return withCode(ExitCouldntCheck, errors.New("nothing was linted"))
			case len(all) > 0:
				cmd.SilenceErrors = true
				fmt.Fprintf(cmd.ErrOrStderr(), "%s to fix, listed above\n", plural(len(all), "finding"))
				return withCode(ExitFailed, errLintFindings)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&action, "action", "", `only this action, such as "site release deploy", or all actions under "site release" or "site"`)
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per finding and a summary")
	return cmd
}

func writeLintText(out io.Writer, found []lintFinding, skipped []lintNotChecked, sum lintSummary) {
	// Names and messages come from the tool's code, and a step's name may hold
	// escape sequences.
	for _, f := range found {
		where := printable.Line(f.Action)
		if f.Step != "" {
			where += ": " + printable.Line(f.Step)
		}
		fmt.Fprintf(out, "%s: %s: %s (%s)\n", where, f.Rule, printable.Line(f.Message), f.Link)
	}
	for _, s := range skipped {
		fmt.Fprintf(out, "%s: not checked: %s\n", printable.Line(s.Action), printable.Line(s.Error))
	}
	fmt.Fprintf(out, "%s: %s, %d not checked\n", plural(sum.Actions, "action"), plural(sum.Findings, "finding"), sum.NotChecked)
}
