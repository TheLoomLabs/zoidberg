package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func versioned(version string, broken *fakeStep) []System {
	return []System{{Name: "db", Resources: []Resource{{Name: "users", Actions: []Action{{
		Name: "drop", Version: version,
		Steps: []engine.Step{&fakeStep{name: "first"}, broken},
	}}}}}}
}

func TestResumeRefusesChangedProcess(t *testing.T) {
	dir := t.TempDir()
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	if _, err := run(t, dir, versioned("1", broken), "db", "users", "drop"); err == nil {
		t.Fatal("want the first run to fail")
	}
	broken.applyErr = nil

	out, err := run(t, dir, versioned("2", broken), "db", "users", "drop", "--resume")
	if err == nil || !strings.Contains(err.Error(), "changed since its last run started (fingerprint ") ||
		!strings.Contains(err.Error(), "--allow-changed") || strings.Contains(err.Error(), "the process changed") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if code := ExitCode(err); code != ExitUsage {
		t.Errorf("exit code %d, want %d", code, ExitUsage)
	}
	if _, err := run(t, dir, versioned("2", broken), "db", "users", "drop", "--allow-changed"); err == nil ||
		!strings.Contains(err.Error(), "only applies with --resume") {
		t.Errorf("--allow-changed without --resume: err = %v", err)
	}
	if out, err := run(t, dir, versioned("2", broken), "db", "users", "drop", "--resume", "--allow-changed"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if broken.applies != 2 {
		t.Errorf("broken applied %d times, want 2", broken.applies)
	}
}
