# Writing actions

This page shows how to write a process with zoidberg that is safe to run, safe to run again, and
safe to stop halfway. It is for anyone writing one: an operator turning a runbook into code, or a
developer adding an action to a team's tool.

[Getting started](../getting-started.md) makes a tool and writes an action's first steps. This page starts
from a tool that builds and covers what goes inside an action. Its worked example is [`examples/guide`](../../examples/guide), a
small tool whose `site release deploy` action builds a release of a website, uploads it with a
script, asks before going live, waits for a person to announce it, and makes it the current
release. Every Go snippet below is code from that example or from the zoidberg source, and a
test checks that it still is. The commands' output is what the tool printed.

The snippets leave out `package` and `import` lines. The packages they use are all under
`github.com/TheLoomLabs/zoidberg/`: `cli`, `engine`, `files` and `script` here, and the others where a page uses them.

## Steps: check, then apply

A process is an ordered list of steps. Each step has a name and two methods:

```go
type Step interface {
	Name() string
	// Check reports whether the step's effect is already in place.
	Check(ctx context.Context, env *Env) (done bool, err error)
	// Apply makes the step's effect happen.
	Apply(ctx context.Context, env *Env) error
}
```

This is the interface as package `engine` declares it; in your own package, `Env` is
`engine.Env`, as in the build step below.

For each step, the run calls `Check`. If it reports done, the step is skipped; otherwise the
run calls `Apply`. That one rule is what makes a process safe to run again, and it only holds
if every step keeps this contract:

1. **A check changes nothing.** Checks run on every run, during `--dry-run`, and when a gate
   shows its plan. A check that writes, restarts or sends something does it at those times
   too.
2. **Done means verifiably done.** A check reports done only when the whole effect is in
   place, not when it has started. If an apply can fail halfway, the next run's check must not
   mistake the half-done result for a finished one.
3. **An apply that returns nil leaves the step done.** If it can't finish, it returns an
   error; the run stops there, and `--resume` continues from that step.
4. **Only a definite "not there" means not done.** A check that can't tell, because a server
   doesn't answer or a file can't be read, returns an error. An error fails the step;
   reporting "not done" instead would run the apply blind. The build step below treats only
   a missing file as not done, and any other error as an error.
