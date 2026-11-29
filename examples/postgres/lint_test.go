package main

import (
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// The example is written right: lint, which a team puts in CI, finds nothing.
func TestLintIsClean(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := newTool(func(string) string { return "" }, &secret.Local{}, func(string) (sqlexec.Executor, error) { return &sqlexec.Fake{}, nil })
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Errorf("lint: %v\n%s", err, out.String())
	}
}
