//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package cli

import "golang.org/x/sys/unix"

// discardInput drops input typed on the terminal fd but not read yet, by
// setting its current attributes again with TIOCSETAF, which discards
// pending input first: tcsetattr(fd, TCSAFLUSH, ...).
func discardInput(fd int) error {
	t, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return err
	}
	return unix.IoctlSetTermios(fd, unix.TIOCSETAF, t)
}
