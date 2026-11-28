// Package mdfiles lists the Markdown files the documentation tests check.
// It is for those tests only.
package mdfiles

import (
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
)

// Tracked returns README.md and the Markdown files under docs in the git
// repository at root, as slash paths from root, in the order git lists them.
// Only files git tracks count: a note someone keeps in docs/ and doesn't
// commit isn't documentation and must not fail the tests. Outside a git
// repository (a source archive) it returns every such file on disk.
func Tracked(root string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--", "README.md", "docs")
	cmd.Dir = root
	if out, err := cmd.Output(); err == nil {
		var files []string
		for f := range strings.SplitSeq(string(out), "\x00") {
			if f == "README.md" || strings.HasPrefix(f, "docs/") && strings.HasSuffix(f, ".md") {
				files = append(files, f)
			}
		}
		return files, nil
	}
	files := []string{"README.md"}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	})
	return files, err
}
