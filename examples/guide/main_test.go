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
	old := stepsDir
	stepsDir = "steps"
	t.Cleanup(func() { stepsDir = old })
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

// A bad version stops the run before Build, with exit code 2, so nothing
// changes, in a dry run too.
func TestBadVersion(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, args := range [][]string{{"--version", "../1.4"}, {"--version", "../1.4", "--dry-run"}} {
		out, err := deploy(t, t.TempDir(), "", args...)
		if code := cli.ExitCode(err); code != cli.ExitUsage || err.Error() != `--version: "../1.4": use digits and dots, such as 1.4.0` {
			t.Errorf("%v: exit %d, err = %v\n%s", args, code, err, out)
		}
		if strings.Contains(out, "releases-dir") {
			t.Errorf("%v: a step ran:\n%s", args, out)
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

// TestDocsCheckExample holds the guide's transcript of `check` to what the
// tool prints.
func TestDocsCheckExample(t *testing.T) {
	old := stepsDir
	stepsDir = "steps"
	t.Cleanup(func() { stepsDir = old })
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GUIDE_UPLOAD_TOKEN", "tok-123")
	cfg := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(cfg, []byte(`{"targets": {"prod": {"settings": {"version": "1.4.0"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	var b strings.Builder
	shown := func(command string, args ...string) {
		root := newTool()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"--state-dir", state, "--config", cfg}, args...))
		code := cli.ExitCode(root.ExecuteContext(t.Context()))
		b.WriteString("$ " + command + "\n" + out.String())
		fmt.Fprintf(&b, "exit %d\n", code)
	}
	shown(`./guide check; echo "exit $?"`, "check")
	shown(`./guide check --target prod; echo "exit $?"`, "check", "--target", "prod")

	doc, err := os.ReadFile("../../docs/guides/ci-cron-and-bots.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), b.String()) {
		t.Errorf("the CI guide lacks this transcript of check:\n%s", b.String())
	}
}

// TestHelpOnTheParametersPage holds the --help output shown in
// docs/guides/parameters-and-data.md to what the tool prints.
func TestHelpOnTheParametersPage(t *testing.T) {
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"site", "release", "deploy", "--help"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../docs/guides/parameters-and-data.md")
	if err != nil {
		t.Fatal(err)
	}
	shown := "$ go run ./examples/guide site release deploy --help\n" + out.String() + "```"
	if !strings.Contains(string(doc), shown) {
		t.Errorf("the parameters page lacks this --help output:\n%s\n"+
			"If a dependency (pflag, cobra) changed how --help is printed, every tool built with zoidberg now prints it that way: "+
			"first decide whether that is acceptable. If not, hold the dependency (an ignore entry in .github/dependabot.yml, "+
			"as for pflag v1.1.0, which adds [=true|false] to every boolean flag). If so, replace the output on docs/guides/parameters-and-data.md "+
			"with the text above, and say so in docs/upgrading.md.", shown)
	}
}

// TestHotfix runs the action made of deploy: one run with the steps of both,
// the steps of deploy under the name release, and the answers asked inside it.
func TestHotfix(t *testing.T) {
	old := stepsDir
	stepsDir = "steps"
	t.Cleanup(func() { stepsDir = old })
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GUIDE_UPLOAD_TOKEN", "tok-123")
	state := t.TempDir()
	hotfix := func(answers string, args ...string) (string, error) {
		root := newTool()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetIn(strings.NewReader(answers))
		root.SetArgs(append([]string{"--state-dir", state, "site", "release", "hotfix"}, args...))
		err := root.ExecuteContext(t.Context())
		return out.String(), err
	}

	out, err := hotfix("yes\nyes\n", "--version", "1.4.1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"applied     hotfixes-dir", "applied     release/build", "uploaded 1.4.1", "confirmed   release/go-live",
		"confirmed   release/announce", "applied     release/make-current", "applied     note-hotfix",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	root := filepath.Join(tmp, "zoidberg-guide")
	if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != filepath.Join(root, "releases", "1.4.1") {
		t.Errorf("current -> %q, %v", target, err) // make-current found build's output by the name it knows
	}
	if _, err := os.Stat(filepath.Join(root, "hotfixes", "1.4.1")); err != nil {
		t.Error(err)
	}

	// Again: the gate asks, everything else is done, and the announcement was made.
	out, err = hotfix("yes\n", "--version", "1.4.1")
	if err != nil || !strings.Contains(out, "skipped     release/build") || !strings.Contains(out, "skipped     release/announce") || !strings.Contains(out, "skipped     note-hotfix") {
		t.Errorf("a rerun: %v\n%s", err, out)
	}

	// The history says which steps are deploy's, and what it was given.
	var logs strings.Builder
	filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "audit.jsonl" {
			b, _ := os.ReadFile(path)
			logs.Write(b)
		}
		return nil
	})
	for _, want := range []string{`"scope":"release"`, `"scope_path":"site release deploy"`, `"scope_params":{"notice":"1","version":"1.4.1"}`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the history lacks %s", want)
		}
	}

	// A value deploy refuses is refused before anything is checked.
	if out, err := hotfix("", "--version", "1.4.x"); err == nil {
		t.Errorf("a bad version was accepted:\n%s", out)
	}
}
