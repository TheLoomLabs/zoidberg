package store

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Local keeps each Dir as a directory under base: state.json, its lock
// state.json.lock, and the audit log audit.jsonl, which is appended to. A
// run's lock is an flock on the lock file, so it ends with the process that
// holds it, however that ends. Locks are unix-only.
func Local(base string) Store { return localStore{base} }

type localStore struct{ base string }

func (s localStore) Dir(key string) Dir {
	dir := filepath.Join(s.base, filepath.FromSlash(key))
	return &localDir{base: s.base, key: key, dir: dir, state: filepath.Join(dir, "state.json"), audit: filepath.Join(dir, "audit.jsonl")}
}

// Files is a Dir whose state and audit log are the files at the two paths,
// which needn't share a directory name; the lock is statePath + ".lock". An
// empty path leaves that part out. It is for a program that has its own
// files, as engine.Options.StatePath and AuditPath say.
func Files(statePath, auditPath string) Dir {
	dir := filepath.Dir(statePath)
	if statePath == "" {
		dir = filepath.Dir(auditPath)
	}
	return &localDir{dir: dir, state: statePath, audit: auditPath}
}

// Keys walks base for audit logs.
func (s localStore) Keys(ctx context.Context, warn func(error)) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(s.base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == s.base {
				return fs.SkipAll // nothing kept yet
			}
			if path == s.base {
				return err
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed since it was listed, as runs clean does
			}
			// One unreadable directory hides only its own runs.
			warn(err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || d.Name() != "audit.jsonl" {
			return nil
		}
		rel, err := filepath.Rel(s.base, filepath.Dir(path))
		if err != nil {
			return err
		}
		keys = append(keys, filepath.ToSlash(rel))
		return ctx.Err()
	})
	return keys, err
}

type localDir struct {
	base, key, dir string // base and key are empty for Files
	state, audit   string
}

func (d *localDir) String() string {
	if d.state != "" {
		return d.state
	}
	return d.audit
}

func (d *localDir) Lock(context.Context) (Lease, error) {
	if d.state == "" {
		return nil, errors.New("no state file to lock")
	}
	l, err := lock(d.state + ".lock")
	if err != nil {
		return nil, err
	}
	// The lock is held, so no other run is writing: a temporary file left
	// here was left by a run that crashed mid-write (a state holds a copy of
	// that run's outputs), or by a clean that was killed.
	removeTemps(filepath.Dir(d.state), filepath.Base(d.state)+".tmp")
	if d.audit != "" {
		removeTemps(filepath.Dir(d.audit), filepath.Base(d.audit)+".tmp")
	}
	return localLease{l, d}, nil
}

// localLease is an flock, which ends with the process and so is never lost:
// nothing needs fencing.
type localLease struct {
	*os.File
	d *localDir
}

func (localLease) Lost() <-chan struct{} { return nil }

func (d *localDir) Held(context.Context) error {
	if d.state == "" {
		return nil
	}
	return lockHeld(d.state + ".lock")
}

func (d *localDir) LoadState(context.Context) ([]byte, error) {
	if d.state == "" {
		return nil, ErrNotExist
	}
	return os.ReadFile(d.state)
}

// SaveState replaces the state file atomically and durably: the contents are
// synced before the rename and the directory after it, so a crash or power
// loss leaves either the old or the new state, never a torn file, and a
// returned nil means the new state is on disk.
func (l localLease) SaveState(_ context.Context, data []byte) error {
	d := l.d
	if d.state == "" {
		return errors.New("no state file")
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.state), filepath.Base(d.state)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), d.state); err != nil {
		return err
	}
	// Sync the directory too, so the rename itself survives a power loss.
	return syncDir(filepath.Dir(d.state), "sync state dir")
}

func syncDir(path, what string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func (l localLease) RemoveState(context.Context) error {
	d := l.d
	if d.state == "" {
		return nil
	}
	if err := os.Remove(d.state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *localDir) Audit() Audit { return localAudit{d.audit} }

// RewriteAudit is the local audit log's Rewrite.
func (l localLease) RewriteAudit(ctx context.Context, keep func([]byte) bool) (bool, error) {
	return localAudit{l.d.audit}.rewrite(ctx, keep)
}

// Tidy removes the directory of a Dir with no audit log and no state left, and
// then its parents up to the action directory, when they are empty. The
// lock file goes last: a run that opens it afterwards makes a new one and
// holds that, and the directory then isn't empty to remove.
func (l localLease) Tidy(context.Context) {
	d := l.d
	if d.base == "" {
		return
	}
	for _, name := range []string{d.audit, d.state} {
		if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			return
		}
	}
	removeTemps(d.dir, "state.json.tmp") // left by a run that crashed
	os.Remove(d.state + ".lock")
	parts := strings.Split(d.key, "/")
	action := filepath.Join(append([]string{d.base}, parts[:min(3, len(parts))]...)...)
	for dir := d.dir; dir != action && strings.HasPrefix(dir, action); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break // not empty
		}
	}
}

