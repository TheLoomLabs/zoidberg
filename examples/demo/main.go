// Command demo is a toy process built with zoidberg: `demo notes site publish`
// creates a directory, writes a page into it and publishes it.
//
// The publish step fails unless DEMO_PUBLISH_OK is set, to show a failed run
// followed by --resume:
//
//	go run ./examples/demo notes site publish --dry-run
//	go run ./examples/demo notes site publish               # fails at publish
//	DEMO_PUBLISH_OK=1 go run ./examples/demo notes site publish --resume
package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func main() {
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
			}},
		}},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cli.New("demo", notes).ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}
