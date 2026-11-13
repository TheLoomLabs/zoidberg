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
	return flushing{f, discardInput}
}

// flushing reads a terminal after discarding what was typed before the
// read, so a "yes" typed while an earlier step ran can't answer a question
// the operator hasn't seen yet. The engine reads only once the question is
// shown.
type flushing struct {
	f       *os.File
	discard func(fd int) error
}

func (t flushing) Read(p []byte) (int, error) {
	// Best effort: if discarding fails, the read still works.
	_ = t.discard(int(t.f.Fd()))
	return t.f.Read(p)
}
