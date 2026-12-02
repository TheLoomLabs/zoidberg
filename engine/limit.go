package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Limits bounds how long a step may take and how often it is tried. Give
// them to any step with Limit.
type Limits struct {
	// Timeout bounds each call of the step's Check and of its Apply. When
	// it runs out, the call's context ends, and the call fails with a
	// *TimeoutError: "timed out after 5m". Ending the context stops a shell
	// command or script with what it started (see package shell), cancels a
	// SQL statement on the server, and closes an SSH session, which stops
	// its command on OpenSSH servers. A Go step stops only if it watches
	// its context. Zero means no limit.
	Timeout time.Duration
	// Attempts is how many times the step is tried in all; zero or one
	// means once. Before each attempt after the first, the runner waits and
	// then runs Check again, so an Apply that failed but made its change
	// anyway isn't repeated: the step counts as applied. An attempt whose
	// Check fails is tried again too. A dry run tries once. An error marked
	// with NoRetry isn't tried again.
	Attempts int
	// Wait is the pause before the second attempt. Each later pause is
	// twice the one before, up to an hour. An error marked with RetryAfter,
	// as an HTTP step's 429 Too Many Requests is, sets its own pause, up to
	// an hour, and no later than Within allows.
	Wait time.Duration

	// Poll makes the step one that waits for something to finish, such as a
	// job an API started, instead of changing anything: when its Check says
	// not done, the runner checks again every Poll until it says done, and
	// never runs its Apply. Within bounds how long it waits; it is needed
	// with Poll. A check that fails while waiting is an attempt; Attempts
	// counts those in a row, starting again after a check that answers.
	// When Within has passed, the step fails with a *NotDoneError, which
	// isn't tried again, and --resume waits again. A dry run checks once
	// and doesn't wait.
	Poll, Within time.Duration
	// Park, with Poll and Within, makes the wait one the process doesn't stay
	// for: when the check says not done, the run records that it is parked,
	// due Poll later (and no later than Within, counted from the first time
	// the step waited), and ends with ErrParked. Anyone's --resume checks again
	// when it is due: done goes on, not done parks again, until Within has
	// passed, when the step fails as one that waited in the process does. A
	// resume that comes after Within checks once more before failing.
	Park bool
}

// maxWait caps the doubling pauses between attempts.
const maxWait = time.Hour

