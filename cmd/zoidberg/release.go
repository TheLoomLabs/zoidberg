package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// releaseFiles are the files of a project's release setup: a GoReleaser
// config and a GitHub Actions workflow that releases a pushed tag. init also
// writes ciFile, a workflow that tests every push; release-setup leaves a
// project's own CI alone. Their action and GoReleaser versions are
// zoidberg's own, which a test keeps the same.
var releaseFiles = map[string]*template.Template{
	".goreleaser.yaml":              goreleaserTmpl,
	".github/workflows/release.yml": releaseTmpl,
}

const ciFile = ".github/workflows/ci.yml"

// privateSecret names the repository secret the workflows fetch a team's
// private modules with.
const privateSecret = "PRIVATE_MODULES_TOKEN"

// workflowData is what the release templates are filled in with.
type workflowData struct {
	Tool string
	// Zoidberg is zoidberg's module path.
	Zoidberg string
	// Private is the team's own private repositories, as host/owner/repo
	// from privateRepos; empty when there are none.
	Private []string
	Secret  string
}

func newWorkflowData(tool string, private []string) workflowData {
	return workflowData{Tool: tool, Zoidberg: modulePath, Private: private, Secret: privateSecret}
}

// Paths is the repositories as a GOPRIVATE list.
func (d workflowData) Paths() string { return strings.Join(d.Private, ",") }

// Listed is the repositories as a list for a person to read.
func (d workflowData) Listed() string { return strings.Join(d.Private, ", ") }

var repoSegmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// privateRepos turns the module paths of a team's private modules, such as
// github.com/acme-consulting/steps/v2, into the repositories that hold them,
// github.com/acme-consulting/steps. Git is given the token per repository,
// and a fine-grained token belongs to one owner, so every path must be on
// GitHub and have the same owner.
func privateRepos(paths []string) ([]string, error) {
	var repos []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		parts := strings.Split(p, "/")
		if len(parts) < 3 || parts[0] != "github.com" ||
			!repoSegmentRE.MatchString(parts[1]) || !repoSegmentRE.MatchString(parts[2]) {
			return nil, fmt.Errorf("--private %q: want a module on GitHub, such as github.com/acme-consulting/steps", p)
		}
		if strings.HasSuffix(parts[2], ".git") {
			return nil, fmt.Errorf("--private %q: write the module path, without .git", p)
		}
		repo := strings.Join(parts[:3], "/")
		if len(repos) > 0 && !strings.EqualFold(strings.Split(repos[0], "/")[1], parts[1]) {
			return nil, fmt.Errorf("--private %q: the token is one fine-grained token, which covers the repositories of one owner; %s is %s's, and %s is not", p, repos[0], strings.Split(repos[0], "/")[1], parts[1])
		}
		if !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	return repos, nil
}

// writeCI writes the workflow that tests every push into the project in dir.
func writeCI(dir, tool string, private []string) error {
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		return err
	}
	return render(filepath.Join(dir, ciFile), ciTmpl, newWorkflowData(tool, private))
}

// writeRelease writes the release setup for tool into the project in dir.
// It refuses to replace any file that is already there.
func writeRelease(dir, tool string, private []string) error {
	var there []string
	for name := range releaseFiles {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			there = append(there, name)
		}
	}
	switch slices.Sort(there); len(there) {
	case 0:
	case 1:
		return fmt.Errorf("%s already exists; remove it first to replace it", there[0])
	default:
		return fmt.Errorf("%s already exist; remove them first to replace them", strings.Join(there, " and "))
	}
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		return err
	}
	data := newWorkflowData(tool, private)
	for name, tmpl := range releaseFiles {
		if err := render(filepath.Join(dir, name), tmpl, data); err != nil {
			return err
		}
	}
	// GoReleaser writes its archives to dist/, which isn't for committing.
	return ignore(dir, "/dist/")
}

// privateStepTmpl is the access step alone, as the workflows have it.
var privateStepTmpl = template.Must(template.New("private").Delims("[[", "]]").Parse(privateAccess))

// privateStep is the access step for repos, as init writes it: the lines that
// begin at its comment and end with the line that sets GOPRIVATE. Every
// release that writes it (v0.11.0 on) writes this text; if it changes, keep
// recognising the old text in withPrivateStep, so that a workflow written by
// an older zoidberg is still taken as ours.
func privateStep(repos []string) string {
	var b strings.Builder
	if err := privateStepTmpl.Execute(&b, newWorkflowData("", repos)); err != nil {
		panic(err) // the template and its data are ours
	}
	return b.String()
}

