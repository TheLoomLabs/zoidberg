package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"unicode"
	"unicode/utf8"
)

// Limits on a runbook: a hand-written one is far below both.
const (
	maxRunbookBytes = 1 << 20
	maxRunbookSteps = 500
)

// runbookStep is one step of an imported runbook.
type runbookStep struct {
	Name string
	// Text is the step's instruction: the runbook's own text, with code
	// blocks, minus the list marker's indentation.
	Text string
	// Line is where the step starts in the runbook, counting from 1.
	Line int
}

// runbook is a parsed runbook, ready to become an action.
type runbook struct {
	// Source is the runbook's file name, for the comments in the action.
	Source string
	// Title is the first heading, or "".
	Title string
	Steps []runbookStep
}

var (
	numberedRE = regexp.MustCompile(`^( {0,2})(\d{1,9})[.)](?: +(.*))?$`)
	headingRE  = regexp.MustCompile(`^ {0,3}(#{1,6})(?: +(.*?))?(?: +#+)?\s*$`)
	fenceRE    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
)

// readRunbook reads and parses the runbook in file. It reads at most one
// byte over the size limit, so a huge or endless file is refused cheaply.
func readRunbook(file string) (*runbook, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", file)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRunbookBytes+1))
	if err != nil {
		return nil, err
	}
	rb, err := parseRunbook(filepath.Base(file), data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return rb, nil
}

// parseRunbook turns Markdown into steps. Nothing in it is run or
// evaluated: it is only split into lines and cut into pieces.
//
// The steps are the runbook's numbered list: every numbered item that is
// not indented under another item, in order, so a list restarted after a
// heading goes on with the same steps. A step is its item up to the next
// numbered item or heading, so the code blocks and nested lists after it are
// part of it. Without a numbered list, the steps are its top-level headings:
// the shallowest level used, or the next one when the document has a single
// title above all the others. A step is then the heading's text and
// everything under it, down to the next heading of that level.
// Nothing else is left out: the text before a step that no step holds, such
// as an introduction or a heading and the warning under it, is put in front
// of the next step's instruction, and the text after the last step, such as a
// rollback section, at the end of the last step's. Only the first heading is
// not repeated in a step: it is the action's title. Fenced code blocks are
// never read for items or headings.
func parseRunbook(source string, data []byte) (*runbook, error) {
	if len(data) > maxRunbookBytes {
		return nil, fmt.Errorf("the runbook is larger than %d KiB; split it into one per process", maxRunbookBytes>>10)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("the runbook has a NUL byte, so it is not text")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("the runbook is not valid UTF-8")
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("the runbook is empty")
	}
	lines := strings.Split(text, "\n")

	// Classify each line outside fenced code blocks.
	type kind int
	const (
		plain kind = iota
		item
		heading
	)
	kinds := make([]kind, len(lines))
	levels := make([]int, len(lines)) // heading level
	var fence string                  // the open fence's marker, or ""
	for i, l := range lines {
		if fence != "" {
			if m := fenceRE.FindStringSubmatch(l); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(l) == m[1] {
				fence = ""
			}
			continue
		}
		probe := l
		if m := numberedRE.FindStringSubmatch(l); m != nil {
			kinds[i] = item
			probe = m[3] // an item may open a code block on its own line
		} else if m := headingRE.FindStringSubmatch(l); m != nil {
			kinds[i], levels[i] = heading, len(m[1])
		}
		if m := fenceRE.FindStringSubmatch(probe); m != nil {
			fence = m[1]
		}
	}

	rb := &runbook{Source: source}
	titleLine := -1 // the first heading, which names the action
	for i, k := range kinds {
		if k == heading {
			titleLine = i
			rb.Title = cleanInline(headingRE.FindStringSubmatch(lines[i])[2])
			break
		}
	}

	var starts []int // first line of each step
	var ends []int   // one past its last line
	if slices.Contains(kinds, item) {
		for i, k := range kinds {
			if k == item {
				starts = append(starts, i)
			}
		}
		for n, s := range starts {
			end := len(lines)
			if n+1 < len(starts) {
				end = starts[n+1]
			}
			for j := s + 1; j < end; j++ {
				if kinds[j] == heading {
					end = j
					break
				}
			}
			ends = append(ends, end)
		}
	} else {
		var hs []int
		for i, k := range kinds {
			if k == heading {
				hs = append(hs, i)
			}
		}
		if len(hs) == 0 {
			return nil, errors.New("no steps found: write the steps as a numbered list (1. ...), or as headings (## ...)")
		}
		level := 7
		for _, h := range hs {
			level = min(level, levels[h])
		}
		if level == 1 && countLevel(hs, levels, 2) > 0 {
			level = 2 // level 1 holds titles and sections, such as an appendix
		} else if countLevel(hs, levels, level) == 1 && len(hs) > 1 && levels[hs[0]] == level {
			level = nextLevel(hs, levels, level) // a single title above the steps
		}
		for n, h := range hs {
			if levels[h] != level {
				continue
			}
			end := len(lines)
			for _, g := range hs[n+1:] {
				if levels[g] <= level {
					end = g
					break
				}
			}
			starts = append(starts, h)
			ends = append(ends, end)
		}
	}
	if len(starts) > maxRunbookSteps {
		return nil, fmt.Errorf("the runbook has %d steps; at most %d are imported, so split it into one runbook per process", len(starts), maxRunbookSteps)
	}

	// Nothing is left out: the lines before a step that no step holds (an
	// introduction, a heading, a warning) go in front of its instruction, and
	// those after the last step (a rollback section) go at the end of it.
	around := func(from, to int) string {
		var out []string
		for i := from; i < to; i++ {
			if i != titleLine {
				out = append(out, lines[i])
			}
		}
		return trimBlank(out)
	}
	seen := map[string]bool{}
	prevEnd := 0
	for n, s := range starts {
		var step runbookStep
		step.Line = s + 1
		var own string
		if kinds[s] == item {
			own = itemText(lines[s:ends[n]])
		} else {
			title := headingRE.FindStringSubmatch(lines[s])[2]
			own = trimBlank(append([]string{title}, lines[s+1:ends[n]]...))
		}
		step.Name = uniqueName(stepName(own, n+1), seen)
		parts := []string{around(prevEnd, s), own}
		if n == len(starts)-1 {
			parts = append(parts, around(ends[n], len(lines)))
		}
		parts = slices.DeleteFunc(parts, func(p string) bool { return p == "" })
		step.Text = strings.Join(parts, "\n\n")
		prevEnd = ends[n]
		rb.Steps = append(rb.Steps, step)
	}
	return rb, nil
}

func countLevel(hs, levels []int, level int) int {
	n := 0
	for _, h := range hs {
		if levels[h] == level {
			n++
		}
	}
	return n
}

// nextLevel is the shallowest heading level deeper than below.
func nextLevel(hs, levels []int, below int) int {
	next := 7
	for _, h := range hs {
		if levels[h] > below {
			next = min(next, levels[h])
		}
	}
	return next
}

// itemText is a numbered item's text without its marker; the lines after the
// first lose the indentation the marker gave them.
func itemText(lines []string) string {
	m := numberedRE.FindStringSubmatch(lines[0])
	marker := len(lines[0]) - len(m[3])
	if m[3] == "" {
		marker = len(lines[0]) + 1
	}
	out := []string{m[3]}
	for _, l := range lines[1:] {
		// Remove up to the marker's width of leading spaces.
		n := 0
		for n < marker && n < len(l) && l[n] == ' ' {
			n++
		}
		out = append(out, l[n:])
	}
	return trimBlank(out)
}

// trimBlank joins lines, without blank lines at either end or trailing
// spaces.
func trimBlank(lines []string) string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Join(lines, "\n")
}

