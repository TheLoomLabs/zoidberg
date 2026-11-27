package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

func greet(t *testing.T, stateDir string, args ...string) (string, error) {
	t.Helper()
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", stateDir}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

// TestSend runs the real scripts: the second gets the first one's output
// and the token, and the token never reaches the output.
func TestSend(t *testing.T) {
	useSteps(t, "steps")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GREET_TOKEN", "tok-123")
	state := t.TempDir()

	out, err := greet(t, state, "files", "greeting", "send", "--name", "ada")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file := tmp + "/zoidberg-script-demo/ada.txt"
	for _, want := range []string{"applied     write-greeting", "wrote " + file, "uploading " + file + " with token [redacted]", "applied     upload"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "tok-123") {
		t.Errorf("the token leaked:\n%s", out)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "hello ada\n" {
		t.Errorf("greeting file: %q, %v", b, err)
	}

	// Again: both checks say done, and upload still finds the path, which
	// write-greeting's check outputs.
	out, err = greet(t, state, "files", "greeting", "send", "--name", "ada")
	if err != nil || !strings.Contains(out, "skipped     write-greeting\nskipped     upload\n") {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

// TestInventory runs the action on the targets an inventory script lists
// (people.sh, named in targets.json), each with the file's defaults: a reason is
// needed, which the script can't waive.
func TestInventory(t *testing.T) {
	useSteps(t, "steps")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GREET_TOKEN", "tok-123")
	state := t.TempDir()
	send := []string{"--config", "targets.json", "files", "greeting", "send", "--targets", "*"}

	out, err := greet(t, state, send...)
	if cli.ExitCode(err) != cli.ExitUsage || !strings.Contains(out, "usage") {
		t.Errorf("without --reason: %v\n%s", err, out)
	}
	out, err = greet(t, state, append(send, "--reason", "CHG-1 greet everyone")...)
	if err != nil || !strings.Contains(out, "3 of 3 targets succeeded") {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"ada", "grace", "linus"} {
		if b, err := os.ReadFile(tmp + "/zoidberg-script-demo/" + name + ".txt"); err != nil || string(b) != "hello "+name+"\n" {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	out, err = greet(t, state, "--config", "targets.json", "files", "config", "show")
	if err != nil || !strings.Contains(out, "grace (from inventory people, needs --reason): name=grace") {
		t.Errorf("config show: %v\n%s", err, out)
	}
}

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/script docs > examples/script/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestJSONRedactsSecrets runs with --output json and an upload script that
// fails after printing the token: neither the events nor stderr show it.
func TestJSONRedactsSecrets(t *testing.T) {
	useSteps(t, t.TempDir())
	write, err := os.ReadFile("steps/write-greeting.sh")
	if err != nil {
		t.Fatal(err)
	}
	failing := "#!/bin/sh\n[ \"$1\" = check ] && exit 1\necho \"upload refused for token $API_TOKEN\" >&2\nexit 1\n"
	for name, body := range map[string]string{"write-greeting.sh": string(write), "upload.sh": failing} {
		if err := os.WriteFile(filepath.Join(stepsDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GREET_TOKEN", "tok-123")

	root := newTool()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--state-dir", t.TempDir(), "--output", "json", "files", "greeting", "send", "--name", "ada"})
	err = root.ExecuteContext(t.Context())
	if code := cli.ExitCode(err); code != cli.ExitFailed {
		t.Fatalf("exit code %d, want %d: %v", code, cli.ExitFailed, err)
	}
	if !strings.Contains(stdout.String(), `"result":"failed","error":"`) || !strings.Contains(stdout.String(), "upload refused for token [redacted]") {
		t.Errorf("events lack the redacted error:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "tok-123") {
		t.Errorf("the token leaked:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

// useSteps makes the tool take its scripts from dir for the rest of the
// test.
func useSteps(t *testing.T, dir string) {
	old := stepsDir
	stepsDir = dir
	t.Cleanup(func() { stepsDir = old })
}