// removeTemps removes the files in dir whose names start with prefix.
func removeTemps(dir, prefix string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

type localAudit struct{ path string }

func (a localAudit) Appender(context.Context, string) (Appender, error) {
	if a.path == "" {
		return nil, errors.New("no audit log")
	}
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if errors.Is(err, fs.ErrNotExist) && os.MkdirAll(filepath.Dir(a.path), 0o700) == nil {
		f, err = os.OpenFile(a.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	}
	if err != nil {
		return nil, err
	}
	return &localAppender{f: f, cut: endsMidLine(a.path)}, nil
}

// endsMidLine reports whether the file at path ends in the middle of a line: it isn't empty and its
// last byte isn't a newline, as a crash or a full disk leaves a line it was writing. A file that can't be read
// is taken to be whole.
func endsMidLine(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
		return false
	}
	return last[0] != '\n'
}

type localAppender struct {
	f *os.File
	// cut is set when the log ended in the middle of a line when it was opened: the first record
	// starts a line of its own, so it isn't glued to what the crash left, and lost with it.
	cut bool
}

func (a *localAppender) Append(line []byte) error {
	buf := make([]byte, 0, len(line)+2)
	if a.cut {
		buf = append(buf, '\n')
	}
	// One write, so a record is never apart from the newline before it.
	_, err := a.f.Write(append(append(buf, line...), '\n'))
	// A write that failed may have written part of the line: the next record starts a line of its own.
	a.cut = err != nil
	return err
}
func (a *localAppender) Close() error { return a.f.Close() }

func (a localAudit) Read(ctx context.Context, fn func(Line) bool) error {
	f, err := os.Open(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	n := 0
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			n++
			if data := bytes.TrimRight(line, "\r\n"); len(bytes.TrimSpace(data)) > 0 {
				if !fn(Line{Data: data, Where: func() string { return fmt.Sprintf("%s:%d", a.path, n) }}) {
					return nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// ReadBackward reads the file from its end in growing chunks.
func (a localAudit) ReadBackward(ctx context.Context, fn func(Line) bool) error {
	f, err := os.Open(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	return lastLines(f, func(data []byte, offset int64) bool {
		return fn(Line{Data: data, Where: func() string { return fmt.Sprintf("%s:%d", a.path, lineNumber(f, offset)) }})
	})
}

// lastLines calls fn with each non-empty line of f, the last line first,
// and the offset it starts at, until fn returns false. A line can be of any
// length.
func lastLines(f *os.File, fn func(line []byte, offset int64) bool) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// Most reads want a line or two: start small.
	chunk := int64(4 << 10)
	end := info.Size()
	var tail []byte // the start of the file's unread part, after its last newline
	for end > 0 {
		start := max(end-chunk, 0)
		chunk = min(2*chunk, 64<<10)
		buf := make([]byte, end-start, int(end-start)+len(tail))
		if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
			return err
		}
		buf = append(buf, tail...)
		// Every line after a newline in buf is whole.
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			if line := buf[i+1:]; len(bytes.TrimSpace(line)) > 0 && !fn(line, start+int64(i)+1) {
				return nil
			}
			buf = buf[:i]
		}
		tail = buf
		end = start
	}
	if len(bytes.TrimSpace(tail)) > 0 {
		fn(tail, 0)
	}
	return nil
}

// lineNumber is the number of the line that starts at offset in f, for a
// warning.
func lineNumber(f *os.File, offset int64) int {
	n := 1
	buf := make([]byte, 64<<10)
	for pos := int64(0); pos < offset; {
		k, err := f.ReadAt(buf[:min(int64(len(buf)), offset-pos)], pos)
		n += bytes.Count(buf[:k], []byte("\n"))
		pos += int64(k)
		if err != nil {
			break
		}
	}
	return n
}

// Rewrite replaces the log with one without the lines keep refuses, or
// removes it when no line is left, and reports whether any is. The log keeps
// its owner, group and mode.
func (a localAudit) rewrite(_ context.Context, keep func(line []byte) bool) (left bool, err error) {
	in, err := os.Open(a.path)
	if err != nil {
		return false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(a.path), filepath.Base(a.path)+".tmp*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	w := bufio.NewWriter(tmp)
	r := bufio.NewReader(in)
	for {
		line, rerr := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && keep(bytes.TrimRight(line, "\r\n")) {
			left = true
			if _, err := w.Write(line); err != nil {
				return false, err
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return false, rerr
		}
	}
	if !left {
		return false, os.Remove(a.path)
	}
	if err := w.Flush(); err != nil {
		return false, err
	}
	// The log stays its owner's and group's, so the runs that write it can
	// go on doing so whoever cleans it.
	if err := keepOwner(tmp, info); err != nil {
		return false, err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), a.path); err != nil {
		return false, err
	}
	if err := syncDir(filepath.Dir(a.path), "sync audit dir"); err != nil {
		return true, err
	}
	return true, nil
}