const (
	privateStepFirstLine = "      # Go fetches the private modules with git, which sends a read-only token\n"
	privateStepName      = "- name: Access to private modules"
	setupGoLine          = "      - uses: actions/setup-go@"
)

var goPrivateRE = regexp.MustCompile(`(?m)^          echo "GOPRIVATE=\$\{GOPRIVATE:\+\$GOPRIVATE,\}([^"]*)" >> "\$GITHUB_ENV"\n`)

// withPrivateStep returns the workflow with its access step covering repos:
// the step added before each setup-go step when the file has none, or, when
// the file has zoidberg's own step (in every job that has it), each replaced.
// "Zoidberg's own" is byte for byte, for some list of repositories. changed
// is false when it already covers repos. A file where neither is so (a
// hand-edited step, no setup-go step at the indentation init writes, or
// Windows line endings) is a problem: why is a sentence, and the file is left
// alone. A job added later, with no step of its own, gets it too.
func withPrivateStep(text string, repos []string) (out string, changed bool, was []string, why string) {
	want := privateStep(repos)
	differs := "its step \"Access to private modules\" differs from the step this version writes (edited by hand, or written by an older zoidberg)"
	if strings.Contains(text, "\r\n") {
		return "", false, nil, "it has Windows line endings (CRLF), which the step this version writes doesn't"
	}
	type block struct{ start, end int }
	var blocks []block
	for pos := 0; ; {
		i := strings.Index(text[pos:], privateStepFirstLine)
		if i < 0 {
			break
		}
		start := pos + i
		m := goPrivateRE.FindStringSubmatchIndex(text[start:])
		if m == nil {
			return "", false, nil, differs
		}
		end := start + m[1]
		blockWas := strings.Split(text[start+m[2]:start+m[3]], ",")
		if text[start:end] != privateStep(blockWas) {
			return "", false, nil, differs
		}
		if was == nil {
			was = blockWas
		}
		blocks = append(blocks, block{start, end})
		pos = end
	}
	if len(blocks) != strings.Count(text, privateStepName) {
		return "", false, nil, differs // a step with that name whose comment lines were changed
	}
	if len(blocks) == 0 {
		n := strings.Count(text, "\n"+setupGoLine) + btoi(strings.HasPrefix(text, setupGoLine))
		if n == 0 {
			return "", false, nil, "it has no step \"actions/setup-go\" at the indentation init writes, to put the step before"
		}
		return strings.ReplaceAll("\n"+text, "\n"+setupGoLine, "\n"+want+setupGoLine)[1:], true, nil, ""
	}
	out = text
	for k := len(blocks) - 1; k >= 0; k-- { // from the end, so the offsets before stay right
		out = out[:blocks[k].start] + want + out[blocks[k].end:]
	}
	out = coverLateJobs(out, want)
	return out, out != text, was, ""
}

// jobHeaderRE is the line that starts a job: two spaces and a name, as init
// writes them. A job whose name is quoted isn't found, and a job added after
// it gets no step of its own.
var jobHeaderRE = regexp.MustCompile(`(?m)^  [A-Za-z0-9_-]+:\n`)

