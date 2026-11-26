//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// A run whose state directory is missing makes it, owner-only, and keeps
// its state and audit log there.
func TestRunMakesMissingStateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone", "run")
	opts := Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}
	if err := (&Runner{Steps: steps(&fakeStep{name: "a"}), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("state directory mode %v, want 0700", info.Mode().Perm())
	}
	for _, name := range []string{"state.json", "audit.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
}
