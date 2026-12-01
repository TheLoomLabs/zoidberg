package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/user"
	"slices"
	"strings"
	"time"
	"unicode"
	"uuid"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// rules say who may change things on a target, in the targets file:
//
//	"prod": {"rules": {
//	  "run": [{"actions": ["postgres role"], "users": ["alice"], "groups": ["dba"]},
//	          {"groups": ["ops"]}],
//	  "approve": {"groups": ["leads"]},
//	  "confirm": [{"actions": ["db replica promote"], "steps": ["promote"], "groups": ["dba"], "other": true}],
//	  "override_window": {"users": ["alice"]}
//	}}
//
// User and group names are the machine's: this is a guard rail and an audit
// for machines the team trusts, not access control.
type rules struct {
	// Run lists who may run actions on the target: a run, a resume, an apply,
	// a revert and the undo of --undo-on-failure. Without it anyone may; with
	// it only what a grant allows is allowed.
	Run []grant `json:"run"`
	// Approve is who may approve a plan of the target. Without it anyone but
	// the person who made the plan may.
	Approve *who `json:"approve"`
	// OverrideWindow is who may run outside the maintenance window, with
	// --outside-window. Without it anyone may.
	OverrideWindow *who `json:"override_window"`
	// Confirm hands manual steps and gates to another person: the run stops at
	// one that a rule names, for someone the rule allows to confirm it from their
	// own terminal. The first rule that names a step decides.
	Confirm []confirmRule `json:"confirm"`
}

// confirmRule says who answers the manual steps and gates it names, for the
// actions it names. A step it names is answered by someone who is in Users or
// Groups, when it gives them, and who is not the person running it when Other
// is set. A person running the process who is allowed to answer, and needn't be
// another, is asked as before: the step is handed off only when they are not.
type confirmRule struct {
	// Actions are command paths, as in a run grant; none means every action. A
	// step of an action that another uses counts for the action it is of, and
	// for the action that uses it.
	Actions []string `json:"actions"`
	// Steps are step names; none means every manual step and gate of the
	// actions. A step of a used action is named without the name of its use.
	Steps  []string `json:"steps"`
	Users  []string `json:"users"`
	Groups []string `json:"groups"`
	// Other says the person running the process may not answer.
	Other bool `json:"other"`
}

// who is a set of people: the named users and the members of the named
// groups.
type who struct {
	Users  []string `json:"users"`
	Groups []string `json:"groups"`
}

// grant lets who run the actions that start with one of Actions, each a
// command path such as "postgres role" (which includes "postgres role
// create"); with none, every action.
type grant struct {
	Actions []string `json:"actions"`
	Users   []string `json:"users"`
	Groups  []string `json:"groups"`
}

// Replaced by tests.
var (
	lookupUser  = user.Lookup
	lookupGroup = user.LookupGroup
	// groupsOf are the names of the groups the user is a member of.
	groupsOf = func(name string) ([]string, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return nil, err
		}
		ids, err := u.GroupIds()
		if err != nil {
			return nil, err
		}
		var names []string
		for _, id := range ids {
			if g, err := user.LookupGroupId(id); err == nil {
				names = append(names, g.Name)
			}
		}
		return names, nil
	}
)

