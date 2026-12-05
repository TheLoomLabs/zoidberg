package cli_test

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
)

// A tool is a list of systems, each with resources, each with actions: `site web content publish`
// here. New makes the command. A dry run says what each step would change, a run does it, and
// the same run again finds the work done.
func ExampleNew() {
	dir, err := os.MkdirTemp("", "new-example")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	here, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	defer os.Chdir(here)
	if err := os.Chdir(dir); err != nil { // so that the paths the steps print are short
		panic(err)
	}
	run := func(args ...string) {
		publish := cli.Action{
			Name:  "publish",
			Short: "Make the site's folder",
			Steps: []engine.Step{files.Dir("site-dir", "site")},
		}
		tool := cli.New("site", cli.System{
			Name:      "web",
			Resources: []cli.Resource{{Name: "content", Actions: []cli.Action{publish}}},
		})
		tool.SetOut(os.Stdout)
		tool.SetErr(os.Stdout)
		tool.SetArgs(append([]string{"--state-dir", "state", "web", "content", "publish"}, args...))
		if err := tool.Execute(); err != nil {
			panic(err)
		}
	}
	run("--dry-run")
	run()
	run()
	// Output:
	// would-apply site-dir
	//     create directory site
	// applied     site-dir
	// skipped     site-dir
}
