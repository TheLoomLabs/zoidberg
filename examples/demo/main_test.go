package main

import (
	"io"
	"testing"
)

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/demo docs > examples/demo/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
