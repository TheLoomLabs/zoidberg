//go:build unix

package files

import (
	"io/fs"
	"os"
	"syscall"
)

// keepOwner gives the file name the owner and group of old, the file it
// replaces, when they differ.
func keepOwner(name string, old fs.FileInfo) error {
	want, ok := old.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	if have, ok := info.Sys().(*syscall.Stat_t); ok && have.Uid == want.Uid && have.Gid == want.Gid {
		return nil
	}
	return os.Chown(name, int(want.Uid), int(want.Gid))
}
