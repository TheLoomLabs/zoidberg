package shell

import (
	"os"
	"strconv"
	"strings"
)

// processes returns the running processes' children, by parent pid.
func processes() map[int][]int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // it exited
		}
		// pid (comm) state ppid ...; comm can hold spaces and parentheses.
		_, rest, ok := strings.CutLast(string(stat), ")")
		if !ok {
			continue
		}
		if fields := strings.Fields(rest); len(fields) > 1 {
			if ppid, err := strconv.Atoi(fields[1]); err == nil {
				children[ppid] = append(children[ppid], pid)
			}
		}
	}
	return children
}
