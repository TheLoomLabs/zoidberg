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

// A console command that goes on in the next line is one command, with the status the block shows
// for it, and the output after it is not a command.
func TestConsoleCommandThatGoesOnInTheNextLine(t *testing.T) {
	doc := "<!-- stranger: wrapped -->\n```console\n$ run one \\\n  --flag x \\\n  --other y\nout\n$ run two\nexit status 1\n```\n"
	want := "0\trun one   --flag x   --other y\n1\trun two\n"
	if got, err := render("cmds", doc, "wrapped"); err != nil || got != want {
		t.Errorf("= %q, %v; want %q", got, err, want)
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

func TestTapeCommands(t *testing.T) {
	tape := "Output a.gif\nSet FontSize 14\nHide\nType \"cd $ZB_SRC\"\nEnter\nShow\nCtrl+L\n" +
		"Type@50ms 'echo '\nType `echo \"hi\"`\nEnter\n# exit 1\nType \"false\"\nEnter\nSleep 1s\nWait@120s /\\$ $/\n" +
		"# not a status\nType \"true\"\nEnter@1s\n"
	want := "0\tcd $ZB_SRC\n0\techo echo \"hi\"\n1\tfalse\n0\ttrue\n"
	if got, err := tapeCommands(tape); err != nil || got != want {
		t.Errorf("tapeCommands = %q, %v; want %q", got, err, want)
	}
}

func TestTapeRefusals(t *testing.T) {
	for _, tc := range []struct{ name, tape, want string }{
		{"Ctrl+C", "Type \"a\"\nCtrl+C\nEnter\n", "changes what was typed"},
		{"Backspace", "Type \"ab\"\nBackspace\nEnter\n", "changes what was typed"},
		{"Tab", "Type \"a\"\nTab\nEnter\n", "changes what was typed"},
		{"Space", "Type \"a\"\nSpace\nType \"b\"\nEnter\n", "changes what was typed"},
		{"Env", "Env X 1\nType \"a\"\nEnter\n", "changes what was typed"},
		{"a counted Enter", "Type \"a\"\nEnter 2\n", "Enter runs one command"},
		{"an Enter with nothing typed", "Enter\n", "nothing typed"},
		{"no Enter at the end", "Type \"a\"\nEnter\nType \"b\"\n", "ends in the middle"},
		{"Ctrl+L mid-command", "Type \"a\"\nCtrl+L\nEnter\n", "in the middle of a command"},
		{"Wait mid-command", "Type \"a\"\nWait /x/\nEnter\n", "in the middle of a command"},
		{"a backslash", "Type \"a\\\\n\"\nEnter\n", "backslash"},
		{"an unquoted Type", "Type a\nEnter\n", "quoted text"},
		{"a lone quote", "Type \"\nEnter\n", "quoted text"},
		{"a quote that is not closed by the same one", "Type \"abc'\nEnter\n", "quoted text"},
		{"the quote inside", "Type \"a\"b\"\nEnter\n", "is inside it"},
		{"a bad status", "# exit x\nType \"a\"\nEnter\n", "not an exit status"},
		{"a status with no command", "Type \"a\"\nEnter\n# exit 1\n", "no command after it"},
		{"no command", "Output a.gif\n", "types no command"},
	} {
		if _, err := tapeCommands(tc.tape); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}
