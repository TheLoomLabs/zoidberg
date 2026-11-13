package cli

import (
	"bytes"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPTY opens a pseudo-terminal: the controller end, which types, and the
// terminal end, which a program reads as its terminal.
func openPTY(t *testing.T) (controller, tty *os.File) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	controller = os.NewFile(uintptr(fd), "/dev/ptmx")
	t.Cleanup(func() { controller.Close() })
	if err := ioctl(fd, unix.TIOCPTYGRANT, nil); err != nil {
		t.Fatal(err)
	}
	if err := ioctl(fd, unix.TIOCPTYUNLK, nil); err != nil {
		t.Fatal(err)
	}
	name := make([]byte, 128)
	if err := ioctl(fd, unix.TIOCPTYGNAME, unsafe.Pointer(&name[0])); err != nil {
		t.Fatal(err)
	}
	tty, err = os.OpenFile(string(name[:bytes.IndexByte(name, 0)]), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close() })
	return controller, tty
}

func ioctl(fd int, req uint, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}
