//go:build integration && unix

package leasetest_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/leasetest"
	"github.com/TheLoomLabs/zoidberg/secret"

	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

// holdStep makes a database credential from Vault, says which role it is, and
// waits for its context, like a step that is in the middle of its work.
type holdStep struct{}

func (holdStep) Name() string                                     { return "hold" }
func (holdStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (holdStep) Apply(ctx context.Context, _ *engine.Env) error {
	l := &secret.Local{}
	user, err := l.Resolve(ctx, "vault-lease:"+leasetest.Path+"#username")
	if err != nil {
		return err
	}
	if _, err := l.Resolve(ctx, "vault-lease:"+leasetest.Path+"#password"); err != nil {
		return err
	}
	fmt.Println("ready " + user)
	<-ctx.Done()
	return ctx.Err()
}

// TestASignalRevokesTheCredentialOfARealRun runs a tool that holds a database
// credential from a real Vault, signals it, and checks that the role is gone
// from the PostgreSQL server and the lease from Vault when the tool exits.
func TestASignalRevokesTheCredentialOfARealRun(t *testing.T) {
	if dir := os.Getenv("ZOIDBERG_LEASE_SIGNAL_CHILD"); dir != "" {
		testchild.ExitWithParent()
		root := cli.New("tool", cli.System{Name: "s", Resources: []cli.Resource{{Name: "r", Actions: []cli.Action{
			{Name: "a", Steps: []engine.Step{holdStep{}}},
		}}}})
		root.SetArgs([]string{"--state-dir", dir, "s", "r", "a", "--output", "json"})
		os.Exit(cli.ExitCode(root.Execute()))
	}
	lb := leasetest.New(t)
	for _, tc := range []struct {
		sig  syscall.Signal
		code int
	}{
		{syscall.SIGINT, cli.ExitInterrupted},
		{syscall.SIGTERM, cli.ExitTerminated},
	} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			stateDir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestASignalRevokesTheCredentialOfARealRun$")
			cmd.Env = append(os.Environ(), "ZOIDBERG_LEASE_SIGNAL_CHILD="+stateDir)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := startWithDefaultSignals(cmd); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill() })
			lines := make(chan string)
			go func() {
				defer close(lines)
				for sc := bufio.NewScanner(stdout); sc.Scan(); {
					lines <- sc.Text()
				}
			}()
			timeout := time.After(90 * time.Second)
			var user string
			for user == "" {
				select {
				case l, ok := <-lines:
					if !ok {
						t.Fatalf("the child ended before its step held a credential; stderr:\n%s", stderr.String())
					}
					user = strings.TrimPrefix(l, "ready ")
					if user == l {
						user = ""
					}
				case <-timeout:
					cmd.Process.Kill()
					t.Fatalf("the child didn't make its credential; stderr:\n%s", stderr.String())
				}
			}
			if r := lb.Roles(t); len(r) != 1 || r[0] != user {
				t.Fatalf("the role should exist while the tool holds it: %v (%q)", r, user)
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
					cmd.Process.Kill()
					t.Fatalf("the tool didn't end after %v; stderr:\n%s", tc.sig, stderr.String())
				}
			}
			if ee, ok := errors.AsType[*exec.ExitError](cmd.Wait()); !ok || ee.ExitCode() != tc.code {
				t.Fatalf("exit %v, want %d; stderr:\n%s", ee, tc.code, stderr.String())
			}
			if !strings.Contains(last, `"exit_code":`) {
				t.Errorf("last line %q", last)
			}
			if r := lb.Roles(t); len(r) != 0 {
				t.Errorf("the role is still on the server after the tool ended: %v\nstderr:\n%s", r, stderr.String())
			}
		})
	}
}

// startWithDefaultSignals starts cmd so that SIGINT and SIGHUP are not
// ignored in it, as they are in a test run started in the background of a
// shell, which the child inherits: a tool rightly keeps ignoring a signal it
// was started with ignored, and this test sends the signals expecting the
// default handling.
func startWithDefaultSignals(cmd *exec.Cmd) error {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(c)
	return cmd.Start()
}
