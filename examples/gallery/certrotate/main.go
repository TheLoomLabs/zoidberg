// Command certrotate renews the TLS certificate on a web server and reloads
// nginx, one host at a time, as a process:
//
//	certrotate --target web-1 web cert rotate
//	certrotate --targets 'web-*' --canary 1 --max-failures 0 web cert rotate
//
// The second line is the prod rotation: web-1 first, the rest only when it
// succeeded. See README.md for what each step checks and how to copy this
// into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "certrotate"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("web"), and for resources, keyed by system and resource ("web cert").
// zoidberg never edits this file.
var descriptions = map[string]string{
	"web":      "The web servers",
	"web cert": "A web server's TLS certificate",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
