//go:build unix

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

// A run whose state directory is missing makes it, owner-only, and keeps
// its state and audit log there.
func TestRunMakesMissingStateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone", "run")
	opts := Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}
	if err := (&Runner{Steps: steps(&fakeStep{name: "a"}), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("state directory mode %v, want 0700", info.Mode().Perm())
	}
	for _, name := range []string{"state.json", "audit.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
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
	if err := LockHeld(state); err != nil {
		t.Fatalf("never locked: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(state)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("LockHeld made the directory: %v", err)
	}
	l, err := LockState(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := LockHeld(state); !errors.Is(err, ErrLocked) {
		t.Errorf("held: err = %v, want ErrLocked", err)
	}
	l.Close()
	if err := LockHeld(state); err != nil {
		t.Errorf("released: %v", err)
	}
	// Looking doesn't leave the lock held, or in the way of a run.
	l, err = LockState(state)
	if err != nil {
		t.Fatalf("after LockHeld: %v", err)
	}
	l.Close()
}

func TestLockWaitsForAnInstant(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	l, err := LockState(state)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(15*time.Millisecond, func() { l.Close() })
	// Held for a moment: taken once it lets go, not refused.
	l2, err := LockState(state)
	if err != nil {
		t.Fatalf("a lock held for an instant: %v", err)
	}
	l2.Close()
	// Held for good: refused, after the wait.
	l3, err := LockState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer l3.Close()
	if _, err := LockState(state); !errors.Is(err, ErrLocked) {
		t.Errorf("a lock held for good: err = %v, want ErrLocked", err)
	}
}