// coverLateJobs adds the step before the setup-go step of each job that has
// none: a job added to the workflow after the step was. text's steps are all
// want; a job has the step when one lies between its header, a line of two
// spaces and a name, and the next job's.
func coverLateJobs(text, want string) string {
	headers := jobHeaderRE.FindAllStringIndex(text, -1)
	for from := len(text); ; {
		a := strings.LastIndex(text[:from], "\n"+setupGoLine)
		if a < 0 {
			return text
		}
		a++ // the line's start
		from = a
		jobStart, jobEnd := 0, len(text)
		for _, h := range headers {
			if h[0] < a {
				jobStart = h[0]
			} else {
				jobEnd = h[0]
				break
			}
		}
		// The step anywhere in the job counts, also after setup-go where someone moved it:
		// a second one would be a duplicate.
		if !strings.Contains(text[jobStart:jobEnd], privateStepName) {
			text = text[:a] + want + text[a:]
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// privateEdit is a workflow file with its access step in place.
type privateEdit struct {
	name, text string
	was        []string // the repositories its step covered; nil when it had none
}

// planPrivate works out the edits that make the workflows of the project in
// dir give git a token for repos, for ci.yml and release.yml, whichever of
// them there are. It writes nothing. When one needs a hand edit, it is an
// error that says which and shows the step to paste.
func planPrivate(dir string, repos []string) ([]privateEdit, error) {
	var edits []privateEdit
	var problems []string
	for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		text, changed, was, why := withPrivateStep(string(b), repos)
		switch {
		case why != "":
			problems = append(problems, name+": "+why)
		case changed:
			// Before anything is written, since release-setup may write the
			// release files next: a file that can't be written stops it all.
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().Perm()&0o200 == 0 {
				problems = append(problems, name+": it is read-only")
			}
			edits = append(edits, privateEdit{name, text, was})
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("nothing was changed: %s\nPut this step in the job, before the step that runs actions/setup-go, in each workflow that builds the tool (replacing the old step if it has one):\n\n%s", strings.Join(problems, "; "), privateStep(repos))
	}
	return edits, nil
}

// applyPrivate writes the edits, and returns the ones it wrote. Each file is
// written beside itself first and the files are renamed over the originals
// once all are written, so a failed write leaves every workflow as it was.
func applyPrivate(dir string, edits []privateEdit) ([]privateEdit, error) {
	var tmps []string
	cleanup := func() {
		for _, t := range tmps {
			os.Remove(t)
		}
	}
	var targets []string // the files themselves: a workflow can be a symlink
	for _, e := range edits {
		path, err := filepath.EvalSymlinks(filepath.Join(dir, e.name))
		if err != nil {
			cleanup()
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			cleanup()
			return nil, err
		}
		if info.Mode().Perm()&0o200 == 0 {
			cleanup()
			return nil, fmt.Errorf("%s is read-only; nothing was changed", e.name)
		}
		tmp := path + ".zoidberg-new"
		tmps = append(tmps, tmp)
		targets = append(targets, path)
		if err := os.WriteFile(tmp, []byte(e.text), info.Mode().Perm()); err != nil {
			cleanup()
			return nil, err
		}
		if err := os.Chmod(tmp, info.Mode().Perm()); err != nil { // the umask doesn't apply
			cleanup()
			return nil, err
		}
	}
	var written []privateEdit
	for k, e := range edits {
		if err := os.Rename(tmps[k], targets[k]); err != nil {
			cleanup()
			return written, err
		}
		written = append(written, e)
	}
	return written, nil
}

// ignore adds pattern to dir's .gitignore unless a line there already is
// pattern.
func ignore(dir, pattern string) error {
	path := filepath.Join(dir, ".gitignore")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		pattern = "\n" + pattern
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, pattern)
	return errors.Join(err, f.Close())
}

var toolNameRE = regexp.MustCompile(`(?m)^const name = "([a-z][a-z0-9-]*)"$`)

// projectTool is the name of the tool in the project in dir, from the
// main.go zoidberg init wrote.
func projectTool(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, registry)); err != nil {
		return "", fmt.Errorf("no %s in %s; run zoidberg release-setup inside a project made by zoidberg init", registry, dir)
	}
	src, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		return "", err
	}
	m := toolNameRE.FindSubmatch(src)
	if m == nil {
		return "", fmt.Errorf(`main.go has no line const name = "<tool>", which zoidberg init writes; the release setup needs the tool's name`)
	}
	return string(m[1]), nil
}

var goModGitHubRE = regexp.MustCompile(`github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+`)

// requiredFromGitHub is the GitHub repositories that go.mod requires, as
// written there: the require lines only, not comments or other directives.
func requiredFromGitHub(gomod string) []string {
	var used []string
	inBlock := false
	for line := range strings.Lines(gomod) {
		line, _, _ = strings.Cut(line, "//")
		line = strings.TrimSpace(line)
		switch {
		case inBlock && line == ")":
			inBlock = false
		case inBlock:
		case line == "require (":
			inBlock = true
			continue
		default:
			rest, ok := strings.CutPrefix(line, "require ")
			if !ok {
				continue
			}
			line = rest
		}
		used = append(used, goModGitHubRE.FindAllString(line, -1)...)
	}
	return used
}

// checkPrivateCase refuses a private repository that the go.mod in dir
// requires with different capital letters: Go's GOPRIVATE and git's http.<url>
// setting both match the case exactly, so the step would not send the token.
func checkPrivateCase(dir string, repos []string) error {
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil // projectTool has already said this is not a project
	}
	used := requiredFromGitHub(string(mod))
	for _, repo := range repos {
		for _, u := range used {
			if u != repo && strings.EqualFold(u, repo) {
				return fmt.Errorf("--private %s: go.mod has %s, and the case must match exactly; write it as in go.mod", repo, u)
			}
		}
	}
	return nil
}

