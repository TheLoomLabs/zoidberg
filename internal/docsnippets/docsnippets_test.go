// Package docsnippets only has tests: they check that the Go code the
// README and the docs show is code from this repository, which the
// build compiles and the tests run.
package docsnippets

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/mdfiles"
)

// docs are the documents whose Go blocks must be repository code, and the
// least number of Go blocks each has, so a moved file can't pass by being
// empty. A document that has a Go block and isn't here is an error too: see
// TestEveryDocumentIsChecked.
var docs = map[string]int{
	"../../README.md":                            1,
	"../../docs/getting-started.md":              1,
	"../../docs/organising-work.md":              2,
	"../../docs/guides/composing-processes.md":   1,
	"../../docs/guides/documenting-actions.md":   1,
	"../../docs/guides/executors.md":             1,
	"../../docs/guides/from-a-script.md":         2,
	"../../docs/guides/http.md":                  7,
	"../../docs/guides/linting.md":               1,
	"../../docs/guides/manual-steps.md":          1,
	"../../docs/guides/parameters-and-data.md":   2,
	"../../docs/guides/ready-made-steps.md":      1,
	"../../docs/guides/rollback.md":              1,
	"../../docs/guides/script-steps.md":          1,
	"../../docs/guides/sql.md":                   6,
	"../../docs/guides/ssh.md":                   2,
	"../../docs/guides/testing.md":               7,
	"../../docs/guides/timeouts-and-retries.md":  2,
	"../../docs/guides/writing-actions.md":       4,
	"../../skills/zoidberg/references/shapes.md": 11,
}

// docs/upgrading.md shows Go in its snippets of what to change in a tool;
// they aren't code of this repository.
var notChecked = map[string]bool{"../../docs/upgrading.md": true}

// TestEveryDocumentIsChecked finds Markdown with Go blocks that docs doesn't
// list, so a page added later can't show code nobody checks. It looks at the
// files git tracks: a local note in docs/ that isn't committed isn't checked.
func TestEveryDocumentIsChecked(t *testing.T) {
	tracked, err := mdfiles.Tracked("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range tracked {
		f := filepath.Join("../..", filepath.FromSlash(name))
		text, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, b := range fenced(string(text)) {
			if b.lang == "go" {
				n++
			}
		}
		least, listed := docs[f]
		if n > 0 && !listed && !notChecked[f] {
			t.Errorf("%s has %d Go blocks, and isn't in docs: add it, so they are checked", f, n)
		}
		if listed && n == 0 && least > 0 {
			t.Errorf("%s is in docs and has no Go block", f)
		}
	}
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
	var ticks int // the length of the fence that opened cur
	for i, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		n := len(trimmed) - len(strings.TrimLeft(trimmed, "`"))
		switch {
		case cur == nil && n >= 3:
			indent = line[:len(line)-len(trimmed)]
			cur = &block{lang: trimmed[n:], line: i + 1}
			ticks = n
		case cur != nil && n >= ticks && len(line)-len(trimmed) < len(indent)+4 && strings.TrimSpace(trimmed[n:]) == "":
			// A fence closes with at least as many backticks as opened it, and
			// shorter ones inside are text (a ````markdown block showing ```).
			// One indented four more spaces than the opener is text too (a
			// console block showing a fenced list item).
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

// The diagram the documenting-actions guide shows is the one `docs` wrote for
// examples/guide, not a copy that can drift.
func TestGuideDiagramIsFromTheExample(t *testing.T) {
	guide, err := os.ReadFile("../../docs/guides/documenting-actions.md")
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile("../../examples/guide/DOCS.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(guide), "```mermaid\n")
	if !ok {
		t.Fatal("the guide shows no diagram")
	}
	block, _, _ := strings.Cut(rest, "```")
	if !strings.Contains(string(example), "```mermaid\n"+block+"```") {
		t.Errorf("the guide's diagram is not in examples/guide/DOCS.md:\n%s", block)
	}
}

// The gallery page shows, for each process in examples/gallery, the diagram
// `docs` wrote for it, not a copy that can drift; every process has a section
// and every section has a process; and the page is linked from the README and
// the documentation index.
func TestGalleryPageHoldsEachDiagram(t *testing.T) {
	page, err := os.ReadFile("../../docs/gallery.md")
	if err != nil {
		t.Fatal(err)
	}
	// The sections, by the folder name their heading starts with.
	sections := map[string]string{}
	var heading string
	var body strings.Builder
	flush := func() {
		if heading != "" {
			sections[heading] = body.String()
		}
		body.Reset()
	}
	for _, line := range strings.Split(string(page), "\n") {
		if name, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			heading, _, _ = strings.Cut(name, ":")
			continue
		}
		body.WriteString(line + "\n")
	}
	flush()

	folders, err := os.ReadDir("../../examples/gallery")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range folders {
		if !f.IsDir() {
			continue
		}
		seen++
		name := f.Name()
		section, ok := sections[name]
		if !ok {
			t.Errorf("examples/gallery/%s has no section in docs/gallery.md: add a heading %q", name, "## "+name+": what it does")
			continue
		}
		docs, err := os.ReadFile("../../examples/gallery/" + name + "/DOCS.md")
		if err != nil {
			t.Error(err)
			continue
		}
		blocks := mermaidBlocks(string(docs))
		if len(blocks) == 0 {
			t.Errorf("examples/gallery/%s/DOCS.md has no diagram", name)
		}
		for _, b := range blocks {
			if !strings.Contains(section, "```mermaid\n"+b+"```") {
				t.Errorf("the section %s of docs/gallery.md doesn't hold the diagram of examples/gallery/%s/DOCS.md; copy this block into it:\n```mermaid\n%s```", name, name, b)
			}
		}
		for _, link := range []string{"../examples/gallery/" + name + "/README.md", "../examples/gallery/" + name + "/DOCS.md"} {
			if !strings.Contains(section, "]("+link+")") {
				t.Errorf("the section %s doesn't link %s", name, link)
			}
		}
	}
	for name := range sections {
		if _, err := os.Stat("../../examples/gallery/" + name); err != nil {
			t.Errorf("docs/gallery.md has a section %q and examples/gallery has no such folder", name)
		}
	}
	if seen == 0 {
		t.Error("examples/gallery has no process")
	}
	for _, f := range []string{"../../README.md", "../../docs/README.md"} {
		text, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), "gallery.md") {
			t.Errorf("%s doesn't link docs/gallery.md", f)
		}
	}
}

// mermaidBlocks returns the text of each mermaid block in a document.
func mermaidBlocks(doc string) []string {
	var out []string
	rest := doc
	for {
		_, after, ok := strings.Cut(rest, "```mermaid\n")
		if !ok {
			return out
		}
		block, tail, _ := strings.Cut(after, "```")
		out = append(out, block)
		rest = tail
	}
}
