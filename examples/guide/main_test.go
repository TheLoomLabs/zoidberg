package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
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
	want := "skipped     check-input\nskipped     releases-dir\nskipped     build\nskipped     upload\n"
	if err != nil || !strings.Contains(out, want) || !strings.Contains(out, "skipped     announce\nskipped     make-current\n") {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

// A bad version fails check-input, the first step, so nothing changes,
// and docs still lists every step because Build rejects nothing.
func TestBadVersion(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, args := range [][]string{{"--version", "../1.4"}, {"--version", "../1.4", "--dry-run"}} {
		out, err := deploy(t, t.TempDir(), "", args...)
		if code := cli.ExitCode(err); code != cli.ExitFailed || !strings.Contains(err.Error(), `step "check-input": check: version "../1.4": use digits and dots`) {
			t.Errorf("%v: exit %d, err = %v\n%s", args, code, err, out)
		}
		if strings.Contains(out, "releases-dir") {
			t.Errorf("%v: a step after check-input ran:\n%s", args, out)
		}
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Errorf("bad input changed %s: %v", tmp, entries)
	}
}

// Checks report "not done" only when the thing isn't there; anything else
// they can't tell from is an error.
func TestChecksReportErrors(t *testing.T) {
	dir := t.TempDir()
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	build := &buildStep{dir: notADir, version: "1"}
	if _, err := build.Check(t.Context(), &engine.Env{}); err == nil {
		t.Error("build check: no error when the release path is a file")
	}
	if done, err := (&buildStep{dir: filepath.Join(dir, "missing")}).Check(t.Context(), &engine.Env{}); done || err != nil {
		t.Errorf("build check of a missing release: %v, %v; want not done", done, err)
	}

	if _, err := pointsAt(dir, "x"); err == nil {
		t.Error("pointsAt: no error when the link is a directory")
	}
	if done, err := pointsAt(filepath.Join(dir, "missing"), "x"); done || err != nil {
		t.Errorf("pointsAt a missing link: %v, %v; want false", done, err)
	}
}
