package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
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
	// Checks is how many times a step that waits for a job was checked in all
	// the invocations so far.
	Checks int `json:"checks,omitempty"`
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

// Apply is only called by a runner that doesn't know the step waits, such as one
// seeing it through a wrapper it can't look into: a wait that was skipped
// silently would cut over at once, so it fails instead.
func (w *waitStep) Apply(context.Context, *Env) error {
	return fmt.Errorf("step %q waits for a time, and something hid it from the runner, which can't park the run: it was not skipped", w.name)
}

func (w *waitStep) dueAt(started time.Time) time.Time {
	if w.after > 0 {
		return started.Add(w.after)
	}
	return w.until
}

// waiterOf is the step as a waiter, through what wraps it: the limits and undo
// that Limit and Undo give it, and the name a process that another uses gives
// it (a wait inside a used action parks the run too).
func waiterOf(s Step) waiter {
	for {
		switch v := s.(type) {
		case *wrapped:
			s = v.Step
		case named:
			s = v.Step
		default:
			w, _ := s.(waiter)
			return w
		}
	}
}

var (
	// ErrNotParked means Abandon was asked to end a run, and the state holds none
	// that is parked.
	ErrNotParked = errors.New("no parked run")
	// ErrAbandoned means a resume was asked for a run that someone ended with
	// Abandon.
	ErrAbandoned = errors.New("the run was abandoned")
)

// parkEndLease is the lease of a revert of a parked run, until the revert goes on:
// what it saves is the parked run's own state, with the credential notes the
// revert adds or drops, so a revert that is declined at the target's gate
// leaves the run parked, resumable, and with no note lost. end replaces the
// parked state with the revert's, at the one point the run goes on.
type parkEndLease struct {
	store.Lease
	prior state
	ended bool
}

func (l *parkEndLease) SaveState(ctx context.Context, data []byte) error {
	if l.ended {
		return l.Lease.SaveState(ctx, data)
	}
	var now struct {
		Credentials []credNote `json:"credentials"`
	}
	if err := json.Unmarshal(data, &now); err != nil {
		return err
	}
	kept := l.prior
	kept.Credentials = now.Credentials
	return saveState(ctx, l.Lease, kept)
}

// end saves st, the revert's own state, over the parked run's.
func (l *parkEndLease) end(ctx context.Context, st state) error {
	if err := saveState(ctx, l.Lease, st); err != nil {
		return err
	}
	l.ended = true
	return nil
}

// Abandoned is the parked run that Abandon ended.
type Abandoned struct {
	RunID string
	Step  string
	Due   time.Time
}

// Abandon ends the parked run that dir's state holds: it can no longer be
// resumed, and a new run may start. It takes the lock, so it fails with
// ErrLocked while a process holds it, and with ErrNotParked when the state's run
// isn't parked (ErrNoPreviousRun when there is none). It changes nothing else
// and writes no history: the caller records who did it.
func Abandon(ctx context.Context, dir store.Dir) (*Abandoned, error) {
	l, err := dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer l.Close()
	st, err := loadState(ctx, dir)
	if err != nil {
		return nil, err
	}
	if st.Parked == nil {
		return nil, ErrNotParked
	}
	done := &Abandoned{RunID: st.RunID, Step: st.Parked.Step, Due: st.Parked.Due}
	st.Parked, st.Abandoned = nil, true
	if err := saveState(ctx, l, st); err != nil {
		return nil, err
	}
	return done, nil
}