// check refuses rules that can't mean what they say. actions are the tool's
// action paths. A user or group the machine doesn't know isn't an error,
// because the file may be shared by machines with different people: it is a
// warning, which the second result lists.
func (r *rules) check(actions map[string][]Param) (warnings map[string][]string, err error) {
	if r == nil {
		return nil, nil
	}
	warnings = map[string][]string{}
	// note records, under the rule, the names the machine doesn't know.
	note := func(rule string, users, groups []string) {
		seen := map[string]bool{}
		for _, u := range users {
			if !seen["u:"+u] {
				seen["u:"+u] = true
				if _, err := lookupUser(u); err != nil {
					warnings[rule] = append(warnings[rule], fmt.Sprintf("user %s isn't known on this machine, so it matches nobody here", u))
				}
			}
		}
		for _, g := range groups {
			if !seen["g:"+g] {
				seen["g:"+g] = true
				if _, err := lookupGroup(g); err != nil {
					warnings[rule] = append(warnings[rule], fmt.Sprintf("group %s isn't known on this machine, so it matches nobody here", g))
				}
			}
		}
	}
	if r.Run != nil && len(r.Run) == 0 {
		return nil, errors.New("rules.run is empty, which would let nobody run anything: leave it out to let everyone, or list who may")
	}
	for i, g := range r.Run {
		where := fmt.Sprintf("rules.run[%d]", i+1)
		if err := checkNames(where, g.Users, g.Groups); err != nil {
			return nil, err
		}
		for _, a := range g.Actions {
			if a == "" || a != strings.Join(strings.Fields(a), " ") {
				return nil, fmt.Errorf("%s: action %q: write a command path with single spaces, such as \"postgres role\"", where, a)
			}
			if !slices.ContainsFunc(slices.Collect(mapKeys(actions)), func(k string) bool { return k == a || strings.HasPrefix(k, a+" ") }) {
				return nil, fmt.Errorf("%s: no action starts with %q, so this grant would never apply; actions are written as the command path, such as \"postgres role create\"", where, a)
			}
		}
		note("run", g.Users, g.Groups)
	}
	if r.Confirm != nil && len(r.Confirm) == 0 {
		return nil, errors.New("rules.confirm is empty: leave it out, or list the steps that someone else confirms")
	}
	for i, c := range r.Confirm {
		where := fmt.Sprintf("rules.confirm[%d]", i+1)
		if len(c.Users)+len(c.Groups) == 0 && !c.Other {
			return nil, fmt.Errorf("%s: name who confirms (users or groups) or set \"other\": true; a rule that holds nobody to anything hands nothing off", where)
		}
		if len(c.Users)+len(c.Groups) > 0 {
			if err := checkNames(where, c.Users, c.Groups); err != nil {
				return nil, err
			}
		}
		for _, a := range c.Actions {
			if a == "" || a != strings.Join(strings.Fields(a), " ") {
				return nil, fmt.Errorf("%s: action %q: write a command path with single spaces, such as \"db replica promote\"", where, a)
			}
			if !slices.ContainsFunc(slices.Collect(mapKeys(actions)), func(k string) bool { return k == a || strings.HasPrefix(k, a+" ") }) {
				return nil, fmt.Errorf("%s: no action starts with %q, so this rule would never apply; actions are written as the command path, such as \"db replica promote\"", where, a)
			}
		}
		for _, st := range c.Steps {
			if st == "" || strings.TrimSpace(st) != st || strings.ContainsFunc(st, unicode.IsControl) {
				return nil, fmt.Errorf("%s: %q isn't a step name", where, st)
			}
		}
		note("confirm", c.Users, c.Groups)
	}
	for _, rule := range []string{"approve", "override_window"} {
		w := map[string]*who{"approve": r.Approve, "override_window": r.OverrideWindow}[rule]
		if w == nil {
			continue
		}
		if err := checkNames("rules."+rule, w.Users, w.Groups); err != nil {
			return nil, err
		}
		note(rule, w.Users, w.Groups)
	}
	return warnings, nil
}

