// Command demo is a toy process built with zoidberg: `demo notes site publish`
// creates a directory, writes a page into it and publishes it.
//
// The publish step fails unless DEMO_PUBLISH_OK is set, to show a failed run
// followed by --resume:
//
//	go run ./examples/demo notes site publish --dry-run
//	go run ./examples/demo notes site publish               # fails at publish
//	DEMO_PUBLISH_OK=1 go run ./examples/demo notes site publish --resume
//
// `demo notes site unpublish` takes it down again. It asks before changing
// anything, and one of its steps is done by hand:
//
//	go run ./examples/demo notes site unpublish
//
// `demo notes site archive` passes data from one step to the next: archive
// saves a copy of the page and outputs its path, and link-latest records it.
//
//	go run ./examples/demo notes site archive
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func main() {
	if err := newTool().Execute(); err != nil {
		os.Exit(1)
	}
}

func newTool() *cobra.Command {
	dir := filepath.Join(os.TempDir(), "zoidberg-demo")
	page := filepath.Join(dir, "index.html")
	published := filepath.Join(dir, "PUBLISHED")
	archive := &archiveStep{page: page, dir: filepath.Join(dir, "archive")}

	notes := cli.System{
		Name:   "notes",
		Short:  "A toy notes website",
		Config: map[string]string{"dir": dir},
		Resources: []cli.Resource{{
			Name:  "site",
			Short: "The notes site",
			Actions: []cli.Action{{
				Name:  "publish",
				Short: "Create, write and publish the site",
				Steps: []engine.Step{
					&shell.Step{
						StepName:  "create-dir",
						CheckArgv: []string{"test", "-d", dir},
						ApplyArgv: []string{"mkdir", "-p", dir},
					},
					&shell.Step{
						StepName:  "write-page",
						CheckArgv: []string{"test", "-f", page},
						// The shell is explicit: this step needs a redirect.
						ApplyArgv: []string{"sh", "-c", `echo '<h1>notes</h1>' > "$1"`, "sh", page},
					},
					&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"sh", "-c",
							`[ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1"`,
							"sh", published},
					},
				},
			}, {
				Name:  "unpublish",
				Short: "Take the site down and delete it",
				Steps: []engine.Step{
					// Asks before anything changes, showing the plan below.
					&engine.Gate{StepName: "confirm"},
					// Not automated yet: a person does it and says so.
					&engine.Manual{
						StepName:    "tell-readers",
						Instruction: "Post a notice that the notes site is going away.\nLink to the archive at https://example.com/notes-archive.",
					},
					&shell.Step{
						StepName:  "unpublish",
						CheckArgv: []string{"sh", "-c", `! test -e "$1"`, "sh", published},
						ApplyArgv: []string{"rm", "-f", published},
					},
					&shell.Step{
						StepName:  "delete-dir",
						CheckArgv: []string{"sh", "-c", `! test -e "$1"`, "sh", dir},
						ApplyArgv: []string{"rm", "-rf", dir},
					},
				},
			}, {
				Name:    "archive",
				Short:   "Save a copy of the page and point LATEST at it",
				Version: "1",
				Steps: []engine.Step{
					archive,
					&latestStep{file: filepath.Join(dir, "LATEST"), from: archive.Name()},
				},
			}},
		}},
	}

	return cli.New("demo", notes)
}

// archiveStep copies the page to archive/<hash of its content>.html and
// outputs that path as "path". Its Check sets the output too, when the copy
// already exists, so a run that skips the step still passes the path on.
type archiveStep struct{ page, dir string }

func (s *archiveStep) Name() string { return "archive" }

func (s *archiveStep) path() (string, error) {
	content, err := os.ReadFile(s.page)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return filepath.Join(s.dir, hex.EncodeToString(sum[:6])+".html"), nil
}

func (s *archiveStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	path, err := s.path()
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(path); err != nil {
		return false, nil
	}
	env.SetOutput("path", path)
	return true, nil
}

func (s *archiveStep) Apply(_ context.Context, env *engine.Env) error {
	path, err := s.path()
	if err != nil {
		return err
	}
	content, err := os.ReadFile(s.page)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	// Write a temporary file and rename it, so a failed copy never looks done.
	if err := os.WriteFile(path+".tmp", content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	env.SetOutput("path", path)
	return nil
}

// latestStep writes the path that step from output as "path" into file.
type latestStep struct{ file, from string }

func (s *latestStep) Name() string { return "link-latest" }

func (s *latestStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	path, err := env.Output(s.from, "path")
	if err != nil {
		return false, err
	}
	have, err := os.ReadFile(s.file)
	return err == nil && string(have) == path+"\n", nil
}

func (s *latestStep) Apply(_ context.Context, env *engine.Env) error {
	path, err := env.Output(s.from, "path")
	if err != nil {
		return err
	}
	return os.WriteFile(s.file, []byte(path+"\n"), 0o644)
}
