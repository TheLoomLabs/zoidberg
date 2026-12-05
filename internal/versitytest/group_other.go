//go:build integration && !unix

package versitytest

import "os/exec"

// ownGroup does nothing here: the integration tests are for Unix, and this is only so that the
// package builds, and vet runs, on other systems.
func ownGroup(*exec.Cmd) {}
