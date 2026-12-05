//go:build integration && unix

package versitytest

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the command in a process group of its own, so that signalling the group
// reaches everything it started.
func ownGroup(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
