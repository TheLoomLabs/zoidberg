package s3store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// How a lease keeps two runs apart, in numbers (TTL 2 minutes, Renew 30 s, Grace 30 s):
//
//   - The holder renews every Renew, by writing the lock object again, so the
//     server stamps it with its own time. A renewal's request ends, at the
//     latest, TTL/2 after the last one that succeeded began.
//   - The holder stops, with store.ErrLost, when its last successful renewal
//     began more than TTL/2 ago, whatever its renewals are doing, and nothing
//     it writes after that lands. It measures that on both its monotonic
//     clock and its wall clock, so a machine that slept notices too.
//   - Another run takes the lease over only when the lock object is older
//     than TTL+Grace by the server's clock (the Date of the answer, minus
//     the object's Last-Modified), so a wrong clock on any machine changes
//     nothing. The holder has stopped TTL/2+Grace before that, and Last-Modified
//     counts whole seconds, which is under a second of that.
//   - A holder that is suspended and wakes up after another took over, before
//     it notices, is refused by the state's version (see wrapState).

// dir is one action's objects, under base ("prefix/key/").
type dir struct {
	s    *s3Store
	key  string
	base string
}

func (d *dir) String() string { return "s3://" + d.s.bucket + "/" + d.base }

// lockRecord is what the lock object says. Seq changes with each renewal, so
// that the object's version does: a renewal that arrives late can't pass for
// the version a taker saw, nor a taker for the version a renewal saw.
type lockRecord struct {
	Who   string    `json:"who"`
	Token string    `json:"token"`
	Since time.Time `json:"since"`
	Seq   int       `json:"seq"`
}

func (r lockRecord) String() string {
	return fmt.Sprintf("%s, since %s", r.Who, r.Since.Local().Format(time.DateTime))
}

func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (d *dir) lockKey() string  { return d.base + "lock" }
func (d *dir) stateKey() string { return d.base + "state.json" }

// errUnreadable is a lock object that isn't a lock record: someone's edit, or
// a different tool's.
var errUnreadable = errors.New("the lock is unreadable")

// readLock reads the lock object: who holds it, its version, and how old it
// is by the server's clock.
func (d *dir) readLock(ctx context.Context) (rec lockRecord, o object, err error) {
	o, err = d.s.getObject(ctx, d.lockKey())
	if err != nil {
		return rec, o, err
	}
	if err := json.Unmarshal(o.data, &rec); err != nil {
		return rec, o, fmt.Errorf("%w: %s (%v); unlock it if nobody holds it", errUnreadable, d, err)
	}
	return rec, o, nil
}

func (d *dir) heldBy(rec lockRecord, o object) error {
	return fmt.Errorf("%w: %s holds %s, renewed %s ago", store.ErrLocked, rec, d, o.age().Round(time.Second))
}

// lapsed says whether a lock object is old enough to take over.
func (s *s3Store) lapsed(o object) bool { return o.age() > s.ttl+s.grace }

// Lock takes the lease: it creates the lock object, or takes over one that
// lapsed. Only one of any number of runs can win either write.
func (d *dir) Lock(ctx context.Context) (store.Lease, error) {
	s := d.s
	rec := lockRecord{Who: s.who, Token: token(), Since: localNow().UTC()}
	body := func() []byte { b, _ := json.Marshal(rec); return b }
	for range 5 {
		start := time.Now()
		etag, err := s.putOwn(ctx, d.lockKey(), body(), "", true)
		if err == nil {
			return d.acquired(ctx, rec, etag, start)
		}
		if !isConflict(err) {
			return nil, fmt.Errorf("lock %s: %w", d, err)
		}
		cur, o, err := d.readLock(ctx)
		if errors.Is(err, store.ErrNotExist) {
			continue // let go just now
		}
		if err != nil {
			return nil, err
		}
		if !s.lapsed(o) {
			return nil, d.heldBy(cur, o)
		}
		// The holder stopped renewing: take over, if no one else just did.
		start = time.Now()
		etag, err = s.putOwn(ctx, d.lockKey(), body(), o.etag, false)
		if err == nil {
			return d.acquired(ctx, rec, etag, start)
		}
		if !isConflict(err) {
			return nil, fmt.Errorf("lock %s: %w", d, err)
		}
	}
	return nil, fmt.Errorf("%w: %s is being taken by others at this moment", store.ErrLocked, d)
}

// Held says whether a lease that hasn't lapsed is on the Dir.
func (d *dir) Held(ctx context.Context) error {
	rec, o, err := d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !d.s.lapsed(o) {
		return d.heldBy(rec, o)
	}
	return nil
}

