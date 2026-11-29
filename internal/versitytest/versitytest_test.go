//go:build integration

package versitytest

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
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
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatal("the server was still running 30s after its test run was killed")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
