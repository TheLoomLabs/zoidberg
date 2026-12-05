//go:build integration && unix

package versitytest

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestServerStopsWhenTheTestRunIsKilled starts a server in a copy of this test
// binary, kills the copy with SIGKILL, which no cleanup survives, and checks
// that the server is stopped anyway.
func TestServerStopsWhenTheTestRunIsKilled(t *testing.T) {
	if os.Getenv("VERSITYTEST_CHILD") == "1" {
		s := Start(t)
		os.Stdout.WriteString(strconv.Itoa(s.pid) + "\n")
		time.Sleep(time.Minute) // until it is killed
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^TestServerStopsWhenTheTestRunIsKilled$", "-test.timeout=2m")
	child.Env = append(os.Environ(), "VERSITYTEST_CHILD=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the test copy printed no server pid (skipped, or failed to start it?): %v", err)
	}
	pid, err := strconv.Atoi(line[:len(line)-1])
	if err != nil {
		t.Fatalf("pid %q: %v", line, err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the server isn't running before the kill: %v", err)
	}
	child.Process.Kill()
	child.Wait()
	// The guard polls every half second, then stops the server with SIGTERM.
	deadline := time.Now().Add(30 * time.Second)
	for running(pid) {
		if time.Now().After(deadline) {
			syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatal("the server was still running 30s after its test run was killed")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// running reports whether the process exists and isn't a zombie: kill with
// signal 0 succeeds for a process that has died but isn't reaped yet.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(state)), "Z")
}

// TestGuardScriptInEachShell runs the guard script under every POSIX shell the
// machine has: sh, and dash and bash where they exist as /bin/dash and
// /bin/bash. A test run on macOS, whose sh is not Ubuntu's dash, would
// otherwise never find a script that dash rejects.
func TestGuardScriptInEachShell(t *testing.T) {
	for _, shell := range []string{"sh", "/bin/dash", "/bin/bash"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("no %s here", shell)
			continue
		}
		t.Run(shell, func(t *testing.T) {
			parent := exec.Command("sleep", "60")
			if err := parent.Start(); err != nil {
				t.Fatal(err)
			}
			defer parent.Process.Kill()
			server := exec.Command("sleep", "60")
			server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a group of its own, as versitygw has
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(-server.Process.Pid, syscall.SIGKILL)
			exited := make(chan struct{})
			go func() { server.Wait(); close(exited) }() // reaps it, so it isn't a zombie
			guard(path, parent.Process.Pid, server.Process.Pid)

			time.Sleep(time.Second)
			select {
			case <-exited:
				t.Fatal("the guard stopped the server while its parent was alive")
			default:
			}
			parent.Process.Kill()
			parent.Wait()
			select {
			case <-exited:
			// SIGTERM takes about a second; the script's SIGKILL comes after
			// five more, so a wait this short fails a script whose TERM fails.
			case <-time.After(4 * time.Second):
				t.Fatalf("%s: the server was still running 4s after its parent died", shell)
			}
		})
	}
}
