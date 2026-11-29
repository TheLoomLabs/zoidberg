package cli_test

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// A step with no check runs its apply every time, which lint says. A step that
// is safe to repeat by nature, as an rsync is, can say so with a LintIgnore,
// which needs a reason.
func ExampleLintIgnore() {
	upload := cli.Action{
		Name:  "upload",
		Short: "Copy the site to the web server",
		Steps: []engine.Step{
			&shell.Step{
				StepName:  "sync",
				ApplyArgv: []string{"rsync", "-a", "site/", "web1:/srv/site/"},
			},
		},
		LintIgnore: []cli.LintIgnore{{
			Rule:   "no-check",
			Name:   "sync",
			Reason: "rsync copies only what differs, so repeating it is safe",
		}},
	}
	tool := cli.New("site", cli.System{
		Name:      "web",
		Resources: []cli.Resource{{Name: "content", Actions: []cli.Action{upload}}},
	})
	tool.SetOut(os.Stdout)
	tool.SetArgs([]string{"lint"})
	if err := tool.Execute(); err != nil {
		panic(err)
	}
	// Output:
	// 1 action: 0 findings, 0 not checked
}
