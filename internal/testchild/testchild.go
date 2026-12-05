// Package testchild is for a test that runs its own binary again as a helper process (a tool
// to send a signal to, a second holder of a lock). A test run that is killed, by SIGKILL or by
// go test's timeout, cleans up nothing, and such a helper then waits for ever with its parent
// gone. A helper calls ExitWithParent first, and ends with its parent.
package testchild

import (
	"os"
	"time"
)

// ExitWithParent makes the process exit once the process that started it is gone: its parent
// process id changes then (to init's, or a subreaper's), on Linux and on macOS alike. It is a
// watch in the process itself, so that nothing outside has to be there to see the parent die.
// A parent that was gone before the call is seen at once: init is the parent then.
func ExitWithParent() {
	parent := os.Getppid()
	// A parent that was gone already. (A test binary run as process 1, a container's entrypoint,
	// cannot use helpers: run it under go test or a shell.)
	if parent == 1 {
		os.Exit(2)
	}
	go func() {
		for {
			time.Sleep(250 * time.Millisecond)
			if os.Getppid() != parent {
				os.Exit(2)
			}
		}
	}()
}
