package files

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func check(t *testing.T, s engine.Step) bool {
	t.Helper()
	done, err := s.Check(t.Context(), nil)
	if err != nil {
		t.Fatalf("%s: check: %v", s.Name(), err)
	}
	return done
}

func TestDir(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a", "b")
	s := Dir("make-dir", path)
	if s.Name() != "make-dir" {
		t.Errorf("name = %q", s.Name())
	}
	if check(t, s) {
		t.Error("check says done before the directory exists")
	}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if !check(t, s) {
		t.Error("check says not done after apply")
	}

	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Dir("d", file).Check(t.Context(), nil); err == nil {
		t.Error("a file where the directory should be: check succeeded")
	}
	if err := Dir("d", filepath.Join(file, "sub")).Apply(t.Context(), nil); err == nil {
		t.Error("apply under a file succeeded")
	}
}

func TestFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "motd")
	s := File("motd", path, "hello\n")
	if check(t, s) {
		t.Error("check says done before the file exists")
	}
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if check(t, s) {
		t.Error("check says done for other content")
	}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if !check(t, s) {
		t.Error("check says not done after apply")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("replaced file has mode %v, want its old 0600", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries, want the file alone", len(entries))
	}

	fresh := filepath.Join(dir, "fresh")
	if err := File("fresh", fresh, "x").Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(fresh); err != nil || string(b) != "x" {
		t.Errorf("new file = %q, %v", b, err)
	}

	if err := File("f", filepath.Join(dir, "missing", "f"), "x").Apply(t.Context(), nil); err == nil {
		t.Error("apply into a missing directory succeeded")
	}
}

func TestAbsent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Absent("clear-cache", dir)
	if check(t, s) {
		t.Error("check says done while the directory exists")
	}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if !check(t, s) {
		t.Error("check says not done after apply")
	}
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		return // can't make a directory whose entries can't be removed
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if err := Absent("a", locked).Apply(t.Context(), nil); err == nil {
		t.Error("apply on a directory it can't empty succeeded")
	}
}

// The steps run like any other: here with a timeout, through a Runner.
func TestRunner(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "site")
	r := &engine.Runner{Steps: []engine.Step{
		engine.Limit(Dir("site-dir", dir), engine.Limits{Timeout: 10 * time.Second}),
		File("page", filepath.Join(dir, "index.html"), "<h1>hi</h1>\n"),
		Absent("old", filepath.Join(root, "old")),
	}}
	for range 2 { // the second run finds everything done
		if err := r.Run(t.Context(), &engine.Env{}); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "index.html")); err != nil || string(b) != "<h1>hi</h1>\n" {
		t.Errorf("page = %q, %v", b, err)
	}
}

// On Windows only the read-only bit can be kept, so only it is compared;
// elsewhere the whole mode is.
func TestSameMode(t *testing.T) {
	for _, c := range []struct {
		goos       string
		have, want os.FileMode
		same       bool
	}{
		{"linux", 0o600, 0o600, true},
		{"linux", 0o644, 0o600, false},
		{"darwin", 0o640, 0o600, false},
		{"windows", 0o666, 0o600, true},  // writable, as 0600 is
		{"windows", 0o444, 0o600, false}, // read-only, 0600 isn't
		{"windows", 0o444, 0o400, true},
		{"windows", 0o666, 0o444, false},
	} {
		if got := sameMode(c.goos, c.have, c.want); got != c.same {
			t.Errorf("sameMode(%s, %v, %v) = %v, want %v", c.goos, c.have, c.want, got, c.same)
		}
	}
}
