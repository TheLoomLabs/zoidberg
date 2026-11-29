package main

import (
	"strings"
	"testing"
)

// The example is written right: lint, which a team puts in CI, finds nothing.
func TestLintIsClean(t *testing.T) {
	root := newTool(t.TempDir())
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Errorf("lint: %v\n%s", err, out.String())
	}
}
