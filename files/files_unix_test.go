//go:build unix

package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// A link keeps pointing where it did, and the file it points to gets the
// content.
func TestFileThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real.conf"), filepath.Join(dir, "app.conf")
	if err := os.WriteFile(real, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.conf", link); err != nil {
		t.Fatal(err)
	}
	s := File("conf", link, "new\n")
	if check(t, s) {
		t.Error("check says done before apply")
	}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(link); err != nil || target != "real.conf" {
		t.Errorf("link = %q, %v; want it kept, pointing at real.conf", target, err)
	}
	if b, _ := os.ReadFile(real); string(b) != "new\n" {
		t.Errorf("real.conf = %q, want the new content", b)
	}
	if info, _ := os.Stat(real); info.Mode().Perm() != 0o600 {
		t.Errorf("real.conf mode = %v, want its old 0600", info.Mode().Perm())
	}
	if !check(t, s) {
		t.Error("check says not done after apply")
	}

	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink("missing", dangling); err != nil {
		t.Fatal(err)
	}
	err := File("d", dangling, "x").Apply(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Errorf("apply through a link to nothing: err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); err == nil {
		t.Error("apply created the missing file")
	}
}

// A replaced file keeps its group (and owner): here a second group the
// test's user belongs to, which needs no root.
func TestFileKeepsOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	other := -1
	for _, g := range groups {
		if uint32(g) != st.Gid {
			other = g
			break
		}
	}
	if other < 0 {
		t.Skip("the test's user is in one group only")
	}
	if err := os.Chown(path, -1, other); err != nil {
		t.Fatal(err)
	}
	if err := File("conf", path, "new\n").Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Sys().(*syscall.Stat_t); int(got.Gid) != other || got.Uid != st.Uid {
		t.Errorf("owner:group = %d:%d, want %d:%d", got.Uid, got.Gid, st.Uid, other)
	}
}

