// Package mdfiles lists the Markdown files the documentation tests check.
// It is for those tests only.
package mdfiles

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// rootDocs are the documents at the root of the repository.
var rootDocs = map[string]bool{"README.md": true, "CONTRIBUTING.md": true, "SECURITY.md": true}

// Tracked returns the root documents (README.md, CONTRIBUTING.md,
// SECURITY.md) and the Markdown files under docs and skills in the git repository at root, as slash paths from root, in the order git lists them.
// Only files git tracks count: a note someone keeps in docs/ and doesn't
// commit isn't documentation and must not fail the tests. Outside a git
// repository (a source archive) it returns every such file on disk.
func Tracked(root string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--", "README.md", "CONTRIBUTING.md", "SECURITY.md", "docs", "skills")
	cmd.Dir = root
	if out, err := cmd.Output(); err == nil {
		var files []string
		for f := range strings.SplitSeq(string(out), "\x00") {
			if rootDocs[f] || (strings.HasPrefix(f, "docs/") || strings.HasPrefix(f, "skills/")) && strings.HasSuffix(f, ".md") {
				files = append(files, f)
			}
		}
		return files, nil
	}
	var files []string
	for _, f := range []string{"README.md", "CONTRIBUTING.md", "SECURITY.md"} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			files = append(files, f)
		}
	}
	for _, dir := range []string{"docs", "skills"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && p == filepath.Join(root, dir) {
				return fs.SkipDir // a source archive may have no such folder
			}
			if err == nil && strings.HasSuffix(p, ".md") {
				rel, _ := filepath.Rel(root, p)
				files = append(files, filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil {
			return files, err
		}
	}
	return files, nil
}
