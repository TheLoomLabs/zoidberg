//go:build unix

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// shellCase is a shell on this machine to record: every bash that is here (the
// one on the PATH, and Homebrew's, which is newer on macOS) and zsh.
type shellCase struct{ name, path string }

func shellCases() []shellCase {
	var out []shellCase
	seen := map[string]bool{}
	add := func(program, versionVar string) {
		path, err := exec.LookPath(program)
		if err != nil {
			return
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil || seen[real] {
			return
		}
		seen[real] = true
		version, _ := exec.Command(path, "-c", "echo $"+versionVar).Output()
		v, _, _ := strings.Cut(strings.TrimSpace(string(version)), "(")
		out = append(out, shellCase{filepath.Base(program) + "-" + v, path})
	}
	add("bash", "BASH_VERSION")
	add("/opt/homebrew/bin/bash", "BASH_VERSION")
	add("/usr/local/bin/bash", "BASH_VERSION")
	add("zsh", "ZSH_VERSION")
	return out
}

// syncBuf is an output the session writes while a test reads it.
type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type liveSession struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *syncBuf
	done chan sessionEnd
	n    int
}

type sessionEnd struct {
	caps []captured
	err  error
}

// startSession runs a recording of the shell, with a home that holds a history
// file, and returns it for the test to type into.
func startSession(t *testing.T, shell string, rc ...string) (*liveSession, string, string) {
	t.Helper()
	if _, err := exec.LookPath(shell); err != nil {
		t.Skipf("no %s on this machine", shell)
	}
	home, tmp := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("ZDOTDIR", "")
	t.Setenv("BASH_ENV", "")
	hist := filepath.Join(home, ".bash_history")
	if err := os.WriteFile(hist, []byte("old command\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(rc) > 0 {
		file := map[string]string{"bash": ".bashrc", "zsh": ".zshrc"}[filepath.Base(shell)]
		if err := os.WriteFile(filepath.Join(home, file), []byte(rc[0]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pr, pw := io.Pipe()
	s := &liveSession{t: t, in: pw, out: &syncBuf{}, done: make(chan sessionEnd, 1)}
	go func() {
		caps, err := recordSession(shell, pr, s.out, s.out)
		s.done <- sessionEnd{caps, err}
	}()
	return s, tmp, hist
}

// type sends lines to the shell and waits until it has run them all.
func (s *liveSession) type_(lines ...string) {
	s.t.Helper()
	s.n++
	mark := "done-mark-" + strings.Repeat("x", s.n)
	for _, l := range lines {
		if _, err := io.WriteString(s.in, l+"\n"); err != nil {
			s.t.Fatal(err)
		}
	}
	io.WriteString(s.in, "echo "+mark+"\n")
	for range 400 {
		if strings.Contains(s.out.String(), mark+"\n") {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	s.t.Fatalf("the shell did not get to %s:\n%s", mark, s.out.String())
}

func (s *liveSession) finish() sessionEnd {
	s.t.Helper()
	io.WriteString(s.in, "exit\n")
	s.in.Close()
	select {
	case e := <-s.done:
		return e
	case <-time.After(20 * time.Second):
		s.t.Fatal("the session did not end")
		return sessionEnd{}
	}
}

// filesIn lists what the recording's folder holds, and fails if a regular file
// there holds text.
func recordingFolder(t *testing.T, tmp string, secrets ...string) []string {
	t.Helper()
	dirs, _ := filepath.Glob(filepath.Join(tmp, recordDirPrefix+"*"))
	if len(dirs) != 1 {
		t.Fatalf("the recording's folders: %v", dirs)
	}
	if st, err := os.Stat(dirs[0]); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("the folder's mode: %v %v", st, err)
	}
	var names []string
	entries, _ := os.ReadDir(dirs[0])
	for _, e := range entries {
		names = append(names, e.Name())
		info, _ := e.Info()
		p := filepath.Join(dirs[0], e.Name())
		if info.Mode()&os.ModeNamedPipe != 0 {
			if info.Mode().Perm() != 0o600 {
				t.Errorf("the pipe's mode is %v", info.Mode().Perm())
			}
			continue
		}
		data, _ := os.ReadFile(p)
		for _, s := range secrets {
			if strings.Contains(string(data), s) {
				t.Errorf("%s holds %q", e.Name(), s)
			}
		}
	}
	return names
}

func TestRecordSessionCapturesWhatWasTyped(t *testing.T) {
	for _, sc := range shellCases() {
		shell := sc.path
		t.Run(sc.name, func(t *testing.T) {
			s, tmp, hist := startSession(t, shell)
			work := t.TempDir()
			s.type_("cd "+work, "export REGION=eu", "true", "false")
			s.type_(" echo not-recorded-because-of-the-space", "echo hi", "echo hi")
			// A password typed at a prompt is read by the shell's own command from
			// the terminal: it is not a command line, so no hook sees it.
			s.type_("read -rs PW", "hunter2-typed-at-a-prompt")
			// A secret on a command line is in no file while the session runs.
			s.type_("export API_TOKEN=very-secret-value-1234")
			names := recordingFolder(t, tmp, "hunter2-typed", "very-secret-value", "echo hi", "not-recorded")
			if len(names) == 0 || len(names) > 3 {
				t.Errorf("the folder holds %v", names)
			}
			end := s.finish()
			if end.err != nil {
				t.Fatal(end.err)
			}
			var got []string
			status := map[string]int{}
			for _, c := range end.caps {
				got = append(got, c.Command)
				status[c.Command] = c.Status
				if strings.Contains(c.Command, "hunter2") || strings.Contains(c.Command, "mark") && !strings.HasPrefix(c.Command, "echo done-mark") {
					t.Errorf("recorded %q", c.Command)
				}
			}
			for _, want := range []string{"cd " + work, "export REGION=eu", "true", "false", "echo hi", "read -rs PW", "export API_TOKEN=very-secret-value-1234"} {
				if !contains(got, want) {
					t.Errorf("%q was not recorded; got %q", want, got)
				}
			}
			for _, c := range got {
				if strings.Contains(c, "not-recorded") || strings.Contains(c, "hunter2") {
					t.Errorf("recorded %q", c)
				}
			}
			if status["false"] != 1 || status["true"] != 0 {
				t.Errorf("exit statuses: %v", status)
			}
			n := 0
			for _, c := range got {
				if c == "echo hi" {
					n++
				}
			}
			if n != 2 {
				t.Errorf("a command typed twice on purpose was recorded %d times", n)
			}
			// The recording's folder is gone, and the user's history is as it was.
			if dirs, _ := filepath.Glob(filepath.Join(tmp, recordDirPrefix+"*")); len(dirs) != 0 {
				t.Errorf("left behind: %v", dirs)
			}
			if b, _ := os.ReadFile(hist); string(b) != "old command\n" {
				t.Errorf("the user's history file changed: %q", b)
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".zsh_history")); err == nil {
				t.Error("a zsh history file was written")
			}
			// What the prompt took is in no recorded line, nor the output.
			if strings.Contains(s.out.String(), "hunter2") {
				t.Errorf("the output has the password:\n%s", s.out.String())
			}
		})
	}
}

func TestRecordSessionReadsTheUsersOwnStartupFile(t *testing.T) {
	for _, sc := range shellCases() {
		shell := sc.path
		t.Run(sc.name, func(t *testing.T) {
			// The user's rc runs (an alias, and a history setting that would drop
			// repeated lines), and the recording still sees every line.
			s, _, _ := startSession(t, shell, "alias hello='echo from-the-alias'\nHISTCONTROL=ignoredups\nsetopt HIST_IGNORE_DUPS 2>/dev/null\n")
			s.type_("hello", "echo hi", "echo hi")
			end := s.finish()
			if end.err != nil {
				t.Fatal(end.err)
			}
			if !strings.Contains(s.out.String(), "from-the-alias") {
				t.Errorf("the user's alias did not run:\n%s", s.out.String())
			}
			n := 0
			for _, c := range end.caps {
				if c.Command == "echo hi" {
					n++
				}
			}
			if n != 2 {
				t.Errorf("echo hi was recorded %d times: %v", n, end.caps)
			}
		})
	}
}

// Without a terminal (a pipe, a CI job) bash says on its own that it has no job control: two
// lines that are not about anything the person did. The recording does not show them, and shows
// anything else the shell says.
func TestRecordSessionWithoutATerminalHidesTheShellsJobControlWarnings(t *testing.T) {
	for _, sc := range shellCases() {
		shell := sc.path
		t.Run(sc.name, func(t *testing.T) {
			// A person may have set it already; the test must not rely on that.
			t.Setenv("BASH_SILENCE_DEPRECATION_WARNING", "")
			os.Unsetenv("BASH_SILENCE_DEPRECATION_WARNING")
			s, _, _ := startSession(t, shell)
			s.type_("echo hi", "echo a-real-complaint >&2", "echo \"y: no job control in this shell\" >&2")
			if end := s.finish(); end.err != nil {
				t.Fatal(end.err)
			}
			out := s.out.String()
			for _, noise := range []string{"bash: no job control", "terminal process group", "default interactive shell is now zsh"} {
				if strings.Contains(out, noise) {
					t.Errorf("the recording shows the shell's %q warning:\n%s", noise, out)
				}
			}
			if !strings.Contains(out, "a-real-complaint") {
				t.Errorf("what the shell wrote to its error output is gone:\n%s", out)
			}
			// A line of the person's own that ends the way the shell's does is not the shell's.
			if !strings.Contains(out, "y: no job control in this shell\n") {
				t.Errorf("a command's own line was dropped for ending like the shell's:\n%s", out)
			}
		})
	}
}

func TestRecordSessionIsStoppedBySIGTERMAndLeavesNothing(t *testing.T) {
	s, tmp, _ := startSession(t, "bash")
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGTERM) // so that the test survives whatever the order
	defer signal.Stop(keep)
	s.type_("echo working")
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case e := <-s.done:
		if e.err == nil || !strings.Contains(e.err.Error(), "nothing was written") {
			t.Errorf("err = %v", e.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not end")
	}
	if dirs, _ := filepath.Glob(filepath.Join(tmp, recordDirPrefix+"*")); len(dirs) != 0 {
		t.Errorf("left behind: %v", dirs)
	}
}

func TestRecordShellKinds(t *testing.T) {
	for _, ok := range []string{"bash", "/bin/zsh", "/usr/local/bin/bash"} {
		if _, err := recordShellKind(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"fish", "/usr/bin/fish", "sh", "nu"} {
		if _, err := recordShellKind(bad); err == nil || !strings.Contains(err.Error(), "--shell bash") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestRecordSessionMarksAliasesAndFunctions(t *testing.T) {
	for _, sc := range shellCases() {
		shell := sc.path
		t.Run(sc.name, func(t *testing.T) {
			s, _, _ := startSession(t, shell, "alias k='echo from-alias'\nmyfn() { echo from-fn; }\n")
			s.type_("k a", "myfn", "echo plain")
			end := s.finish()
			if end.err != nil {
				t.Fatal(end.err)
			}
			alias := map[string]bool{}
			for _, c := range end.caps {
				alias[c.Command] = c.Alias
			}
			if !alias["k a"] || !alias["myfn"] || alias["echo plain"] {
				t.Errorf("aliases: %v", alias)
			}
		})
	}
}

// What a shell hands the hook for a here-document differs: bash 3.2 keeps the
// first line only, bash 5 and zsh the whole text. The recording acts on the text
// it receives: a body that is there is cleaned and is a step, and a body that is
// not is a manual step. A secret in a body is never in any file.
func TestRecordAHereDocumentIsTreatedByWhatTheShellHandsOver(t *testing.T) {
	for _, sc := range shellCases() {
		t.Run(sc.name, func(t *testing.T) {
			s, _, _ := startSession(t, sc.path)
			s.type_("cat > /dev/null <<EOF", "name=a", "password=Hunter22xxyy", "EOF")
			end := s.finish()
			if end.err != nil {
				t.Fatal(end.err)
			}
			var got string
			for _, c := range end.caps {
				if strings.HasPrefix(c.Command, "cat > /dev/null") {
					got = c.Command
				}
			}
			if got == "" {
				t.Fatalf("the here-document was not recorded: %v", end.caps)
			}
			hasBody := strings.Contains(got, "Hunter22xxyy")
			lines := prepareRecording([]captured{{Status: 0, Command: got}})
			if hasBody {
				if lines[0].Use != useStep || strings.Contains(lines[0].Text, "Hunter22xxyy") || !strings.Contains(lines[0].Text, `password="${password}"`) {
					t.Errorf("the body arrived whole, and is not a cleaned step: %+v", lines[0])
				}
			} else if lines[0].Use != useManual || lines[0].Manual != hereDoc {
				t.Errorf("the body did not arrive, and is not a manual step: %+v", lines[0])
			}
			t.Logf("%s hands over the body: %v", sc.name, hasBody)
		})
	}
}

// The user's own PROMPT_COMMAND may be an array (bash 5.1 and later): the hook
// goes in front of it either way.
func TestRecordSessionWithAnArrayPromptCommand(t *testing.T) {
	for _, sc := range shellCases() {
		if !strings.HasPrefix(sc.name, "bash") {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			s, _, _ := startSession(t, sc.path, "PROMPT_COMMAND=(true)\n")
			s.type_("echo one", "echo two")
			end := s.finish()
			if end.err != nil {
				t.Fatal(end.err)
			}
			var got []string
			for _, c := range end.caps {
				got = append(got, c.Command)
			}
			if !contains(got, "echo one") || !contains(got, "echo two") {
				t.Errorf("recorded %q", got)
			}
		})
	}
}

func TestSweepRecordingsRemovesOnlyTheDeadOnes(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	mk := func(name string) string {
		p := filepath.Join(tmp, name)
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dead := mk(fmt.Sprintf("%s%d-abc", recordDirPrefix, 2147483000))
	alive := mk(fmt.Sprintf("%s%d-abc", recordDirPrefix, os.Getpid()))
	other := mk("zoidberg-record-notapid-abc")
	unrelated := mk("something-else")
	sweepRecordings()
	for p, wantExists := range map[string]bool{dead: false, alive: true, other: true, unrelated: true} {
		if _, err := os.Stat(p); (err == nil) != wantExists {
			t.Errorf("%s: exists = %v, want %v", filepath.Base(p), err == nil, wantExists)
		}
	}
}
