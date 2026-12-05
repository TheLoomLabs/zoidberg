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
	if wf := read(t, dir, ".github/workflows/ci.yml"); !strings.Contains(wf, "args: check") || strings.Contains(wf, "release --clean") || !strings.Contains(wf, "- run: go run . lint\n") {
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
	// The project's CI gets the step too, with the list given: init wrote it
	// for two modules, and release-setup was given one.
	if got := read(t, ".", ciFile); got == ci || !strings.Contains(got, "GOPRIVATE=${GOPRIVATE:+$GOPRIVATE,}github.com/acme-consulting/steps\"") || strings.Contains(got, "other") {
		t.Errorf("ci.yml:\n%s", got)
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

// runIn runs zoidberg with args in dir and returns its output.
func runIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	t.Chdir(dir)
	var out strings.Builder
	cmd := command()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// newTool makes a project with init, with the private modules, if any.
func newTool(t *testing.T, private ...string) string {
	t.Helper()
	repos, err := privateRepos(private)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Private: repos}); err != nil {
		t.Fatal(err)
	}
	return dir
}

const (
	repoSteps = "github.com/acme/steps"
	repoMore  = "github.com/acme/more"
)

var workflows = []string{".github/workflows/ci.yml", ".github/workflows/release.yml"}

// release-setup --private on a tool that exists gives its workflows the step
// the way init --private writes it, byte for byte: a tool that took its
// private module later is the tool that had it from the start.
func TestReleaseSetupPrivateOnAnExistingTool(t *testing.T) {
	want := newTool(t, repoSteps)
	dir := newTool(t)
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || strings.Count(out, "added the step") != 2 || !strings.Contains(out, "PRIVATE_MODULES_TOKEN") {
		t.Fatalf("release-setup --private: %v\n%s", err, out)
	}
	for _, f := range workflows {
		if got, w := read(t, dir, f), read(t, want, f); got != w {
			t.Errorf("%s differs from what init --private writes:\n%s\nwant:\n%s", f, got, w)
		}
	}
	// The same list again changes nothing.
	out, err = runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || !strings.Contains(out, "nothing to change") {
		t.Errorf("again: %v\n%s", err, out)
	}
	// Another list replaces the step's list, which the message says, and the
	// files are what init with that list writes.
	other := newTool(t, repoSteps, repoMore)
	out, err = runIn(t, dir, "release-setup", "--private", repoSteps, "--private", repoMore)
	if err != nil || strings.Count(out, "covers "+repoSteps+", "+repoMore+" (it covered "+repoSteps+";") != 2 {
		t.Fatalf("a longer list: %v\n%s", err, out)
	}
	for _, f := range workflows {
		if got, w := read(t, dir, f), read(t, other, f); got != w {
			t.Errorf("%s with two modules differs from init's", f)
		}
	}
	// A shorter list removes one.
	if _, err := runIn(t, dir, "release-setup", "--private", repoMore); err != nil {
		t.Fatal(err)
	}
	only := newTool(t, repoMore)
	for _, f := range workflows {
		if got, w := read(t, dir, f), read(t, only, f); got != w {
			t.Errorf("%s with the shorter list differs from init's", f)
		}
	}
}