// The state object is a line that says which lease wrote it, then the state,
// which may be empty. A lease that takes the lock writes it again under its own
// name as soon as it has the lock, which changes the object's version even
// when the state is the same, and that is what refuses a holder that was only
// slow or asleep. The object always exists once a Dir has been locked, so there
// is no first write that a stale holder could make; removing the state writes
// it empty.
func wrapState(token string, data []byte) []byte {
	return append([]byte(`{"lease":"`+token+`"}`+"\n"), data...)
}

func unwrapState(obj []byte) ([]byte, error) {
	_, data, ok := bytes.Cut(obj, []byte("\n"))
	if !ok {
		return nil, errors.New("the state object has no lease line")
	}
	return data, nil
}

func (d *dir) LoadState(ctx context.Context) ([]byte, error) {
	obj, _, err := d.s.get(ctx, d.stateKey())
	if err != nil {
		return nil, err
	}
	data, err := unwrapState(obj)
	if err == nil && len(data) == 0 {
		return nil, store.ErrNotExist
	}
	return data, err
}

// acquired fences whoever held the lock before, then starts the renewals.
func (d *dir) acquired(ctx context.Context, rec lockRecord, etag string, start time.Time) (store.Lease, error) {
	l := &lease{d: d, token: rec.Token, rec: rec, etag: etag, lost: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	l.setDeadline(start)
	l.timer = time.AfterFunc(l.margin()-time.Since(start), l.lose)
	obj, err := d.s.getObject(ctx, d.stateKey())
	switch {
	case errors.Is(err, store.ErrNotExist):
		l.stateETag, err = d.s.putOwn(ctx, d.stateKey(), wrapState(l.token, nil), "", true)
	case err == nil:
		var data []byte
		if data, err = unwrapState(obj.data); err == nil {
			l.stateETag, err = d.s.putOwn(ctx, d.stateKey(), wrapState(l.token, data), obj.etag, false)
		}
	}
	if isConflict(err) {
		err = fmt.Errorf("%w: the state of %s changed while it was being taken", store.ErrLocked, d)
	} else if err != nil {
		err = fmt.Errorf("lock %s: %w", d, err)
	}
	if err != nil {
		l.timer.Stop()
		d.s.del(context.WithoutCancel(ctx), d.lockKey(), etag)
		return nil, err
	}
	go l.renewLoop()
	return l, nil
}

// lease is a held lock.
type lease struct {
	d     *dir
	token string // the lease's, which the lock object says while it is held
	lost  chan struct{}
	stop  chan struct{}
	done  chan struct{}
	timer *time.Timer // loses the lease when its last renewal is too old
	// ctx ends the renewal in flight when the lease is closed.
	ctx    context.Context
	cancel context.CancelFunc

	lostOnce, closeOnce, stopOnce sync.Once

	mu      sync.Mutex // guards rec, etag and the deadlines: the renewals
	rec     lockRecord
	etag    string // of the lock object
	monoEnd time.Time
	wallEnd time.Time // the same instant on the wall clock, which a sleep moves

	smu       sync.Mutex // guards stateETag, so a slow write doesn't hold up a renewal
	stateETag string     // of the state
}

func (l *lease) Lost() <-chan struct{} { return l.lost }

// margin is how long a lease is good for after a renewal began: half its TTL.
func (l *lease) margin() time.Duration { return l.d.s.ttl / 2 }

// setDeadline notes a renewal that began at start and succeeded.
func (l *lease) setDeadline(start time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.monoEnd = start.Add(l.margin())
	l.wallEnd = start.Round(0).Add(l.margin())
}

func (l *lease) deadline() (mono, wall time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.monoEnd, l.wallEnd
}

// lose notes that the lock is lost: the run stops, and nothing more is written.
// What it still says in the history it says briefly, since a lease is often
// lost because the store isn't answering.
func (l *lease) lose() {
	l.lostOnce.Do(func() {
		l.d.s.failing.Store(true)
		close(l.lost)
	})
}

// check fails with store.ErrLost when the lease is lost, or too old to trust.
func (l *lease) check() error {
	select {
	case <-l.lost:
		return store.ErrLost
	default:
	}
	mono, wall := l.deadline()
	if now := time.Now(); now.After(mono) || now.Round(0).After(wall) {
		l.lose()
		return store.ErrLost
	}
	return nil
}

// renewLoop writes the lock object again every Renew. A renewal that finds
// another holder's lock loses the lease; one that can't be done leaves
// it to run out, which the timer notices whatever the request is doing.
func (l *lease) renewLoop() {
	defer close(l.done)
	t := time.NewTicker(l.d.s.renew)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-l.lost:
			return
		case <-t.C:
		}
		start := time.Now()
		mono, _ := l.deadline()
		l.mu.Lock()
		rec, etag := l.rec, l.etag
		l.mu.Unlock()
		rec.Seq++
		ctx, cancel := context.WithDeadline(l.ctx, mono)
		body, _ := json.Marshal(rec)
		newETag, err := l.d.s.putOwn(ctx, l.d.lockKey(), body, etag, false)
		cancel()
		switch {
		case err == nil:
			l.setDeadline(start)
			l.mu.Lock()
			l.rec, l.etag = rec, newETag
			l.mu.Unlock()
			l.timer.Reset(l.margin() - time.Since(start))
		case isConflict(err), isNotFound(err): // replaced, or unlocked
			l.lose()
			return
		}
	}
}

