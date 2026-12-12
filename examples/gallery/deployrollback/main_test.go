package main

import (
	"io"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/gallery/deployrollback docs > examples/gallery/deployrollback/DOCS.md
func TestDocs(t *testing.T) {
	root := cli.New(name, systems()...)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
