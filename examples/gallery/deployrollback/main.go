// Command deployrollback puts the version before a bad deploy back as a process:
//
//	deployrollback --target prod service deploy rollback --bad-version v42 --good-version v41
//
// It reads which version the service runs and how often it fails, asks for a
// confirmation, changes the version, waits until the error rate is under the
// limit, and ends with the status and the follow-up, which only a person can
// post. See README.md for what each step checks and how to copy this into
// your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "deployrollback"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("service"), and for resources, keyed by system and resource ("service
// deploy"). zoidberg never edits this file.
var descriptions = map[string]string{
	"service":        "What runs in production",
	"service deploy": "The version of a service that is deployed",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
