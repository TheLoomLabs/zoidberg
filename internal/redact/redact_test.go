package redact

import "testing"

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
