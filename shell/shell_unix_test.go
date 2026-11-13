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

// RunEnv gives the command exactly env, without putting it on its command
// line; nil keeps the tool's environment.
func TestRunEnv(t *testing.T) {
	t.Setenv("ZOIDBERG_TEST_INHERITED", "kept")
	script := `echo "${ZOIDBERG_TEST_ADDED:-unset} ${ZOIDBERG_TEST_INHERITED:-unset}"`
	out, _, err := Exec{}.RunEnv(t.Context(), []string{"ZOIDBERG_TEST_ADDED=added"}, "/bin/sh", "-c", script)
	if err != nil || string(out) != "added unset\n" {
		t.Errorf("exact env: out = %q, err = %v", out, err)
	}
	out, _, err = Exec{}.RunEnv(t.Context(), append(os.Environ(), "ZOIDBERG_TEST_ADDED=added"), "/bin/sh", "-c", script)
	if err != nil || string(out) != "added kept\n" {
		t.Errorf("added to the tool's env: out = %q, err = %v", out, err)
	}
	out, _, err = Exec{}.RunEnv(t.Context(), nil, "/bin/sh", "-c", script)
	if err != nil || string(out) != "unset kept\n" {
		t.Errorf("nil env: out = %q, err = %v", out, err)
	}
}

// Exec keeps the first 1 MiB of a command's output, and names the signal
// that killed a command.
func TestExecLimitAndSignal(t *testing.T) {
	out, _, err := Exec{}.Run(t.Context(), "/bin/sh", "-c", "head -c 3000000 /dev/zero")
	if err != nil || len(out) != 1<<20 {
		t.Errorf("kept %d bytes, err %v; want 1 MiB", len(out), err)
	}
	_, _, err = Exec{}.Run(t.Context(), "/bin/sh", "-c", "kill -TERM $$")
	exit, ok := errors.AsType[*ExitError](err)
	if !ok || exit.Code != -1 || exit.Signal != "terminated" || !strings.Contains(err.Error(), "killed by signal terminated") {
		t.Errorf("err = %v (%#v)", err, exit)
	}
}
