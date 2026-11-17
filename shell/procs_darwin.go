package shell

import "golang.org/x/sys/unix"

// processes returns the running processes' children, by parent pid.
func processes() map[int][]int {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, p := range procs {
		ppid := int(p.Eproc.Ppid)
		children[ppid] = append(children[ppid], int(p.Proc.P_pid))
	}
	return children
}
