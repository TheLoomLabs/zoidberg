// Command offboard takes an employee's access away as a process:
//
//	offboard --target prod employee account offboard --employee jo.smith@example.invalid
//
// It looks the person up at the identity provider and shows who it is, asks
// for a confirmation (a second person's, on prod), suspends the account, ends
// its sessions, deactivates the SaaS account, removes the GitHub member, and
// ends with the equipment and files, which only a person can collect. See
// README.md for what each step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "offboard"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("employee"), and for resources, keyed by system and resource ("employee
// account"). zoidberg never edits this file.
var descriptions = map[string]string{
	"employee":         "The people who work here",
	"employee account": "An employee's access",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
