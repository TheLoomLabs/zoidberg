package cli

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// A Use is an action that other actions are made of: a tool declares it once,
// names it in the Uses of each action that runs it, and gets its steps in
// that action's Build with Steps.
//
//	var rebuild = cli.Use{Path: "db replica rebuild", Action: dbReplicaRebuild}
//
//	// on the outer action:   Uses: []cli.Use{rebuild},
//	// in its Build:          steps, err := rebuild.Steps(v, "standby", cli.Values{"host": v["standby"]})
//
// The outer action's run is one run: the steps of the used action are in its
// list, so its dry run, its gates, its resume, its revert and its plan cover
// them, and its history shows them under their names. See Steps.
type Use struct {
	// Path is the action's command path as the tool registers it, such as
	// "db replica rebuild": system, resource and action name.
	Path string
	// Action returns the action. It is called whenever the tool needs it, so
	// it is the function that makes the action, not a value.
	Action func() Action
}

// maxUseDepth is how many actions deep uses may nest: an action that uses one
// that uses one that uses one... is not a process anyone can read.
const maxUseDepth = 4

// placeholderMaps holds the maps of values that docs and lint build an action
// with, by identity: those values are placeholders, such as <host>, not real
// ones, and Steps doesn't call Validate on them. The mark is on the map and not
// in it, so a Build that ranges over its values sees nothing else; a real
// value that looks like a placeholder is validated like any other.
var placeholderMaps sync.Map

// markPlaceholders says that values, the map a Build is about to be given, are
// placeholders. The returned function ends it, when Build has returned.
func markPlaceholders(values Values) (unmark func()) {
	p := reflect.ValueOf(values).Pointer()
	placeholderMaps.Store(p, true)
	return func() { placeholderMaps.Delete(p) }
}

func arePlaceholders(values Values) bool {
	if values == nil {
		return false
	}
	_, ok := placeholderMaps.Load(reflect.ValueOf(values).Pointer())
	return ok
}

// Steps returns the steps of the used action, to be put in the outer action's
// list: each is named "<as>/<its name>", so that one action can be used twice,
// as standby and spare, and every step knows which use it is of. as is one
// word, with no slash. outer is the values the outer action's Build was given:
// Steps needs them to know when they are placeholders that docs or lint made
// up, which it doesn't validate (see below).
//
// values are what the used action runs with: the outer action's values or
// constants, by the used action's parameter names. They are checked as a run
// checks them (Required, Type, Choices, Validate), and the parameters left out
// get their Default. A value that a target would give the used action when it
// runs alone is not given here: the outer action declares the parameter and
// passes it in, as a secret reference is.
//
// outer must be the map the outer action's Build was given, not a copy of it:
// the mark that says the values are placeholders is on that map. An action that
// is not in the outer action's Uses is an error, found once the steps are built.
func (u Use) Steps(outer Values, as string, values Values) ([]engine.Step, error) {
	if as == "" || strings.Contains(as, "/") {
		return nil, fmt.Errorf("%s: %q is not a name for this use: one word, with no slash", u.Path, as)
	}
	act := u.Action()
	placeholders := arePlaceholders(outer)
	given := make(Values, len(act.Params))
	known := map[string]bool{}
	for _, p := range act.Params {
		known[p.Name] = true
		v, has := values[p.Name]
		f := &paramValue{p: p, value: v, given: has}
		if p.Required && v == "" && !placeholders {
			return nil, fmt.Errorf("%s (as %s): --%s is required: give it a value from the action that uses it", u.Path, as, p.Name)
		}
		switch {
		case !has && p.Default != "":
			f.value = p.Default
		case !has && p.Type == Bool:
			f.value = "false"
		}
		if placeholders {
			given[p.Name] = f.value
			continue
		}
		checked, err := f.check()
		if err != nil {
			return nil, fmt.Errorf("%s (as %s): %w", u.Path, as, err)
		}
		given[p.Name] = checked
	}
	for name := range values {
		if !known[name] {
			return nil, fmt.Errorf("%s (as %s): it has no parameter --%s", u.Path, as, name)
		}
	}
	steps, err := act.Steps, error(nil)
	if act.Build != nil {
		in := cloneValues(given)
		if placeholders {
			defer markPlaceholders(in)()
		}
		if steps, err = act.Build(in); err != nil {
			return nil, fmt.Errorf("%s (as %s): %w", u.Path, as, err)
		}
	}
	version := act.Version
	return engine.Scope(as, u.Path, version, given, steps), nil
}

func cloneValues(v Values) Values {
	out := make(Values, len(v))
	for k, x := range v {
		out[k] = x
	}
	return out
}

