// Command docblock prints a fenced block of a Markdown document, found by the
// marker line above it:
//
//	<!-- stranger: name -->
//
// so that a check can run the commands a document tells a newcomer to type,
// instead of a copy of them that can drift. The marker is a comment: it does not
// show in the rendered page.
//
//	docblock text DOC NAME   the block as written
//	docblock cmds DOC NAME   the commands of the block, one per line as
//	                         "<exit status the document shows><TAB><command>"
//
// For a console block the commands are its "$ " lines; an "exit status N" line
// in the output below a command is the status the document says it exits with,
// and every other command is expected to exit 0. For a block of another kind
// (sh) every non-blank line is a command.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/mdfiles"
)

func main() {
	if len(os.Args) != 4 || (os.Args[1] != "text" && os.Args[1] != "cmds") {
		fmt.Fprintln(os.Stderr, "usage: docblock text|cmds DOC NAME")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out, err := render(os.Args[1], string(data), os.Args[3])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[2], err)
		os.Exit(1)
	}
	fmt.Print(out)
}

const markerPrefix, markerSuffix = "<!-- stranger: ", " -->"

// block is a fenced block that has a marker.
type block struct {
	name, lang string
	lines      []string
}

// blocks returns the fenced blocks of doc that have a marker line directly above
// them (the fences are read by mdfiles.Fenced, as the other checks of the
// documents read them), and an error for a marker with no closed fenced block
// directly under it or a name used twice.
func blocks(doc string) ([]block, error) {
	fenced := map[int]mdfiles.Block{} // by the line the fence opens on
	for _, b := range mdfiles.Fenced(doc) {
		fenced[b.Line] = b
	}
	var found []block
	seen := map[string]bool{}
	for i, line := range strings.Split(doc, "\n") {
		name, ok := strings.CutPrefix(line, markerPrefix)
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, markerSuffix)
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			return nil, fmt.Errorf("line %d: a marker is %q name %q", i+1, markerPrefix, markerSuffix)
		}
		if seen[name] {
			return nil, fmt.Errorf("line %d: the marker %q is used twice", i+1, name)
		}
		seen[name] = true
		b, ok := fenced[i+2]
		if !ok {
			return nil, fmt.Errorf("line %d: the marker %q has no closed fenced block directly under it", i+1, name)
		}
		found = append(found, block{name: name, lang: strings.TrimSpace(b.Lang), lines: b.Lines})
	}
	return found, nil
}

// render is the block called name, as text or as commands.
func render(mode, doc, name string) (string, error) {
	all, err := blocks(doc)
	if err != nil {
		return "", err
	}
	for _, b := range all {
		if b.name != name {
			continue
		}
		if mode == "text" {
			return strings.Join(b.lines, "\n") + "\n", nil
		}
		return commands(b)
	}
	return "", fmt.Errorf("no block has the marker %q", name)
}

func commands(b block) (string, error) {
	var out strings.Builder
	if b.lang != "console" {
		// A line that ends in a backslash goes on in the next one: they are one command.
		var cur string
		for _, l := range b.lines {
			if strings.TrimSpace(l) == "" && cur == "" {
				continue
			}
			if before, ok := strings.CutSuffix(l, "\\"); ok {
				cur += before
				continue
			}
			fmt.Fprintf(&out, "0\t%s\n", cur+l)
			cur = ""
		}
		if cur != "" {
			fmt.Fprintf(&out, "0\t%s\n", cur)
		}
		return out.String(), nil
	}
	type cmd struct {
		text string
		want string
	}
	var cs []cmd
	for _, l := range b.lines {
		if c, ok := strings.CutPrefix(l, "$ "); ok {
			cs = append(cs, cmd{text: c, want: "0"})
			continue
		}
		if status, ok := strings.CutPrefix(l, "exit status "); ok && len(cs) > 0 {
			cs[len(cs)-1].want = strings.TrimSpace(status)
		}
	}
	if len(cs) == 0 {
		return "", fmt.Errorf("the block %q has no line starting with \"$ \"", b.name)
	}
	for _, c := range cs {
		fmt.Fprintf(&out, "%s\t%s\n", c.want, c.text)
	}
	return out.String(), nil
}
