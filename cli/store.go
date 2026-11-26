package cli

import (
	"path"
	"strings"

	"github.com/TheLoomLabs/zoidberg/store"
)

// openStore is where this tool keeps its state, locks and run history: the
// state directory, or --state-dir.
func (g *globals) openStore() (store.Store, error) {
	base, err := defaultStateDir(g.tool, *g.stateDir)
	if err != nil {
		return nil, err
	}
	return newStore(base), nil
}

// newStore makes the store for the state directory base; a test replaces it.
var newStore = func(base string) store.Store { return store.Local(base) }

// actionKey names an action's state, lock and audit log in the store. Runs
// against different targets never share them: "target-" can't clash with a
// run's hash. Each set of values that decides the run has its own.
func actionKey(action []string, tgt *target, run Values) string {
	parts := append([]string(nil), action...)
	if tgt != nil {
		parts = append(parts, "target-"+tgt.name)
	}
	if len(run) > 0 {
		parts = append(parts, run.key())
	}
	return path.Join(parts...)
}

// keyParts splits a key into the action's system, resource and name, and the
// target it is for, if any.
func keyParts(key string) (action []string, target string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) < 3 {
		return nil, "", false // not an action's
	}
	if len(parts) > 3 {
		if t, found := strings.CutPrefix(parts[3], "target-"); found {
			target = t
		}
	}
	return parts[:3], target, true
}
