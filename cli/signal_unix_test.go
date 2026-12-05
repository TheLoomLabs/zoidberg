//go:build unix

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

// startWithDefaultSignals starts cmd so that SIGINT and SIGHUP are not
// ignored in it, as they are in a test run started with nohup or in the
// background of a shell, which the child inherits: a tool rightly keeps
// ignoring a signal it was started with ignored (see
// TestIgnoredSignalStaysIgnored), and these tests send the signals expecting
// the default handling. A signal that is caught while the child starts is
// reset to the default by exec.
func startWithDefaultSignals(cmd *exec.Cmd) error {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(c)
	return cmd.Start()
}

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
		testchild.ExitWithParent()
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
	if err := startWithDefaultSignals(cmd); err != nil {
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
// signal: the run stops and the tool exits 130 for SIGINT, 143 for SIGTERM
// and 129 for SIGHUP.
func TestSignalExitCode(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "exit-code" {
		testchild.ExitWithParent()
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{waitStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "s", "r", "a", "--output", "json"})
		os.Exit(ExitCode(root.Execute()))
	}

	for _, tc := range []struct {
		sig    syscall.Signal
		code   int
		result string
	}{
		{syscall.SIGINT, ExitInterrupted, "interrupted"},
		{syscall.SIGTERM, ExitTerminated, "terminated"},
		{syscall.SIGHUP, ExitHangup, "hangup"},
	} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestSignalExitCode$")
			cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=exit-code", "ZOIDBERG_STATE_DIR="+t.TempDir())
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := startWithDefaultSignals(cmd); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill() })
			// The events come first, on the same stdout as "ready". The child's
			// lines are read in a goroutine so that a child that hangs fails
			// the test, with what it said, instead of hanging the whole run.
			lines := make(chan string)
			go func() {
				defer close(lines)
				for sc := bufio.NewScanner(stdout); sc.Scan(); {
					lines <- sc.Text()
				}
			}()
			timeout := time.After(60 * time.Second)
			hung := func(what string) {
				cmd.Process.Kill()
				t.Fatalf("the child tool %s within 60s; its stderr:\n%s", what, stderr.String())
			}
			for ready := false; !ready; {
				select {
				case l, ok := <-lines:
					if !ok {
						t.Fatalf("child ended before its step started; its stderr:\n%s", stderr.String())
					}
					ready = l == "ready"
				case <-timeout:
					hung("didn't start its step")
				}
			}
			cmd.Process.Signal(tc.sig)
			var last string
			for open := true; open; {
				select {
				case l, ok := <-lines:
					if ok {
						last = l
					}
					open = ok
				case <-timeout:
					hung("didn't end after " + tc.sig.String())
				}
			}
			err = cmd.Wait()
			if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != tc.code {
				t.Fatalf("tool ended with %v, want exit code %d; its stderr:\n%s", err, tc.code, stderr.String())
			}
			if want := fmt.Sprintf(`"result":%q,"exit_code":%d`, tc.result, tc.code); !strings.Contains(last, want) {
				t.Errorf("last line %q lacks %s", last, want)
			}
		})
	}
}

// TestIgnoredSignalStaysIgnored starts the child tool with a signal
// ignored, as nohup does for SIGHUP and a shell does for SIGINT in a
// background job. That signal must not stop the run; another one still
// does.
func TestIgnoredSignalStaysIgnored(t *testing.T) {
	for _, tc := range []struct {
		trap    string
		ignored syscall.Signal
		then    syscall.Signal
		code    int
	}{
		{"HUP", syscall.SIGHUP, syscall.SIGTERM, ExitTerminated},
		{"INT", syscall.SIGINT, syscall.SIGTERM, ExitTerminated},
	} {
		t.Run(tc.ignored.String(), func(t *testing.T) {
			// trap '' makes the shell ignore the signal, and exec keeps it
			// ignored in the tool.
			cmd := exec.Command("sh", "-c", `trap '' `+tc.trap+`; exec "$0" "$@"`, os.Args[0], "-test.run=^TestSignalExitCode$")
			cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=exit-code", "ZOIDBERG_STATE_DIR="+t.TempDir())
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill() })
			sc := bufio.NewScanner(stdout)
			for sc.Scan() && sc.Text() != "ready" {
			}
			if sc.Text() != "ready" {
				t.Fatal("child didn't start its step")
			}
			done := make(chan error, 1)
			go func() {
				for sc.Scan() {
				}
				done <- cmd.Wait()
			}()
			cmd.Process.Signal(tc.ignored)
			select {
			case err := <-done:
				t.Fatalf("ignored %v ended the tool: %v", tc.ignored, err)
			case <-time.After(300 * time.Millisecond):
			}
			cmd.Process.Signal(tc.then)
			select {
			case err := <-done:
				if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != tc.code {
					t.Fatalf("tool ended with %v, want exit code %d", err, tc.code)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%v did not stop the tool", tc.then)
			}
		})
	}
}

// TestSignalDuringWebhook re-runs this test binary as a tool whose target's
// webhook hangs. One SIGINT while the start message is being sent stops the
// tool at once, with exit code 130, without waiting for the webhook again.
func TestSignalDuringWebhook(t *testing.T) {
	if os.Getenv("ZOIDBERG_SIGNAL_CHILD") == "webhook" {
		testchild.ExitWithParent()
		root := New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
			{Name: "a", Steps: []engine.Step{&fakeStep{name: "x"}}},
		}}}})
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "--config", os.Getenv("ZOIDBERG_CONFIG"),
			"--target", "prod", "s", "r", "a", "--reason", "r"})
		os.Exit(ExitCode(root.Execute()))
	}

	arrived, stop := make(chan struct{}, 2), make(chan struct{})
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select { // hang until the client gives up, or the test ends
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer hook.Close()
	defer close(stop)
	cfg := writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK"}}}`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalDuringWebhook$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_SIGNAL_CHILD=webhook", "ZOIDBERG_STATE_DIR="+t.TempDir(),
		"ZOIDBERG_CONFIG="+cfg, "TEST_RUN_WEBHOOK="+hook.URL)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the start message never arrived")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	start := time.Now()
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		ee, ok := errors.AsType[*exec.ExitError](err)
		if !ok || ee.ExitCode() != 130 {
			t.Errorf("tool ended with %v, want exit code 130", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("the tool took %v to stop", elapsed)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("one signal did not stop the tool while the webhook hung")
	}
	if len(arrived) != 0 {
		t.Error("the end message was sent to the hung webhook too")
	}
}
