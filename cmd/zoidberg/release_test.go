package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestInitWritesRelease(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	if cfg := read(t, dir, ".goreleaser.yaml"); !strings.Contains(cfg, "binary: ops\n") ||
		!strings.Contains(cfg, "-X github.com/TheLoomLabs/zoidberg/cli.Version={{ if .IsSnapshot }}") {
		t.Errorf(".goreleaser.yaml:\n%s", cfg)
	}
	if wf := read(t, dir, ".github/workflows/ci.yml"); !strings.Contains(wf, "args: check") || strings.Contains(wf, "release --clean") {
		t.Errorf("ci.yml:\n%s", wf)
	}
	if wf := read(t, dir, ".github/workflows/release.yml"); !strings.Contains(wf, "args: release --clean") || !strings.Contains(wf, "GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}") {
		t.Errorf("release.yml:\n%s", wf)
	}
	if ig := read(t, dir, ".gitignore"); ig != "/dist/\n" {
		t.Errorf(".gitignore: %q", ig)
	}
}

// release-setup adds the release files to a project that has none, leaves
// its own CI alone, adds /dist/ to its .gitignore once, and replaces nothing.
func TestReleaseSetup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	// A project from before init wrote the release setup.
	for _, f := range []string{".goreleaser.yaml", ".github", ".gitignore"} {
		if err := os.RemoveAll(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.out"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The project's own CI.
	if err := os.MkdirAll(filepath.Join(dir, ".github/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".github/workflows/ci.yml"), []byte("ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	zoidberg := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := command()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := zoidberg("release-setup")
	if err != nil || !strings.Contains(out, "created .goreleaser.yaml and .github/workflows/release.yml\n") {
		t.Fatalf("release-setup: %v\n%s", err, out)
	}
	if cfg := read(t, dir, ".goreleaser.yaml"); !strings.Contains(cfg, "binary: ops\n") {
		t.Errorf(".goreleaser.yaml:\n%s", cfg)
	}
	if ig := read(t, dir, ".gitignore"); ig != "*.out\n/dist/\n" {
		t.Errorf(".gitignore: %q", ig)
	}
	if ci := read(t, dir, ".github/workflows/ci.yml"); ci != "ours\n" {
		t.Errorf("the project's CI changed: %q", ci)
	}
	// Again: it refuses, and changes nothing.
	if err := os.WriteFile(".goreleaser.yaml", []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := zoidberg("release-setup"); err == nil || !strings.Contains(out, "Error: .github/workflows/release.yml and .goreleaser.yaml already exist; remove them first") {
		t.Errorf("second release-setup: %v\n%s", err, out)
	}
	if cfg := read(t, dir, ".goreleaser.yaml"); cfg != "mine\n" {
		t.Errorf("replaced .goreleaser.yaml: %q", cfg)
	}
	if ig := read(t, dir, ".gitignore"); ig != "*.out\n/dist/\n" {
		t.Errorf(".gitignore after a refusal: %q", ig)
	}

	// Not a project.
	t.Chdir(t.TempDir())
	if out, err := zoidberg("release-setup"); err == nil || !strings.Contains(out, "inside a project made by zoidberg init") {
		t.Errorf("outside a project: %v\n%s", err, out)
	}
}

// The release setup pins the same actions and GoReleaser as zoidberg's own
// workflows and release config.
func TestReleasePinsMatchOurs(t *testing.T) {
	uses := regexp.MustCompile(`(?m)^\s*- uses: (\S+)@(\S+) # (\S+)$`)
	goreleaser := regexp.MustCompile(`(?m)^\s*version: (v\S+)$|goreleaser/v2@(v\S+)`)
	ours := map[string][]string{} // action -> the uses lines
	var ourGoreleaser []string
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	files = append(files, "../../.goreleaser.yaml")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range uses.FindAllStringSubmatch(string(b), -1) {
			ours[m[1]] = append(ours[m[1]], m[2]+" "+m[3])
		}
		for _, m := range goreleaser.FindAllStringSubmatch(string(b), -1) {
			ourGoreleaser = append(ourGoreleaser, m[1]+m[2])
		}
	}
	if len(ours) == 0 || len(ourGoreleaser) == 0 {
		t.Fatal("found no pins in zoidberg's own workflows")
	}
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".goreleaser.yaml", ciFile, ".github/workflows/release.yml"} {
		text := read(t, dir, name)
		for _, m := range uses.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(ours[m[1]], m[2]+" "+m[3]) {
				t.Errorf("%s: %s@%s # %s, zoidberg's own: %v", name, m[1], m[2], m[3], ours[m[1]])
			}
		}
		for _, m := range goreleaser.FindAllStringSubmatch(text, -1) {
			if v := m[1] + m[2]; !slices.Contains(ourGoreleaser, v) {
				t.Errorf("%s: GoReleaser %s, zoidberg's own: %v", name, v, ourGoreleaser)
			}
		}
	}
}
