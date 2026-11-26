//go:build unix

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A lock that is held is tried again lockTries times, lockWait apart, before
// it is called held. A check takes a lock for an instant to see whether a run
// holds it, and a run holds it for far longer, so a refusal that lasts is a
// run, and one that doesn't is not.
const (
	lockTries = 6
	lockWait  = 10 * time.Millisecond
)

// flock takes a lock of the kind how (LOCK_EX or LOCK_SH) without blocking,
// waiting for a short time for one that is held.
func flock(f *os.File, how int) error {
	var err error
	for try := range lockTries {
		if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if try < lockTries-1 {
			time.Sleep(lockWait)
		}
	}
	return err
}

// lockHeld says whether another process holds the exclusive lock at path,
// with ErrLocked. It takes a shared lock, which other shared locks don't
// conflict with, and lets it go at once; and a run that wants the lock
// meanwhile waits for it, as flock does. A lock file that doesn't exist
// isn't made: nobody has locked it.
func lockHeld(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open lock: %w", err)
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_SH); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("%w: %s", ErrLocked, path)
		}
		return fmt.Errorf("lock %s: %w", path, err)
	}
	return nil
}

// lock takes an exclusive flock on path that waits only for a short time (see
// lockTries), making its directory if it is missing. The lock is released when the returned file is closed or
// the process exits.
//
// Whoever holds the lock can remove the lock file and its directory, as
// cleaning old runs does once a directory has none left. So a lock is only
// kept when the file locked is still the one at path, and a directory that
// is gone is made again.
func lock(path string) (*os.File, error) {
	for range 10 {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			// Make the directory, and say why when it can't be made: a state
			// directory that is read-only or a file is what a person has to fix.
			if _, serr := os.Stat(filepath.Dir(path)); serr != nil {
				if mkerr := os.MkdirAll(filepath.Dir(path), 0o700); mkerr != nil {
					return nil, mkerr
				}
				continue
			}
			return nil, fmt.Errorf("open lock: %w", err)
		}
		if err := flock(f, syscall.LOCK_EX); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, fmt.Errorf("%w: %s", ErrLocked, path)
			}
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		held, herr := f.Stat()
		now, nerr := os.Stat(path)
		if herr == nil && nerr == nil && os.SameFile(held, now) {
			return f, nil
		}
		f.Close() // removed while it was being taken
	}
	// Removed again and again: something else is at work here.
	return nil, fmt.Errorf("%w: %s", ErrLocked, path)
}
