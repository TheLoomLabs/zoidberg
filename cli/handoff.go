package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
// A name is known when it is one of this run's steps, or a step the action
// builds with the values lint builds it with, or with one yes/no parameter
// turned on, or with one of the other choices of a parameter (stepNames). A name
// that none of the rule's actions has is a miss: the run is refused before any
// step. A name that is only not in this run's steps is a step other values add,
// and is no problem. When an action can't be built for those values, a name that
// is not in this run's steps can't be judged: it is a warning, not a miss.
func (g *globals) confirmMisses(t *target, action string, steps []engine.Step) (misses, warnings []string) {
	if t == nil || t.Rules == nil {
		return nil, nil
	}
	under := func(prefix, path string) bool {
		return prefix == "" || path == prefix || strings.HasPrefix(path, prefix+" ")
	}
	bare := func(s engine.Step) string { return strings.TrimPrefix(s.Name(), engine.ScopeOf(s)+"/") }
	named := func(steps []engine.Step, n string) bool {
		for _, s := range steps {
			if s.Name() == n || bare(s) == n {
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
	known := map[string]stepNamesOf{} // by action path, built once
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
			found, unsure := false, ""
			names := map[string]bool{}
			for _, s := range steps {
				names[bare(s)] = true
			}
			for _, it := range g.all {
				path := strings.Join(it.path, " ")
				if !slices.ContainsFunc(entries, func(e string) bool { return under(e, path) }) {
					continue
				}
				k, ok := known[path]
				if !ok {
					k = stepNames(it.act)
					known[path] = k
				}
				if k.names[n] {
					found = true
				}
				for name := range k.names {
					names[name] = true
				}
				if k.err != nil && unsure == "" {
					unsure = path + ": " + k.err.Error()
				}
			}
			where := strings.Join(rule.Actions, ", ")
			if where == "" {
				where = "any action of this tool"
			}
			switch {
			case found:
			case unsure != "":
				warnings = append(warnings, fmt.Sprintf("rules.confirm[%d] of target %s names step %q of %s, which this run doesn't have, and it can't be told whether other values add it (%s): if it is a typo, the step it meant is answered by the person running it", i+1, t.name, n, where, unsure))
			default:
				hint := ""
				if best := nearestName(n, names); best != "" {
					hint = fmt.Sprintf(" (did you mean %q?)", best)
				}
				misses = append(misses, fmt.Sprintf("rules.confirm[%d] of target %s names step %q of %s, which has no such step, even with each yes/no parameter on and each choice, so it would hand nothing off and the person running it would answer%s: fix the step name in the rule. A step that only some values add must be one a yes/no parameter or a parameter's choices add", i+1, t.name, n, where, hint))
			}
		}
	}
	return misses, warnings
}

// nearestName is the name in names within two edits of n, the closest one, or "".
func nearestName(n string, names map[string]bool) string {
	best, bestDist := "", 3
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if d := distance(n, name); d < bestDist {
			best, bestDist = name, d
		}
	}
	return best
}

// buildSteps builds an action with placeholder values for stepNames. The action
// is not the one being run, so a Build that panics must not stop this run: it is
// an error, as a Build that refuses the values is.
func buildSteps(act Action, v Values) (steps []engine.Step, err error) {
	unmark := markPlaceholders(v)
	defer unmark()
	defer func() {
		if r := recover(); r != nil {
			steps, err = nil, fmt.Errorf("Build panicked: %v", r)
		}
	}()
	return act.Build(v)
}

// stepNamesOf is the step names an action can have, and why they couldn't all be
// told.
type stepNamesOf struct {
	names map[string]bool
	err   error
}

// maxStepBuilds bounds the builds stepNames makes of one action.
const maxStepBuilds = 64

// stepNames are the names of the steps an action has: those of a fixed one, or of
// one built from its parameters with the values lint builds it with and then
// with each yes/no parameter true and each other choice of a parameter, one
// parameter at a time: how a step usually comes in only for some values. A build
// that fails is err, and the names found stay.
func stepNames(act Action) stepNamesOf {
	out := stepNamesOf{names: map[string]bool{}}
	add := func(steps []engine.Step) {
		for _, s := range steps {
			out.names[s.Name()] = true
			out.names[strings.TrimPrefix(s.Name(), engine.ScopeOf(s)+"/")] = true
		}
	}
	if act.Build == nil {
		add(act.Steps)
		return out
	}
	base := lintValues(act.Params)
	variants := []Values{base}
	for _, p := range act.Params {
		var others []string
		switch {
		case p.Type == Bool:
			others = []string{"true"}
		case len(p.Choices) > 1:
			others = p.Choices[1:]
		}
		for _, o := range others {
			v := maps.Clone(base)
			v[p.Name] = o
			variants = append(variants, v)
		}
	}
	if len(variants) > maxStepBuilds {
		variants = variants[:maxStepBuilds]
		out.err = errors.New("more than " + strconv.Itoa(maxStepBuilds) + " ways to build it, the first were tried")
	}
	for _, v := range variants {
		steps, err := buildSteps(act, v)
		if err != nil {
			if out.err == nil {
				out.err = err
			}
			continue
		}
		add(steps)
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
