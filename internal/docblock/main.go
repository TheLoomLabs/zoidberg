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
//
//	docblock tape TAPE       the commands a VHS tape types, in the same format
//
// The tape mode is not Markdown: a tape is a script for a terminal recording, and
// this mode only reuses the runner's format (a status and a command per line), so
// that a check can run what the recording types. A command is the text of the Type
// lines up to the Enter that runs it; a "# exit N" line directly above it is the
// status it exits with (otherwise 0). A tape that edits what it typed (Backspace,
// Ctrl+C, Tab, Space, a counted Enter, Env) or ends in the middle of a command is
// refused, since what is run would not be what the viewer saw.
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/mdfiles"
)

func main() {
	tape := len(os.Args) == 3 && os.Args[1] == "tape"
	if !tape && (len(os.Args) != 4 || (os.Args[1] != "text" && os.Args[1] != "cmds")) {
		fmt.Fprintln(os.Stderr, "usage: docblock text|cmds DOC NAME | docblock tape TAPE")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var out string
	if tape {
		out, err = tapeCommands(string(data))
	} else {
		out, err = render(os.Args[1], string(data), os.Args[3])
	}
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
	for i := 0; i < len(b.lines); i++ {
		l := b.lines[i]
		if c, ok := strings.CutPrefix(l, "$ "); ok {
			// A command line that ends in a backslash goes on in the next line: one command.
			for strings.HasSuffix(c, "\\") && i+1 < len(b.lines) {
				i++
				c = strings.TrimSuffix(c, "\\") + b.lines[i]
			}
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

// tapeCommands is the commands a tape types, as "<exit status><TAB><command>" lines.
func tapeCommands(tape string) (string, error) {
	var out strings.Builder
	var cur strings.Builder
	typed := false // something is typed and not yet run
	want := "0"
	wantSet := false
	for i, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		at := fmt.Sprintf("line %d", i+1)
		if line == "" {
			continue
		}
		if c, ok := strings.CutPrefix(line, "#"); ok {
			if n, ok := strings.CutPrefix(strings.TrimSpace(c), "exit "); ok {
				if typed {
					return "", fmt.Errorf("%s: an exit status comment in the middle of a command", at)
				}
				if n = strings.TrimSpace(n); n == "" || strings.Trim(n, "0123456789") != "" {
					return "", fmt.Errorf("%s: %q is not an exit status", at, n)
				}
				want, wantSet = n, true
			}
			continue
		}
		word, rest, _ := strings.Cut(line, " ")
		word, _, _ = strings.Cut(word, "@") // Type@50ms, Wait@120s
		switch word {
		case "Type":
			text, err := tapeString(rest)
			if err != nil {
				return "", fmt.Errorf("%s: %w", at, err)
			}
			cur.WriteString(text)
			typed = true
		case "Enter":
			if rest != "" {
				return "", fmt.Errorf("%s: %q: Enter runs one command, once", at, line)
			}
			if !typed {
				return "", fmt.Errorf("%s: Enter with nothing typed", at)
			}
			fmt.Fprintf(&out, "%s\t%s\n", want, cur.String())
			cur.Reset()
			typed, want, wantSet = false, "0", false
		case "Output", "Set", "Hide", "Show", "Sleep", "Wait", "Require", "Ctrl+L":
			if typed {
				return "", fmt.Errorf("%s: %s in the middle of a command", at, word)
			}
		default:
			return "", fmt.Errorf("%s: %q changes what was typed, or isn't known to this check", at, line)
		}
	}
	if typed {
		return "", errors.New("the tape ends in the middle of a command: no Enter after the last Type")
	}
	if wantSet {
		return "", errors.New("an exit status comment with no command after it")
	}
	if out.Len() == 0 {
		return "", errors.New("the tape types no command")
	}
	return out.String(), nil
}

// tapeString is the text of a Type argument: "...", '...' or `...`, with no backslash.
func tapeString(s string) (string, error) {
	if len(s) < 2 || !strings.ContainsRune("\"'`", rune(s[0])) || s[len(s)-1] != s[0] {
		return "", fmt.Errorf("Type wants a quoted text, got %q", s)
	}
	if strings.Contains(s, "\\") {
		return "", fmt.Errorf("a backslash in %s: not read the same by this check and by the tape", s)
	}
	if strings.ContainsRune(s[1:len(s)-1], rune(s[0])) {
		return "", fmt.Errorf("the quote that opens %s is inside it", s)
	}
	return s[1 : len(s)-1], nil
}
