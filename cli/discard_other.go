//go:build !(darwin || freebsd || netbsd || openbsd || dragonfly || linux)

package cli

// discardInput does nothing here: input typed ahead is not discarded.
func discardInput(int) error { return nil }
