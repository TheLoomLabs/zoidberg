//go:build unix

package files

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strconv"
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
	err = os.Chown(name, int(want.Uid), int(want.Gid))
	if errors.Is(err, fs.ErrPermission) {
		who := userName(want.Uid)
		run := "run as " + who + " or as root"
		if want.Uid == 0 || int(want.Uid) == os.Getuid() {
			run = "run as root" // the group is what this user can't give
		}
		return fmt.Errorf("it belongs to %s, group %s, which this run may not give a file; %s", who, groupName(want.Gid), run)
	}
	return err
}

// userName is uid's name, or the number when it has none.
func userName(uid uint32) string {
	id := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(id); err == nil {
		return u.Username
	}
	return "uid " + id
}

// groupName is gid's name, or the number when it has none.
func groupName(gid uint32) string {
	id := strconv.FormatUint(uint64(gid), 10)
	if g, err := user.LookupGroupId(id); err == nil {
		return g.Name
	}
	return "gid " + id
}
