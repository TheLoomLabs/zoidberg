package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"encoding/json/v2"
)

func lines(t *testing.T, a Audit) []string {
	t.Helper()
	var got []string
	if err := a.Read(t.Context(), func(l Line) bool { got = append(got, string(l.Data)); return true }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLocalState(t *testing.T) {
	d := Local(t.TempDir()).Dir("s/r/a/target-prod")
	if _, err := d.LoadState(t.Context()); !errors.Is(err, ErrNotExist) {
		t.Errorf("no state yet: err = %v", err)
	}
	// Saving makes the directory, owner-only.
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"one"}`)); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"two"}`)); err != nil {
		t.Fatal(err)
	}
	got, err := d.LoadState(t.Context())
	if err != nil || string(got) != `{"run_id":"two"}` {
		t.Errorf("LoadState = %q, %v", got, err)
	}
	if err := l.RemoveState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := l.RemoveState(t.Context()); err != nil {
		t.Errorf("removing no state: %v", err)
	}
	if _, err := d.LoadState(t.Context()); !errors.Is(err, ErrNotExist) {
		t.Errorf("removed state: err = %v", err)
	}
}

// Taking the lock cleans up what a run or a clean that crashed left behind.
func TestLocalLockRemovesLeftovers(t *testing.T) {
	base := t.TempDir()
	d := Local(base).Dir("s/r/a")
	dir := filepath.Join(base, "s", "r", "a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"state.json.tmp123", "audit.jsonl.tmp456", "other.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"other.tmp", "state.json.lock"}; !slices.Equal(names, want) {
		t.Errorf("left %v, want %v", names, want)
	}
}

