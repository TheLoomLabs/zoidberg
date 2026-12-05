//go:build unix

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// maxRecordedLine is the longest command line a recording keeps.
const maxRecordedLine = 64 << 10

// recordDirPrefix starts the name of the folder a recording works in; the
// process id follows, so that one left by a killed process can be told.
const recordDirPrefix = "zoidberg-record-"

// bashRC is what the recording's bash reads in place of ~/.bashrc: it reads that
// file, then sets the hook. After every command the hook sends the line and its
// exit status down a pipe to the process that started the shell. The text goes
// by printf, a builtin, so it is never in the arguments of any process. The
// history is the shell's own, in memory: no file is kept (HISTFILE is unset, so
// the user's history file is not changed either), and a line that starts with a
// space is not in it, so it is not recorded.
const bashRC = `[ -f "$HOME/.bashrc" ] && . "$HOME/.bashrc"
unset HISTFILE HISTTIMEFORMAT
HISTCONTROL=ignorespace
HISTIGNORE=
set -o history
__zr_num() {
	local l
	l=$(builtin history 1) || return 1
	l=${l#"${l%%[![:space:]]*}"}
	__zr_n=${l%%[[:space:]]*}
	__zr_l=${l#"$__zr_n"}
	__zr_l=${__zr_l#"${__zr_l%%[![:space:]]*}"}
}
__zr_note() {
	local s=$?
	{
		if __zr_num && [ "$__zr_n" != "$__zr_last" ]; then
			__zr_last=$__zr_n
			__zr_a=
			case $(type -t "${__zr_l%%[[:space:]]*}") in alias|function) __zr_a=a ;; esac
			[ -n "$__zr_l" ] && kill -0 "$__ZR_PID" && printf '%s\0%s\0' "$s$__zr_a" "$__zr_l" > "$__ZR_FIFO"
		fi
	} 2>/dev/null
	return $s
}
case "$(declare -p PROMPT_COMMAND 2>/dev/null)" in
"declare -a"*) PROMPT_COMMAND=(__zr_note "${PROMPT_COMMAND[@]}") ;;
*) PROMPT_COMMAND="__zr_note${PROMPT_COMMAND:+;$PROMPT_COMMAND}" ;;
esac
PS1="(record) $PS1"
__zr_num; __zr_last=$__zr_n
`

// zshEnv and zshRC are the files of the ZDOTDIR a recording's zsh starts with.
// Each reads the user's own file with ZDOTDIR set to the user's, as it is
// outside a recording, then puts it back to the user's.
const zshEnv = `__zr_dir=$ZDOTDIR
ZDOTDIR=$__ZR_ZDOTDIR
[ -f "$ZDOTDIR/.zshenv" ] && . "$ZDOTDIR/.zshenv"
ZDOTDIR=$__zr_dir
unset __zr_dir
`

const zshRC = `ZDOTDIR=$__ZR_ZDOTDIR
[ -f "$ZDOTDIR/.zshrc" ] && . "$ZDOTDIR/.zshrc"
unset HISTFILE
SAVEHIST=0
__zr_cmd=
__zr_pre() { __zr_cmd=$1 }
__zr_post() {
	local s=$? l=$__zr_cmd a=
	__zr_cmd=
	{
		case "$(whence -w "${l%%[[:space:]]*}")" in *": alias"|*": function") a=a ;; esac
		[[ -n $l && $l != [[:space:]]* ]] && kill -0 "$__ZR_PID" && printf '%s\0%s\0' "$s$a" "$l" > "$__ZR_FIFO"
	} 2>/dev/null
	return $s
}
preexec_functions=(__zr_pre $preexec_functions)
precmd_functions=(__zr_post $precmd_functions)
PROMPT="(record) $PROMPT"
`

// recordShellKind is bash or zsh for the shell program named, or an error that
// says what is supported.
func recordShellKind(program string) (string, error) {
	switch name := filepath.Base(program); name {
	case "bash", "zsh":
		return name, nil
	default:
		return "", fmt.Errorf("record works with bash and zsh, not %s: run it with --shell bash (or zsh)", name)
	}
}

// sweepRecordings removes the folders of recordings whose process is gone (one
// that was killed could not remove its own). They hold only a pipe and the
// hook's text, no command.
func sweepRecordings() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), recordDirPrefix+"*"))
	for _, d := range dirs {
		rest := strings.TrimPrefix(filepath.Base(d), recordDirPrefix)
		pid, _, ok := strings.Cut(rest, "-")
		n, err := strconv.Atoi(pid)
		if !ok || err != nil || n <= 0 {
			continue
		}
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() {
			continue
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
			continue
		}
		if err := syscall.Kill(n, 0); errors.Is(err, syscall.ESRCH) {
			os.RemoveAll(d)
		}
	}
}

