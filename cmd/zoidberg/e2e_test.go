//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEndToEnd builds and runs a generated project against this checkout:
// init, three actions (two in one system), then the project's own build,
// vet, docs check and tests. It runs the go command with GOPROXY=off, so the
// module cache must already hold zoidberg's dependencies (any earlier build
// of this repository does that). It is behind the integration tag:
//
//	go test -tags integration ./cmd/zoidberg
func TestEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	zoidberg := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		cmd := command()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("zoidberg %s: %v\n%s", strings.Join(args, " "), err, out.String())
		}
		return out.String()
	}
	// goCmd runs the go command in the project; wantErr says it should fail.
	goCmd := func(wantErr bool, args ...string) string {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantErr {
			t.Fatalf("go %s: err = %v, want error %v\n%s", strings.Join(args, " "), err, wantErr, out)
		}
		return string(out)
	}

	// The commit under test isn't published: build against this checkout.
	if out := zoidberg("init", "ops", "--module", "example.com/ops", "--replace", repo); !strings.Contains(out, "created ops\n") {
		t.Errorf("init output:\n%s", out)
	}
	t.Chdir("ops")
	goCmd(false, "mod", "tidy")
	goCmd(false, "test", ".") // the docs of an empty tool are current

	zoidberg("new", "app", "backup", "run")
	zoidberg("new", "app", "logs", "rotate")
	if out := zoidberg("new", "db", "dump", "create"); !strings.Contains(out, "go run . docs > DOCS.md") {
		t.Errorf("new output doesn't say how to update the docs:\n%s", out)
	}
	goCmd(false, "build", "./...")
	goCmd(false, "vet", "./...")
	if out := goCmd(true, "test", "."); !strings.Contains(out, "DOCS.md is out of date") {
		t.Errorf("stale docs: test output:\n%s", out)
	}

	if out := goCmd(false, "run", ".", "app", "backup", "run", "--dry-run"); !strings.Contains(out, "would-apply todo") {
		t.Errorf("dry run:\n%s", out)
	}
	if out := goCmd(true, "run", ".", "app", "backup", "run"); !strings.Contains(out, "app backup run is not implemented yet") {
		t.Errorf("run:\n%s", out)
	}

	// The same action on several targets, by the built tool: each target's
	// own run, a line for each under its name, and a summary.
	targets := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(targets, []byte(`{"targets": {"alpha": {}, "beta": {}, "gamma": {}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := goCmd(false, "run", ".", "--config", targets, "app", "backup", "run", "--dry-run", "--targets", "*", "--concurrency", "2")
	for _, want := range []string{"alpha | would-apply", "beta  | would-apply", "gamma | would-apply", "3 of 3 targets succeeded"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run on three targets lacks %q:\n%s", want, out)
		}
	}
	out = goCmd(true, "run", ".", "--config", targets, "app", "backup", "run", "--targets", "alpha,gamma", "--concurrency", "2")
	for _, want := range []string{"alpha | ", "gamma | ", "is not implemented yet", "0 of 2 targets succeeded (2 failed)", "2 of 2 targets did not succeed"} {
		if !strings.Contains(out, want) {
			t.Errorf("run on two targets lacks %q:\n%s", want, out)
		}
	}

	// A plain go build, with no tag and no release setup, still has --version.
	if out := goCmd(false, "run", ".", "--version"); !strings.Contains(out, "ops version (development build") {
		t.Errorf("--version of a plain build: %q", out)
	}

	docs := goCmd(false, "run", ".", "docs")
	for _, want := range []string{"#### app backup run", "#### app logs rotate", "#### db dump create", "1. `todo`"} {
		if !strings.Contains(docs, want) {
			t.Errorf("docs lack %q:\n%s", want, docs)
		}
	}
	if err := os.WriteFile("DOCS.md", []byte(docs), 0o644); err != nil {
		t.Fatal(err)
	}
	goCmd(false, "run", ".", "docs", "--check", "DOCS.md")
	goCmd(false, "test", ".")

	// An action that still has the todo step zoidberg new wrote is not finished: lint says so
	// for each, and exits 1, which fails the CI step that runs it until the steps are written.
	if out := goCmd(true, "run", ".", "lint"); !strings.Contains(out, "3 actions: 3 findings, 0 not checked") || strings.Count(out, ": stub-step: ") != 3 {
		t.Errorf("lint of a new tool:\n%s", out)
	}

	// Every generated file is gofmt-clean.
	if out := goCmd(false, "fmt", "./..."); out != "" {
		t.Errorf("go fmt changed: %s", out)
	}
}

// TestReleaseBuild checks a new project's release setup with GoReleaser:
// goreleaser check passes, and a build of a tagged commit, made the way the
// release makes it, prints the tag as its --version. It needs goreleaser on
// PATH and skips without it, unless ZOIDBERG_TEST_GORELEASER is set, as CI
// sets it.
func TestReleaseBuild(t *testing.T) {
	goreleaser, err := exec.LookPath("goreleaser")
	if err != nil {
		if os.Getenv("ZOIDBERG_TEST_GORELEASER") != "" {
			t.Fatal(err)
		}
		t.Skip("goreleaser isn't on PATH")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		// A throwaway repository: no settings of the user's, such as signing.
		// Go would also stamp a clean tagged commit's version into the build,
		// which --version falls back to: -buildvcs=false leaves the config's
		// ldflags as the only source.
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod -buildvcs=false", "GOPROXY=off", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("go", "mod", "tidy")
	run("git", "init", "-q")
	// GoReleaser finds the GitHub repository to release to from the remote;
	// nothing is fetched or pushed.
	run("git", "remote", "add", "origin", "https://github.com/example/ops.git")
	run("git", "add", "-A")
	run("git", "commit", "-q", "-m", "ops")
	run("git", "tag", "v1.2.3")
	run(goreleaser, "check")
	run(goreleaser, "build", "--clean", "--single-target")
	bins, _ := filepath.Glob("dist/*/ops")
	if len(bins) != 1 {
		t.Fatalf("built %v", bins)
	}
	if out := run(bins[0], "--version"); out != "ops version v1.2.3\n" {
		t.Errorf("--version: %q", out)
	}
	// The build left the repository clean: dist/ is ignored.
	if out := run("git", "status", "--porcelain"); out != "" {
		t.Errorf("git status after the build:\n%s", out)
	}
}
