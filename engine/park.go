package engine

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrParked means the run ended because a step is waiting for a time, and
// nothing else: nothing failed. The state says when it is due, and --resume,
// called later by anyone, goes on from there. A ParkedError says which step
// and until when.
var ErrParked = errors.New("parked")

// ParkedError is why a run ended without finishing: a step parks it until Due.
// Still means the run was resumed before Due, and did nothing. Fresh means a
// new run was refused because the state holds a parked one, which a new run
// would replace.
type ParkedError struct {
	Step string
	Due  time.Time
	// RunID is the run that is parked.
	RunID string
	// Still is set when a resume came before Due.
	Still bool
	// Fresh is set when a run that isn't a resume found the state parked.
	Fresh bool
}

func (e *ParkedError) Error() string {
	due := e.Due.UTC().Format("Mon 2006-01-02 15:04 UTC")
	switch {
	case e.Fresh:
		return fmt.Sprintf("a run is parked at step %q until %s: continue it with --resume", e.Step, due)
	case e.Still:
		return fmt.Sprintf("parked at step %q until %s: nothing to do yet", e.Step, due)
	}
	return fmt.Sprintf("parked at step %q until %s: --resume goes on from there", e.Step, due)
}

func (e *ParkedError) Is(target error) bool { return target == ErrParked }

// parkRecord is what the state keeps of a run that is parked: the step, when it
// first waited (a limit counts from there) and when it is due. All in UTC.
type parkRecord struct {
	Step    string    `json:"step"`
	Started time.Time `json:"started"`
	Due     time.Time `json:"due"`
}

// A waiter is a step that waits for a time rather than for something to
// change: the runner parks the run until the time comes.
type waiter interface {
	// dueAt is when the step is done, given when it first waited.
	dueAt(started time.Time) time.Time
}

type waitStep struct {
	name  string
	until time.Time // WaitUntil
	after time.Duration
}

// WaitUntil is a step that is done at the time t, which the run waits for by
// parking: it records when it is due, ends with ErrParked, and a later
// --resume goes on from here once the time has come. Nothing runs, and
// nothing is changed. A dry run says it would park.
func WaitUntil(name string, t time.Time) Step {
	return &waitStep{name: name, until: t.UTC()}
}

// WaitFor is a step that is done d after the step first waited, which is when
// the run first reached it: the same as WaitUntil with that time, which a
// resume does not start again.
func WaitFor(name string, d time.Duration) Step {
	if d < 0 {
		panic(fmt.Sprintf("engine: step %q: negative wait %s", name, d))
	}
	return &waitStep{name: name, after: d}
}

func (w *waitStep) Name() string { return w.name }

// Check is for a caller that has no run to ask, such as a plan: whether the
// time has come by the machine's clock. A run decides with its own clock.
func (w *waitStep) Check(_ context.Context, _ *Env) (bool, error) {
	if w.after > 0 {
		return false, nil
	}
	return !time.Now().Before(w.until), nil
}

func (w *waitStep) Apply(context.Context, *Env) error { return nil }

func (w *waitStep) dueAt(started time.Time) time.Time {
	if w.after > 0 {
		return started.Add(w.after)
	}
	return w.until
}

// waiterOf is the step as a waiter, through the wrapper that limits give it.
func waiterOf(s Step) waiter {
	if w, ok := s.(*wrapped); ok {
		s = w.Step
	}
	w, _ := s.(waiter)
	return w
}
