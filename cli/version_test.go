package cli

import (
	"errors"
	"runtime/debug"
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

func TestVersionOf(t *testing.T) {
	build := func(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: version}, Settings: settings}
	}
	rev := debug.BuildSetting{Key: "vcs.revision", Value: "0123456789abcdef0123"}
	for _, c := range []struct {
		name    string
		version string
		info    *debug.BuildInfo
		want    string
	}{
		{"a release build's tag wins", "v1.2.0", build("v9.9.9"), "v1.2.0"},
		{"the version go install was given", "", build("v1.4.0"), "v1.4.0"},
		{"a version Go made up from the commit", "", build("v0.0.0-20260101000000-0123456789ab+dirty"), "v0.0.0-20260101000000-0123456789ab+dirty"},
		{"a plain go build", "", build("(devel)"), "(development build)"},
		{"no version recorded", "", build(""), "(development build)"},
		{"no build info", "", nil, "(development build)"},
		{"the commit, when it is known", "", build("(devel)", rev), "(development build, commit 0123456789ab)"},
		{"and changes after it", "", build("(devel)", rev, debug.BuildSetting{Key: "vcs.modified", Value: "true"}), "(development build, commit 0123456789ab, with changes)"},
		{"a short revision", "", build("(devel)", debug.BuildSetting{Key: "vcs.revision", Value: "abc"}), "(development build, commit abc)"},
	} {
		if got := versionOf(c.version, c.info); got != c.want {
			t.Errorf("%s: versionOf = %q, want %q", c.name, got, c.want)
		}
	}
}

// Every tool has --version, a development build included.
func TestVersionAlwaysWorks(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = ""
	out, _, err := execute(t.Context(), t.TempDir(), nil, strings.NewReader(""), "--version")
	if err != nil || !strings.HasPrefix(out, "tool version ") || strings.TrimSpace(out) == "tool version" {
		t.Errorf("--version = %q, %v", out, err)
	}
}
