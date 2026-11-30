// Command guide is the worked example of docs/guides/writing-actions.md.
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
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/script"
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
			Actions: []cli.Action{deployAction(root), hotfixAction(root)},
		}},
	}
	return cli.New("guide", site)
}

// deployUse is the deploy action as other actions use it: by its command path and
// the function that makes it.
func deployUse(root string) cli.Use {
	return cli.Use{Path: "site release deploy", Action: func() cli.Action { return deployAction(root) }}
}

// hotfixAction is made of deploy: its own steps, then the steps of deploy for
// the same version, as one run with one dry run, one resume and one history.
func hotfixAction(root string) cli.Action {
	return cli.Action{
		Name:    "hotfix",
		Short:   "Deploy a release as a hotfix, and keep a note that it was one",
		Version: "1",
		Params: []cli.Param{
			{Name: "version", Usage: "the release, such as 1.4.1", Required: true, Validate: checkVersion},
			{Name: "notice", Usage: "minutes of notice the announcement gives", Type: cli.Int, Default: "1", SameRun: true},
		},
		Examples: []cli.Example{
			{Args: "--version 1.4.1", Text: "Deploy 1.4.1 as a hotfix, announcing it a minute ahead"},
		},
		// Uses names the actions this one is made of, so that a target's rules, the
		// locks, lint and the docs know them before Build runs.
		Uses: []cli.Use{deployUse(root)},
		Build: func(v cli.Values) ([]engine.Step, error) {
			release, err := deployUse(root).Steps(v, "release", cli.Values{"version": v["version"], "notice": v["notice"]})
			if err != nil {
				return nil, err
			}
			steps := []engine.Step{files.Dir("hotfixes-dir", filepath.Join(root, "hotfixes"))}
			steps = append(steps, release...)
			return append(steps, files.Dir("note-hotfix", filepath.Join(root, "hotfixes", v["version"]))), nil
		},
	}
}

func deployAction(root string) cli.Action {
	return cli.Action{
		Name:    "deploy",
		Short:   "Build a release, upload it and make it current",
		Version: "1",
		Params: []cli.Param{
			{Name: "version", Usage: "the release, such as 1.4.0", Required: true, Validate: checkVersion},
			{Name: "notice", Usage: "minutes of notice the announcement gives", Type: cli.Int, Default: "5", SameRun: true},
		},
		Examples: []cli.Example{
			{Args: "--version 1.4.0", Text: "Deploy 1.4.0, announcing it five minutes ahead"},
			{Args: "--version 1.4.0 --dry-run --exit-code", Text: "Exit 5 if 1.4.0 is no longer deployed as it was"},
		},
		// Build only puts the steps together. The cli has checked the values
		// already, but docs calls Build with placeholders, so Build rejects
		// nothing.
		Build: func(v cli.Values) ([]engine.Step, error) {
			version := v["version"]
			releases := filepath.Join(root, "releases")
			dir, current := filepath.Join(releases, version), filepath.Join(root, "current")
			return []engine.Step{
				files.Dir("releases-dir", releases),
				&buildStep{dir: dir, version: version},
				engine.Purpose(&script.Step{
					StepName: "upload",
					Path:     filepath.Join(stepsDir, "upload.sh"),
					Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
				}, "the CDN serves the release from its upload"),
				&engine.Gate{StepName: "go-live"},
				&engine.Manual{
					StepName:    "announce",
					Instruction: "Post in #releases that " + version + " goes live in " + v["notice"] + " minutes.",
					// A release that is already current was announced.
					Done: func(context.Context, *engine.Env) (bool, error) {
						return pointsAt(current, dir)
					},
				},
				&currentStep{link: current, from: "build"},
			}, nil
		},
	}
}
