// Command dnscutover points a DNS record at a new address, with the TTL
// lowered first and raised after, as a process:
//
//	dnscutover --target prod dns record cutover --new-value 192.0.2.20
//
// It lowers the record's TTL, waits out the old one, changes the record,
// checks it from public resolvers and raises the TTL again. See README.md for
// what each step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "dnscutover"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("dns"), and for resources, keyed by system and resource ("dns record").
// zoidberg never edits this file.
var descriptions = map[string]string{
	"dns":        "A DNS provider",
	"dns record": "A record in a zone",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
