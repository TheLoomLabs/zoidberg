//go:build !unix

package files

import "io/fs"

func umask() (fs.FileMode, bool) { return 0, false }
