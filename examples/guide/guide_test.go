package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guidePath is the guide this package is the worked example of.
const guidePath = "../../docs/writing-processes.md"

// TestGuideSnippets checks that the guide's code is real: every Go snippet
// must be lines of a .go file in this repository, which the build compiles
// and the tests run, give or take the same leading tabs on every line; and
// a shell script shown whole must be the file in steps/ it names.
func TestGuideSnippets(t *testing.T) {
	guide, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var sources [][]string
	err = filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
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
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	blocks := fenced(string(guide))
	var goBlocks int
	for _, b := range blocks {
		switch {
		case b.lang == "go":
			goBlocks++
			if !foundIn(b.lines, sources) {
				t.Errorf("guide line %d: this Go snippet is not code from the repository:\n%s", b.line, strings.Join(b.lines, "\n"))
			}
		case b.lang == "sh" && len(b.lines) > 0 && strings.HasPrefix(b.lines[0], "#!"):
			want, err := os.ReadFile(filepath.Join("steps", "upload.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(b.lines, "\n") + "\n"; got != string(want) {
				t.Errorf("guide line %d: the script differs from steps/upload.sh", b.line)
			}
		}
	}
	if goBlocks < 10 {
		t.Errorf("found %d Go snippets; is %s still the guide?", goBlocks, guidePath)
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
