package cli

import (
	"io"
	"os"

	"golang.org/x/term"
)

// terminal returns where answers come from: stdin when it is a terminal,
// or any reader that isn't a file, such as one a test sets. For anything
// else (a pipe, a file, /dev/null as under cron, /dev/zero) it returns nil,
// so a step that needs an answer fails at once instead of reading one from
// a script.
func terminal(in io.Reader) io.Reader {
	f, ok := in.(*os.File)
	if !ok {
		return in
	}
	if !term.IsTerminal(int(f.Fd())) {
		return nil
	}
	return tty{f}
}

// tty is stdin when it is a terminal. The engine calls Discard just before
// each question, so a "yes" typed while an earlier step ran can't answer a
// question the operator hasn't seen yet, and an answer typed after the
// question appears is never dropped.
type tty struct{ *os.File }

func (t tty) Discard() error { return discardInput(int(t.Fd())) }
