package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// localStateNote is said while a step waits for a person and the state is a
// directory on this machine, which only another terminal of the same user sees.
const localStateNote = "the state is a directory on this machine: only a terminal of the same operating system user sees this run; with state.s3 in the targets file, people on other machines do"

// sharedState reports whether the targets file keeps state in a store that
// other machines share, and no --state-dir overrides it.
func (g *globals) sharedState() bool {
	kind, _, err := g.stateSetting()
	return err == nil && kind != "" && *g.stateDir == ""
}

// confirmPoll is how often a waiting run looks for an answer; zero is the
// engine's own. Tests shorten it.
var confirmPoll time.Duration

// handoffsFor finds the manual steps and gates that the target's confirm rules
// hand to another person, for the person who runs the process (me), as the
// engine's Handoffs: each by its step name. A step is named by the rules of
// the action it is of, with its own name, and by the rules of the action that
// is run, with the name it has in it, so a process that uses another is held to
// the other's rules as for who may run it. A step is not handed off to someone
// who may answer it themselves: they are asked, as without the rule.
func handoffsFor(tool string, t *target, action string, steps []engine.Step, me access, note string) map[string]engine.Handoff {
	if t == nil || t.Rules == nil || len(t.Rules.Confirm) == 0 {
		return nil
	}
	var out map[string]engine.Handoff
	for _, s := range steps {
		switch s.(type) {
		case *engine.Manual, *engine.Gate:
		default:
			continue
		}
		rule := ruleOfStep(t, action, s)
		if rule == nil || rule.satisfiedBy(me.name, me.groups) {
			continue
		}
		confirm, runner := *rule, me.name
		// The person who confirms sees who is running it.
		who := strings.ReplaceAll(confirm.whoText(), "the person running it", runner)
		if out == nil {
			out = map[string]engine.Handoff{}
		}
		out[s.Name()] = engine.Handoff{
			Who:    who,
			Note:   note,
			Accept: func(user string, groups []string) string { return confirm.refuses(t, user, runner, groups) },
			Command: func(runID, step string) string {
				return tool + " runs confirm " + runID + " " + shellQuote(step)
			},
		}
	}
	return out
}

// confirmMisses finds the steps that a confirm rule names and none of the
// actions it names has: such a rule hands nothing off for that step, so the
// person running the process would answer it themselves. It is judged per rule:
// a step name is a typo only when none of the rule's actions has it. A rule names
// actions by command path (the action that is run, one that it uses, or a
// system or resource with the actions under it; none means every action).
//
// An action whose steps depend on its parameters can't be judged: the step may
// come with other values, so a rule is not refused for it. Of an action that
// is not this run's, the steps are the fixed ones, or those it builds with
// no parameters.
func (g *globals) confirmMisses(t *target, action string, steps []engine.Step) []string {
	if t == nil || t.Rules == nil {
		return nil
	}
	under := func(prefix, path string) bool {
		return prefix == "" || path == prefix || strings.HasPrefix(path, prefix+" ")
	}
	named := func(steps []engine.Step, n string) bool {
		for _, s := range steps {
			if s.Name() == n || strings.TrimPrefix(s.Name(), engine.ScopeOf(s)+"/") == n {
				return true
			}
		}
		return false
	}
	// The actions of this run: the one that is run, and those it uses, whose
	// steps are in steps with their real values.
	ofRun := map[string]bool{action: true}
	for _, s := range steps {
		if p, _ := engine.ScopeProcess(s); p != "" {
			ofRun[p] = true
		}
	}
	var out []string
	for i, rule := range t.Rules.Confirm {
		entries := rule.Actions
		if len(entries) == 0 {
			entries = []string{""}
		}
		applies := false
		for _, e := range entries {
			applies = applies || under(e, action)
			for p := range ofRun {
				applies = applies || under(e, p)
			}
		}
		for _, n := range rule.Steps {
			if !applies || named(steps, n) {
				continue
			}
			found, unsure := false, false
			for _, it := range g.all {
				path := strings.Join(it.path, " ")
				if !slices.ContainsFunc(entries, func(e string) bool { return under(e, path) }) {
					continue
				}
				built := it.act.Build != nil && len(it.act.Params) > 0 // its steps may depend on its values
				if ofRun[path] {
					unsure = unsure || built // its real steps were looked at above
					continue
				}
				if built {
					unsure = true
					continue
				}
				other := it.act.Steps
				if it.act.Build != nil {
					var err error
					if other, err = it.act.Build(Values{}); err != nil {
						unsure = true
						continue
					}
				}
				if named(other, n) {
					found = true
				}
			}
			if !found && !unsure {
				where := strings.Join(rule.Actions, ", ")
				if where == "" {
					where = "any action of this tool"
				}
				out = append(out, fmt.Sprintf("rules.confirm[%d] of target %s names step %q of %s, which has no such step, so it would hand nothing off and the person running it would answer: fix the step name in the rule", i+1, t.name, n, where))
			}
		}
	}
	return out
}

// ruleOfStep is the confirm rule that names the step: by the action it is of
// and its own name, or by the action that is run and the name it has there.
func ruleOfStep(t *target, action string, s engine.Step) *confirmRule {
	name := s.Name()
	if scope := engine.ScopeOf(s); scope != "" {
		own := strings.TrimPrefix(name, scope+"/")
		if path, _ := engine.ScopeProcess(s); path != "" {
			if r := t.confirmRuleFor(path, own); r != nil {
				return r
			}
		}
	}
	return t.confirmRuleFor(action, name)
}

// revokeCredential ends a credential that an earlier run made and could not
// revoke, from the ID its state noted: a Vault lease.
var revokeCredential = func(ctx context.Context, id string) error {
	return (&secret.Local{}).RevokeLease(ctx, id)
}
