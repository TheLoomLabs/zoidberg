package processtest

import (
	"context"
	"errors"
	"sync"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// A Step is a scripted step, for a test of a process whose real steps would
// need a system: it says what the system is like, and fails the way the test
// asks. Apply makes it done; Check says whether it is.
//
//	migrate := processtest.NewStep("migrate").FailApply(1, errors.New("lock timeout"))
//
// fails the first Apply, and succeeds the second. Replace the real step with
// it in a copy of the action's steps, or build the action from steps that
// the test passes in.
type Step struct {
	name string

	mu                   sync.Mutex
	done                 bool
	failApply, failCheck int
	applyErr, checkErr   error
	checks, applies      int
}

// NewStep returns a step called name that isn't done yet.
func NewStep(name string) *Step { return &Step{name: name} }

// Done makes the step already done, so a run skips it.
func (s *Step) Done() *Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	return s
}

// FailApply makes the first n calls of Apply fail with err, and later calls
// succeed. A failed Apply leaves the step not done.
func (s *Step) FailApply(n int, err error) *Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failApply, s.applyErr = n, err
	return s
}

// FailCheck makes the first n calls of Check fail with err, and later calls
// answer.
func (s *Step) FailCheck(n int, err error) *Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCheck, s.checkErr = n, err
	return s
}

// Checks is how many times the step was checked.
func (s *Step) Checks() int { s.mu.Lock(); defer s.mu.Unlock(); return s.checks }

// Applies is how many times the step was applied, failed ones included.
func (s *Step) Applies() int { s.mu.Lock(); defer s.mu.Unlock(); return s.applies }

// SetDone changes what the system is like between runs: a step that Apply
// made done is not done again, or one that wasn't is.
func (s *Step) SetDone(done bool) *Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = done
	return s
}

// Name implements engine.Step.
func (s *Step) Name() string { return s.name }

// Check implements engine.Step.
func (s *Step) Check(context.Context, *engine.Env) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks++
	if s.failCheck > 0 {
		s.failCheck--
		return false, orFailed(s.checkErr)
	}
	return s.done, nil
}

// Apply implements engine.Step.
func (s *Step) Apply(context.Context, *engine.Env) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applies++
	if s.failApply > 0 {
		s.failApply--
		return orFailed(s.applyErr)
	}
	s.done = true
	return nil
}

func orFailed(err error) error {
	if err == nil {
		return errors.New("failed, as the test scripted")
	}
	return err
}

var _ engine.Step = (*Step)(nil)
