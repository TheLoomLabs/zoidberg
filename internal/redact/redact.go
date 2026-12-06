// Package redact keeps secrets out of text that is shown: command output,
// response bodies and errors.
package redact

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

// Forms returns each secret as a program or server may echo it back: as is, and
// escaped for JSON (also with \/ for /, with every non-ASCII character as a \u
// escape as Python writes it, and with & < > as Go writes them, in either case of hex), Go strings and URLs (also with the hex of a
// percent escape in lower case), and each of these in lower and in upper case,
// as a server that normalises what it echoes shows it. Each form has control
// characters removed, as Text removes them from the text before matching. The
// longest come first, so a secret that contains another is replaced whole.
func Forms(secrets []string) []string {
	var forms []string
	add := func(f string) {
		if f = StripControl(f); f != "" {
			forms = append(forms, f)
		}
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for _, s := range []string{secret, strings.ToLower(secret), strings.ToUpper(secret)} {
			add(s)
			add(strings.Trim(strconv.Quote(s), `"`))
			for _, esc := range []string{url.QueryEscape(s), url.PathEscape(s)} {
				add(esc)
				add(percentHex.ReplaceAllStringFunc(esc, strings.ToLower))
			}
			if j, err := json.Marshal(s); err == nil { // fails on invalid UTF-8
				js := string(j[1 : len(j)-1])
				add(js)
				add(strings.ReplaceAll(js, "/", `\/`))
				// As the JSON writers of other languages escape: every non-ASCII character
				// (Python's default), and & < > and U+2028 and U+2029 (Go's default).
				for _, upper := range []bool{false, true} {
					for _, mode := range []int{escASCII, escHTML, escASCII | escHTML} {
						a := escapeJSON(js, upper, mode)
						add(a)
						add(strings.ReplaceAll(a, "/", `\/`))
					}
				}
			}
		}
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	slices.SortStableFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return forms
}

// percentHex is a percent escape, such as %C3.
var percentHex = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// What escapeJSON escapes besides what JSON requires.
const (
	escASCII = 1 << iota // every non-ASCII character, a surrogate pair above U+FFFF
	escHTML              // & < > and the line and paragraph separators, as Go's encoding/json does
)

// escapeJSON is the inside of a JSON string with the characters mode says as \u escapes, in
// lower or upper case hex.
func escapeJSON(js string, upperHex bool, mode int) string {
	format := `\u%04x`
	if upperHex {
		format = `\u%04X`
	}
	var b strings.Builder
	for _, r := range js {
		switch {
		case mode&escHTML != 0 && (r == '&' || r == '<' || r == '>' || r == '\u2028' || r == '\u2029'):
			fmt.Fprintf(&b, format, r)
		case r < 0x80 || mode&escASCII == 0:
			b.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, format, hi)
			fmt.Fprintf(&b, format, lo)
		default:
			fmt.Fprintf(&b, format, r)
		}
	}
	return b.String()
}

// Text removes terminal control characters other than newline and tab
// first, so that removing them can't put a secret back together, then
// replaces what the forms (from Forms) cover with [redacted]: every byte that any
// occurrence of any form covers, also where occurrences overlap or touch, and each run of
// covered bytes is one [redacted]. So a secret that ends where a longer token starts can't
// leave the token's tail showing, and a short secret can't match inside a [redacted].
//
// Output that holds no form, nearly all of it, costs one pass over the text; only output that
// holds one pays for finding where each form is.
func Text(s string, forms []string) string {
	s = StripControl(s)
	if len(forms) == 0 || replacerFor(forms).Replace(s) == s {
		return s
	}
	covered := make([]bool, len(s))
	for _, f := range forms {
		for from := 0; ; {
			i := strings.Index(s[from:], f)
			if i < 0 {
				break
			}
			i += from
			for k := i; k < i+len(f); k++ {
				covered[k] = true
			}
			from = i + 1 // occurrences may overlap: aa in aaa
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if !covered[i] {
			b.WriteByte(s[i])
			continue
		}
		b.WriteString("[redacted]")
		for i+1 < len(s) && covered[i+1] {
			i++
		}
	}
	return b.String()
}

// replacers keeps the replacer made for each list of forms, which Text uses to tell whether a form
// is in the text at all: the same list is used for every write of a run's output, and making one
// for a list of hundreds of forms costs more than a write.
var replacers struct {
	sync.Mutex
	byForms map[string]*strings.Replacer
	forms   int // the forms in all of them
}

// maxCachedForms bounds the forms replacers keeps, which is what its memory grows with (about 550
// bytes a form: 1000 secrets are some 30000 forms and 16 MB, so this keeps up to some 55 MB): when a
// list would go over it, the cache starts again, and a list that is over it alone is not kept.
const maxCachedForms = 100000

func replacerFor(forms []string) *strings.Replacer {
	key := strings.Join(forms, "\x00") // a form has no control characters but newline and tab
	replacers.Lock()
	defer replacers.Unlock()
	if r, ok := replacers.byForms[key]; ok {
		return r
	}
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, "[redacted]")
	}
	r := strings.NewReplacer(pairs...)
	if len(forms) > maxCachedForms {
		return r
	}
	if replacers.byForms == nil || replacers.forms+len(forms) > maxCachedForms {
		replacers.byForms = map[string]*strings.Replacer{}
		replacers.forms = 0
	}
	replacers.byForms[key] = r
	replacers.forms += len(forms)
	return r
}

// TextCut is Text for text that was cut off at the end, such as output
// kept only up to a limit: a secret the cut went through is no longer whole,
// so when cut is true, the start of a form at the very end is replaced by
// [redacted] too.
func TextCut(s string, forms []string, cut bool) string {
	s = Text(s, forms)
	if !cut {
		return s
	}
	for _, f := range forms { // longest first, so the longest start is taken
		for n := len(f) - 1; n > 0; n-- {
			if strings.HasSuffix(s, f[:n]) {
				return s[:len(s)-n] + "[redacted]"
			}
		}
	}
	return s
}

// Output is what may be shown of a command's output that was kept up to max bytes: redacted,
// and when it reached max, cut there, maybe through a secret, so the start of a form at the
// very end is taken out too and the text says it was cut.
func Output(b []byte, forms []string, max int) string {
	if len(b) < max {
		return Text(string(b), forms)
	}
	return TextCut(string(b), forms, true) + "\n[output cut at 1 MiB]\n"
}

// StripControl removes terminal control characters other than newline and
// tab.
func StripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}
