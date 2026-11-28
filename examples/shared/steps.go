// Package steps is an example of a module of steps that more than one
// client's tool uses: it knows nothing of any client, and a client's tool
// imports it and gives it that client's names and paths. See
// docs/organising-work.md.
package steps

import (
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// DumpToFile makes a step that writes what the command prints to dest. It is
// done when dest exists.
func DumpToFile(name, dest string, command ...string) engine.Step {
	return &shell.Step{
		StepName:  name,
		CheckArgv: []string{"test", "-f", dest},
		// Write to a temporary file and rename it only on success, so a
		// failed command never leaves a file the check accepts (it leaves
		// only the temporary one, which the check ignores).
		ApplyArgv: append([]string{"sh", "-c", `"$@" > "$0.tmp" && mv "$0.tmp" "$0"`, dest}, command...),
	}
}
