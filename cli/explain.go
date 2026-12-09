package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// The verdicts of an explanation, which are the rules' own: a run may still
// stop for a missing value, a lock held, a plan's state or a store that doesn't
// answer.
const (
	verdictMayRun     = "may-run"
	verdictMayRunWith = "may-run-with"
	verdictMayNot     = "may-not-run"
	verdictCantTell   = "cant-tell"
)

// explainCheck is one thing the target says about running an action, in the
// words of the refusal a run would give when it stops it.
type explainCheck struct {
	// Rule is what it is about: run, window, override_window, plan, reason,
	// approve, confirm.
	Rule string `json:"rule"`
	// Status is ok; stops (the person may not, or needs another person: a plan);
	// needs (a flag or a step the person can add: --reason, --outside-window);
	// unknown (it depends on what this machine doesn't know: the groups of a
	// user it has not heard of); note (something to know that doesn't decide).
	Status string `json:"status"`
	Text   string `json:"text"`
	// Exit is the code a run gives when this stops it.
	Exit int `json:"exit,omitempty"`
}

// explainAnswer is what the rules say of one action on one or more targets
// (those whose answers are the same) for one person.
type explainAnswer struct {
	Action  string   `json:"action"`
	Targets []string `json:"targets"`
	User    string   `json:"user"`
	Groups  []string `json:"groups,omitempty"`
	// GroupsKnown is false when this machine couldn't find the user's groups.
	GroupsKnown bool `json:"groups_known"`
	// WhoMayRun is who rules.run allows: "anyone", or the users and groups.
	WhoMayRun string         `json:"who_may_run"`
	Verdict   string         `json:"verdict"`
	Text      string         `json:"text"`
	Checks    []explainCheck `json:"checks"`
	// Exit is the code a run would give at its first stop, 0 when there is none,
	// and 6 when it can't be told.
	Exit int `json:"exit"`
}

// explainScope says what an explanation is of, for the text.
const explainScope = "this is what the target's rules and settings say about a run; a run may still stop for a missing value, a lock another run holds, the state of a plan or a store that doesn't answer. A resume and a revert are held to the same rules, and an apply to the approve line instead of require_plan."

// whoMayRunText says who rules.run allows to run the action.
func whoMayRunText(t *target, action string) string {
	allowed, _ := t.whoMayRun(action)
	switch {
	case t == nil || t.Rules == nil || t.Rules.Run == nil:
		return "anyone"
	case len(allowed) == 0:
		return "nobody: no grant of rules.run covers it"
	}
	return strings.Join(allowed, "; ")
}

// ruleGroups are the groups the target's rules name, anywhere.
func ruleGroups(t *target) []string {
	if t == nil || t.Rules == nil {
		return nil
	}
	var groups []string
	for _, g := range t.Rules.Run {
		groups = append(groups, g.Groups...)
	}
	for _, w := range []*who{t.Rules.Approve, t.Rules.OverrideWindow} {
		if w != nil {
			groups = append(groups, w.Groups...)
		}
	}
	for _, c := range t.Rules.Confirm {
		groups = append(groups, c.Groups...)
	}
	return groups
}

// explainSteps builds the action's steps with the values a run would get from
// the target and the defaults, as check does; err says it can't be done, which
// is not an error of the explanation.
func explainSteps(it checkItem, tgt *target) ([]engine.Step, error) {
	name := strings.Join(it.path, " ")
	flags := make(map[string]*paramValue, len(it.act.Params))
	for _, p := range it.act.Params {
		flags[p.Name] = &paramValue{p: p, value: p.Default}
	}
	values, _, err := actionValues(name, it.act.Params, tgt, flags)
	if err != nil {
		return nil, err
	}
	if it.act.Build == nil {
		return it.act.Steps, nil
	}
	return it.act.Build(maps.Clone(values))
}

