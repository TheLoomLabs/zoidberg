package engine

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// memDir is a store.Dir in memory: the engine may use a Dir only through
// the interface, so a run over one shows it never touches a file of its own.
type memDir struct {
	mu     sync.Mutex
	locked bool
	state  []byte
	lines  []string
	saves  int
}

func (d *memDir) String() string { return "memory" }

func (d *memDir) Lock(context.Context) (io.Closer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.locked {
		return nil, store.ErrLocked
	}
	d.locked = true
	return closer(func() error { d.mu.Lock(); d.locked = false; d.mu.Unlock(); return nil }), nil
}

type closer func() error

func (c closer) Close() error { return c() }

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

func (d *memDir) SaveState(_ context.Context, data []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state, d.saves = append([]byte(nil), data...), d.saves+1
	return nil
}

func (d *memDir) RemoveState(context.Context) error { d.state = nil; return nil }
func (d *memDir) Audit() store.Audit                { return memAudit{d} }
func (d *memDir) Tidy(context.Context)              {}

type memAudit struct{ d *memDir }

type memAppender struct{ d *memDir }

func (a memAppender) Append(line []byte) error {
	a.d.mu.Lock()
	defer a.d.mu.Unlock()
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

func (a memAudit) Rewrite(context.Context, func([]byte) bool) (bool, error) {
	return false, errors.New("not needed")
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
