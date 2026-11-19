//go:build unix

package files

import (
	"bytes"
	"io/fs"
	"os"
	"strconv"
	"sync"
	"syscall"
)

var umaskMu sync.Mutex

// umask returns the process's umask. Linux shows it in /proc. Elsewhere it
// is read by setting it and putting it back; for that moment it is 077, so
// a file another goroutine creates then is readable by fewer users, not
// more.
func umask() (fs.FileMode, bool) {
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		for line := range bytes.Lines(status) {
			if v, ok := bytes.CutPrefix(line, []byte("Umask:")); ok {
				if m, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 8, 32); err == nil {
					return fs.FileMode(m), true
				}
			}
		}
	}
	umaskMu.Lock()
	defer umaskMu.Unlock()
	old := syscall.Umask(0o077)
	syscall.Umask(old)
	return fs.FileMode(old), true
}
