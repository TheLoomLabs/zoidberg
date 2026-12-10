package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// A stop is one thing that keeps a run from starting: the exit code the run
// gives, the rule that says so, and the words it gives.
type stop struct {
	// Code is the exit code of the run that this stops.
	Code int
	// Rule names what stops it: "run", "override_window", "approve" (the target's
	// rules.*), "plan" (require_plan), "outside_window_reason", "window", "reason".
	Rule string
	// Text is why, in the words of the refusal.
	Text string
	// ByRules says it is the target's rules that stop it: the run records it in
	// the audit log, before anything else, and adds what is wrong with the
	// names in the rule.
	ByRules bool
}

// message is what the run says: the stop's text, and for a rule, what is wrong
// with the names in it.
func (s stop) message(t *target) string {
	if s.ByRules {
		return s.Text + refusalNotes(t, s.Rule)
	}
	return s.Text
}

// A gateIn is what decides whether a run may start: who asks, of what, where,
// and the words the person gave.
type gateIn struct {
	me   access
	tool string
	tgt  *target
	path []string
	act  Action
	// apply is the approved plan the run carries out, if it does.
	apply         *planFile
	dryRun        bool
	outsideWindow bool
	// given is the --reason the person gave; reason is what the run has, which
	// is the plan's when apply gives none.
	given, reason string
	// change is the --change the person gave, or the plan's. planning is a run that makes a plan: a dry run,
	// held to the change like a run, so that a plan is never made without the ticket it is approved under.
	// (--unlock and --abandon meet only the stops of the rules, so a missing or ill-shaped ticket never
	// stops them: they record one when it is given.)
	change   string
	planning bool
	at       time.Time
	zone     *time.Location
}

// runStops lists what keeps the run from starting, in the order the run meets
// them: it stops at the first, and `rules explain` says them all. This is the
// one place that says when each applies, so that a run and its explanation
// can't disagree: the target's rules first (run, for each action it uses,
// override_window with --outside-window, an applied plan's approver), then
// require_plan, --outside-window without --reason, the maintenance window, and
// require_reason. A dry run is held to none of them. outside is true when the
// window is closed and --outside-window passes it.
func runStops(in gateIn) (stops []stop, outside bool, err error) {
	t, action := in.tgt, strings.Join(in.path, " ")
	if !in.dryRun && t != nil && t.Rules != nil {
		if why := in.me.run(t, action); why != "" {
			stops = append(stops, stop{ExitNotAllowed, "run", why, true})
		}
		if in.outsideWindow {
			if open, _, _ := t.windowOpen(in.at); !open {
				if why := in.me.override(t); why != "" {
					stops = append(stops, stop{ExitNotAllowed, "override_window", why, true})
				}
			}
		}
		if in.apply != nil && in.apply.Approved != nil {
			if why := in.me.approvedBy(t, in.apply.Approved.By); why != "" {
				stops = append(stops, stop{ExitNotAllowed, "approve", why, true})
			}
		}
		// An action made of others is run only by someone who may run each of
		// them: the stricter of the rules is the one that applies.
		used, uerr := usedActions(action, in.act)
		if uerr != nil && len(stops) == 0 {
			return nil, false, uerr
		}
		for _, u := range used {
			if why := in.me.run(t, u.path); why != "" {
				stops = append(stops, stop{ExitNotAllowed, "run", why + " (it is a part of " + action + ")", true})
			}
		}
	}
	if t != nil && t.RequirePlan && !in.dryRun && in.apply == nil && !standardChange(t, in.path, in.act) {
		stops = append(stops, stop{ExitPlanRefused, "plan", planRequiredMessage(in.tool, t), false})
	}
	if in.outsideWindow && in.given == "" && !in.dryRun {
		stops = append(stops, stop{ExitUsage, "outside_window_reason", outsideWindowReasonMessage(), false})
	}
	if !in.dryRun && t != nil {
		// A run that starts in the window may go on past its end, so only the
		// start counts: a resume is a start, and is held to it too.
		if open, _, _ := t.windowOpen(in.at); !open {
			if in.outsideWindow {
				outside = true
			} else {
				stops = append(stops, stop{ExitOutsideWindow, "window", windowRefusal(t, in.at, in.zone, in.me), false})
			}
		}
	}
	if t != nil && t.RequireReason && in.reason == "" && !in.dryRun {
		stops = append(stops, stop{ExitUsage, "reason", reasonRequiredMessage(t), false})
	}
	if t != nil && (!in.dryRun || in.planning) {
		switch {
		case in.change == "" && t.RequireChange:
			msg := changeRequiredMessage(t)
			if in.apply != nil {
				msg += "; this plan was made without one: make a new plan with --change"
			}
			stops = append(stops, stop{ExitUsage, "change", msg, false})
		case in.change != "" && t.changeRE != nil && !t.changeRE.MatchString(in.change):
			stops = append(stops, stop{ExitUsage, "change_format", changeFormatMessage(t, in.change), false})
		}
	}
	return stops, outside, nil
}