// checkNames refuses an empty set, and names that can't be a user or group.
func checkNames(where string, users, groups []string) error {
	if len(users)+len(groups) == 0 {
		return fmt.Errorf("%s: name at least one user or group (an empty list would let nobody)", where)
	}
	for _, n := range append(slices.Clone(users), groups...) {
		if n == "" || strings.TrimSpace(n) != n || strings.ContainsFunc(n, unicode.IsControl) || strings.ContainsAny(n, "*?,") {
			return fmt.Errorf("%s: %q isn't a user or group name (names are exact, with no wildcards or lists)", where, n)
		}
	}
	return nil
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// has reports whether name, or a group it is a member of, is in the set.
func (w who) has(name string, groups []string) bool {
	return slices.Contains(w.Users, name) || slices.ContainsFunc(w.Groups, func(g string) bool { return slices.Contains(groups, g) })
}

// String says who, such as "users alice, bob and group dba".
func (w who) String() string {
	var parts []string
	for _, set := range []struct {
		word  string
		names []string
	}{{"user", w.Users}, {"group", w.Groups}} {
		switch len(set.names) {
		case 0:
		case 1:
			parts = append(parts, set.word+" "+set.names[0])
		default:
			parts = append(parts, set.word+"s "+strings.Join(set.names, ", "))
		}
	}
	return strings.Join(parts, " and ")
}

// allows reports whether a grant lets name, a member of groups, run the
// action, a command path.
func (g grant) allows(name string, groups []string, action string) bool {
	if len(g.Actions) > 0 && !slices.ContainsFunc(g.Actions, func(a string) bool { return action == a || strings.HasPrefix(action, a+" ") }) {
		return false
	}
	return who{g.Users, g.Groups}.has(name, groups)
}

// access is who is asking: a user and their groups. Its methods give why a
// rule stops them, as text that names the rule and the user, or "" when none
// does.
type access struct {
	t      *target
	name   string
	groups []string
	// groupsErr is why the groups couldn't be read, which only matters when a
	// rule names a group.
	groupsErr error
}

// whoAmI finds out the user and the groups they are in.
func whoAmI() access {
	a := access{name: operator()}
	a.groups, a.groupsErr = groupsOf(a.name)
	return a
}

func (a access) unread(n int) string {
	if a.groupsErr != nil && n > 0 {
		return fmt.Sprintf(" (the groups of %s couldn't be read: %v)", a.name, a.groupsErr)
	}
	return ""
}

// run is why a may not run action on t, or "".
func (a access) run(t *target, action string) string {
	if t == nil || t.Rules == nil || t.Rules.Run == nil {
		return ""
	}
	for _, g := range t.Rules.Run {
		if g.allows(a.name, a.groups, action) {
			return ""
		}
	}
	var allowed []string
	needGroups := 0
	for _, g := range t.Rules.Run {
		if len(g.Actions) > 0 && !slices.ContainsFunc(g.Actions, func(p string) bool { return action == p || strings.HasPrefix(action, p+" ") }) {
			continue
		}
		allowed = append(allowed, who{g.Users, g.Groups}.String())
		needGroups += len(g.Groups)
	}
	if len(allowed) == 0 {
		return fmt.Sprintf("rules.run of target %s lets nobody run %s: no grant covers that action", t.name, action)
	}
	return fmt.Sprintf("rules.run of target %s doesn't let %s run %s: it allows %s%s", t.name, a.name, action, strings.Join(allowed, "; "), a.unread(needGroups))
}

// approve is why a may not approve a plan on t, or "".
func (a access) approve(t *target) string {
	if t == nil || t.Rules == nil || t.Rules.Approve == nil || t.Rules.Approve.has(a.name, a.groups) {
		return ""
	}
	return fmt.Sprintf("rules.approve of target %s doesn't let %s approve plans: it allows %s%s", t.name, a.name, t.Rules.Approve, a.unread(len(t.Rules.Approve.Groups)))
}

// override is why a may not run outside the window of t, or "".
func (a access) override(t *target) string {
	if t == nil || t.Rules == nil || t.Rules.OverrideWindow == nil || t.Rules.OverrideWindow.has(a.name, a.groups) {
		return ""
	}
	return fmt.Sprintf("rules.override_window of target %s doesn't let %s run outside the maintenance window: it allows %s%s", t.name, a.name, t.Rules.OverrideWindow, a.unread(len(t.Rules.OverrideWindow.Groups)))
}

// approvedBy is why the approval of a plan no longer stands: its
// approver isn't one now, or "".
func (a access) approvedBy(t *target, by string) string {
	if t == nil || t.Rules == nil || t.Rules.Approve == nil {
		return ""
	}
	groups, err := groupsOf(by)
	if err != nil {
		groups = nil
	}
	if t.Rules.Approve.has(by, groups) {
		return ""
	}
	return fmt.Sprintf("plan approved by %s, whom rules.approve of target %s doesn't allow (it allows %s)", by, t.name, t.Rules.Approve)
}

// show lists the rules in a line each, for config show.
func (r *rules) show() []string {
	if r == nil {
		return nil
	}
	var lines []string
	for _, g := range r.Run {
		what := "every action"
		if len(g.Actions) > 0 {
			what = strings.Join(g.Actions, ", ")
		}
		lines = append(lines, fmt.Sprintf("run %s: %s", what, who{g.Users, g.Groups}))
	}
	if r.Approve != nil {
		lines = append(lines, "approve plans: "+r.Approve.String())
	}
	if r.OverrideWindow != nil {
		lines = append(lines, "run outside the window: "+r.OverrideWindow.String())
	}
	for _, c := range r.Confirm {
		what := "every manual step and gate"
		if len(c.Steps) > 0 {
			what = strings.Join(c.Steps, ", ")
		}
		of := ""
		if len(c.Actions) > 0 {
			of = " of " + strings.Join(c.Actions, ", ")
		}
		lines = append(lines, fmt.Sprintf("confirm %s%s: %s", what, of, c.whoText()))
	}
	return lines
}

// recordRefusal appends a line to the audit log of dir: who tried what and
// which rule stopped them. It starts no run, and takes no lock; the line has
// a run ID of its own and the run "refused".
func recordRefusal(ctx context.Context, dir store.Dir, line auditLine, warn io.Writer) {
	if err := writeRefusal(ctx, dir, line); err != nil {
		fmt.Fprintf(warn, "warning: the refusal couldn't be recorded in the audit log: %v\n", err)
	}
}

func writeRefusal(ctx context.Context, dir store.Dir, line auditLine) error {
	line.Time = now().UTC().Truncate(time.Second)
	line.RunID = uuid.New().String()
	line.Run, line.Result = "refused", "refused"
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

// runRefusal is why the target's rules stop the person running this from
// doing what o asks, or "": run the action, and for a revert or an applied
// plan the same, since each is a run of it; --outside-window too, when the
// window is closed; and an apply needs its approver to still be one.
// The second result is the rule that stopped them, "run", "approve" or
// "override_window".
func runRefusal(t *target, action string, o *runOpts, resume, outsideWindow bool) (why, rule string) {
	me := whoAmI()
	if why := me.run(t, action); why != "" {
		return why, "run"
	}
	if outsideWindow {
		if open, _, _ := t.windowOpen(now()); !open {
			if why := me.override(t); why != "" {
				return why, "override_window"
			}
		}
	}
	if o.apply != nil && o.apply.Approved != nil {
		return me.approvedBy(t, o.apply.Approved.By), "approve"
	}
	return "", ""
}

// runVerb says what a run of o is, for the audit.
func runVerb(o *runOpts, resume bool) string {
	switch {
	case o.unlock:
		return "unlock"
	case o.apply != nil && resume:
		return "resume the apply of plan " + o.apply.id() + " of"
	case o.apply != nil:
		return "apply plan " + o.apply.id() + " of"
	case o.revert != "" && resume:
		return "resume the revert of run " + o.revert + " of"
	case o.revert != "":
		return "revert run " + o.revert + " of"
	case resume:
		return "resume"
	case o.undoOnFailure:
		return "run, with --undo-on-failure,"
	}
	return "run"
}

// refusalNotes adds what is wrong with the names in the rule that refused,
// which may be why someone is.
func refusalNotes(t *target, rule string) string {
	if len(t.warnings[rule]) == 0 {
		return ""
	}
	return "; note: " + strings.Join(t.warnings[rule], "; ")
}

// allWarnings lists the target's warnings once each, sorted.
func (t *target) allWarnings() []string {
	var all []string
	for _, ws := range t.warnings {
		all = append(all, ws...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// whoText says who confirms: "group dba, not the person running it".
func (c confirmRule) whoText() string {
	text := who{c.Users, c.Groups}.String()
	switch {
	case text == "":
		return "anyone but the person running it"
	case c.Other:
		return text + ", not the person running it"
	}
	return text
}

// covers reports whether the rule names the step of the action: an action that
// starts with one of its actions, and a step name it lists.
func (c confirmRule) covers(action, step string) bool {
	if len(c.Actions) > 0 && !slices.ContainsFunc(c.Actions, func(a string) bool { return action == a || strings.HasPrefix(action, a+" ") }) {
		return false
	}
	return len(c.Steps) == 0 || slices.Contains(c.Steps, step)
}

// satisfiedBy reports whether the person who runs the process may answer the
// step themselves: they are who the rule names (or it names nobody), and it
// doesn't say another person must.
func (c confirmRule) satisfiedBy(name string, groups []string) bool {
	return !c.Other && (len(c.Users)+len(c.Groups) == 0 || who{c.Users, c.Groups}.has(name, groups))
}

// refuses is why the user may not answer a step the rule hands off, or "".
// runner is the person running the process. claimed are the groups the
// user's own line says they are in, where they wrote it: on a machine that
// doesn't know them, those count with the groups this machine finds.
func (c confirmRule) refuses(t *target, user, runner string, claimed []string) string {
	if c.Other && user == runner {
		return "that is the person running it, and rules.confirm of target " + t.name + " wants another"
	}
	if len(c.Users)+len(c.Groups) == 0 {
		return ""
	}
	groups, err := groupsOf(user)
	if err != nil {
		groups = nil
	}
	groups = append(slices.Clone(groups), claimed...)
	if (who{c.Users, c.Groups}).has(user, groups) {
		return ""
	}
	why := fmt.Sprintf("rules.confirm of target %s allows %s", t.name, who{c.Users, c.Groups})
	if err != nil && len(c.Groups) > 0 {
		// The person may be in the group where they are; this machine doesn't know.
		why += fmt.Sprintf(" (the groups of %s couldn't be read on this machine: %v; a group is checked on the machine that runs the process too, so name users, or have the person known here)", user, err)
	}
	return why
}

// confirmRuleFor is the first rule of the target that names the step of an
// action, or nil.
func (t *target) confirmRuleFor(action, step string) *confirmRule {
	if t == nil || t.Rules == nil {
		return nil
	}
	for i := range t.Rules.Confirm {
		if t.Rules.Confirm[i].covers(action, step) {
			return &t.Rules.Confirm[i]
		}
	}
	return nil
}
