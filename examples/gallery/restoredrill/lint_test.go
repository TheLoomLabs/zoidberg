package main

import (
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// The example is written right: lint, which a team puts in CI, finds nothing.
func TestLintIsClean(t *testing.T) {
	root := cli.New(name, systems()...)
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Errorf("lint: %v\n%s", err, out.String())
	}
}
