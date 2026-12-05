//go:build unix

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

// A signal to the tool: the same, through the real signal handling.
func TestFleetSignal(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "fleet" {
		testchild.ExitWithParent()
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{waitStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"), "s", "r", "a", "--targets", "*", "--concurrency", "2"})
		os.Exit(ExitCode(root.Execute()))
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}}}`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetSignal$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=fleet", "ZOIDBERG_STATE_DIR="+t.TempDir(), "ZOIDBERG_CONFIG="+cfg)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	sc := bufio.NewScanner(stdout)
	ready := 0
	var out strings.Builder
	for ready < 2 && sc.Scan() {
		out.WriteString(sc.Text() + "\n")
		if strings.HasSuffix(sc.Text(), "ready") {
			ready++
		}
	}
	if ready != 2 {
		t.Fatalf("two targets should be running: %q %s", out.String(), stderr.String())
	}
	cmd.Process.Signal(syscall.SIGINT)
	for sc.Scan() {
		out.WriteString(sc.Text() + "\n")
	}
	err = cmd.Wait()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != ExitInterrupted {
		t.Fatalf("tool ended with %v, want exit %d\n%s\n%s", err, ExitInterrupted, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), "(2 interrupted, 2 not started)") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// A step that ignores its context holds a fleet up after the first signal; the
// second ends the tool, as it does for one run.
func TestFleetSecondSignalKills(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "fleet-stuck" {
		testchild.ExitWithParent()
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{stuckStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"), "s", "r", "a", "--targets", "*", "--concurrency", "2"})
		root.Execute()
		os.Exit(0) // reached only if the signals were ignored
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}}}`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFleetSecondSignalKills$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=fleet-stuck", "ZOIDBERG_STATE_DIR="+t.TempDir(), "ZOIDBERG_CONFIG="+cfg)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	sc := bufio.NewScanner(stdout)
	for ready := 0; ready < 2; {
		if !sc.Scan() {
			t.Fatal("two targets should be running")
		}
		if strings.HasSuffix(sc.Text(), "ready") {
			ready++
		}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		t.Fatalf("the first signal ended the tool (%v); it should only stop the runs", err)
	case <-time.After(500 * time.Millisecond):
	}
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Fatalf("tool ended with %v, want killed by SIGINT", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second signal did not end the tool")
	}
}

// A signal reaches the runs' own handlers and the fleet's. If the runs ended
// before the fleet's heard it, the fleet would see free places and start more
// targets. Here the fleet's own handler never fires, so the runs always hear it
// first: no target may start after the signal all the same.
func TestFleetStartsNoTargetAfterASignalThatEndedTheRunsFirst(t *testing.T) {
	old := fleetSignals
	fleetSignals = func(ctx context.Context) (context.Context, func()) { return ctx, func() {} }
	t.Cleanup(func() { fleetSignals = old })
	ft := newFleetTool()
	running := make(chan struct{}, 4)
	ft.apply = func(ctx context.Context, _ string) error {
		running <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	cfg := writeConfig(t, `{"targets": {"a": {}, "b": {}, "c": {}, "d": {}}}`)
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, _, err := fleetRun(t, ft, cfg, t.TempDir(), nil, "--targets", "*", "--concurrency", "2")
		done <- result{out, err}
	}()
	for range 2 {
		select {
		case <-running:
		case <-time.After(30 * time.Second):
			t.Fatal("two targets should be running")
		}
	}
	syscall.Kill(os.Getpid(), syscall.SIGINT) // both runs have their handlers: they are in their steps
	var r result
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		ft.mu.Lock()
		started := slices.Clone(ft.started)
		ft.mu.Unlock()
		t.Fatalf("the fleet didn't end after the signal; targets that started: %v", started)
	}
	if ExitCode(r.err) != ExitInterrupted {
		t.Errorf("exit %d, %v", ExitCode(r.err), r.err)
	}
	if ft.total() != 2 {
		t.Errorf("targets started after the signal: %v", ft.applied)
	}
	rows := summaryRows(t, r.out)
	if rows["a"][0] != "interrupted" || rows["b"][0] != "interrupted" || rows["c"][0] != "not-started" || rows["d"][0] != "not-started" {
		t.Errorf("summary: %v\n%s", rows, r.out)
	}
}
