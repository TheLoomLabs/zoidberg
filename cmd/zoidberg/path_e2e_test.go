//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// pageBlock is a fenced code block of a page: its language and lines.
type pageBlock struct {
	lang  string
	lines []string
}

// blocksBetween returns the fenced blocks of the Markdown file from the
// heading "## from" to the heading "## to".
func blocksBetween(t *testing.T, file, from, to string) []pageBlock {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var blocks []pageBlock
	var cur *pageBlock
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case cur == nil && l == "## "+from:
			in = true
		case cur == nil && l == "## "+to:
			return blocks
		case in && cur == nil && strings.HasPrefix(l, "```"):
			cur = &pageBlock{lang: strings.TrimPrefix(l, "```")}
		case cur != nil && l == "```":
			blocks = append(blocks, *cur)
			cur = nil
		case cur != nil:
			cur.lines = append(cur.lines, l)
		}
	}
	t.Fatalf("%s: no section %q followed by %q", file, from, to)
	return nil
}

// TestGettingStartedPath follows docs/getting-started.md as a newcomer does,
// on a machine that has only zoidberg and Go: init, go mod tidy, new, the
// page's edit of the action file, the docs, then the dry run, the failing run,
// the resume and runs, and checks that each prints what the page shows. The one
// difference is that the project is built against this checkout, since the
// commit under test isn't published. Like TestEndToEnd, it runs the go command
// with GOPROXY=off.
//
// The page doesn't show what tar says when it fails, since that differs between
// systems: macOS's tar exits 1 with one line, GNU tar exits 2 and adds another.
// The test runs the path twice, the second time with a tar that fails the way GNU
// tar does, so that the page is held true for both.
func TestGettingStartedPath(t *testing.T) {
	t.Run("this system's tar", func(t *testing.T) { followGettingStarted(t, false) })
	t.Run("a tar that fails as GNU tar does", func(t *testing.T) { followGettingStarted(t, true) })
}

func followGettingStarted(t *testing.T, gnuTar bool) {
	const page = "../../docs/getting-started.md"
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	blocks := blocksBetween(t, page, "Make a tool", "What is in the project")
	t.Chdir(t.TempDir())
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+t.TempDir())
	if gnuTar {
		// A tar that says what GNU tar says when a folder is missing, and is the
		// real one otherwise.
		realTar, err := exec.LookPath("tar")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		script := "#!/bin/sh\nif [ ! -d data ]; then\n\techo \"tar: data: Cannot stat: No such file or directory\" >&2\n\techo \"tar: Exiting with failure status due to previous errors\" >&2\n\texit 2\nfi\nexec " + realTar + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "tar"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	// What a command printed, against what the page shows: line for line, a
	// line of "..." standing for any lines the page leaves out.
	compare := func(command string, want, got []string) {
		t.Helper()
		var gotLines []string
		for _, l := range got {
			gotLines = append(gotLines, strings.TrimRight(l, " "))
		}
		for len(gotLines) > 0 && gotLines[len(gotLines)-1] == "" {
			gotLines = gotLines[:len(gotLines)-1]
		}
		if command == "go run . runs" {
			// Times, IDs and the user differ: compare the action, target and result.
			split := regexp.MustCompile(`\s{2,}`)
			if len(gotLines) != len(want) {
				t.Errorf("%s printed\n%s\nthe page shows\n%s", command, strings.Join(gotLines, "\n"), strings.Join(want, "\n"))
				return
			}
			for i := 1; i < len(want); i++ {
				w, g := split.Split(want[i], -1), split.Split(gotLines[i], -1)
				if len(w) < 4 || len(g) < 4 || strings.Join(w[1:4], "|") != strings.Join(g[1:4], "|") {
					t.Errorf("%s row %d is %q, the page shows %q", command, i, gotLines[i], want[i])
				}
			}
			return
		}
		g := 0
		for i := 0; i < len(want); i++ {
			if want[i] == "..." {
				if i+1 == len(want) {
					return
				}
				for g < len(gotLines) && gotLines[g] != strings.TrimRight(want[i+1], " ") {
					g++
				}
				continue
			}
			if prefix, ok := strings.CutSuffix(want[i], " ..."); ok && g < len(gotLines) && strings.HasPrefix(gotLines[g], prefix+" ") {
				g++ // a line the page cuts short
				continue
			}
			if g >= len(gotLines) || gotLines[g] != strings.TrimRight(want[i], " ") {
				t.Errorf("%s printed\n%s\nbut the page shows\n%s", command, strings.Join(gotLines, "\n"), strings.Join(want, "\n"))
				return
			}
			g++
		}
		if g != len(gotLines) {
			t.Errorf("%s printed more than the page shows:\n%s\nthe page shows\n%s", command, strings.Join(gotLines, "\n"), strings.Join(want, "\n"))
		}
	}

	ran := 0
	for _, b := range blocks {
		switch b.lang {
		case "go":
			// The page's edit of the action file is the file examples/firsttool
			// holds, so that the docs' snippet check sees it as repository code.
			if want, err := os.ReadFile(filepath.Join(repo, "examples", "firsttool", "app_backup_run_action.go")); err != nil || string(want) != strings.Join(b.lines, "\n")+"\n" {
				t.Errorf("the page's Go block differs from examples/firsttool/app_backup_run_action.go (%v)", err)
			}
			if err := os.WriteFile("app_backup_run_action.go", []byte(strings.Join(b.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		case "console":
			// A command for each "$ " line, and what it prints after it.
			type step struct {
				command string
				want    []string
			}
			var steps []step
			for _, l := range b.lines {
				if cmd, ok := strings.CutPrefix(l, "$ "); ok {
					steps = append(steps, step{command: cmd})
				} else if len(steps) > 0 {
					steps[len(steps)-1].want = append(steps[len(steps)-1].want, l)
				}
			}
			for _, s := range steps {
				ran++
				if s.command == "cd ops" {
					t.Chdir("ops")
					continue
				}
				// The page says a command fails by printing the go command's own
				// "exit status 1" line.
				fails := slices.Contains(s.want, "exit status 1")
				var out string
				var err error
				if args, ok := strings.CutPrefix(s.command, "zoidberg "); ok {
					fields := strings.Fields(args)
					if fields[0] == "init" {
						// The commit under test isn't published.
						fields = append(fields, "--module", "example.com/ops", "--replace", repo)
					}
					var sb strings.Builder
					cmd := command()
					cmd.SetOut(&sb)
					cmd.SetErr(&sb)
					cmd.SetArgs(fields)
					err = cmd.Execute()
					out = sb.String()
				} else {
					cmd := exec.Command("sh", "-c", s.command)
					cmd.Env = env
					b, e := cmd.CombinedOutput()
					out, err = string(b), e
				}
				if (err != nil) != fails {
					t.Fatalf("%s: err = %v, but the page says it fails: %v\n%s", s.command, err, fails, out)
				}
				if len(s.want) == 0 {
					continue // the page shows no output
				}
				compare(s.command, s.want, strings.Split(out, "\n"))
			}
		}
	}
	if ran == 0 {
		t.Fatal("the page has no console blocks in its path")
	}
	// The tool the page ends with builds, vets and passes its own tests.
	for _, args := range [][]string{{"vet", "./..."}, {"test", "."}} {
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}
