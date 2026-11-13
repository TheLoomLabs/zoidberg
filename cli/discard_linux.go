package cli

import "golang.org/x/sys/unix"

// discardInput drops input typed on the terminal fd but not read yet:
// tcflush(fd, TCIFLUSH).
func discardInput(fd int) error {
	return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