// stopRenewing ends the renewals, which a holder that is asleep doesn't make
// either.
func (l *lease) stopRenewing() {
	l.stopOnce.Do(func() { close(l.stop); l.cancel() })
	<-l.done
}

// verify checks that the lock object is still this lease's: the renewals
// notice a lock taken over only at their next turn.
func (l *lease) verify(ctx context.Context) error {
	if err := l.check(); err != nil {
		return err
	}
	rec, _, err := l.d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) || err == nil && rec.Token != l.token {
		l.lose()
		return store.ErrLost
	}
	return err
}

// Close lets the lock go, unless it was lost, in which case it isn't ours to
// delete.
func (l *lease) Close() error {
	l.closeOnce.Do(func() {
		l.stopRenewing()
		l.timer.Stop()
		if l.check() == nil {
			l.mu.Lock()
			etag := l.etag
			l.mu.Unlock()
			// One small object: a store that takes longer than this isn't
			// answering, and the lease runs out by itself.
			wait := failedTimeout
			if l.d.s.failing.Load() {
				wait = l.d.s.shortWait() // what is left of the lines' few seconds
			}
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			if err := l.d.s.del(ctx, l.d.lockKey(), etag); err != nil && ctx.Err() != nil {
				l.d.s.failing.Store(true)
			} else if err == nil {
				l.d.s.cutoff.Store(0)
			}
		}
	})
	return nil
}

// write replaces the state with data (none, for no state) if no one has
// written it since this lease last did.
func (l *lease) write(ctx context.Context, data []byte) error {
	if err := l.check(); err != nil {
		return err
	}
	l.smu.Lock()
	defer l.smu.Unlock()
	etag, err := l.d.s.putOwn(ctx, l.d.stateKey(), wrapState(l.token, data), l.stateETag, false)
	if isConflict(err) {
		l.lose()
		return store.ErrLost
	}
	if err != nil {
		return err
	}
	l.stateETag = etag
	return nil
}

func (l *lease) SaveState(ctx context.Context, data []byte) error { return l.write(ctx, data) }

func (l *lease) RemoveState(ctx context.Context) error { return l.write(ctx, nil) }

// Tidy does nothing: a bucket has no directories to leave behind.
func (l *lease) Tidy(context.Context) {}

// Unlock writes the state again under a lease of its own, which refuses
// whatever the holder writes after this, and then deletes the lock object,
// whoever holds it: the holder loses the lease at once, or at its next renewal.
// The next Lock fences again, as it does after any takeover.
func (d *dir) Unlock(ctx context.Context) (string, error) {
	rec, o, err := d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return "", nil
	}
	if err != nil && !errors.Is(err, errUnreadable) {
		return "", err // one that can't be read is what unlock is for
	}
	// The state first, so the holder is fenced before the lock is free: a run
	// that takes the lock after the delete fences itself on a state that
	// nothing of ours changes under it.
	if st, err := d.s.getObject(ctx, d.stateKey()); err == nil {
		if data, uerr := unwrapState(st.data); uerr == nil {
			if _, err := d.s.putOwn(ctx, d.stateKey(), wrapState("unlocked-"+token(), data), st.etag, false); err != nil && !isConflict(err) {
				return "", err
			}
		}
	}
	if err := d.s.del(ctx, d.lockKey(), o.etag); err != nil && !isNotFound(err) {
		if isConflict(err) {
			return "", fmt.Errorf("%w: the lock of %s changed while it was being unlocked; look again", store.ErrLocked, d)
		}
		return "", err
	}
	if rec.Who == "" {
		return "an unreadable lock", nil
	}
	return rec.String(), nil
}
