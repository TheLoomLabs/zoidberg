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

// dir is one action's objects, under base ("prefix/key/").
type dir struct {
	s    *s3Store
	key  string
	base string
}

func (d *dir) String() string { return "s3://" + d.s.bucket + "/" + d.base }

// lockRecord is what the lock object says.
type lockRecord struct {
	Who     string    `json:"who"`
	Token   string    `json:"token"`
	Since   time.Time `json:"since"`
	Expires time.Time `json:"expires"`
}

func (r lockRecord) String() string {
	return fmt.Sprintf("%s, since %s", r.Who, r.Since.Local().Format(time.DateTime))
}

func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// grace is how long past its expiry a lease is still respected, for a holder
// whose renewal is a little late, and for clocks a little apart.
func (s *s3Store) grace() time.Duration { return min(s.ttl/4, 30*time.Second) }

func (d *dir) lockKey() string  { return d.base + "lock" }
func (d *dir) stateKey() string { return d.base + "state.json" }

func (d *dir) readLock(ctx context.Context) (rec lockRecord, etag string, err error) {
	data, etag, err := d.s.get(ctx, d.lockKey())
	if err != nil {
		return rec, "", err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, etag, fmt.Errorf("the lock %s is unreadable (%v); unlock it if nobody holds it", d, err)
	}
	return rec, etag, nil
}

func (d *dir) writeLock(ctx context.Context, rec lockRecord, etag string, create bool) (string, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	return d.s.put(ctx, d.lockKey(), data, etag, create)
}

func (d *dir) heldBy(rec lockRecord) error {
	return fmt.Errorf("%w: %s holds %s until %s", store.ErrLocked, rec, d, rec.Expires.Local().Format(time.TimeOnly))
}

// Lock takes the lease: it creates the lock object, or takes over one that
// lapsed. Only one of any number of runs can win either write.
func (d *dir) Lock(ctx context.Context) (store.Lease, error) {
	s := d.s
	rec := lockRecord{Who: s.who, Token: token(), Since: time.Now().UTC()}
	for range 5 {
		rec.Expires = time.Now().UTC().Add(s.ttl)
		etag, err := d.writeLock(ctx, rec, "", true)
		if err == nil {
			return d.acquired(ctx, rec, etag, false)
		}
		if !isConflict(err) {
			return nil, fmt.Errorf("lock %s: %w", d, err)
		}
		cur, curETag, err := d.readLock(ctx)
		if errors.Is(err, store.ErrNotExist) {
			continue // let go just now
		}
		if err != nil {
			return nil, err
		}
		if time.Now().Before(cur.Expires.Add(s.grace())) {
			return nil, d.heldBy(cur)
		}
		// The holder stopped renewing: take over, if no one else just did.
		rec.Expires = time.Now().UTC().Add(s.ttl)
		etag, err = d.writeLock(ctx, rec, curETag, false)
		if err == nil {
			return d.acquired(ctx, rec, etag, true)
		}
		if !isConflict(err) {
			return nil, fmt.Errorf("lock %s: %w", d, err)
		}
	}
	return nil, fmt.Errorf("%w: %s is being taken by others at this moment", store.ErrLocked, d)
}

// Held says whether a lease that hasn't lapsed is on the Dir.
func (d *dir) Held(ctx context.Context) error {
	rec, _, err := d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if time.Now().Before(rec.Expires.Add(d.s.grace())) {
		return d.heldBy(rec)
	}
	return nil
}

// The state object is a line that says which lease wrote it, then the state.
// A lease that takes the lock over writes it again under its own name, which
// changes the object's version even when the state is the same, and that
// is what refuses the old holder's writes.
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
	return unwrapState(obj)
}

