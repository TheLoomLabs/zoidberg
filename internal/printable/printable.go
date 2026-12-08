// Package printable makes stored text safe to print to a terminal: an
// error from a remote server, say, can hold escape sequences that move the
// cursor, change colours or set the window title, and text from a file can
// hold characters that print as nothing, or reorder what is around them.
package printable

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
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

// JSON makes encoded JSON safe to print: every character that Line and Text show as an escape, which is
// every one that prints as nothing or reorders the text around it, and DEL and the C1 controls, is written
// as \uXXXX (two of them, a surrogate pair, above U+FFFF). A consumer that decodes the JSON gets the same
// string; one that prints it as it is sees the escape. The joiners stay, as in Line. JSON can hold such a
// character only inside a string, so nothing of the syntax changes. b must be valid JSON as an encoder writes it.
func JSON(b []byte) []byte {
	if !jsonNeedsEscape(b) {
		return b
	}
	out := make([]byte, 0, len(b)+32)
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		switch {
		case jsonEscaped(r): // not UTF-8 is RuneError, which isn't one: left as the encoder wrote it
			if r > 0xffff {
				hi, lo := utf16.EncodeRune(r)
				out = fmt.Appendf(out, `\u%04x\u%04x`, hi, lo)
			} else {
				out = fmt.Appendf(out, `\u%04x`, r)
			}
		default:
			out = append(out, b[i:i+n]...)
		}
		i += n
	}
	return out
}

// jsonEscaped is a character that JSON gets written as an escape: the ones Line escapes, but for the
// controls below U+0020, which JSON strings never hold raw.
func jsonEscaped(r rune) bool { return r == 0x7f || r >= 0x80 && r < 0xa0 || invisible(r) }

func jsonNeedsEscape(b []byte) bool {
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if jsonEscaped(r) {
			return true
		}
		i += n
	}
	return false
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
