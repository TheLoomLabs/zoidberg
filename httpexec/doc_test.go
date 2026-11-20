package httpexec

import (
	"strings"
	"testing"
)

func TestDoc(t *testing.T) {
	auth := SecretHeader{Name: "Authorization", Prefix: "Bearer ", Ref: "keychain:api/token"}
	s := &Step{
		StepName:     "create",
		CheckRequest: Request{URL: "https://admin:hunter2@api.example.com/v1/items/x?full=1", SecretHeaders: []SecretHeader{auth}},
		ApplyRequest: Request{
			Method: "PUT", URL: "https://token@api.example.com/v1/items/x",
			Header:        map[string]string{"X-Plain": "shown-nowhere"},
			SecretHeaders: []SecretHeader{auth, {Name: "X-Key", Ref: "env:API_KEY"}},
			Body:          []byte("body-not-shown"),
		},
	}
	want := "check: GET https://api.example.com/v1/items/x?full=...\n" +
		"apply: PUT https://api.example.com/v1/items/x\n" +
		"secret: the Authorization header from keychain:api/token\n" +
		"secret: the X-Key header from env:API_KEY"
	got := s.Doc()
	if got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
	for _, secret := range []string{"admin", "hunter2", "token@", "Bearer", "shown-nowhere", "body-not-shown"} {
		if strings.Contains(got, secret) {
			t.Errorf("Doc() shows %q", secret)
		}
	}

	// A query keeps only its keys, and a fragment is left out.
	for url, want := range map[string]string{
		"https://alice:pw@api.example.com/v1/hook?api_key=s3cret&channel=ops#s3cret-frag": "https://api.example.com/v1/hook?api_key=...&channel=...",
		"https://h.example/p?X-Amz-Signature=s3cret&&flag":                                "https://h.example/p?X-Amz-Signature=...&...",
		"https://h.example/p?abc123s3cret":                                                "https://h.example/p?...",
		"https://h.example/p?=s3cret&k=v":                                                 "https://h.example/p?...&k=...",
		"https://h.example/p?":                                                            "https://h.example/p",
		"https://h.example/p#s3cret":                                                      "https://h.example/p",
	} {
		s := &Step{StepName: "x", ApplyRequest: Request{Method: "POST", URL: url}}
		got := s.Doc()
		if got != "check: none, so apply always runs\napply: POST "+want {
			t.Errorf("Doc() of %s = %q, want POST %s", url, got, want)
		}
		if strings.Contains(got, "s3cret") {
			t.Errorf("Doc() of %s shows the secret: %q", url, got)
		}
	}

	for _, url := range []string{"http://a b.example/%zz", "http:opaque:s3cret@host/p"} {
		s = &Step{StepName: "x", ApplyRequest: Request{Method: "POST", URL: url}}
		if got, want := s.Doc(), "check: none, so apply always runs\napply: POST (a URL that doesn't parse, not shown)"; got != want {
			t.Errorf("Doc() of %s = %q, want %q", url, got, want)
		}
	}
}
