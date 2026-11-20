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
	want := "check: GET https://api.example.com/v1/items/x?full=1\n" +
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

	s = &Step{StepName: "x", ApplyRequest: Request{Method: "POST", URL: "http://a b.example/%zz"}}
	if got, want := s.Doc(), "check: none, so apply always runs\napply: POST (a URL that doesn't parse, not shown)"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
}
