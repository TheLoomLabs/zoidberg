package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/store"
)

// A state directory the run can't write to says so, with the cause, not
// "no such file".
func TestUnwritableStateDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state := t.TempDir()
	if err := os.Chmod(state, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(state, 0o700)
	rt := newRuleTool()
	_, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", writeConfig(t, "{}"), "s", "r", "ship")
	if err == nil || ExitCode(err) != ExitFailed || !strings.Contains(err.Error(), "permission denied") || !strings.Contains(err.Error(), "mkdir") || strings.Contains(err.Error(), "no such file") {
		t.Errorf("exit %d, err = %v", ExitCode(err), err)
	}
	if rt.ship.checks != 0 {
		t.Error("a step ran")
	}
}

// losingStore is the local store whose leases can be lost on cue.
type losingStore struct {
	store.Store
	lost chan struct{}
	once sync.Once
}

func (s *losingStore) lose() { s.once.Do(func() { close(s.lost) }) }

func (s *losingStore) Dir(key string) store.Dir { return losingDir{s.Store.Dir(key), s} }

type losingDir struct {
	store.Dir
	s *losingStore
}

func (d losingDir) Lock(ctx context.Context) (store.Lease, error) {
	l, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return losingLease{l, d.s.lost}, nil
}

type losingLease struct {
	store.Lease
	lost chan struct{}
}

func (l losingLease) Lost() <-chan struct{} { return l.lost }

// A run that loses its lock while a step runs ends with exit 4 and says the
// lock was lost, not "context canceled"; and --undo-on-failure undoes nothing,
// for another run may hold the target now.
func TestLockLostMidStepEndsTheRunAndUndoesNothing(t *testing.T) {
	c := newRevCtx(t)
	ls := &losingStore{lost: make(chan struct{})}
	old := newStore
	newStore = func(base string) store.Store { ls.Store = store.Local(base); return ls }
	t.Cleanup(func() { newStore = old })
	c.tool.c.onApply = func() {
		ls.lose()
		time.Sleep(200 * time.Millisecond) // the run notices and stops the step
	}
	c.tool.c.applyErr = context.Canceled
	out, errOut, err := c.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	if !errors.Is(err, engine.ErrLockLost) || ExitCode(err) != ExitLocked {
		t.Fatalf("exit %d, err = %v\n%s\n%s", ExitCode(err), err, out, errOut)
	}
	if strings.Contains(err.Error(), "context canceled") {
		t.Errorf("the cause is hidden: %v", err)
	}
	if c.tool.ua.applies+c.tool.ub.applies+c.tool.uc.applies != 0 || strings.Contains(out+errOut, "undoing") {
		t.Errorf("something was undone:\n%s\n%s", out, errOut)
	}
}
