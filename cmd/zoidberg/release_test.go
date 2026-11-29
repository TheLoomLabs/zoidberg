package main

import (
	"encoding/base64"
	"flag"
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

var updatePins = flag.Bool("update-pins", false, "rewrite the pins in release.go to zoidberg's own (TestReleasePinsMatchOurs)")

// updateHint says what to do when the pins differ. Dependabot updates the
// actions in .github/workflows and nothing else, so its pull requests fail here
// until the templates follow.
const updateHint = "\nDependabot updated zoidberg's own workflows; the ones zoidberg init writes (the templates in release.go) take the same pins. Run\n\tgo test ./cmd/zoidberg -run TestReleasePinsMatchOurs -update-pins\nand commit the change to cmd/zoidberg/release.go."

// updateReleasePins rewrites release.go, which holds the templates, to use
// the pins zoidberg's own workflows have.
func updateReleasePins(t *testing.T, ours map[string][]string, goreleaser string) {
	t.Helper()
	b, err := os.ReadFile("release.go")
	if err != nil {
		t.Fatal(err)
	}
	// Not anchored to the start of the line: a template line can follow a
	// Go string concatenation, as the setup-go line after privateAccess does.
	inSource := regexp.MustCompile(`- uses: (\S+)@(\S+) # (\S+)`)
	text := inSource.ReplaceAllStringFunc(string(b), func(use string) string {
		m := inSource.FindStringSubmatch(use)
		if pins := ours[m[1]]; len(pins) > 0 {
			sha, version, _ := strings.Cut(pins[0], " ")
			return "- uses: " + m[1] + "@" + sha + " # " + version
		}
		return use
	})
	text = regexp.MustCompile(`(version: |goreleaser/v2@)v\d\S*`).ReplaceAllString(text, "${1}"+goreleaser)
	if err := os.WriteFile("release.go", []byte(text), 0o644); err != nil {
		t.Fatal(err)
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
	if *updatePins {
		updateReleasePins(t, ours, ourGoreleaser[0])
		t.Log("release.go now has zoidberg's own pins; commit it, and run the tests again")
		return
	}
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	drift := false
	for _, name := range []string{".goreleaser.yaml", ciFile, ".github/workflows/release.yml"} {
		text := read(t, dir, name)
		for _, m := range uses.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(ours[m[1]], m[2]+" "+m[3]) {
				t.Errorf("%s: %s@%s # %s, zoidberg's own: %v", name, m[1], m[2], m[3], ours[m[1]])
				drift = true
			}
		}
		for _, m := range goreleaser.FindAllStringSubmatch(text, -1) {
			if v := m[1] + m[2]; !slices.Contains(ourGoreleaser, v) {
				t.Errorf("%s: GoReleaser %s, zoidberg's own: %v", name, v, ourGoreleaser)
				drift = true
			}
		}
	}
	if drift {
		t.Error(updateHint)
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

// With --private, both workflows give git the token for each private
// repository before the go command needs the modules, and fail at once,
// saying what to add, without it. The token is never printed, and GOPRIVATE
// keeps what an earlier step set.
func TestPrivateAccessStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	repos, err := privateRepos([]string{"github.com/acme-consulting/steps", "github.com/acme-consulting/other/v2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Private: repos}); err != nil {
		t.Fatal(err)
	}
	const step = "Access to private modules"
	for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
		workflow := read(t, dir, name)
		script, at := stepScript(t, workflow, step)
		if goAt := strings.Index(workflow, "run: go "); goAt < 0 || strings.Count(workflow[:goAt], "\n") < at {
			t.Errorf("%s: the go command runs before the access step", name)
		}
		if n := strings.Count(workflow, "- name: "+step); n != 1 {
			t.Errorf("%s has %d access steps, want 1", name, n)
		}
		bash := func(token, goprivate string) (string, string, error) {
			home := t.TempDir()
			envFile := filepath.Join(home, "github_env")
			cmd := exec.Command("bash", "-e", "-c", script)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GITHUB_ENV=" + envFile, privateSecret + "=" + token}
			if goprivate != "" {
				cmd.Env = append(cmd.Env, "GOPRIVATE="+goprivate)
			}
			out, err := cmd.CombinedOutput()
			return string(out), home, err
		}

		out, _, err := bash(" \n", "")
		if err == nil || !strings.Contains(out, "::error::Add the repository secret PRIVATE_MODULES_TOKEN: a token with read-only access to the contents of github.com/acme-consulting/steps, github.com/acme-consulting/other.") {
			t.Errorf("%s without the secret: %v\n%s", name, err, out)
		}

		const token = "tok-not-a-real-one"
		// Pasted with a newline and spaces, as a secret often is: it is trimmed.
		out, home, err := bash(" "+token+" \n", "")
		if err != nil || strings.Contains(out, token) {
			t.Errorf("%s with the secret: %v\n%s", name, err, out)
		}
		if env, _ := os.ReadFile(filepath.Join(home, "github_env")); string(env) != "GOPRIVATE=github.com/acme-consulting/steps,github.com/acme-consulting/other\n" {
			t.Errorf("%s: GITHUB_ENV got %q", name, env)
		}
		// An earlier step's GOPRIVATE is kept.
		_, home2, err := bash(token, "github.com/earlier/one")
		if err != nil {
			t.Fatal(err)
		}
		if env, _ := os.ReadFile(filepath.Join(home2, "github_env")); string(env) != "GOPRIVATE=github.com/earlier/one,github.com/acme-consulting/steps,github.com/acme-consulting/other\n" {
			t.Errorf("%s: with GOPRIVATE set, GITHUB_ENV got %q", name, env)
		}
		// git now sends the token to each repository, and to no other.
		gitOut := func(args ...string) string {
			cmd := exec.Command("git", args...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
			b, _ := cmd.Output() // no match exits 1
			return strings.TrimSpace(string(b))
		}
		auth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
		for url, want := range map[string]string{
			"https://github.com/acme-consulting/steps":                                   auth,
			"https://github.com/acme-consulting/other/info/refs?service=git-upload-pack": auth,
			"https://github.com/acme-consulting/steps-other":                             "",
			"https://github.com/acme-consulting/third":                                   "",
			"https://github.com/TheLoomLabs/zoidberg":                                    "",
		} {
			if got := gitOut("config", "--get-urlmatch", "http.extraheader", url); got != want {
				t.Errorf("%s: git sends %q to %s, want %q", name, got, url, want)
			}
		}
	}
}

// Without --private the workflows have no access step, and say nothing of
// private modules or tokens.
func TestNoPrivateNoAccessStep(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ciFile, ".github/workflows/release.yml", ".goreleaser.yaml"} {
		text := strings.ReplaceAll(read(t, dir, name), "GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}", "")
		for _, word := range []string{"private", "token", "extraheader", "secrets."} {
			if strings.Contains(strings.ToLower(text), word) {
				t.Errorf("%s mentions %q:\n%s", name, word, text)
			}
		}
	}
}

// The access step is in both workflows with --private and in neither
// without, as one step of the job: it starts at the indentation of the other
// steps and everything under it is indented further, with no tabs.
func TestWorkflowsHaveTheAccessStep(t *testing.T) {
	for _, private := range [][]string{nil, {"github.com/acme-consulting/steps"}} {
		dir := filepath.Join(t.TempDir(), "ops")
		repos, err := privateRepos(private)
		if err != nil {
			t.Fatal(err)
		}
		if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Private: repos}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
			workflow := read(t, dir, name)
			lines := strings.Split(workflow, "\n")
			at := slices.Index(lines, "      - name: Access to private modules")
			if (at >= 0) != (len(private) > 0) {
				t.Errorf("%s (private %v): the access step is at line %d", name, private, at)
			}
			if at < 0 {
				continue
			}
			// The step's own lines, then the next step at the same indentation.
			for _, l := range lines[at+1:] {
				if strings.HasPrefix(l, "      - ") {
					break
				}
				if strings.Contains(l, "\t") {
					t.Errorf("%s: a tab under the access step: %q", name, l)
				}
				if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "        ") {
					t.Errorf("%s: %q under the access step is not indented as its content", name, l)
				}
			}
			// The line before is a comment of the step, then the step before it
			// is complete: a step line at the step indentation.
			if !strings.HasPrefix(lines[at-1], "      # ") {
				t.Errorf("%s: the step has no comment before it: %q", name, lines[at-1])
			}
		}
	}
}

