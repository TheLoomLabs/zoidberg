// Package docsnippets only has tests: they check that the Go code the
// README and the writing guide show is code from this repository, which the
// build compiles and the tests run.
package docsnippets

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// docs are the documents whose Go blocks must be repository code, and the
// least number of Go blocks each has, so a moved file can't pass by being
// empty.
var docs = map[string]int{
	"../../README.md":                 8,
	"../../docs/writing-processes.md": 10,
}

// TestSnippets checks that the documents' code is real: every Go snippet
// must be lines of a .go file in this repository, give or take the same
// leading tabs on every line; and a shell script shown whole (from its #!
// line) must be a .sh file of this repository.
func TestSnippets(t *testing.T) {
	var sources [][]string
	var scripts []string
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != "../.." && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir // .git, .worktrees
		}
		if strings.HasSuffix(path, ".go") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sources = append(sources, strings.Split(string(b), "\n"))
		}
		if strings.HasSuffix(path, ".sh") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scripts = append(scripts, string(b))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for doc, least := range docs {
		text, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		var goBlocks int
		for _, b := range fenced(string(text)) {
			switch {
			case b.lang == "go":
				goBlocks++
				if !foundIn(b.lines, sources) {
					t.Errorf("%s:%d: this Go snippet is not code from the repository:\n%s", doc, b.line, strings.Join(b.lines, "\n"))
				}
			case b.lang == "sh" && len(b.lines) > 0 && strings.HasPrefix(b.lines[0], "#!"):
				if !slices.Contains(scripts, strings.Join(b.lines, "\n")+"\n") {
					t.Errorf("%s:%d: this script is not a .sh file of the repository", doc, b.line)
				}
			}
		}
		if goBlocks < least {
			t.Errorf("%s has %d Go snippets, want at least %d; is it still the same document?", doc, goBlocks, least)
		}
	}
}

// block is a fenced code block: its language, the guide line it starts on,
// and its lines without the fence's indentation.
type block struct {
	lang  string
	line  int
	lines []string
}

func fenced(doc string) []block {
	var blocks []block
	var cur *block
	var indent string
	for i, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		switch {
		case cur == nil && strings.HasPrefix(trimmed, "```") && len(trimmed) > 3:
			indent = line[:len(line)-len(trimmed)]
			cur = &block{lang: trimmed[3:], line: i + 1}
		case cur != nil && trimmed == "```":
			blocks = append(blocks, *cur)
			cur = nil
		case cur != nil:
			cur.lines = append(cur.lines, strings.TrimPrefix(line, indent))
		}
	}
	return blocks
}

// foundIn reports whether snippet is consecutive lines of one of sources,
// each with the same prefix of tabs.
func foundIn(snippet []string, sources [][]string) bool {
	for _, src := range sources {
		for start := range src {
			prefix, ok := strings.CutSuffix(src[start], snippet[0])
			if !ok || strings.Trim(prefix, "\t") != "" || start+len(snippet) > len(src) {
				continue
			}
			match := true
			for k, line := range snippet {
				have := src[start+k]
				if line == "" {
					match = strings.TrimSpace(have) == ""
				} else {
					match = have == prefix+line
				}
				if !match {
					break
				}
			}
			if match {
				return true
			}
		}
	}
	return false
}

func TestFoundIn(t *testing.T) {
	src := [][]string{{"func f() {", "\tif x {", "\t\treturn", "\t}", "", "}"}}
	for _, tc := range []struct {
		snippet []string
		found   bool
	}{
		{[]string{"if x {", "\treturn", "}"}, true},       // dedented by one tab
		{[]string{"func f() {", "\tif x {"}, true},        // as in the file
		{[]string{"if x {", "return", "}"}, false},        // inner indentation lost
		{[]string{"\t\tif x {"}, false},                   // tabs may be dropped, not added
		{[]string{"x {"}, false},                          // starts mid-line
		{[]string{"\treturn", "}", "", "}", "x"}, false},  // runs past the end
		{[]string{"func f() {", "", "\t\treturn"}, false}, // a blank line only matches a blank one
	} {
		if got := foundIn(tc.snippet, src); got != tc.found {
			t.Errorf("%q: found %v, want %v", tc.snippet, got, tc.found)
		}
	}
}
