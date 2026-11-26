package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// openStore is where this tool keeps its state, locks and run history: the
// store the targets file names in "state", unless --state-dir is given, and
// otherwise the state directory.
func (g *globals) openStore(ctx context.Context) (store.Store, error) {
	kind, settings, err := g.stateSetting()
	if err != nil {
		if *g.stateDir == "" {
			return nil, err
		}
		kind = "" // a directory was asked for: the file's state doesn't matter
	}
	if kind != "" && *g.stateDir != "" && !g.warnedState && g.errOut != nil {
		// Easy to forget, and then to think this is the team's history.
		g.warnedState = true
		fmt.Fprintf(g.errOut, "warning: --state-dir is given, so this uses the directory %s, not the %s store the targets file names: its runs are not the team's\n", *g.stateDir, kind)
	}
	if *g.stateDir == "" {
		if kind != "" {
			who := fmt.Sprintf("%s@%s (process %d)", operator(), hostName(), os.Getpid())
			st, err := store.Open(ctx, kind, settings, who)
			if err != nil {
				return nil, fmt.Errorf("state.%s: %w", kind, err)
			}
			return st, nil
		}
	}
	base, err := defaultStateDir(g.tool, *g.stateDir)
	if err != nil {
		return nil, err
	}
	return newStore(base), nil
}

func hostName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "unknown"
	}
	return h
}

// stateSetting is the kind of store the targets file asks for and its
// settings, or none. It reads only the "state" member, so that a command that
// doesn't need the rest of the file doesn't fail on it; a file that can't be
// read at all fails here too, since carrying on with a local directory would
// split a team's runs without a word.
func (g *globals) stateSetting() (kind string, settings []byte, err error) {
	path, _, err := configPath(g.tool, *g.config)
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var c struct {
		State map[string]jsontext.Value `json:"state"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return "", nil, fmt.Errorf("%s: %w", homeRelative(path), err)
	}
	switch len(c.State) {
	case 0:
		return "", nil, nil
	case 1:
		for kind, v := range c.State {
			return kind, []byte(v), nil
		}
	}
	return "", nil, fmt.Errorf("%s: state: name one store", homeRelative(path))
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
