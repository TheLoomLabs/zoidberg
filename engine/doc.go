package engine

import (
	"fmt"
	"strings"
)

// A Documented step says what it does, for a tool's generated docs: the
// commands it runs, the statements, the request, the path, one a line, and
// the secret references it uses, as references. It is called with the
// values docs makes up for the parameters, so it must only read the step's
// own fields: no connections, files or commands. It must not hold a secret
// value. The ready-made steps are Documented.
type Documented interface {
	Doc() string
}

// Purpose returns s with a one-line purpose, which a tool's docs show
// beside the step's name: why the step is there, such as "the app connects
// as this role". It works for any step, a ready-made one or one of your
// own, and keeps the step's limits. Purpose on a step that already has one
// replaces it.
//
// It panics if s is a Manual step or a Gate, which say what they are for in
// their Instruction or Summary, or if purpose holds a newline.
func Purpose(s Step, purpose string) Step {
	if strings.ContainsAny(purpose, "\r\n") {
		panic(fmt.Sprintf("engine: step %q: a purpose is one line", s.Name()))
	}
	w := wrap(s, "a purpose")
	w.purpose = purpose
	return w
}

// PurposeOf returns the purpose Purpose gave s, or "".
func PurposeOf(s Step) string {
	if w, ok := s.(*wrapped); ok {
		return w.purpose
	}
	return ""
}

// Doc is the step's own Doc, or "" when it has none.
func (w *wrapped) Doc() string {
	if d, ok := w.Step.(Documented); ok {
		return d.Doc()
	}
	return ""
}
