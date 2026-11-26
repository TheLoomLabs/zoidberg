package s3store

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/store"
)

func (d *dir) Audit() store.Audit { return audit{d} }

type audit struct{ d *dir }

func (a audit) root() string { return a.d.base + "audit/" }

// safe keeps a run ID fit for an object name.
func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() == 40 {
			break
		}
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Appender starts an object of its own, named for the day, the time and the
// run, so objects of different invocations sort in the order they started
// and never meet. Each line is kept by writing the whole object again, which
// is small: the lines of one invocation.
func (a audit) Appender(ctx context.Context, runID string) (store.Appender, error) {
	t := time.Now().UTC()
	key := fmt.Sprintf("%s%s/%s-%s-%s.jsonl", a.root(), t.Format("2006/01/02"), t.Format("150405.000000000"), safe(runID), token()[:6])
	// A run that is stopped by a signal still writes its last lines, but
	// not for long: see Append.
	return &appender{s: a.d.s, key: key, run: ctx, ctx: context.WithoutCancel(ctx)}, nil
}

// How long a line may take to be written: a minute, which is long for a few
// kilobytes, and a few seconds once the store has shown it isn't answering, the
// run has lost its lock, or the run was stopped, so that a tool whose store
// froze ends soon after the run does, not a minute for each line it has left.
var (
	appendTimeout = time.Minute
	failedTimeout = 3 * time.Second
)

type appender struct {
	s   *s3Store
	key string
	run context.Context // the run's: cancelled by a signal
	ctx context.Context // the same, which a signal doesn't cancel
	buf []byte
}

func (ap *appender) Append(line []byte) error {
	ap.buf = append(append(ap.buf, line...), '\n')
	timeout := appendTimeout
	if ap.s.failing.Load() || ap.run.Err() != nil {
		timeout = ap.s.shortWait()
	}
	// The request isn't cancelled by the run's context, which a signal cancels,
	// since a stopped run still says how it ended; but it is given only a few
	// seconds more from the moment of the signal, so Ctrl-C ends the tool soon
	// whatever the store does, even for a line that was already waiting.
	ctx, cancel := context.WithCancel(ap.ctx)
	defer cancel()
	deadline := time.Now().Add(timeout)
	timer := time.AfterFunc(timeout, cancel)
	defer timer.Stop()
	cut := make(chan struct{})
	stop := context.AfterFunc(ap.run, func() {
		defer close(cut)
		timer.Reset(max(min(ap.s.shortWait(), time.Until(deadline)), 0))
	})
	defer func() {
		if !stop() { // the signal came: let what it started finish, so nothing of this write outlives it
			<-cut
		}
	}()
	_, err := ap.s.put(ctx, ap.key, ap.buf, "", false)
	switch {
	case err != nil && ctx.Err() != nil:
		ap.s.failing.Store(true) // the store didn't answer: the lines after this one needn't wait for it
	case err == nil:
		ap.s.cutoff.Store(0)
		ap.s.failing.Store(false) // it did: a program that goes on using the store gets its minute again
	}
	return err
}

func (ap *appender) Close() error { return nil }

// lines calls fn with the lines of one object, first to last or last to first.
func lines(data []byte, where string, reverse bool, fn func(store.Line) bool) bool {
	var all [][]byte
	for l := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(l)) > 0 {
			all = append(all, append([]byte(nil), bytes.TrimRight(l, "\r")...))
		}
	}
	if reverse {
		slices.Reverse(all)
	}
	for _, l := range all {
		if !fn(store.Line{Data: l, Where: func() string { return where }}) {
			return false
		}
	}
	return true
}

func (a audit) where(key string) string { return "s3://" + a.d.s.bucket + "/" + key }

// Read reads every object in the order of their names, which is the order
// the invocations started in.
func (a audit) Read(ctx context.Context, fn func(store.Line) bool) error {
	var keys []string
	if err := a.d.s.objects(ctx, a.root(), func(key, _ string) bool { keys = append(keys, key); return true }); err != nil {
		return err
	}
	if len(keys) == 0 {
		return store.ErrNotExist
	}
	for _, key := range keys {
		data, _, err := a.d.s.get(ctx, key)
		if err == store.ErrNotExist {
			continue // cleaned since it was listed
		}
		if err != nil {
			return err
		}
		if !lines(data, a.where(key), false, fn) {
			return nil
		}
	}
	return nil
}

// ReadBackward reads the newest day first, and no more days than it must.
func (a audit) ReadBackward(ctx context.Context, fn func(store.Line) bool) error {
	found := false
	stopped := false
	var days func(prefix string, depth int) error
	days = func(prefix string, depth int) error {
		if depth == 3 { // a day: its objects, newest last
			var keys []string
			if err := a.d.s.objects(ctx, prefix, func(key, _ string) bool { keys = append(keys, key); return true }); err != nil {
				return err
			}
			for _, key := range slices.Backward(keys) {
				data, _, err := a.d.s.get(ctx, key)
				if err == store.ErrNotExist {
					continue
				}
				if err != nil {
					return err
				}
				found = true
				if !lines(data, a.where(key), true, fn) {
					stopped = true
					return nil
				}
			}
			return nil
		}
		subs, err := a.d.s.prefixes(ctx, prefix)
		if err != nil {
			return err
		}
		for _, p := range slices.Backward(subs) {
			if err := days(p, depth+1); err != nil || stopped {
				return err
			}
		}
		return nil
	}
	if err := days(a.root(), 0); err != nil {
		return err
	}
	if !found {
		return store.ErrNotExist
	}
	return nil
}

// RewriteAudit drops lines from the objects that hold them. An object is
// written by one invocation, which isn't running while the lock is held, so
// each is changed or deleted on the version that was read, and a line
// appended meanwhile, which is in an object of its own, is never touched.
func (l *lease) RewriteAudit(ctx context.Context, keep func([]byte) bool) (left bool, err error) {
	if err := l.verify(ctx); err != nil {
		return false, err
	}
	a := audit{l.d}
	type obj struct{ key, etag string }
	var objs []obj
	if err := l.d.s.objects(ctx, a.root(), func(key, etag string) bool { objs = append(objs, obj{key, etag}); return true }); err != nil {
		return false, err
	}
	for _, o := range objs {
		if err := l.check(); err != nil {
			return left, err
		}
		data, etag, err := l.d.s.get(ctx, o.key)
		if err == store.ErrNotExist {
			continue
		}
		if err != nil {
			return left, err
		}
		var out bytes.Buffer
		dropped := false
		for _, line := range bytes.Split(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if keep(bytes.TrimRight(line, "\r")) {
				out.Write(line)
				out.WriteByte('\n')
			} else {
				dropped = true
			}
		}
		switch {
		case !dropped:
			left = true
		case out.Len() == 0:
			err = l.d.s.del(ctx, o.key, etag)
		default:
			left = true
			_, err = l.d.s.put(ctx, o.key, out.Bytes(), etag, false)
		}
		if isConflict(err) {
			return left, fmt.Errorf("%s changed while it was cleaned; try again", o.key)
		}
		if err != nil {
			return left, err
		}
	}
	return left, nil
}
