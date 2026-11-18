//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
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
