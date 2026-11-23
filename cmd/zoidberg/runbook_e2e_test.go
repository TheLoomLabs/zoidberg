//go:build integration && (darwin || linux)

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/ptytest"
)

const orders = `# Restore the orders database

Use this when the primary is lost.

1. **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).
2. Stop the writers:

   ` + "```sh" + `
   systemctl stop orders-api
   ` + "```" + `

   Wait for the queue to drain.
3. Restore the latest snapshot with ` + "`pg_restore`" + `.
4. Confirm the row count looks right.
`

// TestRunbookEndToEnd imports a runbook into a project and runs the result as
// built: without a terminal the first manual step fails at once, and on a
// terminal the run asks one question per step, stops on a "no", and a resumed
// run goes on from that step. It needs the same setup as TestEndToEnd.
func TestRunbookEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("runbook.md", []byte(orders), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state := t.TempDir()
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state)
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	cmd := command()
	cmd.SetOut(&strings.Builder{})
	cmd.SetArgs([]string{"new", "db", "orders", "restore", "--from", "../runbook.md"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	goCmd("vet", ".")
	docs, err := exec.Command("./ops", "docs").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1. `page-the-on-call`", "systemctl stop orders-api", "Wait for the queue to drain."} {
		if !strings.Contains(string(docs), want) {
			t.Errorf("docs lack %q:\n%s", want, docs)
		}
	}

	// No terminal: stdin is /dev/null.
	run := exec.Command("./ops", "db", "orders", "restore")
	run.Env = env
	out, err := run.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(string(out), `step "page-the-on-call": ask: a manual step needs a person to confirm it`) {
		t.Fatalf("non-interactive run: %v\n%s", err, out)
	}

	// A terminal: yes, yes, then no at the third step.
	text, code := runOnTerminal(t, env, []string{"yes", "yes", "no"}, "db", "orders", "restore")
	if code != 1 || strings.Count(text, "stops the run: ") != 3 || !strings.Contains(text, "systemctl stop orders-api") || !strings.Contains(text, "not confirmed") {
		t.Fatalf("run on a terminal: exit %d\n%s", code, text)
	}
	// The resumed run doesn't ask about the two steps already confirmed.
	text, code = runOnTerminal(t, env, []string{"yes", "yes"}, "db", "orders", "restore", "--resume")
	if code != 0 || strings.Count(text, "stops the run: ") != 2 || strings.Contains(text, "asking      page-the-on-call") || !strings.Contains(text, "asking      restore-the-latest-snapshot") {
		t.Fatalf("resumed run: exit %d\n%s", code, text)
	}

	audit, err := os.ReadFile(filepath.Join(state, "ops", "db", "orders", "restore", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"page-the-on-call", "stop-the-writers", "restore-the-latest-snapshot", "confirm-the-row-count"} {
		if !strings.Contains(string(audit), `"step":"`+step+`"`) {
			t.Errorf("audit log lacks step %s:\n%s", step, audit)
		}
	}
	if !strings.Contains(string(audit), `"user":`) {
		t.Errorf("audit log records no one who confirmed:\n%s", audit)
	}
}

// runOnTerminal runs the tool with a pseudo-terminal as its input and output,
// typing the next answer each time it asks. It returns what the tool wrote
// and its exit code.
func runOnTerminal(t *testing.T, env, answers []string, args ...string) (string, int) {
	t.Helper()
	controller, tty := ptytest.Open(t)
	cmd := exec.Command("./ops", args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	tty.Close() // so reading ends when the tool does

	var mu sync.Mutex
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		asked := 0
		for {
			n, err := controller.Read(buf)
			mu.Lock()
			out.Write(buf[:n])
			if got := strings.Count(out.String(), "stops the run: "); got > asked && asked < len(answers) {
				controller.WriteString(answers[asked] + "\n")
				asked++
			}
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	err := cmd.Wait()
	<-done
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), code
}
