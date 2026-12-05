//go:build unix

package cli

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A signal stops the whole command: the run in hand stops as any run does, and no other is started.
func TestResumeDueSignalStopsTheWholeCommand(t *testing.T) {
	c := newDueCtx(t)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	c.park("prod", "soak")
	c.park("stg", "soak")
	setClock(t, utcTime("2026-03-03 10:00"), "UTC")
	dueBeforeResume = func(*runInfo) {
		dueBeforeResume = nil
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Error(err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Cleanup(func() { dueBeforeResume = nil })
	out, code := c.resumeDue()
	if code != ExitTerminated || !strings.Contains(out, "interrupted") || !strings.Contains(out, "1 left for the next call") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// Both are still parked or resumable: the second was never started.
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "stg") {
		t.Errorf("stg should still be listed:\n%s", list)
	}
}
