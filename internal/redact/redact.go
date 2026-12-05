// Package redact keeps secrets out of text that is shown: command output,
// response bodies and errors.
package redact

import (
	"cmp"
	"encoding/json/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Forms returns each secret as a program or server may echo it back: as is, and
// escaped for JSON (also with \/ for /), Go strings and URLs. Each form has
// control characters removed, as Text removes them from the text before
// matching. The longest come first, so a secret that contains another is
// replaced whole.
func Forms(secrets []string) []string {
	var forms []string
	add := func(f string) {
		if f = StripControl(f); f != "" {
			forms = append(forms, f)
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add(s)
		add(strings.Trim(strconv.Quote(s), `"`))
		add(url.QueryEscape(s))
		add(url.PathEscape(s))
		if j, err := json.Marshal(s); err == nil { // fails on invalid UTF-8
			js := string(j[1 : len(j)-1])
			add(js)
			add(strings.ReplaceAll(js, "/", `\/`))
		}
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	slices.SortStableFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return forms
}

// Text removes terminal control characters other than newline and tab
// first, so that removing them can't put a secret back together, then
// replaces every form (from Forms) with [redacted].
func Text(s string, forms []string) string {
	s = StripControl(s)
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, "[redacted]")
	}
	return s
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
