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

	// Every generated file is gofmt-clean.
	if out := goCmd(false, "fmt", "./..."); out != "" {
		t.Errorf("go fmt changed: %s", out)
	}
}
