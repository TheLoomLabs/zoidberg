// Package shell runs commands for process steps.
//
// Commands are argv lists passed straight to the operating system; nothing
// goes through a shell unless a step asks for one explicitly, for example
// []string{"sh", "-c", script}.
package shell

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
	"github.com/TheLoomLabs/zoidberg/internal/shellquote"
)

// Executor runs one command and returns its output.
// A command that runs but exits non-zero returns an *ExitError.
type Executor interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)
}

// EnvRunner is an Executor that can also set a command's environment, a
// list of NAME=value. That keeps values like secrets off the command line,
// where other users of the machine can see them. Exec and Fake are
// EnvRunners.
type EnvRunner interface {
	Executor
	RunEnv(ctx context.Context, env []string, name string, args ...string) (stdout, stderr []byte, err error)
}

// ExitError reports a command that ran and exited with a non-zero status,
// or was killed by a signal.
type ExitError struct {
	Argv []string
	// Code is the exit status, or -1 when a signal killed the command.
	Code int
	// Signal names the signal that killed the command, such as "killed";
	// empty when it exited.
	Signal string
	Stderr []byte
	// From, when set, is where the command is from, such as "failover.sh line 21": the
	// message leads with what the command said and names this in place of the
	// command's own text, which for an imported script is a page of generated shell.
	// Argv and Stderr still hold what they held.
	From string
}

func (e *ExitError) Error() string {
	if e.From != "" {
		how := fmt.Sprintf("exit status %d", e.Code)
		if e.Signal != "" {
			how = "ended by a signal (" + e.Signal + ")"
		}
		if s := strings.TrimSpace(string(e.Stderr)); s != "" {
			return fmt.Sprintf("%s (%s, %s)", s, e.From, how)
		}
		return e.From + ": " + how
	}
	msg := fmt.Sprintf("%s: exit status %d", strings.Join(e.Argv, " "), e.Code)
	if e.Signal != "" {
		msg = fmt.Sprintf("%s: ended by a signal (%s)", strings.Join(e.Argv, " "), e.Signal)
	}
	if s := strings.TrimSpace(string(e.Stderr)); s != "" {
		msg += ": " + s
	}
	return msg
}

// waitDelay is how long Exec waits, after the command exits, for processes it
// left running to release its output pipes.
const waitDelay = time.Second

// Exec runs commands with os/exec. It keeps the first 1 MiB of each of a
// command's stdout and stderr, and drops the rest.
//
// Commands stay in the tool's process group, so they can prompt on the
// terminal (sudo, ssh) and a terminal Ctrl-C reaches them and their children.
// Cancelling ctx (a step's timeout, or a SIGINT or SIGTERM sent only to
// the tool) kills the command and every process it started that is still
// its descendant.
// Processes the tool can't signal, such as what sudo runs, and ones that
// left the tree, such as a daemon, keep running.
//
// A command that exits normally leaves its children running, so a step can
// start a service. Exec returns at most waitDelay (1s) after the command
// exits or is killed, and then closes the output pipes: a leftover process
// that writes to stdout or stderr after that is killed by SIGPIPE. Redirect a
// service's stdout and stderr, for example to a log file.
type Exec struct {
	// Dir is the directory the command runs in; empty is the tool's own.
	Dir string
}

func (e Exec) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return e.RunEnv(ctx, nil, name, args...)
}

