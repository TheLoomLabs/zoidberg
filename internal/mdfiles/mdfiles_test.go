package mdfiles

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func write(t *testing.T, root, name string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A file git doesn't track, ignored or not, isn't listed; a file it tracks
// is, in a folder or not.
func TestTrackedSkipsUntrackedFiles(t *testing.T) {
	root := t.TempDir()
	git(t, root, "init", "-q")
	for _, f := range []string{"README.md", "SECURITY.md", "docs/a.md", "docs/guides/b.md", "docs/notes.txt", "other/c.md", "NOTES.md", "skills/x/SKILL.md", "skills/x/references/r.md", "skills/x/run.sh"} {
		write(t, root, f)
	}
	git(t, root, "add", ".")
	write(t, root, "docs/untracked.md")
	write(t, root, "docs/local.md")
	if err := os.WriteFile(filepath.Join(root, ".git", "info", "exclude"), []byte("/docs/local.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Tracked(root)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"README.md", "SECURITY.md", "docs/a.md", "docs/guides/b.md", "skills/x/SKILL.md", "skills/x/references/r.md"}; !slices.Equal(got, want) {
		t.Errorf("Tracked = %q, want %q", got, want)
	}
}

// Without git's help every Markdown file counts.
func TestTrackedOutsideARepository(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	for _, f := range []string{"README.md", "docs/a.md", "docs/x/b.md", "docs/c.txt", "skills/s/SKILL.md"} {
		write(t, root, f)
	}
	got, err := Tracked(root)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"README.md", "docs/a.md", "docs/x/b.md", "skills/s/SKILL.md"}; !slices.Equal(got, want) {
		t.Errorf("Tracked = %q, want %q", got, want)
	}
}
