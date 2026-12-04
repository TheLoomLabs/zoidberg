package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const doc = "<!-- stranger: continued -->\n```sh\ngh attestation verify a.tar.gz --repo x/y \\\n  --signer-workflow x/y/w.yml\necho after\n```\n\nintro\n\n<!-- stranger: first -->\n```console\n$ run one\nout\n$ run two\nError: x\nexit status 1\n$ run three\n```\n\n<!-- stranger: script -->\n```sh\n#!/bin/bash\n\necho hi\n```\n\n```sh\nnot marked\n```\n"

func TestRender(t *testing.T) {
	for _, tc := range []struct{ mode, name, want string }{
		{"cmds", "first", "0\trun one\n1\trun two\n0\trun three\n"},
		{"cmds", "script", "0\t#!/bin/bash\n0\techo hi\n"},
		{"text", "script", "#!/bin/bash\n\necho hi\n"},
		{"cmds", "continued", "0\tgh attestation verify a.tar.gz --repo x/y   --signer-workflow x/y/w.yml\n0\techo after\n"},
	} {
		got, err := render(tc.mode, doc, tc.name)
		if err != nil || got != tc.want {
			t.Errorf("%s %s = %q, %v; want %q", tc.mode, tc.name, got, err, tc.want)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct{ name, doc, find, want string }{
		{"no such marker", doc, "nothing", `no block has the marker "nothing"`},
		{"no block under a marker", "<!-- stranger: a -->\ntext\n", "a", "no closed fenced block directly under it"},
		{"a blank line between", "<!-- stranger: a -->\n\n```sh\nx\n```\n", "a", "no closed fenced block directly under it"},
		{"used twice", "<!-- stranger: a -->\n```sh\nx\n```\n<!-- stranger: a -->\n```sh\ny\n```\n", "a", "used twice"},
		{"no closed fenced block directly under it", "<!-- stranger: a -->\n```sh\nx\n", "a", "no closed fenced block directly under it"},
		{"a console block with no command", "<!-- stranger: a -->\n```console\nonly output\n```\n", "a", `no line starting with "$ "`},
		{"a name with a space", "<!-- stranger: a b -->\n```sh\nx\n```\n", "a", "a marker is"},
	} {
		if _, err := render("cmds", tc.doc, tc.find); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}

// TestWalkthroughMarkers holds the walkthrough the stranger job runs to the
// documents: every block it asks for exists (so a doc edit that moves or drops a
// marker fails here, not only in the job), and every marker in a document is
// used (so a marker can't be left behind that nothing runs).
func TestWalkthroughMarkers(t *testing.T) {
	script, err := os.ReadFile("../../.github/stranger/walkthrough.sh")
	if err != nil {
		t.Fatal(err)
	}
	use := regexp.MustCompile(`(?m)\bdoc_(cmds|text|run)\s+(\S+\.md)\s+([\w-]+)`)
	used := map[string]bool{}
	for _, m := range use.FindAllStringSubmatch(string(script), -1) {
		mode := m[1]
		if mode == "run" {
			mode = "cmds"
		}
		text, err := os.ReadFile(filepath.Join("../..", m[2]))
		if err != nil {
			t.Errorf("%s: %v", m[0], err)
			continue
		}
		if _, err := render(mode, string(text), m[3]); err != nil {
			t.Errorf("%s: %v", m[0], err)
		}
		used[m[2]+" "+m[3]] = true
	}
	if len(used) == 0 {
		t.Fatal("walkthrough.sh asks for no block of any document")
	}
	for _, file := range []string{"README.md", "docs/install.md", "docs/try-the-demo.md", "docs/getting-started.md", "docs/guides/from-a-script.md", "docs/guides/recording-a-session.md"} {
		text, err := os.ReadFile(filepath.Join("../..", file))
		if err != nil {
			t.Fatal(err)
		}
		all, err := blocks(string(text))
		if err != nil {
			t.Errorf("%s: %v", file, err)
		}
		for _, b := range all {
			if !used[file+" "+b.name] {
				t.Errorf("%s has the marker %q, and walkthrough.sh doesn't use it", file, b.name)
			}
		}
	}
}
