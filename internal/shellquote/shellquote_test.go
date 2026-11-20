package shellquote

import (
	"os/exec"
	"strings"
	"testing"
)

func TestJoin(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"git", "pull", "--ff-only"}, "git pull --ff-only"},
		{[]string{"echo", "two words", ""}, "echo 'two words' ''"},
		{[]string{"echo", "it's", "$HOME", "a*b", "x;y"}, `echo 'it'\''s' '$HOME' 'a*b' 'x;y'`},
		{[]string{"ls", "/srv/site-1.4.0/user@host:x=y,z+%"}, "ls /srv/site-1.4.0/user@host:x=y,z+%"},
		{[]string{"echo", "~", "-n"}, "echo '~' -n"},
	}
	for _, tt := range tests {
		if got := Join(tt.args...); got != tt.want {
			t.Errorf("Join(%q) = %s, want %s", tt.args, got, tt.want)
		}
	}
}

// A shell given the line passes the arguments back exactly.
func TestJoinRoundTrip(t *testing.T) {
	args := []string{"two words", "it's", "$HOME", "a*b", "", "~", "x;y", "tab\there", "new\nline", "ünï"}
	out, err := exec.Command("sh", "-c", `printf '%s\0' `+Join(args...)).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(got) != len(args) {
		t.Fatalf("got %q, want %q", got, args)
	}
	for i := range args {
		if got[i] != args[i] {
			t.Errorf("argument %d: got %q, want %q", i, got[i], args[i])
		}
	}
}
