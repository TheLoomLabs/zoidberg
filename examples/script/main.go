// Command greet shows script steps: each step is a shell script that answers
// check and apply. `greet files greeting send --name ada` writes a greeting
// with one script and uploads it with another, which gets the first one's
// output and an API token from a secret reference. Run it from the
// repository root:
//
//	export GREET_TOKEN=tok-123
//	go run ./examples/script files greeting send --name ada
package main

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/script"
)

// stepsDir holds the scripts, relative to the working directory.
var stepsDir = filepath.Join("examples", "script", "steps")

func main() {
	if err := newTool().Execute(); err != nil {
		os.Exit(1)
	}
}

func newTool() *cobra.Command {
	files := cli.System{
		Name:  "files",
		Short: "Files sent somewhere",
		Resources: []cli.Resource{{
			Name:  "greeting",
			Short: "A greeting file",
			Actions: []cli.Action{{
				Name:   "send",
				Short:  "Write a greeting and upload it",
				Params: []cli.Param{{Name: "name", Usage: "who to greet", Required: true}},
				Build: func(cli.Values) ([]engine.Step, error) {
					return []engine.Step{
						&script.Step{StepName: "write-greeting", Path: filepath.Join(stepsDir, "write-greeting.sh")},
						&script.Step{
							StepName: "upload",
							Path:     filepath.Join(stepsDir, "upload.sh"),
							Secrets:  map[string]string{"API_TOKEN": "env:GREET_TOKEN"},
						},
					}, nil
				},
			}},
		}},
	}
	return cli.New("greet", files)
}
