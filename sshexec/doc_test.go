package sshexec

import "testing"

func TestDoc(t *testing.T) {
	c := &Client{Addr: "web1:2222", User: "deploy", PassphraseRef: "keychain:ssh/deploy"}
	s := &Step{StepName: "pull", CheckCommand: "test -d " + Quote("/srv/site"), ApplyCommand: "git -C /srv/site pull", Exec: c}
	want := "on: deploy@web1:2222\n" +
		"secret: the key's passphrase from keychain:ssh/deploy\n" +
		"check: test -d '/srv/site'\n" +
		"apply: git -C /srv/site pull"
	if got := s.Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
	// Another executor has no host to show.
	s = &Step{StepName: "x", ApplyCommand: "uptime", Exec: &Fake{}}
	if got, want := s.Doc(), "check: none, so apply always runs\napply: uptime"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
	s.Exec = &Client{Addr: "web1"}
	if got, want := s.Doc(), "on: web1\ncheck: none, so apply always runs\napply: uptime"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
}
