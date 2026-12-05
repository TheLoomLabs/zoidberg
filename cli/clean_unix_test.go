//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// The rewritten log keeps its group, so whoever cleans it, the runs that
// write it still can.
func TestRunsCleanKeepsGroup(t *testing.T) {
	base := cleanHistory(t)
	path := filepath.Join(base, "s/r/b/target-prod/audit.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	have := int(info.Sys().(*syscall.Stat_t).Gid)
	groups, _ := os.Getgroups()
	other := slices.IndexFunc(groups, func(g int) bool { return g != have })
	if other < 0 {
		t.Skip("this user is in one group only")
	}
	gid := groups[other]
	if err := os.Chown(path, -1, gid); err != nil {
		t.Fatal(err)
	}
	clean(t, base, "--keep", "2", "--target", "prod")
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := int(info.Sys().(*syscall.Stat_t).Gid); got != gid {
		t.Errorf("the log's group is %d, want %d", got, gid)
	}
}
