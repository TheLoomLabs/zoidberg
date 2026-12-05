//go:build integration && !unix

package pgtest

// alive says a process is there when it can't be asked: nothing is swept, which leaves a folder
// behind and takes nothing from a run that is working. The tests are for Unix.
func alive(int) bool { return true }
