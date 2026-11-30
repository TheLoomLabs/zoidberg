package engine

import (
	"fmt"
	"maps"
	"strings"
)

// A scopeInfo says that a step belongs to an inner process that an outer one
// uses: what its name starts with, which processes it is of (outermost
// first), and the values the inner process was given.
type scopeInfo struct {
	prefix string // "standby/": the start of the step's name; nested, "outer/inner/"
	chain  []scopeLevel
	params map[string]string
}

// A scopeLevel is one use of a process: the name the outer process gave the
// use, which process it is (its command path), and its Version.
type scopeLevel struct{ as, path, version string }

// innermost is the use of the process the step is a step of.
func (s *scopeInfo) innermost() scopeLevel { return s.chain[len(s.chain)-1] }

// name is the scope as the history shows it: "standby", or "outer/inner".
func (s *scopeInfo) name() string { return strings.TrimSuffix(s.prefix, "/") }

// Scope returns the steps of a process that another process uses, in the
// other's list: each is renamed "<as>/<name>" so that one list can hold the
// steps of several processes, or of one used twice, and Manual steps, Gates,
// limits, purposes and undos are kept as they are. path says which process
// they are of (its command path) and version is its Version, which become part
// of the fingerprint of the process that holds them, so a change of the inner
// process stops a resume of the outer one like any change of its steps. params
// are the values the inner process was given: its steps see them as
// Env.Params. Inside the scope Env.Output finds the steps' outputs under the
// names they had before Scope.
//
// Scope applied to steps that are already scoped nests: "outer/inner/name".
func Scope(as, path, version string, params map[string]string, steps []Step) []Step {
	if as == "" || strings.Contains(as, "/") {
		panic(fmt.Sprintf("engine: Scope: %q is not a name for a use: it is one word, with no slash", as))
	}
	out := make([]Step, len(steps))
	for i, s := range steps {
		out[i] = scopeStep(s, scopeLevel{as, path, version}, params)
	}
	return out
}

func scopeStep(s Step, lvl scopeLevel, params map[string]string) Step {
	sc := &scopeInfo{prefix: lvl.as + "/", chain: []scopeLevel{lvl}, params: maps.Clone(params)}
	if inner := scopeOf(s); inner != nil {
		sc.prefix += inner.prefix
		sc.chain = append(sc.chain, inner.chain...)
		sc.params = inner.params // the values the innermost process was given
	}
	return withScope(rename(s, lvl.as+"/"+s.Name()), sc)
}

// scopeOf is the scope of s, or nil.
func scopeOf(s Step) *scopeInfo {
	switch s := s.(type) {
	case *Manual:
		return s.scope
	case *Gate:
		return s.scope
	case *wrapped:
		return s.scope
	case named:
		return s.scope
	}
	return nil
}

// withScope returns s, a step rename made, with scope sc.
func withScope(s Step, sc *scopeInfo) Step {
	switch s := s.(type) {
	case *Manual:
		c := *s
		c.scope = sc
		return &c
	case *Gate:
		c := *s
		c.scope = sc
		return &c
	case *wrapped:
		c := *s
		c.scope = sc
		return &c
	case named:
		s.scope = sc
		return s
	}
	return s
}

// ScopeOf returns the scope Scope gave s, as "standby" or "outer/inner", or "".
func ScopeOf(s Step) string {
	if sc := scopeOf(s); sc != nil {
		return sc.name()
	}
	return ""
}

// ScopeProcess returns the command path and Version of the process s is a step
// of (the innermost, when uses nest), for a tool's docs: "" and nothing for a step that
// isn't scoped.
func ScopeProcess(s Step) (path, version string) {
	if sc := scopeOf(s); sc != nil {
		l := sc.innermost()
		return l.path, l.version
	}
	return "", ""
}

// ScopeParams returns the values the process s is a step of was given (the
// innermost, when uses nest), or nil for a step that isn't scoped.
func ScopeParams(s Step) map[string]string {
	if sc := scopeOf(s); sc != nil {
		return maps.Clone(sc.params)
	}
	return nil
}

// enter makes s the step the Env is for: its name, which step names Output
// reads under, and the values Params returns.
func (e *Env) enter(s Step) {
	e.step, e.scope, e.params = s.Name(), "", e.runParams
	if sc := scopeOf(s); sc != nil {
		e.scope, e.params = sc.prefix, sc.params
	}
}

// fingerprintScope is what a step adds to its process's fingerprint when it is
// a step of a process that is used: nothing for a step that isn't, so the
// fingerprint of a process that uses none is what it always was.
func fingerprintScope(w interface{ Write([]byte) (int, error) }, s Step) {
	if sc := scopeOf(s); sc != nil {
		for _, l := range sc.chain {
			fmt.Fprintf(w, "|%d:%s%d:%s", len(l.path), l.path, len(l.version), l.version)
		}
	}
}
