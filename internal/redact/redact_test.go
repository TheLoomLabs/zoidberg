package redact

import (
	stdjson "encoding/json"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	forms := Forms([]string{"s3cr\"t", "s3cr"})
	got := Text("a s3cr\"t b s3cr \"s3cr\\\"t\" c\x1b[0m", forms)
	if want := `a [redacted] b [redacted] "[redacted]" c[0m`; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if got := Text("no secrets", nil); got != "no secrets" {
		t.Errorf("Text without forms = %q", got)
	}
}

func TestTextCut(t *testing.T) {
	forms := Forms([]string{"SECRETVALUE42"})
	if got := TextCut("aaaSECRE", forms, true); got != "aaa[redacted]" {
		t.Errorf("cut = %q", got)
	}
	if got := TextCut("aaaSECRE", forms, false); got != "aaaSECRE" {
		t.Errorf("not cut = %q", got)
	}
	if got := TextCut("a SECRETVALUE42 b", forms, true); got != "a [redacted] b" {
		t.Errorf("whole = %q", got)
	}
}

func TestOutputCutThroughASecretLosesItsStart(t *testing.T) {
	forms := Forms([]string{"hunter2secret"})
	whole := strings.Repeat("a", 95) + "hunter2secret"
	if got := Output([]byte(whole), forms, 200); got != strings.Repeat("a", 95)+"[redacted]" {
		t.Errorf("below the limit: %q", got)
	}
	cut := strings.Repeat("a", 95) + "hunte" // the output reached the limit in the middle of the secret
	got := Output([]byte(cut), forms, len(cut))
	if strings.Contains(got, "hunte") || !strings.Contains(got, "[output cut at 1 MiB]") {
		t.Errorf("at the limit: %q", got)
	}
}