// recordSession runs the shell with the hook and returns the commands it ran,
// in order. The commands come down a pipe in a private folder and are held in
// memory: nothing typed is ever written to a file. The folder holds the pipe
// and the hook's own text, and is removed when the shell ends, however it ends
// short of a kill.
func recordSession(shell string, stdin io.Reader, stdout, stderr io.Writer) ([]captured, error) {
	program, err := exec.LookPath(shell)
	if err != nil {
		return nil, err
	}
	kind, err := recordShellKind(program)
	if err != nil {
		return nil, err
	}
	sweepRecordings()
	dir, err := os.MkdirTemp("", recordDirPrefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	fifo := filepath.Join(dir, "lines")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		return nil, err
	}
	// Held open for reading and writing, so that the shell's writes never wait
	// for a reader and the reader never sees the end.
	pipe, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer pipe.Close()

	env := append(os.Environ(), "__ZR_FIFO="+fifo, "__ZR_PID="+strconv.Itoa(os.Getpid()))
	var args []string
	switch kind {
	case "bash":
		rc := filepath.Join(dir, "bashrc")
		if err := os.WriteFile(rc, []byte(bashRC), 0o600); err != nil {
			return nil, err
		}
		args = []string{"--rcfile", rc, "-i"}
		// The bash that macOS ships ends its start with four lines about zsh being the default.
		// They are not about anything the person did; this says they are known.
		env = append(env, "BASH_SILENCE_DEPRECATION_WARNING=1")
	case "zsh":
		real := os.Getenv("ZDOTDIR")
		if real == "" {
			real = os.Getenv("HOME")
		}
		for name, text := range map[string]string{".zshenv": zshEnv, ".zshrc": zshRC} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				return nil, err
			}
		}
		env = append(env, "ZDOTDIR="+dir, "__ZR_ZDOTDIR="+real)
		args = []string{"-i"}
	}

	got := make(chan []captured, 1)
	go func() { got <- readRecorded(pipe) }()

	cmd := exec.Command(program, args...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, stdin, stdout, stderr
	var quiet *dropJobControlLines
	if !terminal(stdin) {
		// An interactive bash with no terminal says twice that it has no job control. It is
		// not about anything the person did, and what else it writes is still shown.
		quiet = &dropJobControlLines{w: stderr, own: jobControlLine(program)}
		cmd.Stderr = quiet
		if sameWriter(stdout, stderr) {
			// exec writes one output that is both from a single goroutine; two would write the
			// same writer at once.
			cmd.Stdout = quiet
		}
	}
	if _, ok := stdin.(*os.File); !ok {
		// The shell's input is not a file of ours (a test's): give it a pipe,
		// so that waiting for the shell does not wait for that input to end.
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		go func() { io.Copy(w, stdin); w.Close() }()
		defer w.Close()
		cmd.Stdin = r
	}
	if err := cmd.Start(); err != nil {
		pipe.Write([]byte("end\x00\x00"))
		<-got
		return nil, err
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	stopped := make(chan os.Signal, 1)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sig:
				// ^C reaches the shell too, from the terminal; the others
				// end the recording.
				if s != syscall.SIGINT {
					stopped <- s
					cmd.Process.Signal(syscall.SIGHUP)
				}
			case <-done:
				return
			}
		}
	}()
	waitErr := cmd.Wait()
	if quiet != nil {
		quiet.flush()
	}
	close(done)
	signal.Stop(sig)
	pipe.Write([]byte("end\x00\x00"))
	caps := <-got
	select {
	case s := <-stopped:
		return nil, fmt.Errorf("the recording was stopped (%v): nothing was written", s)
	default:
	}
	var exit *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exit) {
		return nil, waitErr
	}
	return caps, nil
}

// dropJobControlLines passes on what is written to it, a line at a time, except the two lines
// an interactive bash writes when it has no terminal: "cannot set terminal process group (N):
// Inappropriate ioctl for device" and "no job control in this shell".
type dropJobControlLines struct {
	w   io.Writer
	own *regexp.Regexp
	buf []byte
}

func (d *dropJobControlLines) Write(p []byte) (int, error) {
	d.buf = append(d.buf, p...)
	for {
		i := bytes.IndexByte(d.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := d.buf[:i+1]
		if !d.own.Match(bytes.TrimRight(line, "\r\n")) {
			if _, err := d.w.Write(line); err != nil {
				return len(p), err
			}
		}
		d.buf = d.buf[i+1:]
	}
}

// flush writes a last line that had no end.
func (d *dropJobControlLines) flush() {
	if len(d.buf) > 0 && !d.own.Match(bytes.TrimRight(d.buf, "\r\n")) {
		d.w.Write(d.buf)
	}
	d.buf = nil
}

// sameWriter says a and b are the one writer, as exec does to give a command a single output.
func sameWriter(a, b io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false // a type that can't be compared is not the same as another
		}
	}()
	return a == b
}

// jobControlLine matches the two lines as the shell writes them: with its own name in front
// ("bash: ", or "-bash: " for a login shell). A line a command of the person's writes that happens
// to end the same way is not the shell's, and is shown.
func jobControlLine(program string) *regexp.Regexp {
	name := regexp.QuoteMeta(filepath.Base(program))
	return regexp.MustCompile(`^-?` + name + `: (?:no job control in this shell|cannot set terminal process group \(\d+\): Inappropriate ioctl for device)$`)
}

// readRecorded reads the hook's frames, a status and a command each ended by a
// NUL, until the end frame. A status followed by "a" says the command's first
// word is an alias or a function of the shell.
func readRecorded(r io.Reader) []captured {
	br := bufio.NewReader(r)
	var caps []captured
	for {
		status, err := br.ReadString(0)
		if err != nil {
			return caps
		}
		cmd, err := br.ReadString(0)
		if err != nil {
			return caps
		}
		status, cmd = strings.TrimSuffix(status, "\x00"), strings.TrimSuffix(cmd, "\x00")
		if status == "end" {
			return caps
		}
		alias := strings.HasSuffix(status, "a")
		n, err := strconv.Atoi(strings.TrimSuffix(status, "a"))
		if err != nil || len(cmd) > maxRecordedLine || strings.TrimSpace(cmd) == "" {
			continue
		}
		caps = append(caps, captured{Status: n, Command: cmd, Alias: alias})
	}
}
