package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// memDir is a store.Dir in memory: the engine may use a Dir only through
// the interface, so a run over one shows it never touches a file of its own.
// Its leases are fenced as a shared store's are: takeOver gives the lock to a
// new holder, and what an old lease then writes is refused.
type memDir struct {
	mu     sync.Mutex
	locked bool
	gen    int // the holder's generation
	state  []byte
	lines  []string
	saves  int
	lost   chan struct{}
	// appendErr, when set, is what every Append fails with.
	appendErr error
}

func (d *memDir) String() string { return "memory" }

func (d *memDir) Lock(context.Context) (store.Lease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.locked {
		return nil, store.ErrLocked
	}
	d.locked = true
	d.gen++
	d.lost = make(chan struct{})
	return memLease{d, d.gen, d.lost}, nil
}

type memLease struct {
	d    *memDir
	gen  int
	lost chan struct{}
}

func (l memLease) Close() error {
	l.d.mu.Lock()
	defer l.d.mu.Unlock()
	if l.d.gen == l.gen {
		l.d.locked = false
	}
	return nil
}
func (l memLease) Lost() <-chan struct{} { return l.lost }

// fenced reports ErrLost for a lease that is no longer the holder.
func (l memLease) fenced() error {
	if l.d.gen != l.gen {
		return store.ErrLost
	}
	return nil
}

func (l memLease) SaveState(_ context.Context, data []byte) error {
	l.d.mu.Lock()
	defer l.d.mu.Unlock()
	if err := l.fenced(); err != nil {
		return err
	}
	l.d.state, l.d.saves = append([]byte(nil), data...), l.d.saves+1
	return nil
}

func (l memLease) RemoveState(context.Context) error {
	l.d.mu.Lock()
	defer l.d.mu.Unlock()
	if err := l.fenced(); err != nil {
		return err
	}
	l.d.state = nil
	return nil
}

func (l memLease) RewriteAudit(context.Context, func([]byte) bool) (bool, error) {
	return false, errors.New("not needed")
}
func (l memLease) Tidy(context.Context) {}

// loseLock is what happens to the holder when another run takes the lock
// over: its lease is lost, and the new holder's generation fences it.
func (d *memDir) loseLock() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gen++
	close(d.lost)
}

func (d *memDir) Held(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.locked {
		return store.ErrLocked
	}
	return nil
}

func (d *memDir) LoadState(context.Context) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == nil {
		return nil, store.ErrNotExist
	}
	return d.state, nil
}

func (d *memDir) Audit() store.Audit { return memAudit{d} }

type memAudit struct{ d *memDir }

type memAppender struct{ d *memDir }

func (a memAppender) Append(line []byte) error {
	a.d.mu.Lock()
	defer a.d.mu.Unlock()
	if a.d.appendErr != nil {
		return a.d.appendErr
	}
	a.d.lines = append(a.d.lines, string(line))
	return nil
}
func (memAppender) Close() error { return nil }

func (a memAudit) Appender(context.Context, string) (store.Appender, error) {
	return memAppender{a.d}, nil
}

func (a memAudit) Read(_ context.Context, fn func(store.Line) bool) error {
	if len(a.d.lines) == 0 {
		return store.ErrNotExist
	}
	for _, l := range a.d.lines {
		if !fn(store.Line{Data: []byte(l), Where: func() string { return "memory" }}) {
			return nil
		}
	}
	return nil
}

func (a memAudit) ReadBackward(ctx context.Context, fn func(store.Line) bool) error {
	for i := len(a.d.lines) - 1; i >= 0; i-- {
		if !fn(store.Line{Data: []byte(a.d.lines[i]), Where: func() string { return "memory" }}) {
			return nil
		}
	}
	return nil
}

// A run over a Dir that isn't files: state, lock and audit all go through it,
// and a resume reads the state back.
func TestRunOverAnyDir(t *testing.T) {
	d := &memDir{}
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}
	opts := Options{Dir: d, Params: map[string]string{"host": "db"}}
	err := (&Runner{Steps: steps(a, b), Options: opts}).Run(t.Context(), nil)
	if err == nil {
		t.Fatal("b should fail")
	}
	if d.locked {
		t.Error("the lock was not released")
	}
	var st state
	if err := json.Unmarshal(d.state, &st); err != nil || st.RunID == "" || len(st.Completed) != 1 || st.Completed[0] != "a" {
		t.Fatalf("state %s, %v", d.state, err)
	}
	first := st.RunID
	// Resume: the same run ID, a skipped, b applied.
	b.applyErr = nil
	a.applies = 0
	opts.Resume = true
	if err := (&Runner{Steps: steps(a, b), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if a.applies != 0 || !b.done {
		t.Errorf("resume: a applied %d times, b done %v", a.applies, b.done)
	}
	// The audit lines are the log: a start and an end for each invocation, with the run's ID throughout.
	starts, ends := 0, 0
	for _, l := range d.lines {
		var rec auditRecord
		if err := json.Unmarshal([]byte(l), &rec); err != nil || rec.RunID != first {
			t.Fatalf("line %q: run %q, %v", l, rec.RunID, err)
		}
		switch rec.Run {
		case "start":
			starts++
		case "end":
			ends++
		}
	}
	if starts != 2 || ends != 2 {
		t.Errorf("%d starts and %d ends in:\n%s", starts, ends, strings.Join(d.lines, "\n"))
	}
	// ChangesOf reads it through the same interface.
	ch, err := ChangesOf(t.Context(), d.Audit(), first)
	if err != nil || len(ch.Changed) != 2 {
		t.Errorf("ChangesOf = %+v, %v", ch, err)
	}
	if _, err := ChangesOf(t.Context(), (&memDir{}).Audit(), first); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("ChangesOf of an empty log: %v", err)
	}
}

