//go:build unix

package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Holders that remove the lock file and its directory, as cleaning old
// runs does, never leave two holders at once, and the lock is taken again
// after them.
func TestLockRemovedByHolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	path := filepath.Join(dir, "state.json.lock")
	var holders, taken atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				f, err := lock(path)
				if err != nil {
					continue // ErrLocked
				}
				holders.Add(1)
				for range 20 { // work while holding it
					runtime.Gosched()
				}
				if holders.Load() > 1 {
					t.Error("two holders at once")
				}
				taken.Add(1)
				// Removing the lock file gives it up, though the file
				// stays locked until it is closed.
				holders.Add(-1)
				os.Remove(path)
				os.Remove(dir)
				f.Close()
			}
		})
	}
	wg.Wait()
	if taken.Load() == 0 {
		t.Fatal("the lock was never taken")
	}
	f, err := lock(path)
	if err != nil {
		t.Fatalf("after the directory was removed: %v", err)
	}
	f.Close()
}

// A lock file removed while it is held can't give two holders: the next
// lock takes the new file, and the old holder's lock no longer counts.
func TestLockAfterLockFileRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json.lock")
	held, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	// A second lock while the file is in place is refused.
	if f, err := lock(path); !errors.Is(err, ErrLocked) {
		f.Close()
		t.Fatalf("second lock: %v, want ErrLocked", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f, err := lock(path)
	if err != nil {
		t.Fatalf("lock after the file was removed: %v", err)
	}
	defer f.Close()
	now, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := f.Stat()
	if !os.SameFile(mine, now) {
		t.Error("the lock taken isn't on the file at its path")
	}
}

func TestLockHeld(t *testing.T) {
	state := filepath.Join(t.TempDir(), "sub", "state.json")
	// Never locked: not held, and looking makes nothing.
	if err := Files(state, "").Held(t.Context()); err != nil {
		t.Fatalf("never locked: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(state)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("LockHeld made the directory: %v", err)
	}
	l, err := Files(state, "").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := Files(state, "").Held(t.Context()); !errors.Is(err, ErrLocked) {
		t.Errorf("held: err = %v, want ErrLocked", err)
	}
	l.Close()
	if err := Files(state, "").Held(t.Context()); err != nil {
		t.Errorf("released: %v", err)
	}
	// Looking doesn't leave the lock held, or in the way of a run.
	l, err = Files(state, "").Lock(t.Context())
	if err != nil {
		t.Fatalf("after LockHeld: %v", err)
	}
	l.Close()
}

func TestLockWaitsForAnInstant(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	l, err := Files(state, "").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(15*time.Millisecond, func() { l.Close() })
	// Held for a moment: taken once it lets go, not refused.
	l2, err := Files(state, "").Lock(t.Context())
	if err != nil {
		t.Fatalf("a lock held for an instant: %v", err)
	}
	l2.Close()
	// Held for good: refused, after the wait.
	l3, err := Files(state, "").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l3.Close()
	if _, err := Files(state, "").Lock(t.Context()); !errors.Is(err, ErrLocked) {
		t.Errorf("a lock held for good: err = %v, want ErrLocked", err)
	}
}

// A state directory that can't be made says why, as it did before the store:
// the cause is the one to fix.
func TestLockSaysWhyTheDirectoryCantBeMade(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	base := t.TempDir()
	if err := os.Chmod(base, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(base, 0o700)
	_, err := Local(base).Dir("s/r/a/target-prod").Lock(t.Context())
	if err == nil || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "mkdir") || strings.Contains(err.Error(), "no such file") {
		t.Errorf("read-only state directory: err = %v", err)
	}
	// A file where a directory belongs.
	file := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Local(file).Dir("s/r/a").Lock(t.Context())
	if err == nil || !strings.Contains(err.Error(), "not a directory") || !strings.Contains(err.Error(), "mkdir") {
		t.Errorf("state directory is a file: err = %v", err)
	}
}
