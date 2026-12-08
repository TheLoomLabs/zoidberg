package cli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"syscall"

	"github.com/TheLoomLabs/zoidberg/engine"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// Exit codes. A tool's main passes the error from Execute to ExitCode and
// exits with the result, so scripts can tell these apart.
const (
	ExitOK            = 0   // the run succeeded, or the command printed what was asked
	ExitFailed        = 1   // a step failed or was refused, or the run couldn't keep its state; lint found something; rehearse found a break
	ExitUsage         = 2   // a wrong command line, or a --resume that can't continue
	ExitNeedsPerson   = 3   // a manual step or gate needed an answer, and the run couldn't ask
	ExitLocked        = 4   // another run of the same action is in progress
	ExitWouldChange   = 5   // with --dry-run --exit-code, or check: a step would change something
	ExitCouldntCheck  = 6   // check couldn't check an action (a check failed, or a run of it is in progress), or checked none; lint could build none; rehearse ran none
	ExitOutsideWindow = 7   // the target's maintenance window is closed, and --outside-window wasn't given
	ExitPlanRefused   = 8   // a plan can't be used: not approved, expired, applied, edited or out of date; or the target needs one
	ExitNotAllowed    = 9   // the target's rules don't let this user do it
	ExitFleet         = 10  // a fleet run: the targets that didn't succeed ended in different ways
	ExitRotted        = 11  // rot --exit-code: some process may have rotted
	ExitParked        = 12  // the run is parked: a step waits for a time, and --resume goes on once it is due
	ExitHangup        = 129 // SIGHUP stopped the run, as when an ssh session drops (128 + 1)
	ExitInterrupted   = 130 // SIGINT stopped the run (128 + 2, as shells report it)
	ExitTerminated    = 143 // SIGTERM stopped the run (128 + 15)
)

// ExitCode returns the exit code for an error returned by the command New
// builds:
//
//	func main() {
//		os.Exit(cli.ExitCode(cli.New("mytool", systems...).Execute()))
//	}
//
// An error the cli doesn't give a code comes from parsing the command line,
// so it is ExitUsage.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	if e, ok := errors.AsType[*exitError](err); ok {
		return e.code
	}
	return ExitUsage
}

// exitError gives err an exit code. Its message is err's, with control
// characters escaped.
type exitError struct {
	code int
	err  error
}

// Error is the error's text with its control characters shown as escapes:
// it is what the tool prints after "Error: ", and an error from a shell
// command or an SSH host carries that program's stderr, which can hold
// escape sequences. raw is the text itself.
func (e *exitError) Error() string { return printable.Text(e.err.Error()) }

