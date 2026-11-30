// Command clientonboard sets up what a new client needs, from one template,
// as a process:
//
//	clientonboard --target prod client account onboard --client acme
//
// It creates the client's PostgreSQL role and database, its folder on the file
// server and its DNS name, waits for a person to merge the client's entry in
// the config repository, and ends with a welcome only a person can send. See
// README.md for what each step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "clientonboard"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("client"), and for resources, keyed by system and resource ("client
// account"). zoidberg never edits this file.
var descriptions = map[string]string{
	"client":         "The things a client needs",
	"client account": "A client's resources, made from one template",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