// explainOne says what the target's rules and settings say about me running
// the action on it, from the stops a run would meet (runStops, the one place that
// says when each applies) and the rules of who may do what.
func explainOne(g *globals, tgt *target, it checkItem, me access, at time.Time, zone *time.Location) explainAnswer {
	action := strings.Join(it.path, " ")
	a := explainAnswer{Action: action, User: me.name, Groups: me.groups, GroupsKnown: me.groupsErr == nil, WhoMayRun: whoMayRunText(tgt, action)}
	gate := gateIn{me: me, tool: g.tool, tgt: tgt, path: it.path, act: it.act, at: at, zone: zone}
	stops, _, err := runStops(gate)
	if err != nil {
		a.Verdict, a.Text, a.Exit = verdictCantTell, err.Error(), ExitCouldntCheck
		a.Checks = []explainCheck{{"run", "unknown", err.Error(), 0}}
		return a
	}
	// With --outside-window and a reason: what is left of the stops says
	// whether the person may run outside the window.
	via := gate
	via.outsideWindow, via.given, via.reason = true, "x", "x"
	viaStops, _, _ := runStops(via)
	mayOverride := !slices.ContainsFunc(viaStops, func(s stop) bool { return s.Rule == "override_window" })

	// A user this machine doesn't know: a stop that would go if they were in the
	// groups the rules name can't be told.
	unknown := func(stop) bool { return false }
	unknownVia := unknown // the same, for what a run outside the window would meet
	if me.groupsErr != nil {
		// unknownIn: the stop with the note of the unreadable groups taken off,
		// which is what it says when the groups are known, is not among the
		// stops of a person in every group the rules name.
		unknownIn := func(in gateIn) func(stop) bool {
			in.me.groups, in.me.groupsErr = ruleGroups(tgt), nil
			opt, _, _ := runStops(in)
			return func(s stop) bool {
				text := strings.ReplaceAll(s.Text, me.unread(1), "")
				return s.ByRules && !slices.ContainsFunc(opt, func(o stop) bool { return o.Rule == s.Rule && o.Text == text })
			}
		}
		unknown, unknownVia = unknownIn(gate), unknownIn(via)
	}
	// Whether the person may override the window is unknown when the stop that
	// says they may not depends on groups that aren't known.
	overrideUnknown := slices.ContainsFunc(viaStops, func(s stop) bool { return s.Rule == "override_window" && unknownVia(s) })
	cant := fmt.Sprintf(" (can't tell: the groups of %s aren't known on this machine (%v); say them with --groups)", me.name, me.groupsErr)

	add := func(rule, status, text string, code int) {
		a.Checks = append(a.Checks, explainCheck{rule, status, text, code})
	}
	known := false // some stop that doesn't depend on what is unknown
	anyUnknown := false
	var blockers []string
	for _, s := range stops {
		status := "stops"
		text := s.message(tgt)
		switch {
		case unknown(s):
			status, text = "unknown", text+cant
			anyUnknown = true
		case s.Rule == "window":
			if mayOverride {
				status = "needs"
			} else if overrideUnknown {
				status, text = "unknown", text+cant
				anyUnknown = true
			} else {
				blockers = append(blockers, text)
				known = true
			}
		case s.Rule == "reason":
			status = "needs"
		default:
			blockers = append(blockers, text)
			known = true
		}
		add(s.Rule, status, text, s.Code)
	}
	has := func(rule string) bool { return slices.ContainsFunc(stops, func(s stop) bool { return s.Rule == rule }) }
	if tgt != nil && !has("run") && !anyUnknown {
		switch {
		case tgt.Rules == nil || tgt.Rules.Run == nil:
			add("run", "ok", fmt.Sprintf("rules.run of target %s doesn't limit who runs actions: anyone may run %s", tgt.name, action), 0)
		default:
			add("run", "ok", fmt.Sprintf("rules.run of target %s lets %s run %s: it allows %s", tgt.name, me.name, action, a.WhoMayRun), 0)
		}
	}
	if tgt != nil && len(tgt.Windows) > 0 {
		if open, _, _ := tgt.windowOpen(at); open {
			add("window", "ok", fmt.Sprintf("target %s is inside its maintenance window now (%s)", tgt.name, tgt.windowList()), 0)
		} else {
			switch {
			case tgt.Rules == nil || tgt.Rules.OverrideWindow == nil:
				add("override_window", "ok", "anyone may run outside the window, giving --outside-window and --reason", 0)
			case mayOverride:
				add("override_window", "ok", fmt.Sprintf("%s may run outside the window, giving --outside-window and --reason: rules.override_window of target %s allows %s", me.name, tgt.name, tgt.Rules.OverrideWindow), 0)
			default:
				for _, s := range viaStops {
					switch {
					case s.Rule != "override_window":
					case unknownVia(s):
						add("override_window", "unknown", s.message(tgt)+cant, s.Code)
					default:
						add("override_window", "stops", s.message(tgt), s.Code)
					}
				}
			}
		}
	}
	// Who approves a plan of the target, where it matters.
	if tgt != nil && (tgt.RequirePlan || tgt.Rules != nil && tgt.Rules.Approve != nil) {
		switch why := me.approve(tgt); {
		case tgt.Rules == nil || tgt.Rules.Approve == nil:
			add("approve", "note", "a plan of target "+tgt.name+" is approved by anyone but the person who made it", 0)
		case why == "":
			add("approve", "note", fmt.Sprintf("%s may approve a plan of target %s: rules.approve allows %s; not one they made", me.name, tgt.name, tgt.Rules.Approve), 0)
		default:
			add("approve", "note", why+refusalNotes(tgt, "approve"), 0)
		}
	}
	// An action the target lists runs without the plan that require_plan asks for.
	if standardChange(tgt, it.path, it.act) {
		add("plan", "note", fmt.Sprintf("%s is a standard change of target %s: it runs without an approved plan", action, tgt.name), 0)
	}
	// The steps another person confirms, as a run would hand them off.
	if tgt != nil && tgt.Confirm {
		add("confirm", "note", fmt.Sprintf("target %s asks before each run (confirm: true)", tgt.name), 0)
	}
	if tgt != nil && tgt.Rules != nil && len(tgt.Rules.Confirm) > 0 {
		steps, serr := explainSteps(it, tgt)
		if serr != nil {
			add("confirm", "note", fmt.Sprintf("what rules.confirm hands off can't be told: the steps of %s depend on values that aren't known (%v)", action, serr), 0)
		} else {
			miss, warn := g.confirmMisses(tgt, action, steps)
			for _, m := range miss {
				add("confirm", "stops", m, ExitUsage)
				blockers = append(blockers, m)
				known = true
			}
			for _, w := range warn {
				add("confirm", "note", w, 0)
			}
			handed := handoffsFor(g.tool, tgt, action, steps, me, "")
			for _, s := range steps {
				switch s.(type) {
				case *engine.Manual, *engine.Gate:
				default:
					continue
				}
				switch rule := ruleOfStep(tgt, action, s); {
				case rule == nil:
				case me.groupsErr != nil && !rule.Other && len(rule.Groups) > 0 && !slices.Contains(rule.Users, me.name):
					add("confirm", "note", fmt.Sprintf("step %s: can't tell whether %s answers it themselves or it is handed to %s: the groups of %s aren't known on this machine (%v); say them with --groups", s.Name(), me.name, rule.whoText(), me.name, me.groupsErr), 0)
				case handed[s.Name()].Who != "":
					add("confirm", "note", fmt.Sprintf("step %s is handed to %s: the run waits for them to confirm it", s.Name(), handed[s.Name()].Who), 0)
				default:
					add("confirm", "note", fmt.Sprintf("step %s: rules.confirm allows %s to answer it themselves", s.Name(), me.name), 0)
				}
			}
		}
	}

	// In the order a run meets them.
	rank := map[string]int{"run": 0, "plan": 1, "window": 2, "override_window": 3, "outside_window_reason": 4, "reason": 5, "change": 5, "change_format": 5, "approve": 6, "confirm": 7}
	slices.SortStableFunc(a.Checks, func(x, y explainCheck) int { return rank[x.Rule] - rank[y.Rule] })
	// What a run needs to be given is read off the stops: a closed window wants
	// --outside-window, which wants a reason, and so does require_reason. The
	// flags are suggested only if running runStops again with them comes back
	// clear: what else a run would meet is said as well, not guessed.
	with := gate
	for _, s := range stops {
		switch s.Rule {
		case "window":
			with.outsideWindow = true
		case "reason", "outside_window_reason":
			with.given, with.reason = "x", "x"
		case "change", "change_format":
			with.change = "x"
		}
	}
	if with.outsideWindow {
		with.given, with.reason = "x", "x"
	}
	withStops, _, _ := runStops(with)
	var flags []string
	if with.outsideWindow {
		flags = append(flags, "--outside-window")
	}
	if with.given != "" {
		flags = append(flags, "--reason")
	}
	if with.change != "" {
		flags = append(flags, "--change")
	}
	if !known && !anyUnknown && len(withStops) > 0 {
		for _, s := range withStops {
			blockers = append(blockers, s.message(tgt))
		}
		known = true
	}
	switch {
	case known:
		a.Verdict = verdictMayNot
		a.Text = "may not run it now: " + strings.Join(blockers, "; also: ")
	case anyUnknown:
		a.Verdict = verdictCantTell
		a.Text = "can't tell: " + me.name + " isn't known on this machine, so their groups aren't, and rules name groups"
	case len(flags) > 0:
		a.Verdict = verdictMayRunWith
		a.Text = "may run it now, giving " + strings.Join(flags, " and ")
	default:
		a.Verdict, a.Text = verdictMayRun, "may run it now: the rules allow it"
	}
	switch {
	case anyUnknown && !known:
		a.Exit = ExitCouldntCheck
	case len(stops) > 0:
		a.Exit = stops[0].Code
	}
	if a.Exit == 0 && slices.ContainsFunc(a.Checks, func(c explainCheck) bool { return c.Rule == "confirm" && c.Status == "stops" }) {
		a.Exit = ExitUsage // a run is refused for a rule that names a step the action doesn't have
	}
	return a
}

