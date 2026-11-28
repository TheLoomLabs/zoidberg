package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/demo docs > examples/demo/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestReadmeCheckExample holds the `check` transcript in docs/guides/automation.md to what the
// demo prints.
func TestReadmeCheckExample(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("DEMO_PUBLISH_OK", "1")
	state := t.TempDir()
	run := func(args ...string) (string, int) {
		t.Helper()
		root := newTool()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetIn(strings.NewReader(""))
		root.SetArgs(append([]string{"--state-dir", state}, args...))
		code := cli.ExitCode(root.ExecuteContext(t.Context()))
		return out.String(), code
	}
	if out, code := run("notes", "site", "publish"); code != 0 {
		t.Fatalf("publish: exit %d\n%s", code, out)
	}
	var b strings.Builder
	shown := func(command string, args ...string) {
		out, code := run(args...)
		b.WriteString("  $ " + command + "\n")
		for line := range strings.Lines(out) {
			b.WriteString("  " + line)
		}
		fmt.Fprintf(&b, "  exit %d\n", code)
	}
	shown(`./demo check; echo "exit $?"`, "check")
	if err := os.Remove(filepath.Join(os.TempDir(), "zoidberg-demo", "PUBLISHED")); err != nil {
		t.Fatal(err)
	}
	b.WriteString("  $ rm /tmp/zoidberg-demo/PUBLISHED\n")
	shown(`./demo check --action "notes site publish"; echo "exit $?"`, "check", "--action", "notes site publish")

	readme, err := os.ReadFile("../../docs/guides/automation.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), b.String()) {
		t.Errorf("the automation page lacks this transcript of check:\n%s", b.String())
	}
}
