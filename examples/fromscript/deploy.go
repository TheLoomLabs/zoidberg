// Package fromscript holds what `zoidberg new --from` made from deploy-config.sh, as the
// guide shows it, so that the guide's code is code that compiles. failover.sh is the
// script the guide imports.
package fromscript

import (
	"strings"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// appDeployRun is the app deploy run action, imported from the script deploy-config.sh: one step for each
// command of it, each running that command in bash. The steps have no checks yet,
// so a run does every step again that an earlier run didn't finish, and a dry run
// can't say what would change: lint lists them. Write a check for a step by filling
// in its Check: a command for the script's shell that exits 0 when the step's work is already done.
func appDeployRun() cli.Action {
	return cli.Action{
		Name:  "run",
		Short: "Roll out the cache config.",
		Params: []cli.Param{
			{Name: "env", Usage: "the script's $ENV", Env: "ENV", Required: true},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			values := []string{v["env"]}
			return []engine.Step{
				// Make sure the config directory exists.
				// deploy-config.sh, line 8
				appDeployRunStep{
					Name:  "make-sure-config-directory",
					Does:  "Make sure the config directory exists.",
					Run:   `mkdir -p "$CONF_DIR"`,
					Check: ``, // TODO: shell that exits 0 when this step's work is already done
					Above: 3, From: "deploy-config.sh line 8",
				}.Step(values),
				// Check the config directory is there.
				// deploy-config.sh, line 11
				appDeployRunStep{
					Name:  "check-config-directory-is-there",
					Does:  "Check the config directory is there.",
					Run:   `test -d "$CONF_DIR"`,
					Check: ``, // TODO: shell that exits 0 when this step's work is already done
					Above: 3, From: "deploy-config.sh line 11",
				}.Step(values),
			}, nil
		},
	}
}

// appDeployRunChecked is the same action with the first step's Check filled in, as the
// guide says. A check can use the script's variables, such as CONF_DIR.
func appDeployRunChecked() cli.Action {
	return cli.Action{
		Name:  "run-checked",
		Short: "Roll out the cache config.",
		Params: []cli.Param{
			{Name: "env", Usage: "the script's $ENV", Env: "ENV", Required: true},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			values := []string{v["env"]}
			return []engine.Step{
				// Make sure the config directory exists.
				// deploy-config.sh, line 8
				appDeployRunStep{
					Name:  "make-sure-config-directory",
					Does:  "Make sure the config directory exists.",
					Run:   `mkdir -p "$CONF_DIR"`,
					Check: `test -d "$CONF_DIR"`,
					Above: 3, From: "deploy-config.sh line 8",
				}.Step(values),
				// Check the config directory is there.
				// deploy-config.sh, line 11
				appDeployRunStep{
					Name:  "check-config-directory-is-there",
					Does:  "Check the config directory is there.",
					Run:   `test -d "$CONF_DIR"`,
					Check: ``, // TODO: shell that exits 0 when this step's work is already done
					Above: 3, From: "deploy-config.sh line 11",
				}.Step(values),
			}, nil
		},
	}
}

// appDeployRunPrelude is the script's lines that set state for the commands after
// them. A step gets only the lines above it in the script.
var appDeployRunPrelude = []string{
	// line 3
	`set -euo pipefail`,
	// line 4
	`BASE=/srv/cache`,
	// line 5
	`CONF_DIR="$BASE/$ENV/cache"`,
}

// appDeployRunParams gives the shell the named parameters: the first arguments, each
// set when it isn't empty, and not there when it is. What is left of the arguments is the script's own.
const appDeployRunParams = `if [ -n "$1" ]; then export ENV="$1"; else unset ENV; fi; shift`

// appDeployRunStep is one command of the script. Run is its command. Check is a command that exits 0 when the step's
// work is already done, so a run skips the step and a dry run can say what would change: leave it
// empty and the step has no check. Both run in bash with the script's own lines above the step
// and the parameters' values, so a check can use the script's variables (a directory it set, a
// host it was given), and with set -u an unset one makes the check fail, which reads as not done.
// A check runs in a dry run too. Above is how many of those lines come before the step, and From is
// where a failure says the step is from: leave both as they are.
type appDeployRunStep struct {
	Name, Does, Run, Check, From string
	Above                        int
}

// Step is the step to run: with the check when there is one, and the description when there is one.
func (s appDeployRunStep) Step(values []string) engine.Step {
	st := &shell.Step{StepName: s.Name, ApplyArgv: appDeployRunSh(s.Above, s.Run, values...), From: s.From}
	if s.Check != "" {
		st.CheckArgv = appDeployRunSh(s.Above, s.Check, values...)
	}
	if s.Does != "" {
		return engine.Purpose(st, s.Does)
	}
	return st
}

// appDeployRunSh is the command that runs cmd after the first n lines of the prelude, in
// bash. The parameters' values are arguments to the shell, never part of its text.
func appDeployRunSh(n int, cmd string, values ...string) []string {
	script := strings.Join(append([]string{appDeployRunParams}, append(appDeployRunPrelude[:n:n], cmd)...), "\n")
	return append([]string{"bash", "-c", script, "deploy-config.sh"}, values...)
}
