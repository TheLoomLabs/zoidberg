// Command acme is an example of one client's tool: everything the team does
// for Acme, its database and its web servers, is a system in this one tool.
// It imports the shared steps module. See docs/organising-work.md.
package main

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	steps "github.com/TheLoomLabs/zoidberg/examples/shared"
	"github.com/TheLoomLabs/zoidberg/files"
)

func main() {
	os.Exit(cli.ExitCode(newTool("/srv/acme").Execute()))
}

// newTool is the tool, with what it keeps under root.
func newTool(root string) *cobra.Command {
	return cli.New("acme", dbSystem(root), webSystem(root))
}

// dbSystem is Acme's database: `acme db orders backup`.
func dbSystem(root string) cli.System {
	backups := filepath.Join(root, "backups")
	return cli.System{
		Name:  "db",
		Short: "Acme's database",
		Resources: []cli.Resource{{
			Name:  "orders",
			Short: "The orders database",
			Actions: []cli.Action{{
				Name:  "backup",
				Short: "Dump the orders database to a file",
				Params: []cli.Param{
					{Name: "database", Usage: "the database to dump", Default: "orders"},
				},
				Build: func(v cli.Values) ([]engine.Step, error) {
					return []engine.Step{
						files.Dir("backup-dir", backups),
						steps.DumpToFile("dump", filepath.Join(backups, v["database"]+".sql"), "pg_dump", "--dbname", v["database"]),
					}, nil
				},
			}},
		}},
	}
}

// webSystem is Acme's web servers: `acme web site deploy`.
func webSystem(root string) cli.System {
	site := filepath.Join(root, "site")
	return cli.System{
		Name:  "web",
		Short: "Acme's web servers",
		Resources: []cli.Resource{{
			Name:  "site",
			Short: "The public site",
			Actions: []cli.Action{{
				Name:  "deploy",
				Short: "Put the site's page in place",
				Steps: []engine.Step{
					files.Dir("site-dir", site),
					files.File("page", filepath.Join(site, "index.html"), "<h1>Acme</h1>\n"),
				},
			}},
		}},
	}
}
