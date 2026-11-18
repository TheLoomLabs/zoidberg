//go:build unix

package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// lock takes an exclusive, non-blocking flock on path, making its directory
// if it is missing. The lock is released when the returned file is closed or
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
			if _, serr := os.Stat(filepath.Dir(path)); errors.Is(serr, fs.ErrNotExist) {
				if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
					continue
				}
			}
			return nil, fmt.Errorf("open lock: %w", err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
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