// explainKey says what makes two answers one: the same, the target's own name
// in the words aside.
func explainKey(a explainAnswer, target string) string {
	a.Targets = nil
	b, _ := json.Marshal(a)
	return strings.ReplaceAll(string(b), "target "+target, "target @")
}

// writeExplain prints the answers: in full for one action on one target set,
// and a line each for several.
func writeExplain(w io.Writer, answers []explainAnswer, single bool, who string, all int) {
	if single {
		a := answers[0]
		fmt.Fprintf(w, "%s on %s, for %s\n", printable.Line(a.Action), printable.Line(targetsText(a.Targets, all)), printable.Line(who))
		if len(a.Targets) > 1 {
			fmt.Fprintf(w, "(the same for each of these targets; the words below name %s)\n", printable.Line(a.Targets[0]))
		}
		fmt.Fprintf(w, "who may run it: %s\n", printable.Line(a.WhoMayRun))
		for _, c := range a.Checks {
			fmt.Fprintf(w, "  %-8s %-16s %s\n", c.Status, c.Rule, printable.Line(c.Text))
		}
		fmt.Fprintf(w, "verdict: %s\n", printable.Line(a.Text))
		fmt.Fprintf(w, "(%s)\n", explainScope)
		return
	}
	for _, a := range answers {
		stopped := ""
		var rules []string
		for _, c := range a.Checks {
			if c.Status == "stops" || c.Status == "needs" || c.Status == "unknown" {
				rules = append(rules, c.Rule)
			}
		}
		if len(rules) > 0 {
			stopped = " [" + strings.Join(slices.Compact(rules), ", ") + "]"
		}
		fmt.Fprintf(w, "%-28s %-12s %s%s; who may run it: %s\n", printable.Line(a.Action), a.Verdict, printable.Line(targetsText(a.Targets, all)), stopped, printable.Line(a.WhoMayRun))
	}
	fmt.Fprintf(w, "for %s; %s\n", printable.Line(who), explainScope)
}

