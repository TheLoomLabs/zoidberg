// Command ops is the tool docs/getting-started.md builds: zoidberg init ops,
// zoidberg new app backup run, and the edit of app_backup_run_action.go that
// page shows. A test builds the page's own version of it.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "ops"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("app"), and for resources, keyed by system and resource ("app backup").
// zoidberg never edits this file.
var descriptions = map[string]string{}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
