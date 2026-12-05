//go:build unix

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

// A signal while the inventory command runs stops it and what it started, as its
// timeout does, and the tool ends with the signal's code.
func TestInventorySignalStopsTheCommand(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "inventory" {
		testchild.ExitWithParent()
		root := New("tool", newInvTool().systems()...)
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"), "s", "r", "ship", "--targets", "web-*"})
		os.Exit(ExitCode(root.Execute()))
	}
	for _, tt := range []struct {
		sig  syscall.Signal
		code int
	}{{syscall.SIGINT, ExitInterrupted}, {syscall.SIGTERM, ExitTerminated}} {
		cfg := inventoryDir(t, `{}`, hostsCmd, threeWeb)
		dir := filepath.Dir(cfg)
		script := "#!/bin/sh\necho $$ >pid\nsleep 60 &\necho $! >cpid\nwait\n"
		if err := os.WriteFile(filepath.Join(dir, "hosts.sh"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestInventorySignalStopsTheCommand$")
		cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=inventory", "ZOIDBERG_STATE_DIR="+t.TempDir(), "ZOIDBERG_CONFIG="+cfg)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		pids := func() (int, int, bool) {
			a, e1 := os.ReadFile(filepath.Join(dir, "pid"))
			b, e2 := os.ReadFile(filepath.Join(dir, "cpid"))
			p, e3 := strconv.Atoi(strings.TrimSpace(string(a)))
			c, e4 := strconv.Atoi(strings.TrimSpace(string(b)))
			return p, c, e1 == nil && e2 == nil && e3 == nil && e4 == nil
		}
		var script1, child int
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			var ok bool
			if script1, child, ok = pids(); ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the inventory command never started")
			}
		}
		cmd.Process.Signal(tt.sig)
		err := cmd.Wait()
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != tt.code {
			t.Errorf("%v: the tool ended with %v, want exit %d", tt.sig, err, tt.code)
		}
		alive := func(pid int) bool { return syscall.Kill(pid, 0) == nil }
		for deadline := time.Now().Add(5 * time.Second); alive(script1) || alive(child); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Errorf("%v: the command (%v) or its child (%v) is still running", tt.sig, alive(script1), alive(child))
				syscall.Kill(script1, syscall.SIGKILL)
				syscall.Kill(child, syscall.SIGKILL)
				break
			}
		}
	}
}
