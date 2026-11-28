// Package docrows reads the tables of the reference pages, so tests can hold
// a page to the code it describes: a table has a row for everything the code
// has, and nothing the code doesn't. It is for those tests only.
package docrows

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// Rows returns the rows of the first table under the heading (its exact text,
// at any level) in the Markdown file, without the header and its rule. A row
// is its cells, trimmed, with the backticks of a code span taken off. It fails
// the test when the file, the heading or the table isn't there.
func Rows(t testing.TB, file, heading string) [][]string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := parse(string(b), heading)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return rows
}

func parse(doc, heading string) ([][]string, error) {
	lines := strings.Split(doc, "\n")
	fenced := false
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(l, "#") && strings.TrimSpace(strings.TrimLeft(l, "#")) == heading {
			at = i
			break
		}
	}
	if at < 0 {
		return nil, errNoHeading(heading)
	}
	var rows [][]string
	started := false
	for _, l := range lines[at+1:] {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "|"):
			started = true
			rows = append(rows, cells(l))
		case started:
			// The table ended. Drop its header and the rule under it.
			if len(rows) < 2 {
				return nil, errNoTable(heading)
			}
			return rows[2:], nil
		case strings.HasPrefix(l, "#"):
			return nil, errNoTable(heading)
		}
	}
	if started && len(rows) >= 2 {
		return rows[2:], nil
	}
	return nil, errNoTable(heading)
}

type errNoHeading string

func (e errNoHeading) Error() string { return "no heading \"" + string(e) + "\"" }

type errNoTable string

func (e errNoTable) Error() string { return "no table under the heading \"" + string(e) + "\"" }

func cells(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	var res []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '`':
			inCode = !inCode
			cur.WriteByte(c)
		case c == '\\' && i+1 < len(line) && line[i+1] == '|':
			cur.WriteByte('|')
			i++
		case c == '|' && !inCode:
			res = append(res, clean(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(res, clean(cur.String()))
}

func clean(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '`' && s[len(s)-1] == '`' && strings.Count(s, "`") == 2 {
		s = s[1 : len(s)-1]
	}
	return s
}

// Column returns the n'th cell (from 0) of every row.
func Column(rows [][]string, n int) []string {
	var res []string
	for _, r := range rows {
		if n < len(r) {
			res = append(res, r[n])
		}
	}
	return res
}

// Compare fails the test for each name the code has and the page lacks, and
// each the page has and the code lacks. what says what the names are, such as
// "exit code" or "field of a target".
func Compare(t testing.TB, page, what string, inCode, onPage []string) {
	t.Helper()
	for _, n := range inCode {
		if !slices.Contains(onPage, n) {
			t.Errorf("%s has no row for the %s %q, which the code has", page, what, n)
		}
	}
	for _, n := range onPage {
		if !slices.Contains(inCode, n) {
			t.Errorf("%s has a row for the %s %q, which the code doesn't have", page, what, n)
		}
	}
	seen := map[string]bool{}
	for _, n := range onPage {
		if seen[n] {
			t.Errorf("%s has two rows for the %s %q", page, what, n)
		}
		seen[n] = true
	}
}

// Block returns the lines of the first fenced code block with the given
// language (the text after the opening fence) under the heading, up to the
// next heading. It fails the test when there is none.
func Block(t testing.TB, file, heading, lang string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	at := -1
	fenced := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(l, "#") && strings.TrimSpace(strings.TrimLeft(l, "#")) == heading {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatalf("%s: no heading %q", file, heading)
	}
	var block []string
	in := false
	for _, l := range lines[at+1:] {
		switch {
		case !in && strings.TrimSpace(l) == "```"+lang:
			in = true
		case in && strings.HasPrefix(strings.TrimSpace(l), "```"):
			return block
		case in:
			block = append(block, l)
		case strings.HasPrefix(l, "#"):
			t.Fatalf("%s: no %s block under %q", file, lang, heading)
		}
	}
	t.Fatalf("%s: no %s block under %q", file, lang, heading)
	return nil
}
