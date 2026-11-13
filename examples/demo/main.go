// Command demo is a toy process built with zoidberg: `demo notes site publish`
// creates a directory, writes a page into it and publishes it.
//
// The publish step fails unless DEMO_PUBLISH_OK is set, to show a failed run
// followed by --resume:
//
//	go run ./examples/demo notes site publish --dry-run
//	go run ./examples/demo notes site publish               # fails at publish
//	DEMO_PUBLISH_OK=1 go run ./examples/demo notes site publish --resume
//
// `demo notes site unpublish` takes it down again. It asks before changing
// anything, and one of its steps is done by hand:
//
//	go run ./examples/demo notes site unpublish
package main

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func main() {
	if err := newTool().Execute(); err != nil {
		os.Exit(1)
	}
}

func newTool() *cobra.Command {
	dir := filepath.Join(os.TempDir(), "zoidberg-demo")
	page := filepath.Join(dir, "index.html")
	published := filepath.Join(dir, "PUBLISHED")

	notes := cli.System{
		Name:   "notes",
		Short:  "A toy notes website",
		Config: map[string]string{"dir": dir},
		Resources: []cli.Resource{{
			Name:  "site",
			Short: "The notes site",
			Actions: []cli.Action{{
				Name:  "publish",
				Short: "Create, write and publish the site",
				Steps: []engine.Step{
					&shell.Step{
						StepName:  "create-dir",
						CheckArgv: []string{"test", "-d", dir},
						ApplyArgv: []string{"mkdir", "-p", dir},
					},
					&shell.Step{
						StepName:  "write-page",
						CheckArgv: []string{"test", "-f", page},
						// The shell is explicit: this step needs a redirect.
						ApplyArgv: []string{"sh", "-c", `echo '<h1>notes</h1>' > "$1"`, "sh", page},
					},
					&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"sh", "-c",
							`[ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1"`,
							"sh", published},
					},
				},
			}, {
				Name:  "unpublish",
				Short: "Take the site down and delete it",
				Steps: []engine.Step{
					// Asks before anything changes, showing the plan below.
					&engine.Gate{StepName: "confirm"},
					// Not automated yet: a person does it and says so.
					&engine.Manual{
						StepName:    "tell-readers",
						Instruction: "Post a notice that the notes site is going away.\nLink to the archive at https://example.com/notes-archive.",
					},
					&shell.Step{
						StepName:  "unpublish",
						CheckArgv: []string{"sh", "-c", `! test -e "$1"`, "sh", published},
						ApplyArgv: []string{"rm", "-f", published},
					},
					&shell.Step{
						StepName:  "delete-dir",
						CheckArgv: []string{"sh", "-c", `! test -e "$1"`, "sh", dir},
						ApplyArgv: []string{"rm", "-rf", dir},
					},
				},
			}},
		}},
	}

	return cli.New("demo", notes)
}
