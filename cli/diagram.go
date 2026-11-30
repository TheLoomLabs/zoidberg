package cli

import (
	"fmt"
	"strings"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

const (
	// maxDiagramSteps is how many steps an action may have and still be
	// drawn: a longer picture is not read in seconds, and Mermaid on GitHub
	// stops at 500 edges.
	maxDiagramSteps = 50
	// maxLabelRunes cuts a long label, so one long name can't stretch the
	// picture.
	maxLabelRunes = 80
	// maxDiagramParams is how many parameter names the first node shows.
	maxDiagramParams = 8
)

// diagram draws steps as a Mermaid flowchart, top to bottom, one node per
// step in the order they run: a rectangle for a step the run does itself, a
// parallelogram for one done by hand, a diamond for a confirmation. A step
// with limits or an undo says so on a second line, and a first node lists the
// parameters going in. It is built from the steps docs lists, so it shows
// nothing the list doesn't. It returns "" when there are no steps.
//
// Every label is quoted and every character that Mermaid or Markdown could
// read as syntax is a decimal entity, and node ids are s1, s2, ...: a step
// name can't break the picture or end the code fence. <br/> is the only
// markup written.
func diagram(steps []engine.Step, params []Param) string {
	if len(steps) == 0 {
		return ""
	}
	if len(steps) > maxDiagramSteps {
		return fmt.Sprintf("Too many steps to draw (more than %d); see the list below.\n\n", maxDiagramSteps)
	}
	var b strings.Builder
	b.WriteString("```mermaid\nflowchart TD\n")
	prev := ""
	if len(params) > 0 {
		names := make([]string, 0, maxDiagramParams+1)
		for i, prm := range params {
			if i == maxDiagramParams {
				names = append(names, fmt.Sprintf("+%d more", len(params)-maxDiagramParams))
				break
			}
			names = append(names, "--"+prm.Name)
		}
		fmt.Fprintf(&b, "    p([%s])\n", quote("parameters: "+strings.Join(names, ", ")))
		prev = "p"
	}
	runs := scopeRuns(steps)
	for i := 0; i < len(steps); i++ {
		s := steps[i]
		id := fmt.Sprintf("s%d", i+1)
		if r, ok := runs[i]; ok {
			// The steps of an action this one uses are one node, so that the picture
			// shows the outer action's own steps; the list below has them all.
			label := fmt.Sprintf("%d. %s: %s", r.first, printable.Line(r.as), printable.Line(r.path))
			if r.last > r.first {
				label = fmt.Sprintf("%d–%d. %s: %s", r.first, r.last, printable.Line(r.as), printable.Line(r.path))
			}
			lines := []string{label}
			if r.asks {
				lines = append(lines, "asks a person")
			}
			for j, l := range lines {
				lines[j] = escape(cut(l))
			}
			fmt.Fprintf(&b, "    %s[\"%s\"]\n", id, strings.Join(lines, "<br/>"))
			if prev != "" {
				fmt.Fprintf(&b, "    %s --> %s\n", prev, id)
			}
			prev = id
			i = r.last - 1
			continue
		}
		lines := []string{fmt.Sprintf("%d. %s", i+1, printable.Line(s.Name()))}
		open, shut := "[", "]"
		switch kindOf(s) {
		case byHand:
			open, shut = "[/", "/]"
			lines = append(lines, "by hand")
		case confirm:
			open, shut = "{", "}"
			lines = append(lines, "asks a person")
		}
		if l := engine.LimitsOf(s).String(); l != "" {
			lines = append(lines, strings.Split(l, "; ")...)
		}
		switch u := engine.UndoOf(s).(type) {
		case nil:
		case *engine.Manual:
			lines = append(lines, "undo: by hand")
		default:
			lines = append(lines, "undo: "+printable.Line(u.Name()))
		}
		label := make([]string, len(lines))
		for j, l := range lines {
			label[j] = escape(cut(l))
		}
		fmt.Fprintf(&b, "    %s%s\"%s\"%s\n", id, open, strings.Join(label, "<br/>"), shut)
		if prev != "" {
			fmt.Fprintf(&b, "    %s --> %s\n", prev, id)
		}
		prev = id
	}
	b.WriteString("```\n\n")
	return b.String()
}

// A scopeRun is the steps of one use of an action, which follow each other in
// a list: from step first to step last, 1-based, as, which action by its path,
// and whether a person is asked in it.
type scopeRun struct {
	first, last int
	as, path    string
	asks        bool
}

// scopeRuns finds the runs of steps of used actions in steps, by the index
// (0-based) of the first step of each.
func scopeRuns(steps []engine.Step) map[int]scopeRun {
	runs := map[int]scopeRun{}
	for i := 0; i < len(steps); i++ {
		as := engine.ScopeOf(steps[i])
		if as == "" {
			continue
		}
		path, _ := engine.ScopeProcess(steps[i])
		r := scopeRun{first: i + 1, last: i + 1, as: as, path: path}
		for j := i; j < len(steps) && engine.ScopeOf(steps[j]) == as; j++ {
			r.last = j + 1
			if k := kindOf(steps[j]); k == byHand || k == confirm {
				r.asks = true
			}
		}
		runs[i] = r
		i = r.last - 1
	}
	return runs
}

// stepKind is how a step is told apart: the list of steps and the diagram both
// ask kindOf, so one can't draw a step differently from how the other lists it.
type stepKind int

const (
	// auto is a step the run does itself.
	auto stepKind = iota
	// byHand is a manual step: a person does it.
	byHand
	// confirm is a gate: the run asks before it goes on.
	confirm
)

// kindOf says which kind s is. A step a person answers is never wrapped (Limit,
// Purpose and Undo refuse it), so the exact type is enough.
func kindOf(s engine.Step) stepKind {
	switch s.(type) {
	case *engine.Manual:
		return byHand
	case *engine.Gate:
		return confirm
	}
	return auto
}

// diagramLegend explains the pictures; docs writes it once, when any action
// has one.
const diagramLegend = "Each action starts with a diagram of its steps, in the order they run. A rectangle is a step the run does " +
	"itself, a slanted box is one a person does by hand, and a diamond is a confirmation: the run asks before it goes on. " +
	"A line `undo:` names what `--revert` runs for the step; a line with a time or a number of tries is the step's limit. " +
	"A step whose check says it is already done is skipped when the action runs, so the diagram shows the order and not what one run does."

// quote is a whole label, quoted and escaped.
func quote(s string) string { return `"` + escape(cut(printable.Line(s))) + `"` }

// cut shortens s to maxLabelRunes.
func cut(s string) string {
	r := []rune(s)
	if len(r) <= maxLabelRunes {
		return s
	}
	return string(r[:maxLabelRunes-1]) + "…"
}

// escape makes s safe inside a quoted Mermaid label that sits in a Markdown
// code fence: the characters either could read as syntax become Mermaid's
// decimal entities, and a line break (printable.Line removes them, but this
// is called on text that didn't pass it) is a space.
func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case strings.ContainsRune("\"&#%<>[]{}()|;`", r):
			fmt.Fprintf(&b, "#%d;", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
