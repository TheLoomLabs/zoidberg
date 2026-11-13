//go:build unix

package shell

import (
	"context"
	"errors"
	"os"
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

func TestExecCancelReturnsWhileChildRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	// sh is killed on cancel; its child keeps the pipes open until WaitDelay.
	stdout, _, err := Exec{}.Run(ctx, "sh", "-c", "sleep 30 & echo $!; wait")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	pid := pidOf(t, stdout)
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	if elapsed > waitDelay+2*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
}

// TestExecKeepsProcessGroup guards terminal prompts: a command in another
// process group is stopped by SIGTTIN when it reads /dev/tty (sudo, ssh).
func TestExecKeepsProcessGroup(t *testing.T) {
	stdout, _, err := Exec{}.Run(t.Context(), "ps", "-o", "pgid=", "-p", strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := Exec{}.Run(t.Context(), "sh", "-c", `ps -o pgid= -p $$`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(child)), strings.TrimSpace(string(stdout)); got != want {
		t.Errorf("command process group = %s, want the tool's %s", got, want)
	}
}

// RunEnv adds variables to the tool's environment, which the command still
// gets, without putting them on its command line.
func TestRunEnv(t *testing.T) {
	t.Setenv("ZOIDBERG_TEST_INHERITED", "kept")
	out, _, err := Exec{}.RunEnv(t.Context(), []string{"ZOIDBERG_TEST_ADDED=added"},
		"sh", "-c", `echo "$ZOIDBERG_TEST_ADDED $ZOIDBERG_TEST_INHERITED"`)
	if err != nil || string(out) != "added kept\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}
}
