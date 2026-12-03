//go:build unix

package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

// Cancelling stops the command and everything it started, so a step that
// timed out leaves nothing running: here a background child and a
// grandchild.
func TestExecCancelStopsDescendants(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	stdout, _, err := Exec{}.Run(ctx, "sh", "-c", `sleep 30 & echo $!; sh -c 'sleep 30 & echo $!; wait' & wait`)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	var pids []int
	for line := range strings.FieldsSeq(string(stdout)) {
		pids = append(pids, pidOf(t, []byte(line)))
	}
	if len(pids) != 2 {
		t.Fatalf("pids = %v from %q, want a child's and a grandchild's", pids, stdout)
	}
	t.Cleanup(func() {
		for _, pid := range pids {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if elapsed > 2*time.Second {
		t.Errorf("cancel took %v to return", elapsed)
	}
	for _, pid := range pids {
		if !gone(pid) {
			t.Errorf("process %d still runs after the command was cancelled", pid)
		}
	}
}

// gone reports whether pid has exited within two seconds; an orphan that
// was killed is reaped by init soon after.
func gone(pid int) bool {
	for range 40 {
		if !alive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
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
	if !ok || exit.Code != -1 || exit.Signal != "terminated" || !strings.Contains(err.Error(), "ended by a signal (terminated)") {
		t.Errorf("err = %v (%#v)", err, exit)
	}
}

// Exec runs the command in its Dir, so a relative path to it is relative to Dir.
func TestExecRunsInDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "here.sh"), []byte("#!/bin/sh\npwd -P\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := Exec{Dir: dir}.Run(t.Context(), "./here.sh")
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Errorf("ran in %q, %v; want %q", out, err, want)
	}
}
