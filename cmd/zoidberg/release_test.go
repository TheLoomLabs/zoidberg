package main

import (
	"encoding/base64"
	"os"
	"os/exec"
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
	if cfg := read(t, dir, ".goreleaser.yaml"); !strings.Contains(cfg, `binary: "ops" #`) ||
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
	if cfg := read(t, dir, ".goreleaser.yaml"); !strings.Contains(cfg, `binary: "ops" #`) {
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

// stepScript is the run: | script of the step named name in a workflow,
// and the line the step starts on.
func stepScript(t *testing.T, workflow, name string) (string, int) {
	t.Helper()
	lines := strings.Split(workflow, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "- name: "+name })
	if start < 0 {
		t.Fatalf("no step %q in:\n%s", name, workflow)
	}
	run := start + slices.IndexFunc(lines[start:], func(l string) bool { return strings.TrimSpace(l) == "run: |" })
	indent := len(lines[run]) - len(strings.TrimLeft(lines[run], " ")) + 2
	var script []string
	for _, l := range lines[run+1:] {
		if strings.TrimSpace(l) != "" && len(l)-len(strings.TrimLeft(l, " ")) < indent {
			break
		}
		script = append(script, strings.TrimPrefix(l, strings.Repeat(" ", indent)))
	}
	return strings.Join(script, "\n"), start
}

// Both workflows give git the read token for zoidberg's repository before
// the go command needs the module, and fail at once, saying what to add,
// without it. The token is never printed.
func TestPrivateAccessStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
		workflow := read(t, dir, name)
		script, at := stepScript(t, workflow, "Access to the private zoidberg module")
		if goAt := strings.Index(workflow, "run: go "); goAt < 0 || strings.Count(workflow[:goAt], "\n") < at {
			t.Errorf("%s: the go command runs before the access step", name)
		}
		bash := func(token string) (string, string, error) {
			home := t.TempDir()
			envFile := filepath.Join(home, "github_env")
			cmd := exec.Command("bash", "-e", "-c", script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GITHUB_ENV=" + envFile, readSecret + "=" + token}
			out, err := cmd.CombinedOutput()
			return string(out), home, err
		}

		out, _, err := bash(" \n")
		if err == nil || !strings.Contains(out, "::error::Add the repository secret ZOIDBERG_READ_TOKEN: a fine-grained token with read-only access to the contents of TheLoomLabs/zoidberg.") {
			t.Errorf("%s without the secret: %v\n%s", name, err, out)
		}

		const token = "tok-not-a-real-one"
		// Pasted with a newline, as a secret often is: it is trimmed.
		out, home, err := bash(token + "\n")
		if err != nil || strings.Contains(out, token) {
			t.Errorf("%s with the secret: %v\n%s", name, err, out)
		}
		if env, _ := os.ReadFile(filepath.Join(home, "github_env")); string(env) != "GOPRIVATE=github.com/TheLoomLabs/zoidberg\n" {
			t.Errorf("%s: GITHUB_ENV got %q", name, env)
		}
		// git now sends the token to zoidberg's repository, and to no other.
		gitOut := func(args ...string) string {
			cmd := exec.Command("git", args...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
			b, _ := cmd.Output() // no match exits 1
			return strings.TrimSpace(string(b))
		}
		auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
		for url, want := range map[string]string{
			"https://github.com/TheLoomLabs/zoidberg":                                   auth,
			"https://github.com/TheLoomLabs/zoidberg/info/refs?service=git-upload-pack": auth,
			"https://github.com/TheLoomLabs/zoidberg-other":                             "",
			"https://github.com/TheLoomLabs/other":                                      "",
		} {
			if got := gitOut("config", "--get-urlmatch", "http.extraheader", url); got != want {
				t.Errorf("%s: git sends %q to %s, want %q", name, got, url, want)
			}
		}
	}
}

// The templates get zoidberg's module path and repository from modulePath,
// not from a copy of their own.
func TestReleaseTemplatesUseModulePath(t *testing.T) {
	src, err := os.ReadFile("release.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "TheLoomLabs") {
		t.Error("release.go names zoidberg's repository itself; use modulePath")
	}
}
