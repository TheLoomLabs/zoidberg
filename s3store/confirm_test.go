//go:build integration

package s3store_test

// A step another person confirms, from their own machine: the run waits on
// one machine, and the confirmation is written from another, which shares
// the bucket and nothing else.

import (
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const confirmTargets = `{"prod": {"rules": {"confirm": [{"actions": ["s r promote"], "users": ["alice", "bob"], "other": true}]}}}`

func TestStepConfirmedFromAnotherMachine(t *testing.T) {
	sh := newShared(t, confirmTargets)
	carol, bob := sh.machine("carol"), sh.machine("bob")

	var runErr error
	var out, errOut string
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, errOut, runErr = carol.run("--target", "prod", "s", "r", "promote", "--confirm-wait", "60s")
	}()

	// Carol's own machine finds her run waiting (who the program says it is
	// changes with the command that starts, so bob does nothing until it waits).
	var id string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if o, _, err := carol.run("runs", "--output", "json", "--limit", "1"); err == nil && strings.Contains(o, `"run_id"`) {
			id = firstRunID(t, carol)
			if show, _, _ := carol.run("runs", "show", id); strings.Contains(show, "waiting for") {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("the run never waited")
	}
	// The person running it can't confirm it, from any machine.
	if _, _, err := carol.run("runs", "confirm", id, "promote", "--yes"); exitCode(err) != cli.ExitNotAllowed {
		t.Errorf("carol confirming her own run: %v", err)
	}
	if _, errOut, err := bob.run("runs", "confirm", id, "promote", "--yes"); err != nil || !strings.Contains(errOut, "run by      carol") {
		t.Fatalf("bob: %v\n%s", err, errOut)
	}
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the run didn't go on after the confirmation")
	}
	if runErr != nil || sh.tool.post.count() != 1 {
		t.Fatalf("%v (post %d)\n%s\n%s", runErr, sh.tool.post.count(), out, errOut)
	}
	if strings.Contains(errOut, "the state is a directory on this machine") {
		t.Errorf("a shared store was called a directory on one machine:\n%s", errOut)
	}
	if !strings.Contains(errOut, "confirmed by bob") {
		t.Errorf("the run said:\n%s", errOut)
	}
	show := carol.mustRun("runs", "show", id)
	if !strings.Contains(show, "confirmed by bob") {
		t.Errorf("runs show:\n%s", show)
	}
	if md := bob.mustRun("runs", "show", id, "--output", "markdown"); !strings.Contains(md, "confirmed by `bob`") {
		t.Errorf("change record:\n%s", md)
	}
	carol.noLocalState()
	bob.noLocalState()
}

func TestStepConfirmedAfterTheRunStoppedOnAnotherMachine(t *testing.T) {
	sh := newShared(t, confirmTargets)
	carol, alice := sh.machine("carol"), sh.machine("alice")
	_, _, err := carol.run("--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	if exitCode(err) != cli.ExitNeedsPerson {
		t.Fatalf("carol: %v", err)
	}
	id := firstRunID(t, alice)
	if out := alice.mustRun("runs", "confirm", id, "promote", "--yes"); !strings.Contains(out, "the run has stopped") {
		t.Errorf("alice's confirm:\n%s", out)
	}
	// A decline by someone else is not an answer to the same ask a second time.
	if _, _, err := alice.run("runs", "confirm", id, "promote", "--yes"); exitCode(err) != cli.ExitUsage {
		t.Errorf("a second confirm: %v", err)
	}
	out := carol.mustRun("--target", "prod", "s", "r", "promote", "--resume", "--confirm-wait", "0")
	if sh.tool.post.count() != 1 || strings.Contains(out, "awaiting") {
		t.Errorf("the resume (post %d):\n%s", sh.tool.post.count(), out)
	}
	alice.noLocalState()
}
