//go:build unix

package shell

import (
	"os/exec"
	"syscall"
)

// isolate runs cmd in its own process group and makes cancellation kill the
// whole group, so children the command started stop with it.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
