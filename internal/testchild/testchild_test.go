//go:build unix

package testchild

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

// A helper that called ExitWithParent is gone soon after its parent is killed, which no cleanup
// of the parent's survives. The test starts a copy of itself as the "parent", which starts a copy
// as the helper; kills the parent with SIGKILL; and looks for the helper.
func TestHelperEndsWhenItsParentIsKilled(t *testing.T) {
	switch os.Getenv("TESTCHILD_ROLE") {
	case "parent":
		helper := exec.Command(os.Args[0], "-test.run=^TestHelperEndsWhenItsParentIsKilled$")
		helper.Env = append(os.Environ(), "TESTCHILD_ROLE=helper")
		ready, err := helper.StdoutPipe()
		if err != nil {
			os.Exit(3)
		}
		if err := helper.Start(); err != nil {
			os.Exit(3)
		}
		bufio.NewReader(ready).ReadString('\n') // it is watching
		os.Stdout.WriteString(strconv.Itoa(helper.Process.Pid) + "\n")
		time.Sleep(time.Minute)
		return
	case "helper":
		ExitWithParent()
		os.Stdout.WriteString("watching\n")
		time.Sleep(time.Minute)
		return
	}
	parent := exec.Command(os.Args[0], "-test.run=^TestHelperEndsWhenItsParentIsKilled$", "-test.timeout=2m")
	parent.Env = append(os.Environ(), "TESTCHILD_ROLE=parent")
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("the parent printed no helper pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("helper pid %q: %v", line, err)
	}
	defer syscall.Kill(pid, syscall.SIGKILL)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the helper isn't running before the kill: %v", err)
	}
	parent.Process.Kill()
	parent.Wait()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if !running(pid) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper was still running 10s after its parent was killed")
		}
	}
}

// running says the process exists and isn't a zombie: signal 0 succeeds for one that has died
// and isn't reaped yet.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(state)), "Z")
}
