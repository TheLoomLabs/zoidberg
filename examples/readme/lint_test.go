package main

import (
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// The example is written right: lint, which a team puts in CI, finds nothing,
// in the action main registers and in the one the README shows beside it.
func TestLintIsClean(t *testing.T) {
	root := cli.New("ops", backupSystem(), cli.System{Name: "tenants", Resources: []cli.Resource{{Name: "tenant", Actions: []cli.Action{tenantAdd}}}})
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Errorf("lint: %v\n%s", err, out.String())
	}
}
