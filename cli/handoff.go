package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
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

// confirmMisses finds the steps that a confirm rule names and the action it
// names doesn't have: a rule with such a step hands nothing off, so the person
// running the process would answer the step themselves. A rule names an action
// by its command path, the action that is run or one that it uses; a step of a
// used action is named without the name of its use. Rules that cover actions by
// a shorter path (a system, a resource) are not held to it: the step may be of
// another action under it.
func confirmMisses(t *target, action string, steps []engine.Step) []string {
	if t == nil || t.Rules == nil {
		return nil
	}
	paths := map[string]bool{action: true}
	for _, s := range steps {
		if p, _ := engine.ScopeProcess(s); p != "" {
			paths[p] = true
		}
	}
	has := func(path, name string) bool {
		for _, s := range steps {
			if path == action && s.Name() == name {
				return true
			}
			if p, _ := engine.ScopeProcess(s); p == path && strings.TrimPrefix(s.Name(), engine.ScopeOf(s)+"/") == name {
				return true
			}
		}
		return false
	}
	var out []string
	for i, rule := range t.Rules.Confirm {
		for _, a := range rule.Actions {
			if !paths[a] {
				continue
			}
			for _, n := range rule.Steps {
				if !has(a, n) {
					out = append(out, fmt.Sprintf("rules.confirm[%d] of target %s names step %q of %s, which has no such step, so it would hand nothing off and the person running it would answer: fix the step name in the rule", i+1, t.name, n, a))
				}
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
