package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/guide docs > examples/guide/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}

// deploy runs the deploy action with answers as the operator's input.
func deploy(t *testing.T, state, answers string, args ...string) (string, error) {
	t.Helper()
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(answers))
	root.SetArgs(append([]string{"--state-dir", state, "site", "release", "deploy"}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

// TestDeploy runs the real steps and script in a temporary directory.
func TestDeploy(t *testing.T) {
	stepsDir = "steps"
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GUIDE_UPLOAD_TOKEN", "tok-123")
	state := t.TempDir()

	out, err := deploy(t, state, "yes\nyes\n", "--version", "1.4.0")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"applied     build", "uploaded 1.4.0", "confirmed   go-live", "confirmed   announce", "applied     make-current"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	root := filepath.Join(tmp, "zoidberg-guide")
	if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != filepath.Join(root, "releases", "1.4.0") {
		t.Errorf("current -> %q, %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(root, "uploaded", "1.4.0", "index.html")); err != nil {
		t.Error(err)
	}

	// Again: the gate still asks, and every other step is done.
	out, err = deploy(t, state, "yes\n", "--version", "1.4.0")
	want := "skipped     releases-dir\nskipped     build\nskipped     upload\n"
	if err != nil || !strings.Contains(out, want) || !strings.Contains(out, "skipped     announce\nskipped     make-current\n") {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

func TestBadVersion(t *testing.T) {
	_, err := deploy(t, t.TempDir(), "", "--version", "1.4; rm -rf /")
	if err == nil || !strings.Contains(err.Error(), "use digits and dots") {
		t.Errorf("err = %v", err)
	}
}