var (
	linkRE  = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	boxRE   = regexp.MustCompile(`^\[[ xX]\]\s+`)
	wordsRE = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)
)

// cleanInline is a line of Markdown as plain words: links, code spans,
// emphasis and a leading checkbox are reduced to their text.
func cleanInline(s string) string {
	s = boxRE.ReplaceAllString(strings.TrimSpace(s), "")
	s = linkRE.ReplaceAllString(s, "$1")
	s = strings.NewReplacer("`", "", "*", "", "_", " ", "<", " ", ">", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// stepName is a short name from the step's first line of text: its first
// four words, lower-case, joined by hyphens. A step with no such words, such
// as one that is only a code block, is called step-N, N being its position.
// The name follows the text, not the number, so adding a step above doesn't
// rename the others.
func stepName(text string, n int) string {
	first := ""
	for l := range strings.SplitSeq(text, "\n") {
		if fenceRE.MatchString(l) {
			break
		}
		if strings.TrimSpace(l) != "" {
			first = l
			break
		}
	}
	words := wordsRE.FindAllString(strings.ToLower(cleanInline(first)), -1)
	name := ""
	for _, w := range words[:min(len(words), 4)] {
		if name != "" {
			name += "-"
		}
		name += w
	}
	if r := []rune(name); len(r) > 32 {
		name = string(r[:32])
	}
	name = strings.TrimRight(name, "-")
	if name == "" {
		return "step-" + strconv.Itoa(n)
	}
	return name
}

// uniqueName adds -2, -3 and so on to a name already used.
func uniqueName(name string, seen map[string]bool) string {
	got := name
	for i := 2; seen[got]; i++ {
		got = name + "-" + strconv.Itoa(i)
	}
	seen[got] = true
	return got
}

// goString is s as Go source: a raw string when that reads as the text does,
// else one quoted line per line of text.
func goString(s string) string {
	raw := !strings.Contains(s, "`")
	// A line that starts with the marker would be read as an action's.
	for l := range strings.SplitSeq(s, "\n") {
		if strings.HasPrefix(l, marker) {
			raw = false
		}
	}
	for _, r := range s {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			raw = false
		}
	}
	if raw {
		return "`" + s + "`"
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if i < len(lines)-1 {
			l += "\n"
		}
		lines[i] = strconv.Quote(l)
	}
	return strings.Join(lines, " +\n")
}

// comment is s as the text of a one-line Go comment.
func comment(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

var runbookTmpl = template.Must(template.New("runbook").Funcs(template.FuncMap{
	"str": goString, "q": strconv.Quote, "comment": comment,
}).Parse(`package main

import (
	"` + modulePath + `/cli"
	"` + modulePath + `/engine"
)

` + marker + `{{.System}} {{.Resource}} {{.Name}}

// {{.Func}} is the {{.System}} {{.Resource}} {{.Name}} action, imported from
// the runbook {{comment .Runbook.Source}}: one manual step for each step of it,
// each showing the runbook's text. The run shows an instruction and waits for
// the operator to say it's done. Replace a manual step with a real one when
// you can automate it.
func {{.Func}}() cli.Action {
	return cli.Action{
		Name:  "{{.Name}}",
		Short: {{if .Runbook.Title}}{{q .Runbook.Title}}{{else}}"TODO: say what this action does"{{end}},
		Steps: []engine.Step{
		{{- range .Runbook.Steps}}
			// {{comment $.Runbook.Source}}, line {{.Line}}
			&engine.Manual{
				StepName: {{q .Name}},
				Instruction: {{str .Text}},
			},
		{{- end}}
		},
	}
}
`))
