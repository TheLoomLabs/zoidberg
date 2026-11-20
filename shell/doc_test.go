package shell

import "testing"

func TestDoc(t *testing.T) {
	s := &Step{StepName: "pull", CheckArgv: []string{"test", "-d", "/srv/my site"}, ApplyArgv: []string{"git", "clone", "it's"}}
	if got, want := s.Doc(), "check: test -d '/srv/my site'\napply: git clone 'it'\\''s'"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
	s = &Step{StepName: "always", ApplyArgv: []string{"date"}}
	if got, want := s.Doc(), "check: none, so apply always runs\napply: date"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
}
