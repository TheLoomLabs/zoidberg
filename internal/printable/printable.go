// Package printable makes stored text safe to print to a terminal: an
// error from a remote server, say, can hold escape sequences that move the
// cursor, change colours or set the window title, and text from a file can
// hold characters that print as nothing, or reorder what is around them.
package printable

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Line returns s with every control character shown as an escape, such as
// \x1b for ESC and \n for a newline, so it prints as one line. So is every
// character that prints as nothing or changes how the text around it reads:
// the zero-width and bidirectional controls, such as \u200b and \u202e, the
// other Unicode format characters, and the line and paragraph separators. The
// zero-width joiner and non-joiner stay: emoji and several scripts need them.
func Line(s string) string { return clean(s, false) }

// Text is Line, but keeps newlines and tabs, for text of several lines.
func Text(s string) string { return clean(s, true) }

func clean(s string, multiline bool) string {
	if !needsCleaning(s, multiline) {
		return s
	}
	var b strings.Builder
	for i, r := range s {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(s[i:], "�"):
			fmt.Fprintf(&b, `\x%02x`, s[i]) // a byte that isn't UTF-8
		case multiline && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r < 0xa0:
			fmt.Fprintf(&b, `\u%04x`, r) // C1 controls, such as CSI
		case invisible(r):
			if r > 0xffff {
				fmt.Fprintf(&b, `\U%08x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// invisible reports whether r is a format character (Unicode category Cf,
// which holds the zero-width and bidirectional controls and the byte order
// mark), or a line or paragraph separator, other than the two joiners.
func invisible(r rune) bool {
	// The joiners, U+200C and U+200D, are ordinary text in Persian, Indic
	// scripts and emoji sequences, and can't reorder what is around them.
	if r == '\u200c' || r == '\u200d' {
		return false
	}
	return r >= 0xad && (unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029')
}

func needsCleaning(s string, multiline bool) bool {
	for i, r := range s {
		if r < 0x20 && !(multiline && (r == '\n' || r == '\t')) || r == 0x7f || r >= 0x80 && r < 0xa0 || invisible(r) ||
			r == utf8.RuneError && !strings.HasPrefix(s[i:], "�") {
			return true
		}
	}
	return false
}
