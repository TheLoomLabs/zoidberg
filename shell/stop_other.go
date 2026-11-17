//go:build !unix

package shell

import "os/exec"

// stopOnCancel keeps os/exec's default here: cancelling kills the command
// alone.
func stopOnCancel(*exec.Cmd) {}
