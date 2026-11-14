//go:build unix

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// stuckStep ignores its context, like a Go step that doesn't watch ctx.
type stuckStep struct{}

func (stuckStep) Name() string                                     { return "stuck" }
func (stuckStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (stuckStep) Apply(context.Context, *engine.Env) error {
	fmt.Println("ready")
	time.Sleep(30 * time.Second)
	return nil
}

// TestSecondSignalKills re-runs this test binary as a tool whose step ignores
// its context. The first SIGINT only cancels; the second must kill the tool.
func TestSecondSignalKills(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "1" {
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{stuckStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "s", "r", "a"})
		root.Execute()
		os.Exit(0) // reached only if the signals were ignored
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSecondSignalKills$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=1", "ZOIDBERG_STATE_DIR="+t.TempDir())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	if sc := bufio.NewScanner(stdout); !sc.Scan() || sc.Text() != "ready" {
		t.Fatalf("child didn't start its step: %q", sc.Text())
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		t.Fatalf("first signal ended the tool (%v); it should only cancel", err)
	case <-time.After(300 * time.Millisecond):
	}
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		ee, ok := errors.AsType[*exec.ExitError](err)
		if !ok || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Fatalf("tool ended with %v, want killed by SIGINT", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not kill the tool")
	}
}

// waitStep prints ready and waits for its context, like a step that
// watches it.
type waitStep struct{}

func (waitStep) Name() string                                     { return "wait" }
func (waitStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (waitStep) Apply(ctx context.Context, _ *engine.Env) error {
	fmt.Println("ready")
	<-ctx.Done()
	return ctx.Err()
}

// TestSignalExitCode re-runs this test binary as a tool and sends it one
// SIGINT: the run stops and the tool exits with ExitInterrupted.
func TestSignalExitCode(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "exit-code" {
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{waitStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "s", "r", "a"})
		os.Exit(ExitCode(root.Execute()))
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalExitCode$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=exit-code", "ZOIDBERG_STATE_DIR="+t.TempDir())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	if sc := bufio.NewScanner(stdout); !sc.Scan() || sc.Text() != "ready" {
		t.Fatalf("child didn't start its step: %q", sc.Text())
	}
	cmd.Process.Signal(syscall.SIGINT)
	err = cmd.Wait()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != ExitInterrupted {
		t.Fatalf("tool ended with %v, want exit code %d", err, ExitInterrupted)
	}
}
