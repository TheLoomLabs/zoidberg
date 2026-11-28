package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/internal/docrows"
)

func TestDryRun(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"db", "orders", "backup"}, []string{"would-apply backup-dir", "would-apply dump"}},
		{[]string{"web", "site", "deploy"}, []string{"would-apply site-dir", "would-apply page"}},
	} {
		root := newTool(t.TempDir())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"--state-dir", t.TempDir()}, append(tc.args, "--dry-run")...))
		if err := root.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, out.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%v: no %q in\n%s", tc.args, w, out.String())
			}
		}
	}
}

// The targets file in docs/organising-work.md is one the tool accepts, and it
// gives the database each target says.
func TestTargetsFileInTheGuide(t *testing.T) {
	json := strings.Join(docrows.Block(t, "../../docs/organising-work.md", "The targets file", "json"), "\n")
	cfg := filepath.Join(t.TempDir(), "targets.json")
	if err := os.WriteFile(cfg, []byte(json), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ args, want string }{
		{"db orders backup", "orders_staging"},       // the default target
		{"--target prod db orders backup", "orders"}, // asks first: a dry run says so
		{"--target staging db orders backup", "orders_staging"},
	} {
		root := newTool(t.TempDir())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"--state-dir", t.TempDir(), "--config", cfg}, append(strings.Fields(tc.args), "--dry-run")...))
		if err := root.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%s: %v\n%s", tc.args, err, out.String())
		}
		if !strings.Contains(out.String(), "database="+tc.want) {
			t.Errorf("%s: no database=%s in\n%s", tc.args, tc.want, out.String())
		}
	}
}