func TestLocalAudit(t *testing.T) {
	d := Local(t.TempDir()).Dir("s/r/a")
	a := d.Audit()
	if err := a.Read(t.Context(), func(Line) bool { return true }); !errors.Is(err, ErrNotExist) {
		t.Errorf("no log yet: err = %v", err)
	}
	// Lines of any size, in order, across appenders.
	big := `{"run_id":"r1","error":"` + strings.Repeat("x", 3<<20) + `"}`
	for i, batch := range [][]string{{`{"run_id":"r1","n":1}`, big}, {`{"run_id":"r2","n":3}`}} {
		ap, err := a.Appender(t.Context(), fmt.Sprint("r", i+1))
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range batch {
			if err := ap.Append([]byte(l)); err != nil {
				t.Fatal(err)
			}
		}
		if err := ap.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got := lines(t, a); len(got) != 3 || got[1] != big || got[2] != `{"run_id":"r2","n":3}` {
		t.Errorf("Read = %d lines", len(got))
	}
	// Backward: newest first, and it stops when told to.
	var back []string
	err := a.ReadBackward(t.Context(), func(l Line) bool { back = append(back, string(l.Data)); return len(back) < 2 })
	if err != nil || len(back) != 2 || back[0] != `{"run_id":"r2","n":3}` || back[1] != big {
		t.Errorf("ReadBackward = %d lines, %v", len(back), err)
	}
	// Where names the file and the line.
	var where string
	a.ReadBackward(t.Context(), func(l Line) bool { where = l.Where(); return false })
	if !strings.HasSuffix(where, "audit.jsonl:3") {
		t.Errorf("Where = %q", where)
	}
	// Rewrite drops lines, keeps the file's mode, and removes the log when
	// nothing is left.
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	path := filepath.Join(filepath.Dir(d.(*localDir).audit), "audit.jsonl")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	left, err := l.RewriteAudit(t.Context(), func(l []byte) bool { return !bytes.Contains(l, []byte(`"r1"`)) })
	if err != nil || !left {
		t.Fatalf("Rewrite = %v, %v", left, err)
	}
	if got := lines(t, a); len(got) != 1 || got[0] != `{"run_id":"r2","n":3}` {
		t.Errorf("after Rewrite: %v", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want 0640", info.Mode().Perm())
	}
	left, err = l.RewriteAudit(t.Context(), func([]byte) bool { return false })
	if err != nil || left {
		t.Fatalf("Rewrite all = %v, %v", left, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty log is still there: %v", err)
	}
}

func TestLocalKeysAndTidy(t *testing.T) {
	base := t.TempDir()
	s := Local(base)
	for _, key := range []string{"s/r/a", "s/r/a/target-prod", "s/r/b/target-prod/host-db", "s/r/c"} {
		ap, err := s.Dir(key).Audit().Appender(t.Context(), "r")
		if err != nil {
			t.Fatal(err)
		}
		ap.Append([]byte(`{"run_id":"r"}`))
		ap.Close()
	}
	// A directory with state only is not listed.
	l, _ := s.Dir("s/r/d").Lock(t.Context())
	l.SaveState(t.Context(), []byte("{}"))
	l.Close()
	keys, err := s.Keys(t.Context(), func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	if want := []string{"s/r/a", "s/r/a/target-prod", "s/r/b/target-prod/host-db", "s/r/c"}; !slices.Equal(keys, want) {
		t.Errorf("Keys = %v, want %v", keys, want)
	}
	// A store with nothing kept lists nothing.
	if keys, err := Local(filepath.Join(base, "none")).Keys(t.Context(), func(error) {}); err != nil || len(keys) != 0 {
		t.Errorf("empty store: %v, %v", keys, err)
	}

	// Tidy leaves a Dir that still holds something, and sweeps one that
	// holds nothing, with its empty parents up to the action's directory.
	deep := s.Dir("s/r/b/target-prod/host-db")
	l, err = deep.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l.Tidy(t.Context())
	if _, err := os.Stat(filepath.Join(base, "s/r/b/target-prod/host-db")); err != nil {
		t.Errorf("Tidy removed a Dir with an audit log: %v", err)
	}
	if _, err := l.RewriteAudit(t.Context(), func([]byte) bool { return false }); err != nil {
		t.Fatal(err)
	}
	l.Tidy(t.Context())
	l.Close()
	if _, err := os.Stat(filepath.Join(base, "s/r/b/target-prod")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an emptied Dir and its parents are still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "s/r/b")); err != nil {
		t.Errorf("Tidy removed the action's own directory: %v", err)
	}
}

// Files is for a program with its own paths.
func TestFiles(t *testing.T) {
	dir := t.TempDir()
	d := Files(filepath.Join(dir, "mine.json"), filepath.Join(dir, "history.log"))
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SaveState(t.Context(), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	ap, err := d.Audit().Appender(t.Context(), "r")
	if err != nil {
		t.Fatal(err)
	}
	ap.Append([]byte(`{"run_id":"r"}`))
	ap.Close()
	for _, name := range []string{"mine.json", "mine.json.lock", "history.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
	if d.String() != filepath.Join(dir, "mine.json") {
		t.Errorf("String = %q", d)
	}
	if _, err := Files("", "").Lock(t.Context()); err == nil {
		t.Error("a Dir with no files locked")
	}
}

// Appenders of one log may be open together, as a run's and the one that
// records a refusal: no line is lost or torn.
func TestLocalAppendersTogether(t *testing.T) {
	d := Local(t.TempDir()).Dir("s/r/a")
	const writers, each = 8, 200
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			ap, err := d.Audit().Appender(t.Context(), fmt.Sprint("run", w))
			if err != nil {
				t.Error(err)
				return
			}
			defer ap.Close()
			for i := range each {
				if err := ap.Append([]byte(fmt.Sprintf(`{"run_id":"run%d","n":%d,"pad":"%s"}`, w, i, strings.Repeat("x", 500)))); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	counts := map[string]int{}
	d.Audit().Read(t.Context(), func(l Line) bool {
		var rec struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal(l.Data, &rec); err != nil {
			t.Errorf("torn line %q: %v", l.Data[:40], err)
			return false
		}
		counts[rec.RunID]++
		return true
	})
	for w := range writers {
		if counts[fmt.Sprint("run", w)] != each {
			t.Errorf("run%d has %d lines, want %d", w, counts[fmt.Sprint("run", w)], each)
		}
	}
}

// A log that a crash left in the middle of a line gets the next record on a line of its own: the half line
// stays one line, and the record isn't glued to it and lost with it.
func TestLocalAppenderStartsALineOfItsOwn(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, c := range []struct{ name, before, want string }{
		{"no log yet", "", "one\ntwo\n"},
		{"a whole log", "old\n", "old\none\ntwo\n"},
		{"a log that ends in half a line", `{"time":"2026-12-11T19:5`, "{\"time\":\"2026-12-11T19:5\none\ntwo\n"},
		{"a log that ends in a blank line", "old\n\n", "old\n\none\ntwo\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			if c.before != "" {
				if err := os.WriteFile(path, []byte(c.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ap, err := localAudit{path}.Appender(t.Context(), "run")
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range []string{"one", "two"} {
				if err := ap.Append([]byte(line)); err != nil {
					t.Fatal(err)
				}
			}
			ap.Close()
			if got := read(path); got != c.want {
				t.Errorf("the log is %q, want %q", got, c.want)
			}
		})
	}
}

// A write that failed may have left part of a line: the next record, if there is one, starts a line of its own.
func TestLocalAppenderAfterAFailedWrite(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ap := &localAppender{f: f}
	f.Close()
	if err := ap.Append([]byte("one")); err == nil {
		t.Fatal("a write to a closed file worked")
	}
	if !ap.cut {
		t.Error("after a failed write the next record doesn't start a line of its own")
	}
}