// String describes the limits for a person, such as "times out after 5m;
// tried up to 3 times, 10s apart, doubling". It is empty when there are
// none.
func (l Limits) String() string {
	var parts []string
	if l.Timeout > 0 {
		parts = append(parts, "times out after "+short(l.Timeout))
	}
	if l.Poll > 0 && l.Park {
		parts = append(parts, "parks the run for up to "+short(l.Within)+" until its check says done, checking every "+short(l.Poll))
	} else if l.Poll > 0 {
		parts = append(parts, "waits up to "+short(l.Within)+" for its check to say done, checking every "+short(l.Poll))
	}
	if l.Attempts > 1 {
		s := fmt.Sprintf("tried up to %d times", l.Attempts)
		switch {
		case l.Wait <= 0:
		case l.Attempts == 2:
			s += ", " + short(l.Wait) + " apart"
		default:
			s += ", " + short(l.Wait) + " apart, doubling"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// Limit returns s with limits l. Limit on a step that already has limits
// replaces them, and keeps its purpose.
//
// It panics if s is a Manual step or a Gate: a person answers those, so
// they can't time out or be tried again. It panics on negative limits too,
// and on Poll without Within or Within without Poll.
func Limit(s Step, l Limits) Step {
	w := wrap(s, "a timeout or retries")
	if l.Timeout < 0 || l.Attempts < 0 || l.Wait < 0 || l.Poll < 0 || l.Within < 0 {
		panic(fmt.Sprintf("engine: step %q: negative limits %+v", s.Name(), l))
	}
	if l.Park && l.Poll <= 0 {
		panic(fmt.Sprintf("engine: step %q: Park needs Poll and Within: %+v", s.Name(), l))
	}
	if (l.Poll > 0) != (l.Within > 0) {
		panic(fmt.Sprintf("engine: step %q: Poll and Within go together: %+v", s.Name(), l))
	}
	w.limits = l
	return w
}

// LimitsOf returns the limits Limit gave s, or none.
func LimitsOf(s Step) Limits {
	if w, ok := s.(*wrapped); ok {
		return w.limits
	}
	return Limits{}
}

// wrapped is a step with Limits, a purpose, or both, which Limit and Purpose
// give it. Its Check, Apply and Describe apply the timeout, wherever they
// are called from (a gate's plan too); the Runner reads the attempts.
type wrapped struct {
	Step
	limits  Limits
	purpose string
	undo    Step
	scope   *scopeInfo
}

// wrap returns a copy of s's wrapper, or a new one, for Limit or Purpose to
// set what it gives; what. It panics for a Manual step or a Gate: the Runner
// must see those as they are.
func wrap(s Step, what string) *wrapped {
	if w, ok := s.(*wrapped); ok {
		c := *w
		return &c
	}
	if _, ok := s.(question); ok {
		panic(fmt.Sprintf("engine: step %q is answered by a person, so it can't have %s", s.Name(), what))
	}
	return &wrapped{Step: s}
}

func (l *wrapped) Check(ctx context.Context, env *Env) (done bool, err error) {
	err = l.bounded(ctx, func(ctx context.Context) error {
		done, err = l.Step.Check(ctx, env)
		return err
	})
	return done, err
}

func (l *wrapped) Apply(ctx context.Context, env *Env) error {
	return l.bounded(ctx, func(ctx context.Context) error { return l.Step.Apply(ctx, env) })
}

// Describe is the step's own description, with the timeout, so a step keeps
// it when given limits. A step that isn't a Describer describes nothing.
func (l *wrapped) Describe(ctx context.Context, env *Env) (text string, err error) {
	d, ok := l.Step.(Describer)
	if !ok {
		return "", nil
	}
	err = l.bounded(ctx, func(ctx context.Context) error {
		text, err = d.Describe(ctx, env)
		return err
	})
	return text, err
}

// bounded runs call with the timeout, and turns the error of a call that
// ran out of time into a *TimeoutError.
func (l *wrapped) bounded(ctx context.Context, call func(context.Context) error) error {
	if l.limits.Timeout <= 0 {
		return call(ctx)
	}
	callCtx, cancel := context.WithTimeout(ctx, l.limits.Timeout)
	defer cancel()
	err := call(callCtx)
	if err != nil && callCtx.Err() != nil && ctx.Err() == nil {
		return &TimeoutError{After: l.limits.Timeout}
	}
	return err
}

// NoRetry returns err marked so that a step's Limits don't try the step
// again: for an error another attempt can't fix, or one that would repeat a
// change, such as after the apply's request succeeded. The message and
// errors.Is and errors.As are err's own. NoRetry(nil) is nil.
func NoRetry(err error) error {
	if err == nil {
		return nil
	}
	return noRetry{err}
}

type noRetry struct{ error }

func (e noRetry) Unwrap() error { return e.error }

// isNoRetry reports whether NoRetry marked err, or an error it wraps.
func isNoRetry(err error) bool {
	_, ok := errors.AsType[noRetry](err)
	return ok
}

// RetryAfter returns err marked so that, when a step's Limits try it again,
// the next attempt comes after d rather than after Limits.Wait: for a
// server that says how long to wait, as with HTTP's Retry-After. The pause
// is at most an hour, and no later than the step's Within allows. The
// message and errors.Is and errors.As are err's own. RetryAfter(nil, d) is
// nil.
func RetryAfter(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return retryAfter{err, max(d, 0)}
}

type retryAfter struct {
	error
	after time.Duration
}

func (e retryAfter) Unwrap() error { return e.error }

// retryWait returns the pause RetryAfter asked for, if it did.
func retryWait(err error) (time.Duration, bool) {
	e, ok := errors.AsType[retryAfter](err)
	return e.after, ok
}

// NotDoneError is the error of a step with Limits.Poll whose check didn't
// say done within Limits.Within.
type NotDoneError struct {
	After  time.Duration
	Checks int
}

func (e *NotDoneError) Error() string {
	return fmt.Sprintf("not done after %s (%d checks)", short(e.After), e.Checks)
}

// TimeoutError is the error of a step's Check or Apply that ran out of the
// time its Limits allow. It matches context.DeadlineExceeded.
type TimeoutError struct{ After time.Duration }

func (e *TimeoutError) Error() string { return "timed out after " + short(e.After) }

func (e *TimeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

// short writes d as a person would: 5m rather than 5m0s.
func short(d time.Duration) string {
	s := d.String()
	if t, ok := strings.CutSuffix(s, "m0s"); ok {
		s = t + "m"
	}
	if t, ok := strings.CutSuffix(s, "h0m"); ok {
		s = t + "h"
	}
	return s
}
