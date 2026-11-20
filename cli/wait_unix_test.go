//go:build unix

package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// A step that waits, through the tool: a dry run doesn't wait, a run checks
// until done, runs show and docs say so.
func TestWait(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, count := t.TempDir(), filepath.Join(t.TempDir(), "count")
	// The job is done at the third check.
	check := `n=$(cat "$0" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0"; [ $n -ge 3 ]`
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "export", Steps: []engine.Step{
		engine.Limit(&shell.Step{StepName: "wait-export", CheckArgv: []string{"sh", "-c", check, count}},
			engine.Limits{Poll: 20 * time.Millisecond, Within: time.Minute}),
	}}}}}}}

	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "export", "--dry-run")
	if err != nil || out != "would-wait  wait-export (not done; would check every 20ms for up to 1m)\n" {
		t.Errorf("dry run: err %v, output %q", err, out)
	}
	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "export")
	want := "waiting     wait-export (not done; checking every 20ms for up to 1m)\nwaited      wait-export (done after 0s, 2 checks)\n"
	if err != nil || out != want {
		t.Errorf("run: err %v, output %q, want %q", err, out, want)
	}
	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", "--output", "text", latestRun(t, dir, systems))
	if err != nil || !strings.Contains(out, "waited      wait-export (after 0s, 2 checks)\n") {
		t.Errorf("runs show: err %v\n%s", err, out)
	}
	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "docs")
	if err != nil || !strings.Contains(out, "waits up to 1m for its check to say done, checking every 20ms") {
		t.Errorf("docs: err %v\n%s", err, out)
	}
}
