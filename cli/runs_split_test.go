package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refusal takes no lock, so it can be written in the middle of a run's lines. The run
// is one run still: a filter judges all of it, so runs --change finds it, and it isn't
// listed twice or cut in two.
func TestRunsFilterJudgesARunWhoseLinesAreSplit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"dev": {"settings": {"host": "db.dev"}}}}`)
	dir, rt := t.TempDir(), newReasonTool()
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy", "--change", "CHG-1"); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("only %d lines:\n%s", len(lines), raw)
	}
	// Someone refused, with a run ID of their own, after the run's first line.
	refusal := `{"time":"2026-12-10T10:00:00Z","run_id":"refused-1","run":"refused","result":"refused","user":"mallory","error":"mallory tried to run s r deploy: not allowed"}` + "\n"
	split := lines[0] + refusal + strings.Join(lines[1:], "") + "\n"
	if err := os.WriteFile(matches[0], []byte(split), 0o600); err != nil {
		t.Fatal(err)
	}

	list := func(args ...string) []runInfo {
		t.Helper()
		return recoveryRuns(t, dir, cfg, rt, args...)
	}
	all := list()
	var forward []runInfo
	for _, r := range all {
		if r.Result != "refused" {
			forward = append(forward, r)
		}
	}
	if len(all) != 2 || len(forward) != 1 || forward[0].Result != "ok" || forward[0].Change != "CHG-1" {
		t.Fatalf("unfiltered: %+v", all)
	}
	if got := list("--change", "CHG-1"); len(got) != 1 || got[0].ID != forward[0].ID {
		t.Errorf("runs --change CHG-1 lost the split run: %+v", got)
	}
	if got := list("--result", "ok"); len(got) != 1 || got[0].ID != forward[0].ID {
		t.Errorf("runs --result ok: %+v", got)
	}
	if got := list("--limit", "1", "--change", "CHG-1"); len(got) != 1 || got[0].ID != forward[0].ID {
		t.Errorf("with a limit: %+v", got)
	}
	// The refusal is listed as what it is, and a filter for it finds it.
	if got := list("--result", "refused"); len(got) != 1 || got[0].User != "mallory" {
		t.Errorf("runs --result refused: %+v", got)
	}
	if got := list("--change", "CHG-2"); len(got) != 0 {
		t.Errorf("another ticket: %+v", got)
	}
}
