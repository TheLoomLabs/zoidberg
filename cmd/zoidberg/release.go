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

// writeCI writes the workflow that tests every push into the project in dir.
func writeCI(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
		return err
	}
	return render(filepath.Join(dir, ciFile), ciTmpl, nil)
}

// writeRelease writes the release setup for tool into the project in dir.
// It refuses to replace any file that is already there.
func writeRelease(dir, tool string) error {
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
	data := struct{ Tool, Zoidberg string }{tool, modulePath}
	for name, tmpl := range releaseFiles {
		if err := render(filepath.Join(dir, name), tmpl, data); err != nil {
			return err
		}
	}
	// GoReleaser writes its archives to dist/, which isn't for committing.
	return ignore(dir, "/dist/")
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

// The templates use [[ ]], so that GoReleaser's and GitHub Actions' {{ }}
// stay as they are.

var goreleaserTmpl = template.Must(template.New(".goreleaser.yaml").Delims("[[", "]]").Parse(`# Builds [[.Tool]] for Linux and macOS when a tag such as v1.2.0 is pushed:
# .github/workflows/release.yml runs it, and it publishes the archives and
# checksums.txt as a GitHub release. To try it without publishing (it writes
# dist/):
#
#	go run github.com/goreleaser/goreleaser/v2@v2.20.2 release --snapshot --clean
#
# If you ship [[.Tool]] another way, delete this file and release.yml.
version: 2

builds:
  - binary: [[.Tool]]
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

var ciTmpl = template.Must(template.New("ci.yml").Parse(`# Tests every push to main and every pull request. Releases are in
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
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: go vet ./...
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
# this file and .goreleaser.yaml.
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
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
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
