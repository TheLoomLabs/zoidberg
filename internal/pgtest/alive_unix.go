//go:build integration && unix

package pgtest

import (
	"errors"
	"syscall"
)

// alive says a process with this id exists.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
