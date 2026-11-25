package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"encoding/json/v2"
)

// Undo returns s with the step that undoes it. The undo is an ordinary step:
// its Check says whether the change is already undone, and its Apply undoes
// it, so undoing can be repeated, shows in a dry run, and can be any executor's
// step or a Manual instruction. Undo on a step that already has one replaces
// it, and keeps its limits and purpose.
//
// A step's undo is for the change the step's Apply makes. Its Check must say
// "undone" when the step never ran, such as "the role is absent", so that
// undoing a step that changed nothing changes nothing: a revert undoes only
// the steps a run changed, but the undo's Check is what makes it safe to
// repeat. Give a Manual step its undo in its Undo field instead: a step a
// person does is one the Runner must see as it is, so Undo panics for a Manual
// step or a Gate.
func Undo(s, undo Step) Step {
	if undo == nil {
		panic(fmt.Sprintf("engine: step %q: no undo given", s.Name()))
	}
	w := wrap(s, "an undo")
	w.undo = undo
	return w
}

// UndoOf returns the step that undoes s, or nil when s has none: one Undo gave
// it, or a Manual step's Undo field.
func UndoOf(s Step) Step {
	switch s := s.(type) {
	case *wrapped:
		return s.undo
	case *Manual:
		return s.Undo
	}
	return nil
}

// RevertPrefix starts the name of each step of a revert: the step that undoes
// "write-page" is "undo write-page".
const RevertPrefix = "undo "

// A notUndone is the place in a revert of a step that has no undo.
type notUndone struct{ name string }

func (n notUndone) Name() string                                   { return n.name }
func (n notUndone) Check(context.Context, *Env) (bool, error)      { return true, nil }
func (n notUndone) Apply(context.Context, *Env) error              { return nil }
func (n notUndone) notUndone()                                     {}
func (n notUndone) Describe(context.Context, *Env) (string, error) { return "", nil }

type notUndoneStep interface{ notUndone() }

// named is a step under another name.
type named struct {
	Step
	name string
}

func (n named) Name() string { return n.name }

func (n named) Describe(ctx context.Context, env *Env) (string, error) {
	if d, ok := n.Step.(Describer); ok {
		return d.Describe(ctx, env)
	}
	return "", nil
}

func (n named) Doc() string {
	if d, ok := n.Step.(Documented); ok {
		return d.Doc()
	}
	return ""
}

// rename returns s under name, as a step the Runner still sees for what it is:
// a Manual step or a Gate keeps asking, and limits stay.
func rename(s Step, name string) Step {
	switch s := s.(type) {
	case *Manual:
		c := *s
		c.StepName = name
		return &c
	case *Gate:
		c := *s
		c.StepName = name
		return &c
	case *wrapped:
		c := *s
		c.Step = rename(s.Step, name)
		return &c
	}
	return named{s, name}
}

// Revert returns the steps that undo what a run changed: for each step of
// steps whose name is in changed, in reverse order, the step Undo declared for
// it, named "undo <name>". A step with no undo is there as a place that the run
// reports as not undone (Env.NotUndone counts them), so a revert goes on with
// the steps it can undo. It fails when changed names a step that steps doesn't
// have, since that run changed something the process no longer knows how to
// undo.
func Revert(steps []Step, changed []string) ([]Step, error) {
	left := make(map[string]bool, len(changed))
	for _, c := range changed {
		left[c] = true
	}
	var undo []Step
	for _, s := range slices.Backward(steps) {
		name := s.Name()
		if !left[name] {
			continue
		}
		delete(left, name)
		if u := UndoOf(s); u != nil {
			undo = append(undo, rename(u, RevertPrefix+name))
		} else {
			undo = append(undo, notUndone{RevertPrefix + name})
		}
	}
	if len(left) > 0 {
		return nil, fmt.Errorf("the run changed %s, which the process no longer has", quoteJoin(slices.Sorted(mapKeys(left))))
	}
	return undo, nil
}

func mapKeys(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func quoteJoin(names []string) string {
	s := ""
	for i, n := range names {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("%q", n)
	}
	return s
}

// ErrRunNotFound means the audit log has no run with that ID.
var ErrRunNotFound = errors.New("no such run")

// RunChanges is what the audit log says a run did.
type RunChanges struct {
	// Changed are the names of the steps the run changed, in the order it
	// did: the steps whose Apply ran and succeeded, and the Manual steps a
	// person did and confirmed. A step the run found already done isn't here,
	// and neither is one that failed, since a failed Apply may have changed
	// nothing or part of something: the engine can't tell.
	Changed []string
	// Failed are the steps that failed, which may have changed something.
	Failed []string
	// Reverts is the run this run reverts, when it was a revert.
	Reverts string
	// Later are the runs after this one that changed a step this run changed,
	// which a revert of this run would undo too: their changes aren't this
	// run's. A revert of this run doesn't count, nor does a run that only
	// found the step done.
	Later []LaterRun
}

// A LaterRun is a run after another that changed some of the steps the other
// changed.
type LaterRun struct {
	ID    string
	Steps []string
}

// ChangesOf reads the audit log at path for the run with this ID, with every
// invocation of it, resumes included. It returns ErrRunNotFound when the log
// holds no line of that run.
func ChangesOf(path, runID string) (*RunChanges, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	res := &RunChanges{}
	found := false
	// Every run's changes, and the order the runs first appear in: a run's
	// lines are together in the log, since it holds the lock.
	var order []string
	changes := map[string]*RunChanges{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var rec auditRecord
			if json.Unmarshal(line, &rec) == nil && rec.RunID != "" {
				c, ok := changes[rec.RunID]
				if !ok {
					c = &RunChanges{}
					changes[rec.RunID] = c
					order = append(order, rec.RunID)
				}
				c.note(rec)
				if rec.RunID == runID {
					found = true
					res.note(rec)
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	later := false
	for _, id := range order {
		if id == runID {
			later = true
			continue
		}
		if !later {
			continue
		}
		var same []string
		for _, s := range changes[id].Changed {
			if slices.Contains(res.Changed, s) {
				same = append(same, s)
			}
		}
		if len(same) > 0 {
			res.Later = append(res.Later, LaterRun{ID: id, Steps: same})
		}
	}
	return res, nil
}

func (c *RunChanges) note(rec auditRecord) {
	switch {
	case rec.Run == "start" && rec.Reverts != "":
		c.Reverts = rec.Reverts
	case rec.Step == "":
	case rec.Result == Applied, rec.Result == Confirmed && rec.Kind == "manual":
		if !slices.Contains(c.Changed, rec.Step) {
			c.Changed = append(c.Changed, rec.Step)
		}
		c.Failed = slices.DeleteFunc(c.Failed, func(s string) bool { return s == rec.Step })
	case rec.Result == Failed:
		if !slices.Contains(c.Failed, rec.Step) && !slices.Contains(c.Changed, rec.Step) {
			c.Failed = append(c.Failed, rec.Step)
		}
	}
}

// A RevertMismatchError is the error of a resume that isn't of the run's own
// kind: a revert resumed as a run, or a run as a revert, or one revert as
// another.
type RevertMismatchError struct{ Started, Now string }

func (e *RevertMismatchError) Error() string {
	switch {
	case e.Started == "":
		return "the last run isn't a revert, so it can't be continued as one"
	case e.Now == "":
		return "the last run was a revert of run " + e.Started + ", so it is continued with --revert " + e.Started + " --resume"
	}
	return "the last run was a revert of run " + e.Started + ", not of run " + e.Now
}
