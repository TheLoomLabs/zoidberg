// Command restoredrill proves a backup restores, as a process:
//
//	restoredrill --target drill backup restore drill --drill-id drill_20261130
//
// It restores the newest dump into a scratch database on a scratch server,
// checks the data, writes a report and drops the scratch database. It refuses
// to run against anything that isn't the scratch server. See README.md for
// what each step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "restoredrill"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("backup"), and for resources, keyed by system and resource ("backup
// restore"). zoidberg never edits this file.
var descriptions = map[string]string{
	"backup":         "The backups of a PostgreSQL server",
	"backup restore": "Restoring a backup, to prove it can be",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
