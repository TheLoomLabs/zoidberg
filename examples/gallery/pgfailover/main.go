// Command pgfailover moves PostgreSQL's primary to a standby, with the old
// primary fenced first, as a process:
//
//	pgfailover --target prod postgres cluster failover
//
// It checks that the candidate is a caught-up standby, asks you to confirm,
// waits for the old primary to be stopped, promotes the candidate, points the
// application at it and restarts the application. See README.md for what each
// step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "pgfailover"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("postgres"), and for resources, keyed by system and resource ("postgres
// cluster"). zoidberg never edits this file.
var descriptions = map[string]string{
	"postgres":         "A PostgreSQL cluster",
	"postgres cluster": "A primary and its standbys",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
