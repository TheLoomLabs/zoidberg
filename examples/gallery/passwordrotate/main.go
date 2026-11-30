// Command passwordrotate changes the password an application uses to reach
// PostgreSQL without an outage, as a process:
//
//	passwordrotate --target prod postgres role rotate --role-new app_b --role-old app_a
//
// It sets a new password on the role the application is not using, checks it
// by logging in, stores it where the application reads it, restarts the
// application, waits for it to leave the old role and then disables the old
// role. See README.md for why there are two roles, what each step checks and
// how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "passwordrotate"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("postgres"), and for resources, keyed by system and resource ("postgres
// role"). zoidberg never edits this file.
var descriptions = map[string]string{
	"postgres":      "A PostgreSQL server",
	"postgres role": "The login roles an application connects as",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
