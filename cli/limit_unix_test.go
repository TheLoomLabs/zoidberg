//go:build unix

package cli

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// A step that retries and one that times out, through the tool: the
// output, the JSON events, runs show and --resume, with real commands.
func TestTimeoutAndRetry(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, work := t.TempDir(), t.TempDir()
	pidFile, marker, release := filepath.Join(work, "pid"), filepath.Join(work, "marker"), filepath.Join(work, "release")
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "deploy", Steps: []engine.Step{
		&fakeStep{name: "first"},
		// Fails the first time, as after a network blip.
		engine.Limit(&shell.Step{StepName: "upload", ApplyArgv: []string{"sh", "-c", `[ -f "$0" ] || { touch "$0"; echo blip >&2; exit 1; }`, marker}},
			engine.Limits{Attempts: 3, Wait: 10 * time.Millisecond}),
		// Hangs, with a child of its own, until release exists.
		engine.Limit(&shell.Step{StepName: "migrate", ApplyArgv: []string{"sh", "-c", `[ -f "$1" ] && exit 0; sleep 30 & echo $! > "$0"; wait`, pidFile, release}},
			engine.Limits{Timeout: 300 * time.Millisecond}),
	}}}}}}}

	start := time.Now()
	out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "deploy", "--output", "json")
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the run took %v", elapsed)
	}
	if ExitCode(err) != ExitFailed || !strings.Contains(errOut, "timed out after 300ms") {
		t.Fatalf("exit %d, stderr %q; want 1 and the timeout", ExitCode(err), errOut)
	}
	var steps []engine.Event
	for line := range strings.Lines(out) {
		var e engine.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if e.Event == "step" {
			steps = append(steps, e)
		}
	}
	wantSteps := []string{"first applied 0 ", "upload retrying 1 10ms", "upload applied 2 ", "migrate failed 0 "}
	if len(steps) != len(wantSteps) {
		t.Fatalf("step events = %+v, want %v", steps, wantSteps)
	}
	for i, e := range steps {
		if got := e.Step + " " + string(e.Result) + " " + strconv.Itoa(e.Attempt) + " " + e.Wait; got != wantSteps[i] {
			t.Errorf("step event %d = %q, want %q", i, got, wantSteps[i])
		}
	}
	if !strings.Contains(steps[1].Error, "blip") || steps[3].Error != "timed out after 300ms" {
		t.Errorf("errors: retrying %q, failed %q", steps[1].Error, steps[3].Error)
	}

	// The timed-out command's child is gone too.
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	stopped := false
	for range 40 {
		if syscall.Kill(pid, 0) != nil {
			stopped = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !stopped {
		t.Errorf("the timed-out step's child %d still runs", pid)
	}

	out, _, err = execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", "--output", "text", latestRun(t, dir, systems))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"result   failed at migrate\n", "retrying    upload (attempt 1): sh -c ", "applied     upload (attempt 2)\n",
		"failed      migrate: timed out after 300ms\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("runs show lacks %q:\n%s", want, out)
		}
	}

	// --resume continues from the step that timed out.
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = execute(t.Context(), dir, systems, strings.NewReader(""), "s", "r", "deploy", "--resume")
	if err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}
	for _, want := range []string{"resumed     first\n", "resumed     upload\n", "applied     migrate\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("resume output lacks %q:\n%s", want, out)
		}
	}
}

// latestRun returns the ID of the newest run in dir.
func latestRun(t *testing.T, dir string, systems []System) string {
	t.Helper()
	out, _, err := execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	return jsonRuns(t, out)[0].ID
}