func TestPrivateRepos(t *testing.T) {
	got, err := privateRepos([]string{" github.com/acme-consulting/steps ", "github.com/acme-consulting/steps/v2", "github.com/Acme-Consulting/other/sub/dir"})
	if err != nil || !slices.Equal(got, []string{"github.com/acme-consulting/steps", "github.com/Acme-Consulting/other"}) {
		t.Errorf("privateRepos = %v, %v", got, err)
	}
	if got, err := privateRepos(nil); got != nil || err != nil {
		t.Errorf("no paths: %v, %v", got, err)
	}
	for in, want := range map[string]string{
		"gitlab.com/acme/steps":         `want a module on GitHub`,
		"github.com/acme":               `want a module on GitHub`,
		"https://github.com/acme/steps": `want a module on GitHub`,
		"github.com/acme/steps;touch x": `want a module on GitHub`,
		"github.com/acme/*":             `want a module on GitHub`,
		"":                              `want a module on GitHub`,
		"github.com/acme/steps,github.com/acme/other": `want a module on GitHub`,
		"github.com/acme/steps.git":                   `without .git`,
		"github.com/other-owner/steps":                `covers the repositories of one owner`,
	} {
		paths := []string{in}
		if want == `covers the repositories of one owner` {
			paths = []string{"github.com/acme/first", in}
		}
		if _, err := privateRepos(paths); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("privateRepos(%q) = %v, want an error with %q", in, err, want)
		}
	}
}

