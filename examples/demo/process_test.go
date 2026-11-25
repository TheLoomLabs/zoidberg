package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/processtest"
)

// siteAction is the notes action called name, working in a new temporary
// directory, which is returned too.
func siteAction(t *testing.T, name string) (cli.Action, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	for _, act := range notesSystem(dir).Resources[0].Actions {
		if act.Name == name {
			return act, dir
		}
	}
	t.Fatalf("no action %q", name)
	return cli.Action{}, ""
}

func TestPublishProcess(t *testing.T) {
	t.Setenv("DEMO_PUBLISH_OK", "1")
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("create-dir applied", "write-page applied", "publish applied")
	if _, err := os.Stat(filepath.Join(dir, "PUBLISHED")); err != nil {
		t.Error("the site wasn't published:", err)
	}

	// A second run finds everything in place.
	tool.Run(nil).AssertSteps("create-dir skipped", "write-page skipped", "publish skipped")
}

func TestPublishFailsThenResumes(t *testing.T) {
	act, _ := siteAction(t, "publish")
	tool := processtest.New(t, act)

	// The publish step fails until DEMO_PUBLISH_OK is set.
	res := tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertFailed("publish", "publish target unavailable")
	res.AssertSteps("create-dir applied", "write-page applied", "publish failed")

	t.Setenv("DEMO_PUBLISH_OK", "1")
	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("create-dir resumed", "write-page resumed", "publish applied")
}

func TestPublishDryRun(t *testing.T) {
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)

	res := tool.DryRun(nil)
	res.AssertOK()
	res.AssertSteps("create-dir would-apply", "write-page would-apply", "publish would-apply")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("a dry run made the site directory")
	}
}

func TestUnpublishAsksFirst(t *testing.T) {
	act, dir := siteAction(t, "unpublish")
	// A published site to take down.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PUBLISHED"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// The operator confirms the plan, but doesn't do the manual step.
	tool := processtest.New(t, act).Answer("confirm", true).Answer("tell-readers", false)
	res := tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertAsked("confirm", "tell-readers")
	res.AssertSteps("confirm confirmed", "tell-readers refused")

	// Done by now: the resume asks the manual step again, and goes on.
	tool.Answer("tell-readers", true)
	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("confirm resumed", "tell-readers confirmed", "unpublish applied", "delete-dir applied")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the site is still there")
	}

	// In a job nobody answers, so the run stops at the gate.
	act, _ = siteAction(t, "unpublish")
	processtest.New(t, act).NonInteractive().Run(nil).AssertCode(cli.ExitNeedsPerson)
}

// A step that fails twice before it works, tried three times: a scripted step
// stands in for the API that would have been busy.
func TestRetriesAFlakyStep(t *testing.T) {
	busy := processtest.NewStep("start-job").FailApply(2, errors.New("429 Too Many Requests"))
	step := engine.Limit(busy, engine.Limits{Attempts: 3, Wait: time.Millisecond})
	tool := processtest.New(t, cli.Action{Name: "run-job", Steps: []engine.Step{step}})

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("start-job retrying", "start-job retrying", "start-job applied")
	if busy.Applies() != 3 {
		t.Errorf("the step was applied %d times, want 3", busy.Applies())
	}
}

func TestPublishRevert(t *testing.T) {
	t.Setenv("DEMO_PUBLISH_OK", "1")
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)
	id := tool.Run(nil).RunID()

	// A dry run says what would be undone, in reverse order, and changes nothing.
	tool.Args(nil, "--revert="+id, "--dry-run").AssertSteps("undo publish would-apply", "undo write-page would-apply", "undo create-dir would-apply")
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Fatal("a dry run removed the page:", err)
	}

	res := tool.Revert(nil, id)
	res.AssertOK()
	res.AssertSteps("undo publish applied", "undo write-page applied", "undo create-dir applied")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the site is still there")
	}

	// A second revert finds everything undone.
	tool.Revert(nil, id).AssertSteps("undo publish skipped", "undo write-page skipped", "undo create-dir skipped")
}

// A run that failed is reverted too: the steps it applied are undone, and the
// one that failed isn't, since nobody knows what its apply did.
func TestRevertFailedPublish(t *testing.T) {
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)
	res := tool.Run(nil)
	res.AssertFailed("publish", "publish target unavailable")

	rev := tool.Revert(nil, res.RunID())
	rev.AssertOK()
	rev.AssertSteps("undo write-page applied", "undo create-dir applied")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the site is still there")
	}
}

// With --undo-on-failure a run that fails takes back what it had done.
func TestPublishUndoOnFailure(t *testing.T) {
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)

	res := tool.Args(nil, "--undo-on-failure")
	res.AssertCode(cli.ExitFailed)
	res.AssertSteps("create-dir applied", "write-page applied", "publish failed", "undo write-page applied", "undo create-dir applied")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the site is still there")
	}
}
