// Command readme holds the code docs/getting-started.md shows, so that it compiles: main
// is its first tool, and steps.go has its other examples. A test
// checks that that page's Go blocks are still this code.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func main() {
	os.Exit(cli.ExitCode(cli.New("ops", backupSystem()).Execute()))
}

// backupSystem is the tool's app system, with the backup action.
func backupSystem() cli.System {
	const dir = "/var/backups/app"
	archive := dir + "/data.tar.gz"

	return cli.System{
		Name:   "app",
		Short:  "The application server",
		Config: map[string]string{"backup_dir": dir},
		Resources: []cli.Resource{{
			Name:  "backup",
			Short: "Backups of the app's data",
			Actions: []cli.Action{{
				Name:  "create",
				Short: "Archive the data directory",
				Steps: []engine.Step{
					files.Dir("backup-dir", dir),
					&shell.Step{
						StepName:  "archive",
						CheckArgv: []string{"test", "-f", archive},
						// Write to a temporary file and rename it only on success,
						// so a failed tar never leaves a file the check accepts.
						ApplyArgv: []string{"sh", "-c",
							`tar -czf "$1.tmp" -C /srv/app data && mv "$1.tmp" "$1"`,
							"sh", archive},
					},
				},
			}},
		}},
	}
}
