package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// signalError is the cause of a run's context that a signal cancelled.
type signalError struct{ sig os.Signal }

func (e signalError) Error() string { return e.sig.String() }

// cancelOnSignal returns a context that the first SIGINT, SIGTERM or SIGHUP
// cancels, with a signalError naming it as the cause, so the failed step is
// recorded in the audit log and state. The first signal also restores default
// handling, so a second one kills a step that ignores its context. stop
// releases the signals.
//
// A signal the tool started with ignored stays ignored: nohup ignores
// SIGHUP so a run outlives its ssh session, and a shell starts background
// jobs with SIGINT ignored. Notify would undo that.
func cancelOnSignal(parent context.Context) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	sigs := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			signal.Notify(sigs, sig)
		}
	}
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-sigs:
			signal.Stop(sigs)
			cancel(signalError{sig})
		case <-done:
		}
	}()
	return ctx, func() {
		signal.Stop(sigs)
		close(done)
		cancel(nil)
	}
}
