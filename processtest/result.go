package processtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
)

// A Result is what one run, dry run or resume did. Its Assert methods fail
// the test with a message that says what the run did instead.
type Result struct {
	t testing.TB
	// Err is how the run ended, nil when it succeeded; Code is the exit code
	// a script would see (see the cli package's Exit codes).
	Err  error
	Code int
	// Events are the run's events in order: its start, each step's result,
	// the questions it asked.
	Events []engine.Event
	// Stdout is what the tool wrote to standard output, the events as JSON
	// lines; Stderr is what a person reads while it runs: errors, the
	// questions, and what steps write.
	Stdout, Stderr string
}

// RunID is the ID of the run, which Tool.Revert takes; "" when the run never
// started, as when its values were refused.
func (r *Result) RunID() string {
	for _, e := range r.Events {
		if e.Event == "start" {
			return e.RunID
		}
	}
	return ""
}

// Steps lists each step's result, in the order they happened, as "name
// result": "create-dir applied", "write-page skipped", "publish failed". A step
// that was retried has a "retrying" line for each attempt that failed.
func (r *Result) Steps() []string {
	var steps []string
	for _, e := range r.Events {
		if e.Event == "step" {
			steps = append(steps, e.Step+" "+string(e.Result))
		}
	}
	return steps
}

// Result is the last result the step had, or "" when the run never got to it.
func (r *Result) Result(step string) engine.Result {
	var res engine.Result
	for _, e := range r.Events {
		if e.Event == "step" && e.Step == step {
			res = e.Result
		}
	}
	return res
}

// StepError is what a failed step said, or "" if it didn't fail.
func (r *Result) StepError(step string) string {
	var msg string
	for _, e := range r.Events {
		if e.Event == "step" && e.Step == step && e.Result == engine.Failed {
			msg = e.Error
		}
	}
	return msg
}

// Changes is what a dry run said the step would change, or "".
func (r *Result) Changes(step string) string {
	for _, e := range r.Events {
		if e.Event == "step" && e.Step == step && e.Result == engine.WouldApply {
			return e.Changes
		}
	}
	return ""
}

// Asked lists the steps that asked the operator a question, in order.
func (r *Result) Asked() []string {
	var asked []string
	for _, e := range r.Events {
		if e.Event == "ask" {
			asked = append(asked, e.Step)
		}
	}
	return asked
}

func (r *Result) fail(format string, args ...any) {
	r.t.Helper()
	r.t.Errorf(format+"\n%s", append(args, r.summary())...)
}

// summary shows what the run did, for a failure message.
func (r *Result) summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the run ended with exit code %d", r.Code)
	if r.Err != nil {
		fmt.Fprintf(&b, ": %v", r.Err)
	}
	b.WriteString("\nsteps:")
	steps := r.Steps()
	if len(steps) == 0 {
		b.WriteString(" none")
	}
	for _, s := range steps {
		b.WriteString("\n  " + s)
	}
	return b.String()
}

// AssertOK checks that the run succeeded: exit code 0.
func (r *Result) AssertOK() {
	r.t.Helper()
	if r.Code != cli.ExitOK {
		r.fail("the run didn't succeed")
	}
}

// AssertCode checks the exit code a script would see: 0 for success, 1 for a
// failed step, 2 for a usage error such as a missing value, 3 when a step
// needed a person who wasn't there, 5 for a dry run with --exit-code that
// would change something.
func (r *Result) AssertCode(code int) {
	r.t.Helper()
	if r.Code != code {
		r.fail("exit code %d, want %d", r.Code, code)
	}
}

// AssertFailed checks that the run failed at step, and that the error of the
// step contains text.
func (r *Result) AssertFailed(step, text string) {
	r.t.Helper()
	if got := r.Result(step); got != engine.Failed {
		r.fail("step %q: %q, want failed", step, got)
		return
	}
	if msg := r.StepError(step); !strings.Contains(msg, text) {
		r.fail("step %q failed with %q, want an error containing %q", step, msg, text)
	}
}

// AssertSteps checks every step's result, in order, as Steps lists them:
//
//	res.AssertSteps("create-dir skipped", "write-page applied", "publish applied")
//
// A step the run never got to isn't listed.
func (r *Result) AssertSteps(want ...string) {
	r.t.Helper()
	if got := r.Steps(); !slices.Equal(got, want) {
		r.t.Errorf("the steps were:\n  %s\nwant:\n  %s\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), r.summary())
	}
}

// AssertAsked checks which steps asked the operator, in order.
func (r *Result) AssertAsked(want ...string) {
	r.t.Helper()
	if got := r.Asked(); !slices.Equal(got, want) {
		r.t.Errorf("the steps that asked were %q, want %q\n%s", got, want, r.summary())
	}
}
