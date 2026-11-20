package script

import "testing"

func TestDoc(t *testing.T) {
	s := &Step{
		StepName: "rotate",
		Path:     "python3",
		Args:     []string{"scripts/rotate key.py", "--env", "prod"},
		Secrets:  map[string]string{"PGPASSWORD": "keychain:pgops/admin", "API_TOKEN": "env:API_TOKEN"},
	}
	want := "check: python3 'scripts/rotate key.py' --env prod check\n" +
		"apply: python3 'scripts/rotate key.py' --env prod apply\n" +
		"secret: API_TOKEN from env:API_TOKEN\n" +
		"secret: PGPASSWORD from keychain:pgops/admin"
	if got := s.Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
}
