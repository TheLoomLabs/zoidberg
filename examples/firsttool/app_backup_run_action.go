package main

import (
	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// zoidberg:action app backup run

// appBackupRun archives the data directory into backups/.
func appBackupRun() cli.Action {
	const archive = "backups/data.tar.gz"
	return cli.Action{
		Name:  "run",
		Short: "Archive the data directory",
		Steps: []engine.Step{
			files.Dir("backups-dir", "backups"),
			&shell.Step{
				StepName:  "archive",
				CheckArgv: []string{"test", "-f", archive},
				// Write to a temporary file and rename it only on success, so a
				// failed tar never leaves a file the check accepts.
				ApplyArgv: []string{"sh", "-c", `tar -czf "$1.tmp" data && mv "$1.tmp" "$1"`, "sh", archive},
			},
		},
	}
}
