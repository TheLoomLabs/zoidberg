//go:build unix && !linux && !darwin

package shell

// processes can't list processes here, so cancelling a command kills the
// command alone.
func processes() map[int][]int { return nil }