// acquired starts the lease's renewals. It first notes the version of the
// state: its writes are conditional on it. After a takeover it writes the
// state again, which changes its version, so a holder that is only slow can no
// longer write over this one.
func (d *dir) acquired(ctx context.Context, rec lockRecord, etag string, tookOver bool) (store.Lease, error) {
	l := &lease{d: d, token: rec.Token, rec: rec, etag: etag, lost: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{}), validUntil: rec.Expires}
	var err error
	if tookOver {
		var obj, data []byte
		obj, l.stateETag, err = d.s.get(ctx, d.stateKey())
		switch {
		case errors.Is(err, store.ErrNotExist):
			l.stateETag, err = "", nil
		case err == nil:
			if data, err = unwrapState(obj); err == nil {
				l.stateETag, err = d.s.put(ctx, d.stateKey(), wrapState(rec.Token, data), l.stateETag, false)
			}
		}
	} else {
		l.stateETag, err = d.s.head(ctx, d.stateKey())
	}
	if err != nil {
		d.s.del(context.WithoutCancel(ctx), d.lockKey(), etag)
		return nil, fmt.Errorf("lock %s: %w", d, err)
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

	lostOnce, closeOnce, stopOnce sync.Once

	mu         sync.Mutex // guards rec, etag and validUntil: the renewals
	rec        lockRecord
	etag       string // of the lock object
	validUntil time.Time

	smu       sync.Mutex // guards stateETag, so a slow write doesn't hold up a renewal
	stateETag string     // of the state, "" when there is none
}

func (l *lease) Lost() <-chan struct{} { return l.lost }

// lose notes that the lock is lost: the run stops, and nothing more is written.
func (l *lease) lose() { l.lostOnce.Do(func() { close(l.lost) }) }

func (l *lease) check() error {
	select {
	case <-l.lost:
		return store.ErrLost
	default:
		return nil
	}
}

// renewLoop extends the lease every Renew. A renewal refused means someone
// else holds the lock; renewals that can't reach the store leave the lease
// to lapse, which is when it is lost.
func (l *lease) renewLoop() {
	defer close(l.done)
	t := time.NewTicker(l.d.s.renew)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
		}
		l.mu.Lock()
		rec, etag := l.rec, l.etag
		l.mu.Unlock()
		rec.Expires = time.Now().UTC().Add(l.d.s.ttl)
		ctx, cancel := context.WithTimeout(context.Background(), l.d.s.ttl)
		newETag, err := l.d.writeLock(ctx, rec, etag, false)
		cancel()
		switch {
		case err == nil:
			l.mu.Lock()
			l.rec, l.etag, l.validUntil = rec, newETag, rec.Expires
			l.mu.Unlock()
		case isConflict(err):
			l.lose()
			return
		default:
			l.mu.Lock()
			lapsed := time.Now().After(l.validUntil)
			l.mu.Unlock()
			if lapsed {
				l.lose()
				return
			}
		}
	}
}

// stopRenewing ends the renewals, which a holder that is asleep doesn't make
// either.
func (l *lease) stopRenewing() {
	l.stopOnce.Do(func() { close(l.stop) })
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
		if l.check() == nil {
			l.mu.Lock()
			etag := l.etag
			l.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			l.d.s.del(ctx, l.d.lockKey(), etag)
		}
	})
	return nil
}

// SaveState writes the state if no one has written it since this lease last
// did: a lease whose lock was taken over finds the state changed.
func (l *lease) SaveState(ctx context.Context, data []byte) error {
	if err := l.check(); err != nil {
		return err
	}
	l.smu.Lock()
	defer l.smu.Unlock()
	etag, err := l.d.s.put(ctx, l.d.stateKey(), wrapState(l.token, data), l.stateETag, l.stateETag == "")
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

func (l *lease) RemoveState(ctx context.Context) error {
	if err := l.check(); err != nil {
		return err
	}
	l.smu.Lock()
	defer l.smu.Unlock()
	if l.stateETag == "" {
		return nil
	}
	err := l.d.s.del(ctx, l.d.stateKey(), l.stateETag)
	if isConflict(err) {
		l.lose()
		return store.ErrLost
	}
	if err != nil && !isNotFound(err) {
		return err
	}
	l.stateETag = ""
	return nil
}

// Tidy does nothing: a bucket has no directories to leave behind.
func (l *lease) Tidy(context.Context) {}