func (e *exitError) raw() string   { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func withCode(code int, err error) error {
	if err == nil {
		return nil
	}
	if s, ok := errors.AsType[*stoppedError](err); ok {
		code = s.code // stopped by a signal: that is the code, whoever wraps it
	}
	return &exitError{code, err}
}

// stoppedError says a command was stopped by a signal before a run began, with
// the exit code a signal gives.
type stoppedError struct {
	error
	code int
}

func (e *stoppedError) Unwrap() error { return e.error }

// runCode is the exit code for an error from engine.Runner.Run. ctx is the
// run's context, which a signal cancels.
func runCode(ctx context.Context, err error) int {
	sig, signaled := errors.AsType[signalError](context.Cause(ctx))
	switch {
	case err == nil:
		return ExitOK
	case signaled && sig.sig == syscall.SIGTERM:
		return ExitTerminated
	case signaled && sig.sig == syscall.SIGHUP:
		return ExitHangup
	case ctx.Err() != nil:
		return ExitInterrupted
	case isFreshOverParked(err):
		return ExitLocked
	case errors.Is(err, engine.ErrParked):
		return ExitParked
	case errors.Is(err, engine.ErrLocked), errors.Is(err, engine.ErrLockLost):
		return ExitLocked
	case errors.Is(err, engine.ErrNeedsPerson):
		return ExitNeedsPerson
	case errors.Is(err, engine.ErrNotApproved):
		return ExitPlanRefused
	case errors.Is(err, engine.ErrNoPreviousRun), errors.Is(err, engine.ErrAbandoned), errors.Is(err, engine.ErrChanged), isRevertMismatch(err):
		return ExitUsage
	}
	return ExitFailed
}

// endResults names each exit code in the end event.
var endResults = map[int]string{
	ExitOK:            "ok",
	ExitFailed:        "failed",
	ExitUsage:         "usage",
	ExitNeedsPerson:   "needs-person",
	ExitLocked:        "locked",
	ExitWouldChange:   "would-change",
	ExitCouldntCheck:  "could-not-check",
	ExitOutsideWindow: "outside-window",
	ExitPlanRefused:   "plan-refused",
	ExitNotAllowed:    "not-allowed",
	ExitFleet:         "mixed",
	ExitRotted:        "rotted",
	ExitParked:        "parked",
	ExitHangup:        "hangup",
	ExitInterrupted:   "interrupted",
	ExitTerminated:    "terminated",
}

// endEvent is the last line --output json writes: how the command ended.
type endEvent struct {
	V        int    `json:"v"`
	Event    string `json:"event"`
	Result   string `json:"result"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
	// Target is on the end event of one target's run in a fleet run.
	Target string `json:"target,omitempty"`
}

func newEndEvent(err error) endEvent {
	code := ExitCode(err)
	e := endEvent{V: engine.EventVersion, Event: "end", Result: endResults[code], ExitCode: code}
	if err != nil && code != ExitWouldChange {
		e.Error = err.Error()
		if ee, ok := err.(*exitError); ok {
			e.Error = ee.raw() // JSON escapes it already
		}
	}
	return e
}

// writeJSON writes v as one line of JSON. Text that isn't valid UTF-8, such
// as a command's error output, has its invalid bytes replaced rather than
// losing the line. A character that prints as nothing or reorders the text
// around it (a right-to-left override, a zero-width space) is written as a
// \uXXXX escape, as are the controls that text output shows as escapes: the line decodes to
// the same strings, and one that a CI job prints doesn't read differently from what it holds.
func writeJSON(w io.Writer, v any) {
	line, err := json.Marshal(v, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return // events hold only strings, bools, ints and string maps
	}
	w.Write(append(printable.JSON(line), '\n'))
}

// errWouldChange ends a dry run with --exit-code that found steps that would
// change something. It isn't printed as an error.
var errWouldChange = errors.New("steps would change something")

func isRevertMismatch(err error) bool {
	_, ok := errors.AsType[*engine.RevertMismatchError](err)
	return ok
}

// isFreshOverParked is a run that wasn't a resume, refused because the state
// holds a parked one.
func isFreshOverParked(err error) bool {
	p, ok := errors.AsType[*engine.ParkedError](err)
	return ok && p.Fresh
}

// parkedMessage says what a parked run is, and what to do about it, for the
// person or the cron line that meets it.
func parkedMessage(name string, p *engine.ParkedError) string {
	due := p.Due.UTC().Format("Mon 2006-01-02 15:04 UTC")
	switch {
	case p.Fresh:
		return fmt.Sprintf("a run of %s is parked at step %q until %s: continue it with --resume, drop it with --abandon, or undo what it changed with --revert %s", name, p.Step, due, short(p.RunID))
	case p.Still:
		return fmt.Sprintf("%s is parked at step %q until %s: nothing to do yet", name, p.Step, due)
	}
	return fmt.Sprintf("%s is parked at step %q until %s: run the same command with --resume once it is due", name, p.Step, due)
}

// parkedError is the words the person reads for a parked run, which still
// is the engine's *ParkedError to whoever asks (the webhook does).
type parkedError struct {
	msg string
	p   *engine.ParkedError
}

func (e *parkedError) Error() string { return e.msg }
func (e *parkedError) Unwrap() error { return e.p }
