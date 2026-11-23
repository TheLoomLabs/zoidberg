package printable

import "testing"

func TestLine(t *testing.T) {
	tests := []struct{ in, line, text string }{
		{"plain text, ünïcode ✓", "plain text, ünïcode ✓", "plain text, ünïcode ✓"},
		{"red \x1b[31malert\x1b[0m", `red \x1b[31malert\x1b[0m`, `red \x1b[31malert\x1b[0m`},
		{"title \x1b]0;pwned\x07", `title \x1b]0;pwned\x07`, `title \x1b]0;pwned\x07`},
		{"two\nlines\tand tab", `two\nlines\tand tab`, "two\nlines\tand tab"},
		{"cr\roverwrite", `cr\x0doverwrite`, `cr\x0doverwrite`},
		{"del\x7f", `del\x7f`, `del\x7f`},
		{"c1 \u009b31m", `c1 \u009b31m`, `c1 \u009b31m`},
		{"bad \xff byte", `bad \xff byte`, `bad \xff byte`},
		{"kept �", "kept �", "kept �"},
		{"zero\u200bwidth", `zero\u200bwidth`, `zero\u200bwidth`},
		{"gnp\u202etxt.exe", `gnp\u202etxt.exe`, `gnp\u202etxt.exe`},
		{"isolate \u2066x\u2069", `isolate \u2066x\u2069`, `isolate \u2066x\u2069`},
		{"\ufeffbom, soft\u00adhyphen, join\u2060er", `\ufeffbom, soft\u00adhyphen, join\u2060er`, `\ufeffbom, soft\u00adhyphen, join\u2060er`},
		{"sep\u2028and\u2029", `sep\u2028and\u2029`, `sep\u2028and\u2029`},
		{"tag \U000e0041", `tag \U000e0041`, `tag \U000e0041`},
		{"👨\u200d👩 and a\u200cb, a Persian می\u200cخواهم", "👨\u200d👩 and a\u200cb, a Persian می\u200cخواهم", "👨\u200d👩 and a\u200cb, a Persian می\u200cخواهم"},
		{"letters, é, 中文, ✓ and ’ stay", "letters, é, 中文, ✓ and ’ stay", "letters, é, 中文, ✓ and ’ stay"},
	}
	for _, tt := range tests {
		if got := Line(tt.in); got != tt.line {
			t.Errorf("Line(%q) = %q, want %q", tt.in, got, tt.line)
		}
		if got := Text(tt.in); got != tt.text {
			t.Errorf("Text(%q) = %q, want %q", tt.in, got, tt.text)
		}
	}
}
