//go:build !unix

package files

import "io/fs"

// keepOwner does nothing here: files have no Unix owner and group.
func keepOwner(string, fs.FileInfo) error { return nil }
