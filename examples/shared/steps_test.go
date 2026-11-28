package steps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestDumpToFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.sql")
	s := DumpToFile("dump", dest, "echo", "select 1;")
	env := &engine.Env{}
	if done, err := s.Check(t.Context(), env); err != nil || done {
		t.Fatalf("before: done %v, err %v", done, err)
	}
	if err := s.Apply(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "select 1;\n" {
		t.Errorf("file %q, %v", b, err)
	}
	if done, err := s.Check(t.Context(), env); err != nil || !done {
		t.Errorf("after: done %v, err %v", done, err)
	}
	// A command that fails leaves no file the check accepts.
	bad := filepath.Join(t.TempDir(), "bad.sql")
	f := DumpToFile("dump", bad, "false")
	if err := f.Apply(t.Context(), env); err == nil {
		t.Error("a failing command succeeded")
	}
	if done, _ := f.Check(t.Context(), env); done {
		t.Error("a failed dump counts as done")
	}
}
