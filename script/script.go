// Package script makes a step from any executable that answers check and
// apply, so a team's existing Bash, Python or PowerShell scripts become
// steps without being rewritten.
//
// The step runs Path, then Args, then the word check or apply:
//
//	<script> check   exit 0: done; exit 1: not done; anything else is an error
//	<script> apply   exit 0: success; anything else is an error
//
// The script gets the tool's environment, without any ZOIDBERG_ variables
// it inherited (from a shell, or from an outer run), plus these:
//
//	ZOIDBERG_PARAM_<NAME>         each of the action's parameters
//	ZOIDBERG_OUTPUT_<STEP>_<KEY>  each output earlier steps set
//	ZOIDBERG_OUTPUT_FILE          a file to write this step's outputs to
//	<name>                        each of Secrets, resolved, under the name given
//
// <NAME>, <STEP> and <KEY> are the names upper-cased, with every character
// other than A-Z, 0-9 and _ replaced by _: the output "id" of the step
// "create-db" is ZOIDBERG_OUTPUT_CREATE_DB_ID. Two names that map to the
// same variable are an error.
//
// To set outputs, the script writes lines KEY=VALUE to the file named by
// ZOIDBERG_OUTPUT_FILE, in check (when it exits 0 or 1) or apply. A value
// runs to the end of its line, so it can't hold a newline. Outputs are for
// IDs, names and paths: a value that contains one of the step's secrets is
// refused.
//
// Cancelling works as for shell commands: a Ctrl-C typed in the terminal
// reaches the script and what it runs; a SIGINT or SIGTERM sent only to the
// tool, or the step's timeout, stops the script and every process it
// started that hasn't left its process tree, background processes
// included, except processes the tool can't signal, such as what
// sudo runs. The script stays in the tool's process group so that sudo or
// ssh in it can still ask for a password on the terminal. Only the first
// 1 MiB of its stdout and of its stderr is kept.
//
// Secrets reach the script only through the environment, never its command
// line, which other users of the machine can see. After the script exits,
// its stdout is written to env.Out and its stderr to env.Prompt (stderr in
// the cli), both with the step's secrets replaced by [redacted], and so are
// errors.
package script

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
	"github.com/TheLoomLabs/zoidberg/internal/shellquote"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// Step is an engine.Step that runs a script for its check and apply.
type Step struct {
	StepName string
	// Path is the executable: a script with a #! line, or any program.
	Path string
	// Args go between Path and check or apply, for example a script file
	// when Path is an interpreter: Path "python3", Args ["rotate.py"].
	Args []string
	// Secrets maps environment variable names to secret references, such as
	// "PGPASSWORD": "keychain:pgops/admin". They are resolved on every run
	// of the script.
	Secrets map[string]string
	// Resolver resolves Secrets. Nil means &secret.Local{}.
	Resolver secret.Resolver
	// Exec runs the script. Nil means shell.Exec{}; tests can use a
	// shell.Fake.
	Exec shell.EnvRunner
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the command lines for check and apply and the secrets the
// script gets, as references, for docs.
func (s *Step) Doc() string {
	argv := func(word string) string {
		return shellquote.Join(slices.Concat([]string{s.Path}, s.Args, []string{word})...)
	}
	lines := []string{"check: " + argv("check"), "apply: " + argv("apply")}
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		lines = append(lines, "secret: "+name+" from "+s.Secrets[name])
	}
	return strings.Join(lines, "\n")
}

func (s *Step) Check(ctx context.Context, env *engine.Env) (bool, error) {
	code, err := s.run(ctx, env, "check")
	if err != nil {
		return false, err
	}
	return code == 0, nil
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	_, err := s.run(ctx, env, "apply")
	return err
}

// maxOutputFile is the most of the output file that is read.
const maxOutputFile = 1 << 20

// maxValue is the longest output value a script may set.
const maxValue = 64 << 10

// maxErrorText is the most of the script's stderr kept in an error.
const maxErrorText = 4096

// run runs the script for phase and returns its exit code: 0, or 1 for a
// check that says not done. Any other outcome is an error.
func (s *Step) run(ctx context.Context, env *engine.Env, phase string) (int, error) {
	if s.Path == "" {
		return 0, errors.New("no script path")
	}
	vars, secrets, err := s.environ(ctx, env)
	if err != nil {
		return 0, err
	}
	f, err := os.CreateTemp("", "zoidberg-output-*")
	if err != nil {
		return 0, err
	}
	f.Close()
	defer os.Remove(f.Name())
	vars = append(vars, "ZOIDBERG_OUTPUT_FILE="+f.Name())

	stdout, stderr, err := s.executor().RunEnv(ctx, vars, s.Path, append(slices.Clone(s.Args), phase)...)
	// Output at the limit was cut there, maybe through a secret.
	forms := redact.Forms(secrets)
	shownOut := shown(stdout, forms)
	shownErr := shown(stderr, forms)
	if env != nil {
		// stdout to the run's output, stderr to the operator (stderr in the
		// cli), as when the script runs in a terminal.
		if env.Out != nil {
			io.WriteString(env.Out, shownOut)
		}
		if w := cmp.Or[io.Writer](env.Prompt, env.Out); w != nil {
			io.WriteString(w, shownErr)
		}
	}

	code, how := 0, ""
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		code, how = exit.Code, fmt.Sprintf("exit status %d", exit.Code)
		if exit.Signal != "" {
			how = "ended by a signal (" + exit.Signal + ")"
		}
	}
	switch {
	case code == 1 && phase == "check":
	case code != 0:
		msg := fmt.Sprintf("%s %s: %s", s.Path, phase, how)
		if e := strings.TrimSpace(shownErr); e != "" {
			if len(e) > maxErrorText {
				// The error goes into the audit log: keep its end, which
				// usually says what went wrong.
				e = "..." + strings.ToValidUTF8(e[len(e)-maxErrorText:], "")
			}
			msg += ": " + e
		}
		return 0, errors.New(msg)
	case err != nil:
		// The script didn't run or was stopped: not found, not executable,
		// cancelled. Errors from RunEnv hold the argv, which has no secrets.
		return 0, err
	}
	if err := s.readOutputs(f.Name(), env, secrets); err != nil {
		return 0, fmt.Errorf("%s %s: %w", s.Path, phase, err)
	}
	return code, nil
}