// RunEnv is Run with env as the command's whole environment; nil means the
// tool's own. To add to the tool's environment, pass
// append(os.Environ(), more...).
func (e Exec) RunEnv(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	var stdout, stderr limit.Writer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.Dir = e.Dir
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = waitDelay
	stopOnCancel(cmd)
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
		// The command succeeded; only a background child still held the pipes.
		err = nil
	}
	switch ee, isExit := errors.AsType[*exec.ExitError](err); {
	case err != nil && ctx.Err() != nil:
		// Killed because ctx ended (for example Ctrl-C): say so, and let
		// callers match context.Canceled or context.DeadlineExceeded.
		err = fmt.Errorf("%s: %w: %w", name, ctx.Err(), err)
	case isExit:
		exitErr := &ExitError{Argv: append([]string{name}, args...), Code: ee.ExitCode(), Stderr: stderr.Bytes()}
		if ee.ExitCode() == -1 {
			exitErr.Signal = strings.TrimPrefix(ee.ProcessState.String(), "signal: ")
		}
		err = exitErr
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

// Fake records calls and answers them with Func, for tests.
// A nil Func makes every command succeed with no output. EnvFunc, when set,
// answers instead and also gets the environment RunEnv was given.
type Fake struct {
	Func    func(argv []string) (stdout, stderr []byte, err error)
	EnvFunc func(argv, env []string) (stdout, stderr []byte, err error)

	mu    sync.Mutex
	calls [][]string
	envs  [][]string
}

func (f *Fake) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return f.RunEnv(ctx, nil, name, args...)
}

func (f *Fake) RunEnv(_ context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	argv := append([]string{name}, args...)
	f.mu.Lock()
	f.calls = append(f.calls, argv)
	f.envs = append(f.envs, slices.Clone(env))
	f.mu.Unlock()
	switch {
	case f.EnvFunc != nil:
		return f.EnvFunc(argv, env)
	case f.Func != nil:
		return f.Func(argv)
	}
	return nil, nil, nil
}

// Envs returns the environment RunEnv was given for every command run so
// far, in the order of Calls (nil for Run).
func (f *Fake) Envs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.envs)
}

// Calls returns the argv of every command run so far, in order.
func (f *Fake) Calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}

// Step is an engine.Step made of two commands.
//
// Check runs CheckArgv: exit 0 means done, a non-zero exit means not done,
// and any other error (for example command not found) fails the step.
// An empty CheckArgv means never done. Apply runs ApplyArgv and writes its
// stdout to env.Out.
type Step struct {
	StepName  string
	CheckArgv []string
	ApplyArgv []string
	// From, when set, says where the commands are from, such as "failover.sh line 21",
	// and a failure leads with what the command said: "<its stderr> (failover.sh line
	// 21, exit status 1)", not the commands' own text, which for an imported script is
	// the generated shell. Any other error (a command that wasn't found, a context that
	// ended) is "<From>: <error>", and still matches what it matched before: errors.Is
	// context.Canceled, errors.AsType[*ExitError] for an exit. The text of the commands is in Doc and in the
	// source of the step.
	From string
	// Exec runs the commands. Nil means Exec{}.
	Exec Executor
	// Secrets maps environment variable names to secret references, such as "DB_PASS":
	// "env:DB_PASS" or "keychain:pgops/admin". They are resolved by Resolver at every
	// check and apply and given to the command in its environment, never in its arguments,
	// and the values are taken out of what the step shows: its output and its errors. Exec
	// must be an EnvRunner (the default is) when there are any.
	Secrets map[string]string
	// Resolver resolves Secrets: &secret.Local{} (secret imports this package, so it can't be
	// the default). A step with Secrets and no Resolver fails.
	Resolver interface {
		Resolve(ctx context.Context, ref string) (string, error)
	}
}

// secretEnv resolves the step's Secrets: the environment the command runs in (the tool's own
// and the secrets) and the forms of the values to take out of what is shown. With no Secrets
// it is nil, nil, nil: the command runs as it always did.
func (s *Step) secretEnv(ctx context.Context) (env, forms []string, err error) {
	if len(s.Secrets) == 0 {
		return nil, nil, nil
	}
	if s.Resolver == nil {
		return nil, nil, errors.New("the step has secrets and no resolver")
	}
	env = os.Environ()
	var values []string
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		if !secretName.MatchString(name) || strings.HasPrefix(name, "ZOIDBERG_") {
			return nil, nil, fmt.Errorf("secret variable name %q: want letters, digits and _, not starting with a digit or ZOIDBERG_", name)
		}
		value, err := s.Resolver.Resolve(ctx, s.Secrets[name])
		if err != nil {
			return nil, nil, err
		}
		env = append(env, name+"="+value)
		values = append(values, value)
	}
	return env, redact.Forms(values), nil
}

var secretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// run runs argv with the step's secrets, if it has any, and takes their values out of the
// error's text.
func (s *Step) run(ctx context.Context, argv []string) ([]byte, error) {
	env, forms, err := s.secretEnv(ctx)
	if err != nil {
		return nil, err
	}
	if env == nil {
		stdout, _, err := s.executor().Run(ctx, argv[0], argv[1:]...)
		return stdout, err
	}
	runner, ok := s.executor().(EnvRunner)
	if !ok {
		return nil, errors.New("the step has secrets and its executor can't set a command's environment")
	}
	stdout, _, err := runner.RunEnv(ctx, env, argv[0], argv[1:]...)
	stdout = []byte(redact.Output(stdout, forms, limit.Max))
	if ee, ok := errors.AsType[*ExitError](err); ok { // a runner may wrap it
		hidden := *ee
		hidden.Stderr = []byte(redact.Output(ee.Stderr, forms, limit.Max))
		if any(err) == any(ee) {
			err = &hidden
		} else {
			err = &scrubbedError{msg: redact.Text(err.Error(), forms), err: &hidden}
		}
	}
	return stdout, err
}

// scrubbedError is an error that wrapped an *ExitError, with its text and the exit error's
// stderr taken free of the secrets; errors.As still finds the exit error.
type scrubbedError struct {
	msg string
	err error
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.err }

// report is err as the step says it: with From, when the step has one.
func (s *Step) report(err error) error {
	if err == nil || s.From == "" {
		return err
	}
	if ee, ok := err.(*ExitError); ok {
		withFrom := *ee
		withFrom.From = s.From
		return &withFrom
	}
	return fmt.Errorf("%s: %w", s.From, err)
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the check and apply commands, for docs.
func (s *Step) Doc() string {
	check := "none, so apply always runs"
	if len(s.CheckArgv) > 0 {
		check = shellquote.Join(s.CheckArgv...)
	}
	doc := "check: " + check + "\napply: " + shellquote.Join(s.ApplyArgv...)
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		doc += "\nsecret: " + name + " from " + s.Secrets[name] // a reference is not a secret
	}
	return doc
}

func init() {
	engine.RegisterLinter(func(s engine.Step) ([]engine.Finding, bool) {
		if st, ok := s.(*Step); ok { // this exact type, not one that embeds it
			return st.lint(), true
		}
		return nil, false
	})
}

// lint says what is wrong with how the step is written: no check, so apply
// runs every time, or a check that is the apply.
func (s *Step) lint() []engine.Finding {
	switch {
	case len(s.CheckArgv) == 0 && s.From != "":
		// A step made from a script has its check written beside its command, in the field that makes this one.
		// From is a field of any step, so a step written by hand with it is told its own field too.
		return []engine.Finding{{Rule: engine.RuleNoCheck, Message: "no check yet: fill in the step's Check, next to its command in the action's file (a step you wrote with shell.Step has CheckArgv instead), so that a run skips the step when its work is done and a dry run can tell whether it would change anything"}}
	case len(s.CheckArgv) == 0:
		return []engine.Finding{{Rule: engine.RuleNoCheck, Message: "CheckArgv is empty, so the apply runs on every run and a dry run can't tell whether it would change anything"}}
	case slices.Equal(s.CheckArgv, s.ApplyArgv):
		return []engine.Finding{{Rule: engine.RuleCheckIsApply, Message: "CheckArgv is the same command as ApplyArgv, so the check makes the change"}}
	}
	return nil
}

func (s *Step) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if len(s.CheckArgv) == 0 {
		return false, nil
	}
	_, err := s.run(ctx, s.CheckArgv)
	if _, ok := errors.AsType[*ExitError](err); ok {
		return false, nil
	}
	return err == nil, s.report(err)
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	if len(s.ApplyArgv) == 0 {
		return errors.New("no apply command")
	}
	stdout, err := s.run(ctx, s.ApplyArgv)
	if err != nil {
		return s.report(err)
	}
	if env != nil && env.Out != nil {
		_, err = env.Out.Write(stdout)
	}
	return err
}

func (s *Step) executor() Executor {
	if s.Exec == nil {
		return Exec{}
	}
	return s.Exec
}