// When the owner can't be kept, Apply fails and leaves the file alone.
func TestFileOwnerNotKept(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may give a file any owner")
	}
	path := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Stands in for a file that belongs to another user.
	notMine := fakeInfo{FileInfo: old, sys: &syscall.Stat_t{Uid: 0, Gid: 0}}
	tmp := filepath.Join(filepath.Dir(path), "tmp")
	if err := os.WriteFile(tmp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err = keepOwner(tmp, notMine)
	if err == nil || !strings.Contains(err.Error(), "it belongs to root, group ") || !strings.HasSuffix(err.Error(), "; run as root") {
		t.Errorf("keepOwner for root's file, not as root: err = %v", err)
	}
	// The run's own file with a group the user isn't in: only root helps.
	mine := fakeInfo{FileInfo: old, sys: &syscall.Stat_t{Uid: uint32(os.Getuid()), Gid: foreignGroup(t)}}
	if err := keepOwner(tmp, mine); err == nil || !strings.HasSuffix(err.Error(), "; run as root") {
		t.Errorf("keepOwner for the user's own file in a foreign group: err = %v", err)
	}
	// Through Apply: the error names the file, and the file is untouched.
	s := &FileStep{name: "conf", path: path, content: []byte("new\n")}
	real, _ := filepath.EvalSymlinks(path) // the temp dir can be under a link, as on macOS
	if err := applyAs(s, notMine); err == nil || !strings.Contains(err.Error(), "keep the owner and group of "+real+": it belongs to root") {
		t.Errorf("apply: err = %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "old\n" {
		t.Errorf("file = %q after a failed apply, want it untouched", b)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 2 {
		t.Errorf("%d entries left; a temporary file stayed", len(entries))
	}
}

type fakeInfo struct {
	os.FileInfo
	sys any
}

func (f fakeInfo) Sys() any { return f.sys }

// applyAs runs s's Apply as if the file it replaces had info's owner.
func applyAs(s *FileStep, info os.FileInfo) error {
	defer func(f func(string) (os.FileInfo, error)) { statFile = f }(statFile)
	statFile = func(string) (os.FileInfo, error) { return info, nil }
	return s.Apply(context.Background(), nil)
}

// foreignGroup returns a group the test's user isn't in.
func foreignGroup(t *testing.T) uint32 {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for gid := uint32(1); gid < 1<<16; gid++ {
		if !slices.Contains(groups, int(gid)) && gid != uint32(os.Getgid()) {
			return gid
		}
	}
	t.Skip("the test's user is in every group")
	return 0
}

// withUmask runs f with the process's umask set to mask.
func withUmask(mask int, f func()) {
	old := syscall.Umask(mask)
	defer syscall.Umask(old)
	f()
}

func perm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// A new file gets 0644 less the umask, as a directory from Dir gets 0755
// less it.
func TestFileUmask(t *testing.T) {
	root := t.TempDir()
	for _, c := range []struct {
		mask      int
		file, dir os.FileMode
	}{{0o077, 0o600, 0o700}, {0o022, 0o644, 0o755}, {0o027, 0o640, 0o750}} {
		withUmask(c.mask, func() {
			dir := filepath.Join(root, fmt.Sprintf("d%03o", c.mask))
			path := filepath.Join(dir, "conf")
			if err := Dir("d", dir).Apply(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			if err := File("f", path, "x").Apply(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			if got := perm(t, path); got != c.file {
				t.Errorf("umask %03o: new file mode %v, want %v", c.mask, got, c.file)
			}
			if got := perm(t, dir); got != c.dir {
				t.Errorf("umask %03o: new directory mode %v, want %v", c.mask, got, c.dir)
			}
		})
	}
}

// WithMode sets the mode exactly, whatever the umask, on a new file and on
// one that exists, and the check holds the file to it.
func TestFileWithMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env")
	s := File("env", path, "TOKEN_REF=env:T\n").WithMode(0o600)
	withUmask(0, func() {
		if err := s.Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	})
	if got := perm(t, path); got != 0o600 {
		t.Errorf("new file mode %v with umask 0, want 0600", got)
	}
	if !check(t, s) {
		t.Error("check says not done after apply")
	}

	// Same content, wrong mode: not done until apply fixes the mode.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if check(t, s) {
		t.Error("check says done for mode 0644, want 0600")
	}
	if err := s.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got := perm(t, path); got != 0o600 || !check(t, s) {
		t.Errorf("after apply: mode %v, done %v; want 0600 and done", got, check(t, s))
	}

	// Without WithMode, a file's mode isn't the step's business.
	plain := File("env", path, "TOKEN_REF=env:T\n")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if !check(t, plain) {
		t.Error("check without a mode looked at the mode")
	}
}

// The temporary file that holds the content is never readable by more
// users than the final file: a credential isn't exposed while it's
// written.
func TestFileTempModeNeverWider(t *testing.T) {
	var seen os.FileMode
	defer func(f func(string)) { written = f }(written)
	written = func(name string) { seen = perm(t, name) }

	dir := t.TempDir()
	withUmask(0o022, func() {
		path := filepath.Join(dir, "new")
		if err := File("new", path, "PASSWORD=x\n").WithMode(0o600).Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if seen != 0o600 {
			t.Errorf("WithMode(0600): the content was written at %v", seen)
		}

		old := filepath.Join(dir, "old")
		if err := os.WriteFile(old, []byte("PASSWORD=old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := File("old", old, "PASSWORD=new\n").Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if seen != 0o600 {
			t.Errorf("replacing a 0600 file: the content was written at %v", seen)
		}

		// A group-readable file: written for the owner alone, since the
		// temporary file's group isn't the final one yet.
		shared := filepath.Join(dir, "shared")
		if err := os.WriteFile(shared, []byte("PASSWORD=old\n"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := File("shared", shared, "PASSWORD=new\n").Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if seen != 0o600 || perm(t, shared) != 0o640 {
			t.Errorf("replacing a 0640 file: written at %v, final %v; want 0600, then 0640", seen, perm(t, shared))
		}

		if err := File("plain", filepath.Join(dir, "plain"), "x").Apply(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if seen != 0o644 {
			t.Errorf("a new file without a mode: written at %v, want 0644 less umask 022", seen)
		}
	})
}

// A new file without WithMode gets 0644 less the umask: its content shows
// when that lets everyone read it.
func TestDescribeNewFileUmask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new")
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	if got := describe(t, File("new", path, "a\n")); got != "create "+path+" (1 line)\n@@ -0,0 +1,1 @@\n+a" {
		t.Errorf("umask 022: %q", got)
	}
	syscall.Umask(0o027)
	if got := describe(t, File("new", path, "a\n")); got != "create "+path+" (1 line)\ncontent not shown: mode 0640 doesn't let everyone read it" {
		t.Errorf("umask 027: %q", got)
	}
	if mask, _ := umask(); mask != 0o027 {
		t.Errorf("umask() = %04o, want 0027", mask)
	}
}
