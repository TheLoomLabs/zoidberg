//go:build unix

package shell

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// pidOf parses the pid a test command printed with `echo $!`.
func pidOf(t *testing.T, stdout []byte) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(string(stdout)))
	if err != nil {
		t.Fatalf("no pid in output %q", stdout)
	}
	return pid
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestExecBackgroundChildDoesNotBlock(t *testing.T) {
	start := time.Now()
	// The background sleep inherits stdout, like a service that wasn't redirected.
	stdout, _, err := Exec{}.Run(t.Context(), "sh", "-c", "sleep 30 & echo $!")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("err = %v, want success", err)
	}
	pid := pidOf(t, stdout)
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })

	if elapsed > waitDelay+2*time.Second {
		t.Errorf("Run took %v; a background child held it", elapsed)
	}
	if !alive(pid) {
		t.Error("background child was killed; a step that starts a service must leave it running")
	}
}

func TestExecCancelKillsChildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	// sh waits on its child, so only killing the group stops the child.
	stdout, _, err := Exec{}.Run(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > waitDelay+2*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
	pid := pidOf(t, stdout)
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(2 * time.Second); alive(pid); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("child of a cancelled command is still running")
		}
	}
}
