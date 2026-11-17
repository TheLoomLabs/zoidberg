//go:build unix

package shell

import (
	"os/exec"
	"syscall"
)

// stopOnCancel makes cancelling cmd's context kill the command and every
// process it started that is still its descendant, not the command alone:
// a step that timed out leaves nothing running. A process that left the
// tree, such as a daemon, keeps running, and so does one the tool may not
// signal, such as what sudo runs.
func stopOnCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		stopTree(cmd.Process.Pid)
		return nil
	}
}

// stopTree stops root and its descendants with SIGSTOP, so none of them can
// start another while the tree is listed, then kills them all. Where the
// processes can't be listed, it kills root alone.
func stopTree(root int) {
	stopped := []int{root}
	syscall.Kill(root, syscall.SIGSTOP)
	// Each pass stops the processes started since the last one; a tree
	// that keeps changing after many passes is killed as far as it is known.
	for range 100 {
		children := processes()
		var found bool
		seen := map[int]bool{}
		for _, pid := range stopped {
			seen[pid] = true
		}
		for i := 0; i < len(stopped); i++ {
			for _, child := range children[stopped[i]] {
				if !seen[child] {
					seen[child], found = true, true
					syscall.Kill(child, syscall.SIGSTOP)
					stopped = append(stopped, child)
				}
			}
		}
		if !found {
			break
		}
	}
	for _, pid := range stopped {
		syscall.Kill(pid, syscall.SIGKILL)
	}
}