func TestRunOverADirThatIsLocked(t *testing.T) {
	d := &memDir{}
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeStep{name: "a"}
	err = (&Runner{Steps: steps(a), Options: Options{Dir: d}}).Run(t.Context(), nil)
	if !errors.Is(err, ErrLocked) || a.checks != 0 {
		t.Errorf("err = %v, a checked %d times", err, a.checks)
	}
	// A dry run takes no lock and writes nothing.
	if err := (&Runner{Steps: steps(a), Options: Options{Dir: d}}).Run(t.Context(), &Env{DryRun: true}); err != nil {
		t.Errorf("dry run: %v", err)
	}
	if d.saves != 0 || len(d.lines) != 0 {
		t.Errorf("a dry run wrote %d states and %d lines", d.saves, len(d.lines))
	}
	l.Close()
}

// A run whose lock is lost stops before its next step, cancels the step it is
// in, and says why.
func TestRunStopsWhenTheLockIsLost(t *testing.T) {
	d := &memDir{}
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b"}
	lose := &loseAfter{fakeStep: a, d: d}
	err := (&Runner{Steps: []Step{lose, b}, Options: Options{Dir: d}}).Run(t.Context(), nil)
	if !errors.Is(err, ErrLockLost) {
		t.Fatalf("err = %v, want ErrLockLost", err)
	}
	if b.checks != 0 {
		t.Error("a step started after the lock was lost")
	}
	if strings.Contains(err.Error(), "context canceled") {
		t.Errorf("the cause is hidden: %v", err)
	}
	// What the failed step wrote says why, and nothing was saved after the loss.
	last := d.lines[len(d.lines)-2] // the step's line; the end line follows
	if !strings.Contains(last, "lock was lost") {
		t.Errorf("the audit line for the step: %s", last)
	}
	if d.saves != 1 { // the start of the run; nothing after the loss
		t.Errorf("%d state saves", d.saves)
	}
}

// A holder that lost the lock and tries to save is refused, and the state of
// the one that took over is left as it is.
func TestLostLeaseIsFenced(t *testing.T) {
	d := &memDir{}
	old, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.loseLock() // another run takes over
	d.mu.Lock()
	d.locked = false // the old holder's lock lapsed
	d.mu.Unlock()
	cur, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := cur.SaveState(t.Context(), []byte(`{"run_id":"new"}`)); err != nil {
		t.Fatal(err)
	}
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old"}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale save: %v, want ErrLost", err)
	}
	if err := old.RemoveState(t.Context()); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale remove: %v, want ErrLost", err)
	}
	if got, _ := d.LoadState(t.Context()); string(got) != `{"run_id":"new"}` {
		t.Errorf("state = %s", got)
	}
}

// loseAfter loses the lock when its step has applied.
type loseAfter struct {
	*fakeStep
	d *memDir
}

func (l *loseAfter) Apply(ctx context.Context, env *Env) error {
	l.fakeStep.Apply(ctx, env)
	l.d.loseLock()
	// The watcher cancels the run's context; the step fails as one that was
	// stopped does.
	<-ctx.Done()
	return ctx.Err()
}

// saveStateAt saves st as a run of the files at statePath would, holding the
// lock only while it does.
func saveStateAt(t *testing.T, statePath string, st state) error {
	t.Helper()
	l, err := store.Files(statePath, "").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return saveState(t.Context(), l, st)
}

// A history line that can't be written is said, with which one it was, as it
// happens: the lines after it may fail too.
func TestUnwritableHistoryLinesAreSaid(t *testing.T) {
	d := &memDir{appendErr: errors.New("the store isn't answering")}
	var prompt strings.Builder
	a := &fakeStep{name: "a", applyErr: errors.New("boom")}
	err := (&Runner{Steps: steps(a), Options: Options{Dir: d}}).Run(t.Context(), &Env{Prompt: &prompt})
	if err == nil {
		t.Fatal("a run with no history succeeded")
	}
	if got := prompt.String(); !strings.Contains(got, "warning: the history line for the start of the run couldn't be written: the store isn't answering") {
		t.Errorf("prompt:\n%s", got)
	}
	// And a step's line, once the start has been written.
	d = &memDir{}
	prompt.Reset()
	a2 := &fakeStep{name: "a"}
	runner := &Runner{Steps: steps(a2), Options: Options{Dir: d}}
	failAfterStart := &failingAfter{memDir: d, after: 1}
	runner.Options.Dir = failAfterStart
	_ = runner.Run(t.Context(), &Env{Prompt: &prompt})
	if got := prompt.String(); !strings.Contains(got, "the history line for step a (") {
		t.Errorf("a step's line isn't named:\n%s", got)
	}
}

// failingAfter is a Dir whose appenders fail after some lines.
type failingAfter struct {
	*memDir
	after int
}

func (f *failingAfter) Audit() store.Audit { return failingAudit{f.memDir.Audit(), f} }

type failingAudit struct {
	store.Audit
	f *failingAfter
}

func (a failingAudit) Appender(ctx context.Context, run string) (store.Appender, error) {
	ap, err := a.Audit.Appender(ctx, run)
	return &limitedAppender{ap, a.f}, err
}

type limitedAppender struct {
	store.Appender
	f *failingAfter
}

func (l *limitedAppender) Append(line []byte) error {
	if l.f.after <= 0 {
		return errors.New("the store isn't answering")
	}
	l.f.after--
	return l.Appender.Append(line)
}
