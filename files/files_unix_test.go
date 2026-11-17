//go:build unix

package files

import (
	"context"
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
	s := &fileStep{name: "conf", path: path, content: []byte("new\n")}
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
func applyAs(s *fileStep, info os.FileInfo) error {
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
