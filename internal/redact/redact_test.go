package redact

import (
	"strings"
	"testing"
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