5. **Names are unique within an action and stay stable.** `--resume` finds steps by name, and
   the names are part of the process's fingerprint (see [Passing data between
   steps](parameters-and-data.md#passing-data-between-steps)).

The usual way to keep rule 2 is to build the result somewhere else and move it into place
last. The example's build step writes the release into a temporary directory and renames it,
so its check, which looks for `index.html` in the final directory, never sees a partial
build:

```go
// buildStep writes the release into dir and outputs dir as "dir".
type buildStep struct{ dir, version string }

func (s *buildStep) Name() string { return "build" }

func (s *buildStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	_, err := os.Stat(filepath.Join(s.dir, "index.html"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err // can't tell, for example no permission: not "not done"
	}
	env.SetOutput("dir", s.dir) // later steps need it even when this one is skipped
	return true, nil
}

func (s *buildStep) Apply(_ context.Context, env *engine.Env) error {
	// Build next to the release and rename it into place last, so a build
	// that fails halfway never leaves a directory the check accepts.
	tmp := s.dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	page := "<h1>Release " + s.version + "</h1>\n"
	if err := os.WriteFile(filepath.Join(tmp, "index.html"), []byte(page), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.dir); err != nil {
		return err
	}
	env.SetOutput("dir", s.dir)
	return nil
}
```

You rarely need to write a step type: [the executors](executors.md#the-executors) make steps from shell
commands, SQL, HTTP requests and SSH commands, and [script steps](script-steps.md#script-steps) make one from
a script you already have. Write a Go step, as above, when the work is easier in Go.

## An action, start to finish

An action is a command of the tool: `guide site release deploy`. It names its steps, or, when
it takes parameters, a `Build` function that returns them:

```go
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
```

The action belongs to a resource of a system (`hotfixAction`, the second, is made of this one: see [Composing
processes](composing-processes.md)), and `cli.New` turns the systems into the tool's
commands. The tool's `main` exits with the code `cli.ExitCode` gives the run's error (see
[Running from CI, cron and bots](ci-cron-and-bots.md#running-from-ci-cron-and-bots)):

```go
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
```

The rest of this page goes through each part; [Parameters and passing
data](parameters-and-data.md), [Manual steps and gates](manual-steps.md), [Timeouts and
retries](timeouts-and-retries.md), [Script steps](script-steps.md), [Secrets](secrets.md) and the
[executors](executors.md) have their own pages. First, see it run. To follow along, clone zoidberg (`git clone
https://github.com/TheLoomLabs/zoidberg.git && cd zoidberg`); the examples are in its `examples` folder. These commands run from the
repository root of that clone; the example works in `${TMPDIR:-/tmp}/zoidberg-guide`. A dry run calls only the
checks:

```console
$ go run ./examples/guide site release deploy --version 1.4.0 --dry-run
with notice=5 version=1.4.0
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
failed      upload
Error: step "upload": check: env:GUIDE_UPLOAD_TOKEN: the variable is not set
exit status 1
```

The upload script needs a token, from the reference `env:GUIDE_UPLOAD_TOKEN`, and a script
step resolves its secrets for `check` as well as `apply`. A real run fails at the same place,
after it has made the releases directory and built the release:

```console
$ go run ./examples/guide site release deploy --version 1.4.0
with notice=5 version=1.4.0
applied     releases-dir
applied     build
failed      upload
Error: step "upload": check: env:GUIDE_UPLOAD_TOKEN: the variable is not set
exit status 1
```

(`go run` prints the `exit status` line, with the tool's exit code, and then exits 1 itself,
whatever that code was. Build the tool to use its codes in a script; see [Running from CI,
cron and bots](ci-cron-and-bots.md#running-from-ci-cron-and-bots).)

Set the token and continue with `--resume`. It skips the steps the failed run completed,
without checking them again, and shows the plan first with `--dry-run`:

```console
$ export GUIDE_UPLOAD_TOKEN=tok-123
$ go run ./examples/guide site release deploy --version 1.4.0 --resume --dry-run
with notice=5 version=1.4.0
resumed     releases-dir
resumed     build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 5 minutes.
would-apply make-current
```

The real resume asks twice, on the terminal: once at the gate, which shows what the steps
after it would do, and once for the manual step:

```console
$ go run ./examples/guide site release deploy --version 1.4.0 --resume
with notice=5 version=1.4.0
resumed     releases-dir
resumed     build
uploaded 1.4.0
applied     upload
asking      go-live
    would-ask   announce
    would-apply make-current
Proceed? Type yes to go on; anything else stops the run: yes
confirmed   go-live
asking      announce
    Post in #releases that 1.4.0 goes live in 5 minutes.
Type yes when this is done; anything else stops the run: yes
confirmed   announce
applied     make-current
```

Running it again changes nothing. The gate still asks, since a gate asks on every run, but every
other step's check says done, including the manual step's `Done`:

```console
$ go run ./examples/guide site release deploy --version 1.4.0
with notice=5 version=1.4.0
skipped     releases-dir
skipped     build
skipped     upload
asking      go-live
    would-skip  announce
    would-skip  make-current
Proceed? Type yes to go on; anything else stops the run: yes
confirmed   go-live
skipped     announce
skipped     make-current
```

Every run appends each step's outcome to an audit log, `audit.jsonl`, next to the run's state
file. Both live under `$XDG_STATE_HOME/guide/site/release/deploy/` (or
`~/.local/state/guide/...`; the root flag `--state-dir` moves them), in a subdirectory for each
set of parameter values. Each run writes a `start` line, with who started it (and `--reason`,
when given), a line for each step, and an `end` line with how it ended (`ok` or `failed`); a
run that was killed has no end line. This is the line for the failed run's first step:

```json
{"time":"2026-11-16T20:43:53.41582+01:00","run_id":"800ac577-1038-4191-adf9-2f241b0f3e46","step":"releases-dir","result":"applied","params":{"notice":"5","version":"1.4.0"},"process":"c257c95194b011f0"}
```

An action can also be made of other actions: see [Composing processes](composing-processes.md).
