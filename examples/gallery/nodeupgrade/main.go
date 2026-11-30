// Command nodeupgrade upgrades the kubelet of a Kubernetes worker node, one
// node at a time, as a process:
//
//	nodeupgrade --target prod kube node upgrade --node worker-3 --version 1.30.2
//
// It cordons the node, drains it, upgrades the kubelet, waits for the node to
// be Ready on the new version and uncordons it. See README.md for what each
// step checks and how to copy this into your own tool.
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const name = "nodeupgrade"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("kube"), and for resources, keyed by system and resource ("kube node").
// zoidberg never edits this file.
var descriptions = map[string]string{
	"kube":      "A Kubernetes cluster",
	"kube node": "A worker node",
}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