// firstStop is the first stop that is by the target's rules, or with byRules
// false the first that isn't; nil when there is none.
func firstStop(stops []stop, byRules bool) *stop {
	for i := range stops {
		if stops[i].ByRules == byRules {
			return &stops[i]
		}
	}
	return nil
}

// standardChange says the target lists the action, and each action it uses, as a
// standard change: a run of it, on a target that requires a plan, needs none.
// The whole command path is matched, never a part of one.
func standardChange(t *target, path []string, act Action) bool {
	if t == nil || !t.RequirePlan || len(t.Standard) == 0 {
		return false
	}
	used, err := usedActions(strings.Join(path, " "), act)
	if err != nil {
		return false
	}
	if !slices.Contains(t.Standard, strings.Join(path, " ")) {
		return false
	}
	for _, u := range used {
		if !slices.Contains(t.Standard, u.path) {
			return false
		}
	}
	return true
}

// planRequiredMessage is why a target that needs a plan refuses a run.
func planRequiredMessage(tool string, t *target) string {
	return fmt.Sprintf("target %s needs an approved plan: make one with the same values and --plan FILE, have someone else approve it with %s plan approve FILE, then run %s apply FILE", t.name, tool, tool)
}

// outsideWindowReasonMessage is why --outside-window alone is refused.
func outsideWindowReasonMessage() string {
	return "--outside-window needs --reason, saying why this run can't wait for the window, such as --reason \"CHG-1234 fix the outage\""
}

// windowRefusal is why a closed window refuses a run, with how to go on: by
// --outside-window and a reason when the person may run outside the window,
// and when they may not, who may.
func windowRefusal(t *target, at time.Time, zone *time.Location, me access) string {
	if me.override(t) != "" {
		return fmt.Sprintf("%s; to run now anyway, someone whom rules.override_window of target %s allows (%s) gives --outside-window and --reason", t.closedMessage(at, zone), t.name, t.Rules.OverrideWindow)
	}
	return t.closedMessage(at, zone) + "; to run now anyway, give --outside-window and --reason"
}

// changeRequiredMessage is why a target that needs a change ticket refuses a
// run without one.
func changeRequiredMessage(t *target) string {
	return fmt.Sprintf("target %s needs --change, the ID of the change ticket this run is made under%s", t.name, changeExample(t))
}

// changeFormatMessage is why a --change that the target's change_pattern doesn't
// accept is refused. The ID is shown as written: it is one line, with none of
// the characters that hide text.
func changeFormatMessage(t *target, change string) string {
	return fmt.Sprintf("target %s: --change %q is not a change ID it accepts: it must match %s", t.name, change, t.ChangePattern)
}

// changeExample says what an ID looks like, when the target's pattern says.
func changeExample(t *target) string {
	if t.ChangePattern == "" {
		return ", such as --change CHG-1234"
	}
	return ", which must match " + t.ChangePattern
}

// reasonRequiredMessage is why a target that needs a reason refuses a run
// without one.
func reasonRequiredMessage(t *target) string {
	return fmt.Sprintf("target %s needs --reason, saying why this run is made, such as --reason \"CHG-1234 rotate the keys\"", t.name)
}

// recoveryTime is the objective the target sets for the action, as it wrote it, or
// "" when it sets none. A dry run is never measured, nor is a revert: an undo is not a
// recovery, and recorded as one it would count as a recovery that never happened.
func recoveryTime(t *target, path []string, notMeasured bool) string {
	if t == nil || notMeasured {
		return ""
	}
	return t.RecoveryTime[strings.Join(path, " ")]
}
