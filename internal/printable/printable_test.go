package printable

import (
	"encoding/json/v2"
	"testing"
)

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

func TestJSON(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"plain", `{"a":"plain text, ünïcode ✓"}`, `{"a":"plain text, ünïcode ✓"}`},
		{"already escaped", `{"a":"x\u202ey\n"}`, `{"a":"x\u202ey\n"}`},
		{"bidi", "{\"a\":\"gnp\u202etxt.exe\"}", `{"a":"gnp\u202etxt.exe"}`},
		{"isolate", "{\"a\":\"\u2066x\u2069\"}", `{"a":"\u2066x\u2069"}`},
		{"zero width", "{\"a\":\"zero\u200bwidth\"}", `{"a":"zero\u200bwidth"}`},
		{"bom, soft hyphen, word joiner", "{\"a\":\"\ufeffb\u00adc\u2060\"}", `{"a":"\ufeffb\u00adc\u2060"}`},
		{"line and paragraph separators", "{\"a\":\"x\u2028y\u2029\"}", `{"a":"x\u2028y\u2029"}`},
		{"tag character, a surrogate pair", "{\"a\":\"tag \U000e0041\"}", `{"a":"tag \udb40\udc41"}`},
		{"DEL and a C1 control", "{\"a\":\"del\x7f c1 \u009b31m\"}", `{"a":"del\u007f c1 \u009b31m"}`},
		{"in a key", "{\"k\u202e\":1}", `{"k\u202e":1}`},
		{"joiners and letters stay", "{\"a\":\"👨\u200d👩 a\u200cb می\u200cخواهم 中文 ’\"}", "{\"a\":\"👨\u200d👩 a\u200cb می\u200cخواهم 中文 ’\"}"},
		{"not UTF-8 is left alone", "{\"a\":\"bad \xff byte\"}", "{\"a\":\"bad \xff byte\"}"},
	}
	for _, tt := range tests {
		if got := string(JSON([]byte(tt.in))); got != tt.want {
			t.Errorf("%s: JSON(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
	}
}

// What is escaped in JSON is what Line escapes, and a decoder gets the string back.
func TestJSONDecodesToTheSameString(t *testing.T) {
	for _, s := range []string{"gnp\u202etxt.exe", "\u2066x\u2069", "a\u200bb", "\ufeffx", "x\u2028y", "tag \U000e0041", "c1 \u009b31m", "del\x7f", "👨\u200d👩"} {
		enc, err := json.Marshal(map[string]string{"k": s})
		if err != nil {
			t.Fatal(err)
		}
		out := JSON(enc)
		var back map[string]string
		if err := json.Unmarshal(out, &back); err != nil || back["k"] != s {
			t.Errorf("%q: decodes to %q (%v) from %s", s, back["k"], err, out)
		}
		if Line(s) != s && string(out) == string(enc) {
			t.Errorf("%q: Line escapes it and JSON does not: %s", s, out)
		}
	}
}
