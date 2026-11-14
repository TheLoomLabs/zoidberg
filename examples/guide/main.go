// Command guide is the worked example of docs/writing-processes.md.
// `guide site release deploy --version 1.4.0` builds a release of a small
// website, uploads it with a script, asks before going live, waits for a
// person to announce it, and then makes it the current release. Run it from
// the repository root:
//
//	export GUIDE_UPLOAD_TOKEN=tok-123
//	go run ./examples/guide site release deploy --version 1.4.0 --dry-run
//	go run ./examples/guide site release deploy --version 1.4.0
//
// It works in $TMPDIR/zoidberg-guide. executors.go has steps for the SQL,
// HTTP and SSH executors, which the tests run against fakes.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/script"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// stepsDir holds the scripts, relative to the working directory.
var stepsDir = filepath.Join("examples", "guide", "steps")

func main() {
	os.Exit(cli.ExitCode(newTool().Execute()))
}

func newTool() *cobra.Command {
	root := filepath.Join(os.TempDir(), "zoidberg-guide")
	site := cli.System{
		Name:   "site",
		Short:  "A small static website",
		Config: map[string]string{"root": root},
		Resources: []cli.Resource{{
			Name:    "release",
			Short:   "Releases of the site",
			Actions: []cli.Action{deployAction(root)},
		}},
	}
	return cli.New("guide", site)
}

// versionPattern is what a release version looks like.
var versionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

func deployAction(root string) cli.Action {
	return cli.Action{
		Name:    "deploy",
		Short:   "Build a release, upload it and make it current",
		Version: "1",
		Params: []cli.Param{
			{Name: "version", Usage: "the release, such as 1.4.0", Required: true},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			version := v["version"]
			if !versionPattern.MatchString(version) {
				return nil, fmt.Errorf("version %q: use digits and dots, such as 1.4.0", version)
			}
			releases := filepath.Join(root, "releases")
			dir, current := filepath.Join(releases, version), filepath.Join(root, "current")
			return []engine.Step{
				&shell.Step{
					StepName:  "releases-dir",
					CheckArgv: []string{"test", "-d", releases},
					ApplyArgv: []string{"mkdir", "-p", releases},
				},
				&buildStep{dir: dir, version: version},
				&script.Step{
					StepName: "upload",
					Path:     filepath.Join(stepsDir, "upload.sh"),
					Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
				},
				&engine.Gate{StepName: "go-live"},
				&engine.Manual{
					StepName:    "announce",
					Instruction: "Post in #releases that " + version + " goes live in five minutes.",
					// A release that is already current was announced.
					Done: func(context.Context, *engine.Env) (bool, error) {
						target, err := os.Readlink(current)
						return err == nil && target == dir, nil
					},
				},
				&currentStep{link: current, from: "build"},
			}, nil
		},
	}
}