// The case check reads go.mod's require lines, and nothing else.
func TestRequiredFromGitHub(t *testing.T) {
	got := requiredFromGitHub(`module github.com/Me/tool // github.com/Comment/one

go 1.27.4

require github.com/a/single v1.0.0 // see github.com/Comment/two

require (
	github.com/b/block v1.0.0
	example.com/x v1.0.0 // indirect, github.com/Comment/three
	github.com/c/other/v2 v2.0.0
)

replace github.com/b/block => github.com/Fork/block v1.0.1
`)
	if want := []string{"github.com/a/single", "github.com/b/block", "github.com/c/other"}; !slices.Equal(got, want) {
		t.Errorf("requiredFromGitHub = %v, want %v", got, want)
	}
}

// --private is a flag of init and release-setup: init writes the step into
// both workflows and says which secret to add; release-setup writes it into
// release.yml only.
func TestPrivateFlag(t *testing.T) {
	zoidberg := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := command()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	t.Chdir(t.TempDir())
	out, err := zoidberg("init", "ops", "--module", "example.com/ops", "--private", "github.com/acme-consulting/steps", "--private", "github.com/acme-consulting/other")
	if err != nil || !strings.Contains(out, "add the secret PRIVATE_MODULES_TOKEN: a token with read-only access to github.com/acme-consulting/steps, github.com/acme-consulting/other\n") {
		t.Fatalf("init: %v\n%s", err, out)
	}
	for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
		if wf := read(t, "ops", name); !strings.Contains(wf, "- name: Access to private modules") {
			t.Errorf("%s has no access step:\n%s", name, wf)
		}
	}
	if out, err := zoidberg("init", "bad", "--private", "gitlab.com/a/b"); err == nil || !strings.Contains(out, "want a module on GitHub") {
		t.Errorf("init with a GitLab module: %v\n%s", err, out)
	}
	if _, err := os.Stat("bad"); err == nil {
		t.Error("a refused init made the project")
	}

	// release-setup refuses a case that differs from go.mod's.
	gomod, err := os.ReadFile("ops/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("ops/go.mod", append(gomod, "\nrequire github.com/acme-consulting/steps v1.0.0\n"...), 0o644); err != nil {
		t.Fatal(err)
	}

	// release-setup in a project that has none.
	t.Chdir("ops")
	for _, f := range []string{".goreleaser.yaml", ".github/workflows/release.yml"} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	ci := read(t, ".", ciFile)
	if out, err := zoidberg("release-setup", "--private", "github.com/Acme-Consulting/steps"); err == nil || !strings.Contains(out, "go.mod has github.com/acme-consulting/steps, and the case must match exactly") {
		t.Errorf("release-setup with another case: %v\n%s", err, out)
	}
	if _, err := os.Stat(".goreleaser.yaml"); err == nil {
		t.Error("a refused release-setup wrote files")
	}
	out, err = zoidberg("release-setup", "--private", "github.com/acme-consulting/steps/v2")
	if err != nil || !strings.Contains(out, "add the secret PRIVATE_MODULES_TOKEN: a token with read-only access to github.com/acme-consulting/steps\n") {
		t.Fatalf("release-setup: %v\n%s", err, out)
	}
	if wf := read(t, ".", ".github/workflows/release.yml"); !strings.Contains(wf, "GOPRIVATE=${GOPRIVATE:+$GOPRIVATE,}github.com/acme-consulting/steps\"") {
		t.Errorf("release.yml:\n%s", wf)
	}
	if read(t, ".", ciFile) != ci {
		t.Error("release-setup changed ci.yml")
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
