package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

var update = flag.Bool("update", false, "rewrite testdata/events.golden from this run")

// TestEvents runs the demo with --output json, as a script would, and
// compares the events with testdata/events.golden. Run IDs and temporary
// paths are replaced, since they differ on every run. To update the file
// after a deliberate change: go test ./examples/demo -update
func TestEvents(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // the demo works in $TMPDIR/zoidberg-demo
	state := t.TempDir()

	commands := []struct {
		args []string
		env  string // set to 1 for this command
		code int
	}{
		{args: []string{"notes", "site", "publish", "--dry-run"}, code: cli.ExitOK},
		{args: []string{"notes", "site", "publish"}, code: cli.ExitFailed},
		{args: []string{"notes", "site", "publish", "--resume"}, env: "DEMO_PUBLISH_OK", code: cli.ExitOK},
		{args: []string{"notes", "site", "unpublish", "--non-interactive"}, code: cli.ExitNeedsPerson},
		{args: []string{"notes", "site", "unpublish", "--yes", "--non-interactive"}, code: cli.ExitNeedsPerson},
		{args: []string{"notes", "site", "archive"}, code: cli.ExitOK},
	}
	var got bytes.Buffer
	for _, c := range commands {
		if c.env != "" {
			t.Setenv(c.env, "1")
		}
		root := newTool()
		var stdout bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&bytes.Buffer{})
		root.SetIn(strings.NewReader(""))
		root.SetArgs(append([]string{"--state-dir", state, "--output", "json"}, c.args...))
		err := root.ExecuteContext(t.Context())
		if code := cli.ExitCode(err); code != c.code {
			t.Errorf("%s: exit code %d, want %d (%v)", strings.Join(c.args, " "), code, c.code, err)
		}
		got.WriteString("# demo " + strings.Join(c.args, " ") + " --output json\n")
		for line := range strings.SplitSeq(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
			got.WriteString(normalize(line, tmp) + "\n")
		}
	}

	golden := filepath.Join("testdata", "events.golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("events differ from %s (go test ./examples/demo -update rewrites it):\n%s", golden, got.String())
	}
}

// runID matches the run ID, which differs on every run.
var runID = regexp.MustCompile(`"run_id":"[^"]*"`)

// normalize replaces the parts of an event that differ between runs: the
// run ID and the temporary directory.
func normalize(line, tmp string) string {
	line = runID.ReplaceAllLiteralString(line, `"run_id":"<run_id>"`)
	return strings.ReplaceAll(line, tmp, "$TMPDIR")
}
