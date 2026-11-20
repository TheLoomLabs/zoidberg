package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// Doc says which directory the step makes, for docs.
func (s *dirStep) Doc() string { return "directory: " + s.path }

// Doc says which file the step writes and, when WithMode sets it, its
// mode, for docs; never its content.
func (s *FileStep) Doc() string {
	if s.mode != 0 {
		return fmt.Sprintf("file: %s, mode %04o", s.path, s.mode)
	}
	return "file: " + s.path
}

// Doc says what the step removes, for docs.
func (s *absentStep) Doc() string { return "removes: " + s.path }

// Describe says that the directory would be created.
func (s *dirStep) Describe(context.Context, *engine.Env) (string, error) {
	return "create directory " + s.path, nil
}

// Describe says what would be removed.
func (s *absentStep) Describe(context.Context, *engine.Env) (string, error) {
	info, err := os.Lstat(s.path)
	if err != nil {
		return "", err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return "remove symbolic link " + s.path, nil
	case info.IsDir():
		n := 0
		err := filepath.WalkDir(s.path, func(_ string, _ fs.DirEntry, err error) error {
			n++
			return err
		})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("remove directory %s and the %s in it", s.path, count(n-1, "entry", "entries")), nil
	default:
		return fmt.Sprintf("remove file %s (%s)", s.path, count(int(info.Size()), "byte", "bytes")), nil
	}
}

// Describe says how the file would change: a diff of its content when the
// file will be readable by everyone and is text, else only that its content
// would change; and a change of mode.
//
// Content is shown only when it can't be a secret the file keeps from other
// users: when the file, before and after, lets everyone read it. A file
// whose mode lets only some users read it, such as one made with
// WithMode(0o600), a new one under a umask such as 027, or a 0600 file
// about to be made 0644, shows that it changes, not its content.
func (s *FileStep) Describe(context.Context, *engine.Env) (string, error) {
	path, err := resolve(s.path)
	if err != nil {
		return "", err
	}
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	mode := s.mode
	var have fs.FileMode
	if !exists && mode == 0 {
		if mask, ok := umask(); ok {
			mode = 0o644 &^ mask // as Apply creates it
		}
	}
	if exists {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		have = info.Mode().Perm()
		if mode == 0 {
			mode = have
		}
	}

	var out []string
	switch {
	case !exists:
		out = append(out, fmt.Sprintf("create %s (%s)", s.path, count(lineCount(s.content), "line", "lines")))
	case !bytes.Equal(old, s.content):
		out = append(out, "change "+s.path)
	}
	if exists && s.mode != 0 && !sameMode(runtime.GOOS, have, s.mode) {
		out = append(out, fmt.Sprintf("mode %04o -> %04o", have, s.mode))
	}
	if exists && bytes.Equal(old, s.content) {
		return strings.Join(out, "\n"), nil
	}
	switch {
	case mode == 0:
		out = append(out, "content not shown: the new file's mode isn't known; WithMode sets it")
	case exists && have&0o004 == 0:
		// The old content is shown too, as removed lines.
		out = append(out, fmt.Sprintf("content not shown: mode %04o doesn't let everyone read it", have))
	case mode&0o004 == 0:
		out = append(out, fmt.Sprintf("content not shown: mode %04o doesn't let everyone read it", mode))
	case !isText(old) || !isText(s.content):
		out = append(out, fmt.Sprintf("content not shown: not text (%s -> %s)", count(len(old), "byte", "bytes"), count(len(s.content), "byte", "bytes")))
	default:
		out = append(out, diff(string(old), string(s.content))...)
	}
	return strings.Join(out, "\n"), nil
}

func isText(b []byte) bool { return utf8.Valid(b) && !bytes.ContainsRune(b, 0) }

func lineCount(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte("\n"))
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// maxDiffCells bounds the work of comparing two texts: the lines that
// differ, from the first to the last, multiplied.
const maxDiffCells = 4_000_000

// diff returns a unified diff of old and new, without file headers, with two
// lines of context around each change. A last line without a newline is
// marked.
func diff(old, new string) []string {
	a, b := splitLines(old), splitLines(new)
	// Lines the same at both ends need no comparing.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	am, bm := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if (len(am)+1)*(len(bm)+1) > maxDiffCells {
		return []string{fmt.Sprintf("content not shown: too many changed lines to compare (%d -> %d)", len(a), len(b))}
	}
	// lcs[i][j] is the length of the longest common subsequence of am[i:]
	// and bm[j:].
	lcs := make([][]int, len(am)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(bm)+1)
	}
	for i := len(am) - 1; i >= 0; i-- {
		for j := len(bm) - 1; j >= 0; j-- {
			if am[i] == bm[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type op struct {
		kind byte // ' ', '-' or '+'
		line string
	}
	var ops []op
	for _, l := range a[:pre] {
		ops = append(ops, op{' ', l})
	}
	i, j := 0, 0
	for i < len(am) || j < len(bm) {
		switch {
		case i < len(am) && j < len(bm) && am[i] == bm[j]:
			ops = append(ops, op{' ', am[i]})
			i, j = i+1, j+1
		// On a tie, removals come first, as in diff -u.
		case i < len(am) && (j == len(bm) || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, op{'-', am[i]})
			i++
		default:
			ops = append(ops, op{'+', bm[j]})
			j++
		}
	}
	for _, l := range a[len(a)-suf:] {
		ops = append(ops, op{' ', l})
	}

	// Hunks: changes with up to two lines of context, merged when close.
	const around = 2 // lines of context
	var out []string
	for k := 0; k < len(ops); {
		if ops[k].kind == ' ' {
			k++
			continue
		}
		start := max(k-around, 0)
		end := k
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			next := end
			for next < len(ops) && ops[next].kind == ' ' {
				next++
			}
			if next == len(ops) || next-end > 2*around {
				end = min(end+around, len(ops))
				break
			}
			end = next
		}
		oldStart, newStart := 1, 1
		for _, o := range ops[:start] {
			if o.kind != '+' {
				oldStart++
			}
			if o.kind != '-' {
				newStart++
			}
		}
		oldLen, newLen := 0, 0
		for _, o := range ops[start:end] {
			if o.kind != '+' {
				oldLen++
			}
			if o.kind != '-' {
				newLen++
			}
		}
		// An empty side starts at the line before, as in diff -u.
		if oldLen == 0 {
			oldStart--
		}
		if newLen == 0 {
			newStart--
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldLen, newStart, newLen))
		for _, o := range ops[start:end] {
			out = append(out, string(o.kind)+o.line)
		}
		k = end
	}
	return out
}

// splitLines splits text into lines without their newlines; a last line
// without one is marked, so adding a newline at the end shows as a change.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		if s, ok := strings.CutSuffix(l, "\n"); ok {
			lines[i] = s
		} else {
			lines[i] = l + "  [no newline at end]"
		}
	}
	return lines
}
