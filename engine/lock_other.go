//go:build !unix

package engine

import (
	"errors"
	"os"
)

// lock is only implemented on unix systems for now.
func lock(string) (*os.File, error) {
	return nil, errors.New("state locking is only supported on unix systems")
}

// lockHeld can't tell on systems with no locks.
func lockHeld(string) error { return nil }