// The templates use [[ ]], so that GoReleaser's and GitHub Actions' {{ }}
// stay as they are.

var goreleaserTmpl = template.Must(template.New(".goreleaser.yaml").Delims("[[", "]]").Parse(`# Builds [[.Tool]] for Linux and macOS when a tag such as v1.2.0 is pushed:
# .github/workflows/release.yml runs it, and it publishes the archives and
# checksums.txt as a GitHub release. To try it without publishing (it writes
# dist/):
#
#	go run github.com/goreleaser/goreleaser/v2@v2.20.2 release --snapshot --clean
#
# If you ship [[.Tool]] another way, delete this file, release.yml and the
# GoReleaser step at the end of ci.yml.
version: 2

builds:
  - binary: "[[.Tool]]" # quoted: a tool can be named null or yes
    env:
      - CGO_ENABLED=0
    # Linux and macOS only: zoidberg runs steps through a Unix shell.
    goos: [linux, darwin]
    goarch: [amd64, arm64]
    flags:
      - -trimpath
    # What [[.Tool]] --version prints: the tag, such as v1.2.0.
    ldflags:
      - -s -w -X [[.Zoidberg]]/cli.Version={{ if .IsSnapshot }}{{ .Version }}{{ else }}{{ .Tag }}{{ end }}
    mod_timestamp: "{{ .CommitTimestamp }}"

archives:
  - formats: [tar.gz]
    files:
      - DOCS.md

checksum:
  name_template: checksums.txt

changelog:
  sort: asc
`))

// privateAccess is the step both workflows run, when the tool has private
// modules, before the go command needs them. It adds to GOPRIVATE, so a step
// that sets it earlier keeps its value.
const privateAccess = `[[if .Private]]      # Go fetches the private modules with git, which sends a read-only token
      # from the repository secret [[.Secret]] to those repositories only.
      - name: Access to private modules
        env:
          [[.Secret]]: ${{ secrets.[[.Secret]] }}
        run: |
          # A token pasted with a newline or spaces would break the header.
          token=$(printf %s "$[[.Secret]]" | tr -d ' \t\r\n')
          if [ -z "$token" ]; then
            echo "::error::Add the repository secret [[.Secret]]: a token with read-only access to the contents of [[.Listed]]."
            exit 1
          fi
          auth=$(printf 'x-access-token:%s' "$token" | openssl base64 -A)
          echo "::add-mask::$auth"
          # http.<url> matches whole path segments: the header goes to each
          # repository and not to one whose name only starts the same way.
[[- range .Private]]
          git config --global "http.https://[[.]].extraheader" "Authorization: Basic $auth"
[[- end]]
          echo "GOPRIVATE=${GOPRIVATE:+$GOPRIVATE,}[[.Paths]]" >> "$GITHUB_ENV"
[[end]]`

var ciTmpl = template.Must(template.New("ci.yml").Delims("[[", "]]").Parse(`# Tests every push to main and every pull request. Releases are in
# release.yml.
name: CI

on:
  push:
    branches: [main]
  pull_request:

permissions:
  contents: read

jobs:
  test:
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
` + privateAccess + `      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: go.mod
      - run: go vet ./...
      # What is wrong with how the actions are written, before any run.
      - run: go run . lint
      - run: go test -race ./...
      # A broken release config fails here, before anything is tagged.
      - uses: goreleaser/goreleaser-action@a4f02ab5355a589de60d917a659ce617ed19b3de # v7.3.0
        with:
          distribution: goreleaser
          version: v2.20.2
          args: check
`))

var releaseTmpl = template.Must(template.New("release.yml").Delims("[[", "]]").Parse(`# Releases [[.Tool]] when a tag such as v1.2.0 is pushed:
#
#	git tag v1.2.0 && git push origin v1.2.0
#
# It tests the tagged commit, then GoReleaser (.goreleaser.yaml) builds it
# and publishes a GitHub release. If you ship [[.Tool]] another way, delete
# this file and .goreleaser.yaml, and the GoReleaser step at the end of ci.yml.
name: Release

on:
  push:
    tags: ['v*']

permissions:
  contents: write # to publish the release

jobs:
  release:
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          fetch-depth: 0 # the changelog needs the history since the last tag
          persist-credentials: false
` + privateAccess + `      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: go.mod
      - run: go vet ./...
      - run: go test -race ./...
      - uses: goreleaser/goreleaser-action@a4f02ab5355a589de60d917a659ce617ed19b3de # v7.3.0
        with:
          distribution: goreleaser
          version: v2.20.2
          args: release --clean
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
`))
