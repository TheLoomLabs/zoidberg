package cli

import (
	"os"
	"strings"
	"testing"
)

// A state directory the run can't write to says so, with the cause, not
// "no such file".
func TestUnwritableStateDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state := t.TempDir()
	if err := os.Chmod(state, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(state, 0o700)
	rt := newRuleTool()
	_, _, err := execute(t.Context(), state, rt.systems(), strings.NewReader(""), "--config", writeConfig(t, "{}"), "s", "r", "ship")
	if err == nil || ExitCode(err) != ExitFailed || !strings.Contains(err.Error(), "permission denied") || !strings.Contains(err.Error(), "mkdir") || strings.Contains(err.Error(), "no such file") {
		t.Errorf("exit %d, err = %v", ExitCode(err), err)
	}
	if rt.ship.checks != 0 {
		t.Error("a step ran")
	}
}