// targetsText names the targets of an answer: a few by name and a count.
func targetsText(names []string, all int) string {
	if len(names) == 1 {
		return "target " + names[0]
	}
	const shown = 5
	text := "targets " + strings.Join(names[:min(len(names), shown)], ", ")
	if len(names) > shown {
		text += fmt.Sprintf(" and %d more", len(names)-shown)
	}
	return fmt.Sprintf("%s (%d of %d)", text, len(names), all)
}

func rulesCmd(g *globals) *cobra.Command {
	rules := group("rules", "Ask what the targets' rules allow")
	var user, groupsFlag, output, targetsFlag string
	var exitCode bool
	cmd := &cobra.Command{
		Use:   "explain [system [resource [action]]]",
		Short: "Say who may run an action on a target, and which rule stops whom, before anyone tries",
		Long: `Say what the target's rules and settings say about running an action: who may run it
(rules.run), whether you may, the maintenance window (now, the next one, and who may run outside
it), whether a plan or a reason is needed, who may approve a plan, and the manual steps and gates
that rules.confirm hands to someone else. It changes nothing and writes no history.

The words are the refusals' own: the explanation and a real run are made by the same code, so they
can't disagree. It lists everything that would stop a run, where a run says the first.

The action is a command path, such as "db replica promote", or a system or resource, for the actions
under it; with none, every action. The target is --target, or the targets file's default; --targets
takes names and patterns as a fleet run does ('prod-*,staging', or '*' for all), and targets whose
answers are the same are one line.

--user asks for someone else, with the groups this machine finds for them. A user this machine
doesn't know is said plainly: a rule that names the user is decided, one that names only groups
can't be told, and --groups a,b says what groups they are in.

The exit code is 0 whenever it answers. With --exit-code, for one action on one target it is the
code a run would give at its first stop (9 not allowed, 8 a plan is needed, 7 the window is closed,
2 a reason is needed); for more than one, 9 when any is stopped by who is asking, then 6 when any
can't be told, else 0.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			if groupsFlag != "" && user == "" {
				return withCode(ExitUsage, errors.New("--groups says what groups the person given with --user is in; give --user"))
			}
			cfg, err := loadConfig(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			inventoryErr := cfg.resolve(cmd.Context())
			var targets []*target
			if targetsFlag != "" {
				if targets, err = cfg.selectTargets(cmd.Context(), targetsFlag); err != nil {
					return withCode(ExitUsage, err)
				}
			} else {
				tgt, err := cfg.selectTarget(cmd.Context(), *g.target)
				if err != nil {
					return withCode(ExitUsage, err)
				}
				if tgt == nil {
					return withCode(ExitUsage, fmt.Errorf("the rules belong to a target: give --target or --targets, or set a default target; %s", targetList(cfg)))
				}
				targets = []*target{tgt}
			}
			action := strings.Join(args, " ")
			var items []checkItem
			for _, it := range g.all {
				name := strings.Join(it.path, " ")
				if action == "" || name == action || strings.HasPrefix(name, action+" ") {
					items = append(items, it)
				}
			}
			if len(items) == 0 {
				if action != "" {
					return withCode(ExitUsage, fmt.Errorf("%q matches no action; give a system, a resource or an action, such as \"site release deploy\" or \"site release\"", action))
				}
				return withCode(ExitUsage, errors.New("this tool has no actions"))
			}

			me := whoAmI()
			if user != "" {
				me = access{name: user}
				me.groups, me.groupsErr = groupsOf(user)
				if groupsFlag != "" {
					me.groups, me.groupsErr = slices.DeleteFunc(strings.Split(groupsFlag, ","), func(s string) bool { return strings.TrimSpace(s) == "" }), nil
					for i := range me.groups {
						me.groups[i] = strings.TrimSpace(me.groups[i])
					}
				}
			}
			at, zone := now(), userZone()
			var answers []explainAnswer
			for _, it := range items {
				groups := map[string]*explainAnswer{}
				var order []string
				for _, t := range targets {
					a := explainOne(g, t, it, me, at, zone)
					key := explainKey(a, t.name)
					if groups[key] == nil {
						groups[key] = &a
						order = append(order, key)
					}
					groups[key].Targets = append(groups[key].Targets, t.name)
				}
				for _, k := range order {
					answers = append(answers, *groups[k])
				}
			}

			out := cmd.OutOrStdout()
			total := len(cfg.Targets)
			if output == "json" {
				for _, a := range answers {
					writeJSON(out, a)
				}
			} else {
				who := me.name
				if len(me.groups) > 0 {
					who += " (groups " + strings.Join(me.groups, ", ") + ")"
				}
				if me.groupsErr != nil {
					who += fmt.Sprintf(", whose groups aren't known on this machine: %v", me.groupsErr)
				} else if groupsFlag != "" {
					who += ", with the groups you gave"
				}
				writeExplain(out, answers, len(items) == 1 && len(answers) == 1, who, max(total, len(targets)))
			}
			if inventoryErr != nil {
				return withCode(ExitUsage, inventoryErr)
			}
			if exitCode {
				return explainExit(answers, len(items) == 1 && len(targets) == 1)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&user, "user", "", "ask about this user instead of yourself, with the groups this machine finds for them")
	f.StringVar(&groupsFlag, "groups", "", "with --user: the groups the user is in, as `a,b`, for a user this machine doesn't know")
	f.StringVar(&targetsFlag, "targets", "", "explain for these targets: names and patterns separated by commas, such as 'prod-*,staging', or '*' for all")
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per line")
	f.BoolVar(&exitCode, "exit-code", false, "exit with the code a run would give at its first stop for one action on one target, else 9 when any is stopped, 6 when any can't be told")
	rules.AddCommand(cmd)
	return rules
}

// explainExit is the exit code of --exit-code.
func explainExit(answers []explainAnswer, one bool) error {
	if one {
		if code := answers[0].Exit; code != 0 {
			return withCode(code, fmt.Errorf("%s", answers[0].Text))
		}
		return nil
	}
	for _, a := range answers {
		if a.Verdict == verdictMayNot {
			return withCode(ExitNotAllowed, errors.New("something asked about may not be run"))
		}
	}
	for _, a := range answers {
		if a.Verdict == verdictCantTell {
			return withCode(ExitCouldntCheck, errors.New("something asked about can't be told"))
		}
	}
	return nil
}

// targetList says which targets the file has, for an error.
func targetList(c *config) string {
	if len(c.Targets) == 0 {
		return homeRelative(c.path) + " defines no targets"
	}
	return homeRelative(c.path) + " has " + strings.Join(slices.Sorted(maps.Keys(c.Targets)), ", ")
}
