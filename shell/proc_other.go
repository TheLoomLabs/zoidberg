//go:build !unix

package shell

import "os/exec"

// isolate is a no-op off unix: cancellation kills only the command itself,
// and WaitDelay still bounds the wait for anything it left behind.
func isolate(*exec.Cmd) {}
