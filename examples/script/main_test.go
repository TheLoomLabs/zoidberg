package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func greet(t *testing.T, stateDir string, args ...string) (string, error) {
	t.Helper()
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", stateDir}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

// TestSend runs the real scripts: the second gets the first one's output
// and the token, and the token never reaches the output.
func TestSend(t *testing.T) {
	stepsDir = "steps"
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GREET_TOKEN", "tok-123")
	state := t.TempDir()

	out, err := greet(t, state, "files", "greeting", "send", "--name", "ada")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file := tmp + "/zoidberg-script-demo/ada.txt"
	for _, want := range []string{"applied     write-greeting", "wrote " + file, "uploading " + file + " with token [redacted]", "applied     upload"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tok-123") {
		t.Errorf("the token leaked:\n%s", out)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "hello ada\n" {
		t.Errorf("greeting file: %q, %v", b, err)
	}

	// Again: both checks say done, and upload still finds the path, which
	// write-greeting's check outputs.
	out, err = greet(t, state, "files", "greeting", "send", "--name", "ada")
	if err != nil || !strings.Contains(out, "skipped     write-greeting\nskipped     upload\n") {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/script docs > examples/script/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
