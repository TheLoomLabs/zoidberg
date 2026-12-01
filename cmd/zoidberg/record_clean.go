package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// minLearned is the shortest secret value that is also replaced where it is
// typed bare, on a line no pattern found it in: a short one such as "root"
// would change commands that are not secrets.
const minLearned = 6

// secretNames gives each secret value found in a recording a variable name,
// the same name for the same value on every line. The values are kept in memory
// only, for as long as the recording is being made.
type secretNames struct {
	byValue map[string]string
	taken   map[string]bool
	order   []string // values, in the order they were found
}

func newSecretNames() *secretNames {
	return &secretNames{byValue: map[string]string{}, taken: map[string]bool{}}
}

// name is the variable for value: base for the first value, base_2, base_3
// for other values of the same kind.
func (n *secretNames) name(base, value string) string {
	if got, ok := n.byValue[value]; ok {
		return got
	}
	got := base
	for i := 2; n.taken[got]; i++ {
		got = fmt.Sprintf("%s_%d", base, i)
	}
	n.taken[got] = true
	n.byValue[value] = got
	n.order = append(n.order, value)
	return got
}

// quoteAt says which quote the text is in at pos: 0 for none, ' or ".
func quoteAt(s string, pos int) byte {
	var state byte
	for i := 0; i < pos && i < len(s); i++ {
		c := s[i]
		switch state {
		case 0:
			switch c {
			case '\\':
				i++
			case '\'', '"':
				state = c
			}
		case '\'':
			if c == '\'' {
				state = 0
			}
		case '"':
			switch c {
			case '\\':
				i++
			case '"':
				state = 0
			}
		}
	}
	return state
}

// varRef is the text that reads the variable name where the text has quote
// state q: it is always one word, whatever the quotes around it.
func varRef(q byte, name string) string {
	switch q {
	case '"':
		return "${" + name + "}"
	case '\'':
		return `'"${` + name + `}"'`
	}
	return `"${` + name + `}"`
}

// secretMatch is where a pattern finds a secret in a line: the value's span,
// and the variable name it would be given.
type secretMatch struct {
	start, end int
	value      string
	base       string
	assign     bool // a literal set to a variable: NAME=value
}

// findSecret is the first secret in l that a pattern finds and a recording can
// replace, or nil.
func findSecret(l string) *secretMatch {
	for _, p := range secretPatterns {
		v := p.re.SubexpIndex("v")
		for _, m := range p.re.FindAllStringSubmatchIndex(l, -1) {
			if p.kind == "password given with -p" && portMapRE.MatchString(l[m[0]:m[1]]) {
				continue
			}
			start, end := m[0], m[1]
			if v > 0 && m[2*v] >= 0 {
				start, end = m[2*v], m[2*v+1]
			}
			got := &secretMatch{start: start, end: end, value: l[start:end]}
			if p.base != "" {
				got.base = p.base
				return got
			}
			switch p.kind {
			case "private key":
				got.base = "PRIVATE_KEY"
			case "cloud access key":
				got.base = "ACCESS_KEY"
			case "token":
				got.base = "TOKEN"
			case "password in a URL":
				got.base = "URL_PASSWORD"
			case "authorization header":
				got.base = "AUTH_TOKEN"
			case "password given with -p":
				got.base = "PASSWORD"
				got.value = strings.Trim(got.value, `'"`)
			case "password or token as a flag":
				f := p.re.SubexpIndex("f")
				got.base = strings.ToUpper(strings.ReplaceAll(l[m[2*f]:m[2*f+1]], "-", "_"))
			case "password or token in a quoted pair":
				got.base = "PASSWORD"
			default:
				n := p.re.SubexpIndex("n")
				got.base = l[m[2*n]:m[2*n+1]]
				got.assign = true
			}
			return got
		}
	}
	return nil
}

// credentialOnlyRE is a line that only sets one variable.
var credentialOnlyRE = regexp.MustCompile(`^\s*(?:export\s+|readonly\s+|declare\s+(?:-\w+\s+)*)?[A-Za-z_]\w*=\S*\s*$`)

// cleaned is a recorded line with its secrets replaced by variables.
type cleaned struct {
	Text string
	// Names are the variables the replacements read, in order.
	Names []string
	// CredentialOnly says the line only set a credential: it is not a step.
	CredentialOnly bool
	// Unsafe says a pattern still finds a secret in the cleaned text, so the
	// text must not be shown or written.
	Unsafe bool
}

// clean replaces the secrets in a line by variables. A value is replaced by
// the same variable on every line (see learn).
func (n *secretNames) clean(line string) cleaned {
	out := cleaned{Text: line}
	for range 64 {
		m := findSecret(out.Text)
		if m == nil {
			break
		}
		name := n.name(m.base, m.value)
		ref := varRef(quoteAt(out.Text, m.start), name)
		out.Text = out.Text[:m.start] + ref + out.Text[m.end:]
		out.Names = append(out.Names, name)
	}
	if findSecret(out.Text) != nil {
		out.Unsafe = true
	}
	// A line that only sets a variable to a secret (export TOKEN=ghp_...) is not
	// a step: the run reads the variable from its environment.
	if len(out.Names) > 0 && credentialOnlyRE.MatchString(line) {
		out.CredentialOnly = true
	}
	return out
}

// learn replaces, in text, every secret value found anywhere in the recording
// that is typed bare (the same value on another line, or in a place no pattern
// looks, such as curl -u admin:value). Only values of minLearned characters or
// more are replaced, longest first.
func (n *secretNames) learn(text string) (string, []string) {
	values := slices.DeleteFunc(slices.Clone(n.order), func(v string) bool { return len(v) < minLearned })
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	var names []string
	for _, v := range values {
		for from := 0; ; {
			i := strings.Index(text[from:], v)
			if i < 0 {
				break
			}
			i += from
			name := n.byValue[v]
			ref := varRef(quoteAt(text, i), name)
			text = text[:i] + ref + text[i+len(v):]
			names = append(names, name)
			from = i + len(ref)
		}
	}
	return text, names
}