// usedActions returns every action the action act uses, directly or through
// others, depth first, with the path of each, once. It reports a cycle or a
// nesting deeper than maxUseDepth as an error naming the chain.
func usedActions(path string, act Action) ([]usedAction, error) {
	var out []usedAction
	var walk func(chain []string, act Action) error
	walk = func(chain []string, act Action) error {
		for _, u := range act.Uses {
			next := append(slices.Clone(chain), u.Path)
			if slices.Contains(chain, u.Path) {
				return fmt.Errorf("%s: a cycle of uses: %s", path, strings.Join(next, " -> "))
			}
			if len(next) > maxUseDepth+1 {
				return fmt.Errorf("%s: uses are nested more than %d deep: %s", path, maxUseDepth, strings.Join(next, " -> "))
			}
			inner := u.Action()
			if !slices.ContainsFunc(out, func(x usedAction) bool { return x.path == u.Path }) {
				out = append(out, usedAction{u.Path, inner})
			}
			if err := walk(next, inner); err != nil {
				return err
			}
		}
		return nil
	}
	return out, walk([]string{path}, act)
}

// A usedAction is an action another uses, with its command path.
type usedAction struct {
	path string
	act  Action
}

// checkUses panics at registration on a use that can't work: an action that
// isn't registered at the path, with another name than the path's last word,
// a cycle, or uses nested too deep. all are the tool's actions.
func checkUses(all []checkItem) {
	registered := map[string]Action{}
	for _, it := range all {
		registered[strings.Join(it.path, " ")] = it.act
	}
	for _, it := range all {
		name := strings.Join(it.path, " ")
		for _, u := range it.act.Uses {
			if u.Action == nil {
				panic(fmt.Sprintf("cli: %s: uses %q with no Action", name, u.Path))
			}
			reg, ok := registered[u.Path]
			if !ok {
				panic(fmt.Sprintf("cli: %s: uses %q, which is not an action of this tool", name, u.Path))
			}
			if got := u.Action().Name; got != reg.Name {
				panic(fmt.Sprintf("cli: %s: uses %q, but the Action it names is %q: it is another action", name, u.Path, got))
			}
		}
		if _, err := usedActions(name, it.act); err != nil {
			panic("cli: " + err.Error())
		}
	}
}

// builtUses reports what a list of built steps uses: the command path of each
// action whose steps are in it, and an error for one the action didn't declare
// in Uses. Revert steps are checked too.
func builtUses(name string, act Action, steps []engine.Step) ([]string, error) {
	used, err := usedActions(name, act)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, s := range steps {
		path, _ := engine.ScopeProcess(s)
		if path == "" || slices.Contains(paths, path) {
			continue
		}
		if !slices.ContainsFunc(used, func(u usedAction) bool { return u.path == path }) {
			return nil, fmt.Errorf("%s runs the steps of %s, which it doesn't declare in Uses: the rules of a target, the locks and the docs go by what an action declares", name, path)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// usedLockedError is a refusal because a run of a used action holds its lock:
// it says what the person needs, not where the lock file is, and is ErrLocked.
type usedLockedError struct {
	msg string
	err error
}

func (e *usedLockedError) Error() string { return e.msg }
func (e *usedLockedError) Unwrap() error { return e.err }

// useLock is a lock a composite holds on an action it uses.
type useLocks struct {
	leases []store.Lease
}

func (l *useLocks) Close() {
	for _, x := range slices.Backward(l.leases) {
		x.Close()
	}
}

// lockUses takes the lock of each use that the steps hold, for the same action,
// target and values a run of it alone would lock, so that the used action can't
// be run alone on the same target while this run changes it. A lock is taken
// without waiting, so it can't deadlock with another run: a busy one stops
// this run with ErrLocked. lost, when a lease can be lost, is closed with
// ErrLockLost as its cause.
func lockUses(ctx context.Context, st store.Store, tgt *target, act Action, name string, steps []engine.Step) (*useLocks, context.Context, context.CancelCauseFunc, error) {
	held := &useLocks{}
	ctx, cancel := context.WithCancelCause(ctx)
	used, err := usedActions(name, act)
	if err != nil {
		return nil, ctx, cancel, err
	}
	seen := map[string]bool{}
	for _, s := range steps {
		path, _ := engine.ScopeProcess(s)
		params := engine.ScopeParams(s)
		if path == "" {
			continue
		}
		var inner Action
		for _, u := range used {
			if u.path == path {
				inner = u.act
			}
		}
		run := Values{}
		for _, p := range inner.Params {
			if !p.SameRun {
				run[p.Name] = params[p.Name]
			}
		}
		key := actionKey(strings.Fields(path), tgt, run)
		if seen[key] {
			continue
		}
		seen[key] = true
		lease, err := st.Dir(key).Lock(ctx)
		if err != nil {
			held.Close()
			if errors.Is(err, store.ErrLocked) {
				return nil, ctx, cancel, &usedLockedError{fmt.Sprintf("another run of %s, which %s uses, is in progress with these values; try again when it finishes", path, name), err}
			}
			return nil, ctx, cancel, err
		}
		held.leases = append(held.leases, lease)
		if lost := lease.Lost(); lost != nil {
			go func() {
				select {
				case <-lost:
					cancel(engine.ErrLockLost)
				case <-ctx.Done():
				}
			}()
		}
	}
	return held, ctx, cancel, nil
}