// shown is what may be shown of a script's stdout or stderr: redacted, and
// saying so when it was cut at the limit, maybe through a secret.
func shown(b []byte, forms []string) string {
	if len(b) < limit.Max {
		return redact.Text(string(b), forms)
	}
	return redact.TextCut(string(b), forms, true) + "\n[output cut at 1 MiB]\n"
}

// environ returns the variables for the script and the secret values in
// them.
func (s *Step) environ(ctx context.Context, env *engine.Env) ([]string, []string, error) {
	vars := map[string]string{} // name -> value
	from := map[string]string{} // name -> what it came from, for collisions
	add := func(name, value, source string) error {
		if other, ok := from[name]; ok {
			return fmt.Errorf("%s and %s are both passed as %s", other, source, name)
		}
		vars[name], from[name] = value, source
		return nil
	}
	for name, value := range env.Params() {
		if err := add("ZOIDBERG_PARAM_"+envName(name), value, fmt.Sprintf("parameter %q", name)); err != nil {
			return nil, nil, err
		}
	}
	for step, kv := range env.Outputs() {
		for key, value := range kv {
			// Any step can set an output; a script gets it as an environment
			// variable, which can't hold NUL and, on Linux, 128 KiB.
			switch {
			case strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0):
				return nil, nil, fmt.Errorf("output %q of step %q holds a NUL byte, which a script can't get", key, step)
			case len(value) > maxValue:
				return nil, nil, fmt.Errorf("output %q of step %q is longer than %d bytes, which a script can't get", key, step, maxValue)
			}
			if err := add("ZOIDBERG_OUTPUT_"+envName(step)+"_"+envName(key), value, fmt.Sprintf("output %q of step %q", key, step)); err != nil {
				return nil, nil, err
			}
		}
	}
	var secrets []string
	for _, name := range slices.Sorted(maps.Keys(s.Secrets)) {
		if !validName.MatchString(name) || strings.HasPrefix(name, "ZOIDBERG_") {
			return nil, nil, fmt.Errorf("secret variable name %q: want letters, digits and _, not starting with a digit or ZOIDBERG_", name)
		}
		value, err := s.resolver().Resolve(ctx, s.Secrets[name])
		if err != nil {
			return nil, nil, err
		}
		if err := add(name, value, fmt.Sprintf("secret %q", s.Secrets[name])); err != nil {
			return nil, nil, err
		}
		secrets = append(secrets, value)
	}
	var list []string
	for _, kv := range os.Environ() {
		// Only this run sets ZOIDBERG_ variables: an inherited one would look
		// like this run's parameter or output.
		if !strings.HasPrefix(kv, "ZOIDBERG_") {
			list = append(list, kv)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		list = append(list, name+"="+vars[name])
	}
	return list, secrets, nil
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envName maps a name to the part of a variable name it becomes.
func envName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		}
		return '_'
	}, s)
}

// readOutputs sets the outputs the script wrote as KEY=VALUE lines.
func (s *Step) readOutputs(path string, env *engine.Env, secrets []string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxOutputFile+1))
	if err != nil {
		return err
	}
	if len(data) > maxOutputFile {
		return fmt.Errorf("the output file is larger than %d bytes", maxOutputFile)
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, maxOutputFile)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return fmt.Errorf("output file line %d: want KEY=VALUE", n)
		}
		switch {
		case strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0):
			// A later script gets it as an environment variable, which can't
			// hold NUL: refuse it here, where it was made.
			return fmt.Errorf("output %q holds a NUL byte", key)
		case len(value) > maxValue:
			// Linux limits one environment string to 128 KiB.
			return fmt.Errorf("output %q is longer than %d bytes; outputs are for IDs, names and paths", key, maxValue)
		}
		for _, secret := range secrets {
			if secret != "" && strings.Contains(value, secret) {
				return fmt.Errorf("output %q holds a secret; output a secret reference instead", key)
			}
		}
		env.SetOutput(key, value)
	}
	return sc.Err()
}

func (s *Step) resolver() secret.Resolver {
	if s.Resolver == nil {
		return &secret.Local{}
	}
	return s.Resolver
}

func (s *Step) executor() shell.EnvRunner {
	if s.Exec == nil {
		return shell.Exec{}
	}
	return s.Exec
}
