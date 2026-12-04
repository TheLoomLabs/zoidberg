package mdfiles

import "strings"

// Block is a fenced code block: its language, the line of the document its
// fence opens on (counting from 1), and its lines without the fence's indentation.
type Block struct {
	Lang  string
	Line  int
	Lines []string
}

// Fenced returns the closed fenced code blocks of a Markdown document: the one
// reader of fences that the documents' checks share. A block that is never
// closed is not returned.
func Fenced(doc string) []Block {
	var blocks []Block
	var cur *Block
	var indent string
	var ticks int // the length of the fence that opened cur
	for i, line := range strings.Split(doc, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		n := len(trimmed) - len(strings.TrimLeft(trimmed, "`"))
		switch {
		case cur == nil && n >= 3:
			indent = line[:len(line)-len(trimmed)]
			cur = &Block{Lang: trimmed[n:], Line: i + 1}
			ticks = n
		case cur != nil && n >= ticks && len(line)-len(trimmed) < len(indent)+4 && strings.TrimSpace(trimmed[n:]) == "":
			// A fence closes with at least as many backticks as opened it, and
			// shorter ones inside are text (a ````markdown block showing ```).
			// One indented four more spaces than the opener is text too (a
			// console block showing a fenced list item).
			blocks = append(blocks, *cur)
			cur = nil
		case cur != nil:
			cur.Lines = append(cur.Lines, strings.TrimPrefix(line, indent))
		}
	}
	return blocks
}
