//go:build darwin || linux

package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/ptytest"
)

// recordOnTerminal records a session of bash on a pseudo-terminal, as a person
// at a terminal does: it types the lines, answers the question at the end, and
// returns what the terminal showed and the error.
func recordOnTerminal(t *testing.T, answer string, lines ...string) (string, error) {
	t.Helper()
	controller, tty := ptytest.Open(t)
	seen := &syncBuf{}
	go io.Copy(seen, controller)
	waitFor := func(text string) {
		t.Helper()
		for range 400 {
			if strings.Contains(seen.String(), text) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("the terminal never showed %q:\n%s", text, seen.String())
	}
	cmd := command()
	cmd.SetIn(tty)
	cmd.SetOut(tty)
	cmd.SetErr(tty)
	cmd.SetArgs([]string{"record", "app", "db", "rebuild"})
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	waitFor("recording app db rebuild")
	for i, l := range lines {
		controller.WriteString(l + "\n")
		// A marker the shell computes, so that the echo of the typed line is not it.
		time.Sleep(150 * time.Millisecond)
		_ = i
	}
	controller.WriteString("echo mk$((20+1))\n")
	waitFor("mk21")
	controller.WriteString("exit\n")
	waitFor("[y/N]")
	controller.WriteString(answer + "\n")
	select {
	case err := <-done:
		// What it wrote last is still on its way from the terminal: wait until
		// nothing more comes.
		for last, same := -1, 0; same < 4; time.Sleep(50 * time.Millisecond) {
			if n := len(seen.String()); n == last {
				same++
			} else {
				last, same = n, 0
			}
		}
		return seen.String(), err
	case <-time.After(20 * time.Second):
		t.Fatalf("it did not end:\n%s", seen.String())
		return "", nil
	}
}

// On a terminal a password typed at a prompt is read by the shell and is shown
// nowhere: not in what the terminal showed, not in the list, not in a file.
func TestRecordOnATerminalAPasswordAtAPromptIsNeverSeen(t *testing.T) {
	recordProject(t)
	shown, err := recordOnTerminal(t, "y", "cd /tmp", "true -u root -pRealSecret99", "read -rs PW", "hunter2-typed-at-the-prompt")
	if err != nil {
		t.Fatalf("%v\n%s", err, shown)
	}
	if strings.Contains(shown, "hunter2-typed") {
		t.Errorf("the password was shown:\n%s", shown)
	}
	_, ours, _ := strings.Cut(shown, "recorded ")
	if strings.Contains(ours, "RealSecret99") || !strings.Contains(ours, `true -u root -p"${PASSWORD}"`) {
		t.Errorf("the list:\n%s", ours)
	}
	if !strings.Contains(ours, "created app_db_rebuild_action.go") {
		t.Errorf("not written:\n%s", ours)
	}
	src, _ := os.ReadFile("app_db_rebuild_action.go")
	if strings.Contains(string(src), "hunter2") || strings.Contains(string(src), "RealSecret99") {
		t.Errorf("a secret in the action:\n%s", src)
	}
}

func TestRecordOnATerminalAsksBeforeWriting(t *testing.T) {
	recordProject(t)
	shown, err := recordOnTerminal(t, "n", "cd /tmp", "echo something")
	if err == nil || !strings.Contains(err.Error(), "not written") {
		t.Errorf("err = %v\n%s", err, shown)
	}
	if _, err := os.Stat("app_db_rebuild_action.go"); err == nil {
		t.Error("an action was written after no")
	}
	if !strings.Contains(shown, "Make app db rebuild from these?") {
		t.Errorf("no question:\n%s", shown)
	}
}