// Only the step changes: what a team added to the workflow around it stays.
func TestReleaseSetupPrivateLeavesTheRestOfAFileAlone(t *testing.T) {
	dir := newTool(t)
	f := filepath.Join(dir, ".github/workflows/release.yml")
	edited := strings.Replace(read(t, dir, ".github/workflows/release.yml"), "      - run: go vet ./...", "      # our own note\n      - run: go vet ./...\n      - run: ./scripts/extra.sh", 1)
	edited += "# a comment at the end\n"
	if err := os.WriteFile(f, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil {
		t.Fatal(err)
	}
	if got := strings.Replace(read(t, dir, ".github/workflows/release.yml"), privateStep([]string{repoSteps}), "", 1); got != edited {
		t.Errorf("more than the step changed:\n%s\nwas:\n%s", got, edited)
	}
}

// A step that was edited, or a file with no place for it, is not changed, nor
// is any other file: the error says which and shows the step to paste.
func TestReleaseSetupPrivateRefusesWhatItCannotChangeSafely(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		break_     func(text string) string
	}{
		{"an edited step", "differs from the step this version writes (edited by hand, or written by an older zoidberg)", func(s string) string {
			return strings.Replace(s, "tr -d ' \\t\\r\\n'", "tr -d ' '", 1)
		}},
		{"no setup-go step to put it before", "no step \"actions/setup-go\" at the indentation init writes", func(s string) string {
			return strings.ReplaceAll(s, "      - uses: actions/setup-go@", "    - uses: actions/setup-go@")
		}},
	} {
		dir := newTool(t)
		withStep := newTool(t, repoSteps)
		// release.yml is the one that can't be changed; ci.yml could be, and must stay as it was.
		bad := "release.yml"
		path := ".github/workflows/" + bad
		src := read(t, dir, path)
		if tc.name == "an edited step" {
			src = read(t, withStep, path)
		}
		broken := tc.break_(src)
		if broken == src {
			t.Fatalf("%s: the file wasn't changed to break it", tc.name)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		ciBefore := read(t, dir, ".github/workflows/ci.yml")
		out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was changed") ||
			!strings.Contains(err.Error(), "- name: Access to private modules") {
			t.Errorf("%s: %v\n%s", tc.name, err, out)
		}
		if read(t, dir, path) != broken || read(t, dir, ".github/workflows/ci.yml") != ciBefore {
			t.Errorf("%s: a file was changed", tc.name)
		}
	}
}

// A project from before init wrote the release files gets them with the
// step, and its CI gets the step too, in place: without it the CI fails at the
// first download of the private module.
func TestReleaseSetupPrivateWithoutReleaseFiles(t *testing.T) {
	dir := newTool(t)
	for _, f := range []string{".goreleaser.yaml", ".github/workflows/release.yml"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	want := newTool(t, repoSteps)
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || !strings.Contains(out, "created .goreleaser.yaml") || !strings.Contains(out, "updated .github/workflows/ci.yml") {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, f := range append(workflows, ".goreleaser.yaml") {
		if got, w := read(t, dir, f), read(t, want, f); got != w {
			t.Errorf("%s differs from init --private's", f)
		}
	}
	// A CI that can't take the step stops it before any release file is written.
	dir = newTool(t)
	for _, f := range []string{".goreleaser.yaml", ".github/workflows/release.yml"} {
		os.Remove(filepath.Join(dir, f))
	}
	if err := os.WriteFile(filepath.Join(dir, ".github/workflows/ci.yml"), []byte("ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a CI with no place for the step: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".github/workflows/release.yml")); err == nil {
		t.Error("release.yml was written although the CI couldn't take the step")
	}
}

// The step's script is POSIX shell, so it runs under dash, which is sh on
// Debian and Ubuntu, as well as under bash.
func TestPrivateStepScriptIsPOSIXShell(t *testing.T) {
	step := privateStep([]string{repoSteps, repoMore})
	_, script, ok := strings.Cut(step, "        run: |\n")
	if !ok {
		t.Fatalf("no run: | in the step:\n%s", step)
	}
	var b strings.Builder
	for line := range strings.Lines(script) {
		b.WriteString(strings.TrimPrefix(line, "          "))
	}
	file := filepath.Join(t.TempDir(), "step.sh")
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{"sh", "/bin/dash", "/bin/bash"} {
		path, err := exec.LookPath(sh)
		if err != nil {
			t.Logf("no %s here", sh)
			continue
		}
		if out, err := exec.Command(path, "-n", file).CombinedOutput(); err != nil {
			t.Errorf("%s -n: %v\n%s", sh, err, out)
		}
	}
}

// A workflow with two jobs that run Go gets the step in each, and a second run
// finds both steps as its own: with the same list there is nothing to do, with
// another it replaces both. (A rerun refused its own output once.)
func TestReleaseSetupPrivateWithTwoGoJobs(t *testing.T) {
	dir := newTool(t)
	ci := read(t, dir, ".github/workflows/ci.yml")
	_, steps, ok := strings.Cut(ci, "    steps:\n")
	if !ok {
		t.Fatalf("no steps in ci.yml:\n%s", ci)
	}
	two := ci + "\n  second:\n    runs-on: ubuntu-latest\n    steps:\n" + steps
	if err := os.WriteFile(filepath.Join(dir, ".github/workflows/ci.yml"), []byte(two), 0o644); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		return strings.Count(read(t, dir, ".github/workflows/ci.yml"), "- name: Access to private modules")
	}
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || count() != 2 || !strings.Contains(out, "updated .github/workflows/ci.yml: added the step") {
		t.Fatalf("add: %v, %d steps\n%s", err, count(), out)
	}
	after := read(t, dir, ".github/workflows/ci.yml")
	out, err = runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || !strings.Contains(out, "nothing to change") || read(t, dir, ".github/workflows/ci.yml") != after {
		t.Fatalf("the same list again: %v\n%s", err, out)
	}
	// With nothing changed there is nothing to commit, and the secret is all it says.
	if strings.Contains(out, "commit") || !strings.Contains(out, "next: check that the tool's GitHub repository has the secret PRIVATE_MODULES_TOKEN") {
		t.Errorf("the line after \"nothing to change\":\n%s", out)
	}
	out, err = runIn(t, dir, "release-setup", "--private", repoSteps, "--private", repoMore)
	if err != nil || count() != 2 || strings.Count(read(t, dir, ".github/workflows/ci.yml"), "GOPRIVATE=${GOPRIVATE:+$GOPRIVATE,}"+repoSteps+","+repoMore+"\"") != 2 {
		t.Fatalf("another list: %v, %d steps\n%s", err, count(), out)
	}
	if !strings.Contains(out, "next: commit the workflows, and in the tool's GitHub repository add the secret PRIVATE_MODULES_TOKEN") {
		t.Errorf("the in-place path's last line:\n%s", out)
	}
}

// A workflow with Windows line endings is not given a block with Unix ones.
func TestReleaseSetupPrivateRefusesCRLF(t *testing.T) {
	dir := newTool(t)
	path := filepath.Join(dir, ".github/workflows/release.yml")
	crlf := strings.ReplaceAll(read(t, dir, ".github/workflows/release.yml"), "\n", "\r\n")
	if err := os.WriteFile(path, []byte(crlf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err == nil || !strings.Contains(err.Error(), "Windows line endings") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("CRLF: %v", err)
	}
	if read(t, dir, ".github/workflows/release.yml") != crlf {
		t.Error("the file was changed")
	}
}

// Both workflows are changed or neither: when the second can't be written, the
// first is as it was, and no scratch file is left.
func TestReleaseSetupPrivateWritesBothOrNeither(t *testing.T) {
	dir := newTool(t)
	ci := read(t, dir, ".github/workflows/ci.yml")
	release := read(t, dir, ".github/workflows/release.yml")
	// A directory where release.yml's scratch file goes: writing it fails.
	if err := os.Mkdir(filepath.Join(dir, ".github/workflows/release.yml.zoidberg-new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err == nil {
		t.Fatal("release-setup succeeded although release.yml could not be written")
	}
	if read(t, dir, ".github/workflows/ci.yml") != ci || read(t, dir, ".github/workflows/release.yml") != release {
		t.Error("a workflow was changed although the other could not be")
	}
	if _, err := os.Lstat(filepath.Join(dir, ".github/workflows/ci.yml.zoidberg-new")); err == nil {
		t.Error("a scratch file was left")
	}
}

// A Go job added after the step was has no step of its own, and gets one: it
// is not "nothing to change".
func TestReleaseSetupPrivateCoversAJobAddedLater(t *testing.T) {
	dir := newTool(t)
	path := filepath.Join(dir, ".github/workflows/ci.yml")
	ci := read(t, dir, ".github/workflows/ci.yml")
	_, steps, _ := strings.Cut(ci, "    steps:\n")
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil {
		t.Fatal(err)
	}
	// Now a second job, written by hand, with no step.
	withStep := read(t, dir, ".github/workflows/ci.yml")
	if err := os.WriteFile(path, []byte(withStep+"\n  second:\n    runs-on: ubuntu-latest\n    steps:\n"+steps), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	got := read(t, dir, ".github/workflows/ci.yml")
	if err != nil || strings.Contains(out, "nothing to change") || strings.Count(got, "- name: Access to private modules") != 2 {
		t.Fatalf("%v, %d steps\n%s", err, strings.Count(got, "- name: Access to private modules"), out)
	}
	// And then it is done.
	if out, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil || !strings.Contains(out, "nothing to change") {
		t.Errorf("again: %v\n%s", err, out)
	}
}

// What it says about a job that had no step is not "it covers A (it covered A ...)": the step it
// had covers the same list, and a job that had none got one.
func TestReleaseSetupPrivateSaysAJobThatHadNoStepGotOne(t *testing.T) {
	dir := newTool(t)
	path := filepath.Join(dir, ".github/workflows/ci.yml")
	_, steps, _ := strings.Cut(read(t, dir, ".github/workflows/ci.yml"), "    steps:\n")
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(read(t, dir, ".github/workflows/ci.yml")+"\n  second:\n    runs-on: ubuntu-latest\n    steps:\n"+steps), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	if err != nil || !strings.Contains(out, "to a job that had none") || strings.Contains(out, "it covered") {
		t.Errorf("%v\n%s", err, out)
	}
}

// A step someone moved after setup-go, in a job that has it, is the job's step: a second one
// would be a duplicate.
func TestReleaseSetupPrivateDoesNotDuplicateAStepMovedByHand(t *testing.T) {
	dir := newTool(t)
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".github/workflows/ci.yml")
	text := read(t, dir, ".github/workflows/ci.yml")
	i := strings.Index(text, privateStepFirstLine)
	j := strings.Index(text[i:], setupGoLine)
	if i < 0 || j < 0 {
		t.Fatalf("no step to move in:\n%s", text)
	}
	step, rest := text[i:i+j], text[i+j:]
	// After the setup-go step: its own lines end at the next "      - " line.
	k := strings.Index(rest[len(setupGoLine):], "\n      - ")
	if k < 0 {
		t.Fatal("no step after setup-go")
	}
	k += len(setupGoLine) + 1
	moved := text[:i] + rest[:k] + step + rest[k:]
	if err := os.WriteFile(path, []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runIn(t, dir, "release-setup", "--private", repoSteps)
	got := read(t, dir, ".github/workflows/ci.yml")
	if err != nil || strings.Count(got, "- name: Access to private modules") != 1 {
		t.Errorf("%v, %d steps\n%s", err, strings.Count(got, "- name: Access to private modules"), out)
	}
}

// A workflow that is a symlink is written through, not replaced by a file; a
// file keeps its mode; a read-only one is left alone, with nothing changed.
func TestReleaseSetupPrivateKeepsLinksAndModes(t *testing.T) {
	dir := newTool(t)
	ci := filepath.Join(dir, ".github/workflows/ci.yml")
	real := filepath.Join(dir, "shared-ci.yml")
	if err := os.Rename(ci, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, ci); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(dir, ".github/workflows/release.yml")
	if err := os.Chmod(release, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(ci); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("ci.yml is no longer a symlink: %v, %v", info, err)
	}
	if !strings.Contains(read(t, dir, "shared-ci.yml"), "- name: Access to private modules") {
		t.Error("the file the link points to has no step")
	}
	if info, _ := os.Stat(release); info.Mode().Perm() != 0o664 {
		t.Errorf("release.yml mode = %v, want 0664", info.Mode().Perm())
	}
	if _, err := os.Stat(real + ".zoidberg-new"); err == nil {
		t.Error("a scratch file was left")
	}

	// Read-only: refused, and the other file isn't changed either.
	dir = newTool(t)
	if err := os.Chmod(filepath.Join(dir, ".github/workflows/release.yml"), 0o444); err != nil {
		t.Fatal(err)
	}
	ciBefore := read(t, dir, ".github/workflows/ci.yml")
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("a read-only workflow: %v", err)
	}
	if read(t, dir, ".github/workflows/ci.yml") != ciBefore {
		t.Error("ci.yml was changed although release.yml is read-only")
	}

	// A read-only ci.yml with the release files missing stops release-setup
	// before it writes them: "nothing was changed" is true.
	dir = newTool(t)
	for _, f := range []string{".goreleaser.yaml", ".github/workflows/release.yml"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, ".github/workflows/ci.yml"), 0o444); err != nil {
		t.Fatal(err)
	}
	ignoreBefore, ignoreErr := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if _, err := runIn(t, dir, "release-setup", "--private", repoSteps); err == nil || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a read-only ci.yml, no release files: %v", err)
	}
	for _, f := range []string{".goreleaser.yaml", ".github/workflows/release.yml"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was written although release-setup stopped", f)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, ".gitignore")); string(got) != string(ignoreBefore) || (err == nil) != (ignoreErr == nil) {
		t.Errorf(".gitignore changed although release-setup stopped: %q, %v", got, err)
	}
}
