package main

import (
	"path/filepath"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// siteSystem is the example at the top of the README: publish a small site,
// with a script that is already there for the last step. dir is where the
// site goes.
func siteSystem(dir string) cli.System {
	page := filepath.Join(dir, "index.html")
	published := filepath.Join(dir, "PUBLISHED")

	return cli.System{
		Name:  "site",
		Short: "The notes site",
		Resources: []cli.Resource{{
			Name:  "page",
			Short: "Its page",
			Actions: []cli.Action{{
				Name:  "publish",
				Short: "Create the site, write its page and publish it",
				Steps: []engine.Step{
					files.Dir("create-dir", dir),
					files.File("write-page", page, "<h1>notes</h1>\n"),
					&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"publish-site", dir},
					},
				},
			}},
		}},
	}
}