// A server may echo a secret in another case, as ASCII-only JSON (a non-ASCII character as a
// \u escape, in either case of hex), or percent-encoded with lower-case hex: none of those may
// show it.
func TestTextAlsoTakesEchoesInOtherCaseAndEscapes(t *testing.T) {
	bs := `\`
	forms := Forms([]string{"été-Secret-9", "Tok-AbC-123", "😀smile"})
	for name, echo := range map[string]string{
		"lower case":           "tok-abc-123",
		"upper case":           "TOK-ABC-123",
		"json ascii, lower":    `{"p":"` + bs + `u00e9t` + bs + `u00e9-Secret-9"}`,
		"json ascii, upper":    `{"p":"` + bs + `u00E9t` + bs + `u00E9-Secret-9"}`,
		"surrogate pair":       `{"p":"` + bs + `ud83d` + bs + `ude00smile"}`,
		"surrogate pair upper": `{"p":"` + bs + `uD83D` + bs + `uDE00smile"}`,
		"percent, upper hex":   "%C3%A9t%C3%A9-Secret-9",
		"percent, lower hex":   "%c3%a9t%c3%a9-Secret-9",
		"upper case, percent":  "%C3%89T%C3%89-SECRET-9",
	} {
		got := Text("x "+echo+" y", forms)
		if got != "x [redacted] y" && got != `x {"p":"[redacted]"} y` {
			t.Errorf("%s: %q", name, got)
		}
	}
	// What is not the secret stays.
	if got := Text("tok abc 123 and été", forms); got != "tok abc 123 and été" {
		t.Errorf("over-redacted: %q", got)
	}
}

// A short secret does not match inside the [redacted] that replaced another form of it: the
// text is replaced in one pass.
func TestTextOnePassDoesNotGarbleAShortSecret(t *testing.T) {
	forms := Forms([]string{"a"})
	got := Text("On the PASS1 road: A, a", forms)
	if want := "On the P[redacted]SS1 ro[redacted]d: [redacted], [redacted]"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// The same forms again, from the cache, say the same; another list says its own.
	if again := Text("On the PASS1 road: A, a", forms); again != got {
		t.Errorf("second call: %q", again)
	}
	if other := Text("xyz and a", Forms([]string{"xyz"})); other != "[redacted] and a" {
		t.Errorf("another list: %q", other)
	}
}

// Go's encoding/json writes & < > and U+2028 and U+2029 as unicode escapes by default, so a Go server
// that echoes a secret holding them in JSON shows it that way; the test writes it as encoding/json
// does, not as the code under test thinks it does.
func TestTextTakesAGoServersJSONEcho(t *testing.T) {
	bs := `\`
	secret := "pa&ss<w>ord" + string(rune(0x2028)) + "!"
	forms := Forms([]string{secret})
	echo, err := stdjson.Marshal(map[string]string{"password": secret})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(echo), bs+"u0026") || !strings.Contains(string(echo), bs+"u003c") {
		t.Fatalf("encoding/json did not escape as expected: %s", echo)
	}
	if got := Text("server said "+string(echo), forms); got != `server said {"password":"[redacted]"}` {
		t.Errorf("got %q", got)
	}
	// Upper-case hex, and a secret with a non-ASCII character as well (a writer that does both).
	both := Forms([]string{"\u00e9&x"})
	if got := Text("a "+bs+"u00E9"+bs+"u0026x b", both); got != "a [redacted] b" {
		t.Errorf("both: %q", got)
	}
}

// Every byte that any occurrence of any form covers is hidden, and each run of covered bytes is one
// [redacted]: a secret that ends where a longer token starts must not leave the token's tail.
func TestTextHidesTheUnionOfWhatTheFormsCover(t *testing.T) {
	for _, tc := range []struct {
		name    string
		secrets []string
		in, out string
	}{
		{"one ends where a token starts", []string{"ab", "bcdefgh-TOKEN"}, "x abcdefgh-TOKEN y", "x [redacted] y"},
		{"a service name and a token that share a character", []string{"svc1", "1Zq9-long-api-token"}, "user svc1Zq9-long-api-token", "user [redacted]"},
		{"a secret inside another", []string{"token", "my-token-long"}, "see my-token-long now", "see [redacted] now"},
		{"adjacent secrets are one run", []string{"ab", "cd"}, "x abcd y", "x [redacted] y"},
		{"separate ones stay apart", []string{"ab", "cd"}, "ab and cd", "[redacted] and [redacted]"},
		{"occurrences of one form that overlap", []string{"aa"}, "x aaa y", "x [redacted] y"},
		{"a one-character secret does not garble itself", []string{"a"}, "On the PASS1 road: A, a", "On the P[redacted]SS1 ro[redacted]d: [redacted], [redacted]"},
		{"no secret in the text", []string{"hunter2x"}, "nothing here", "nothing here"},
	} {
		if got := Text(tc.in, Forms(tc.secrets)); got != tc.out {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.out)
		}
	}
}

// Each way a JSON writer escapes on its own is a form on its own: only & < > and the separators
// (Go), only the non-ASCII (Python), those with \/ (PHP).
func TestTextTakesEachWayAJSONWriterEscapes(t *testing.T) {
	bs := `\`
	sep := string(rune(0x2028))
	e := "\u00e9"
	for _, tc := range []struct{ name, secret, echo string }{
		{"Go: & escaped, the non-ASCII character as it is", e + "&x", e + bs + "u0026x"},
		{"Go: the line separator escaped, the non-ASCII character as it is", e + sep + "x", e + bs + "u2028x"},
		{"Python: the non-ASCII character escaped, & < > as they are", e + "&<>x", bs + "u00e9&<>x"},
		{"PHP: the non-ASCII character escaped and / as \\/", e + "/x", bs + "u00e9" + bs + "/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Text("a "+tc.echo+" b", Forms([]string{tc.secret})); got != "a [redacted] b" {
				t.Errorf("echo %q: got %q", tc.echo, got)
			}
		})
	}
	// The Go case is what encoding/json writes.
	echo, err := stdjson.Marshal(e + "&" + sep)
	if err != nil {
		t.Fatal(err)
	}
	if got := Text("x "+string(echo)+" y", Forms([]string{e + "&" + sep})); got != `x "[redacted]" y` {
		t.Errorf("encoding/json echo %s: got %q", echo, got)
	}
}

// What the replacers keep is bounded by the forms in them, not by how many lists there are.
func TestReplacersKeepAtMostMaxCachedForms(t *testing.T) {
	forms := make([]string, 1000)
	for i := range forms {
		forms[i] = "secret-" + strconv.Itoa(i)
	}
	for i := 0; i < 200; i++ { // 200 lists of 1000 forms: far over the bound
		l := slices.Clone(forms)
		l[0] = "list-" + strconv.Itoa(i)
		if got := Text("a "+l[0]+" b", l); got != "a [redacted] b" {
			t.Fatalf("list %d: %q", i, got)
		}
	}
	replacers.Lock()
	kept := replacers.forms
	replacers.Unlock()
	if kept > maxCachedForms {
		t.Errorf("%d forms kept, more than %d", kept, maxCachedForms)
	}
	big := make([]string, maxCachedForms+1)
	for i := range big {
		big[i] = "big-" + strconv.Itoa(i)
	}
	if got := Text("a big-7 b", big); got != "a [redacted] b" {
		t.Errorf("a list over the bound: %q", got)
	}
	replacers.Lock()
	defer replacers.Unlock()
	if _, ok := replacers.byForms[strings.Join(big, "\x00")]; ok {
		t.Error("a list over the bound was kept")
	}
}

// The cut takes the longest start of any form at the end of the text, not the first form's.
func TestTextCutTakesTheLongestStartOfAnyForm(t *testing.T) {
	// "abc" ends the text: it starts abc-SECRET-1 (3 bytes), but another, longer form starts with c.
	forms := Forms([]string{"abc-SECRET-1", "cdefghijklmnopqrstu"})
	if got := TextCut("log line abc", forms, true); got != "log line [redacted]" {
		t.Errorf("got %q", got)
	}
	// The other way round: the longer form starts with b, the cut is after "ab".
	forms = Forms([]string{"ab-SECRET-1", "bcdefghijklmnopqrstu"})
	if got := TextCut("log line ab", forms, true); got != "log line [redacted]" {
		t.Errorf("got %q", got)
	}
	// A start that begins inside what a whole form covers is one run with it.
	forms = Forms([]string{"xyz", "yzw-SECRET"})
	if got := TextCut("a xyz yz", forms, true); got != "a [redacted] [redacted]" {
		t.Errorf("got %q", got)
	}
	if got := TextCut("a xyzw-SEC", Forms([]string{"xyz", "zw-SECRET"}), true); got != "a [redacted]" {
		t.Errorf("a start that overlaps a whole form: %q", got)
	}
}

// Cut a text at every offset: what the output shows, without the markers, is the text without every
// byte that lies in a whole form (overlaps allowed) or in a start of one at the very end.
func TestTextCutHidesEveryByteOfAnyFormOrStartOfOne(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	alpha := []string{"b", "B", "-", "x", "X", "\u00e9", "&", "/"}
	rs := func(lo, hi int) string {
		var b strings.Builder
		for n := lo + rng.Intn(hi-lo+1); n > 0; n-- {
			b.WriteString(alpha[rng.Intn(len(alpha))])
		}
		return b.String()
	}
	for round := 0; round < 3000; round++ {
		var secrets []string
		for i := 0; i < 2+rng.Intn(2); i++ {
			secrets = append(secrets, rs(1, 6))
		}
		forms := Forms(secrets)
		var b strings.Builder
		for i := 0; i < 2+rng.Intn(4); i++ {
			f := forms[rng.Intn(len(forms))]
			if rng.Intn(2) == 0 {
				f = f[rng.Intn(len(f)):]
			}
			b.WriteString(f)
			b.WriteString(rs(0, 2))
		}
		full := b.String()
		for cut := 0; cut <= len(full); cut++ {
			text := full[:cut]
			if !utf8.ValidString(text) {
				continue // a cut inside a character: TestTextCutInsideACharacter
			}
			covered := make([]bool, len(text))
			for _, f := range forms {
				for i := 0; i+len(f) <= len(text); i++ {
					if text[i:i+len(f)] == f {
						for j := i; j < i+len(f); j++ {
							covered[j] = true
						}
					}
				}
				for n := 1; n < len(f) && n <= len(text); n++ { // a start of f at the end
					if strings.HasSuffix(text, f[:n]) {
						for j := len(text) - n; j < len(text); j++ {
							covered[j] = true
						}
					}
				}
			}
			var want strings.Builder
			for i := 0; i < len(text); i++ {
				if !covered[i] {
					want.WriteByte(text[i])
				}
			}
			got := strings.ReplaceAll(TextCut(text, forms, true), "[redacted]", "")
			if got != want.String() {
				t.Fatalf("secrets %q, text %q (cut at %d): shows %q, want %q", secrets, text, cut, got, want.String())
			}
		}
	}
}

// The output limit cuts bytes, so it can cut inside a character: what is left of it must still be
// matched with the start of a secret that has the character.
func TestTextCutInsideACharacter(t *testing.T) {
	// The character has 2, 3 and 4 bytes.
	for _, c := range []string{"\u00e9", "\u20ac", "\U0001F600"} {
		secret := "Tok" + c + "n-9"
		forms := Forms([]string{secret})
		whole := "log " + secret
		for cut := len("log T"); cut < len(whole); cut++ { // every cut inside the secret
			if got := TextCut(whole[:cut], forms, true); got != "log [redacted]" {
				t.Errorf("secret %q cut at %d (%q): %q", secret, cut, whole[:cut], got)
			}
		}
		// A cut inside a character that no secret has is shown as what StripControl makes of it.
		if got := TextCut("log "+c[:1], forms, true); got != "log \ufffd" {
			t.Errorf("%q: got %q", c, got)
		}
	}
}
