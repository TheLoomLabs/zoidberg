# Writing processes

This guide shows how to write a process with zoidberg that is safe to run, safe to run again, and
safe to stop halfway. It is for anyone writing one: an operator turning a runbook into code, or a
developer adding an action to a team's tool.

The README covers [installing zoidberg](../README.md#install) and [starting a new
tool](../README.md#start-a-new-tool). This guide starts from a tool that builds and covers
what goes inside an action. Its worked example is [`examples/guide`](../examples/guide), a
small tool whose `site release deploy` action builds a release of a website, uploads it with a
script, asks before going live, waits for a person to announce it, and makes it the current
release. Every Go snippet below is code from that example or from the zoidberg source, and a
test checks that it still is. Every command was run, and its output is pasted as it came.

The snippets leave out `package` and `import` lines. The packages they use are all under
`github.com/TheLoomLabs/zoidberg/`: `cli`, `engine`, `shell`, `script`, `secret`, `sqlstep`, `sqlexec`,
`httpexec` and `sshexec`. When you test with secrets, use values of realistic length: a
one-letter secret gets redacted wherever that letter appears.

- [Steps: check, then apply](#steps-check-then-apply)
- [An action, start to finish](#an-action-start-to-finish)
- [Parameters](#parameters)
- [Passing data between steps](#passing-data-between-steps)
- [Manual steps and gates](#manual-steps-and-gates)
- [Timeouts and retries](#timeouts-and-retries)
- [Script steps](#script-steps)
- [Secrets](#secrets)
- [Targets](#targets)
- [Ready-made steps](#ready-made-steps)
- [The executors](#the-executors)
- [Documenting an action](#documenting-an-action)
- [Testing a process](#testing-a-process)
- [Running from CI, cron and bots](#running-from-ci-cron-and-bots)
- [Run history](#run-history)
- [Sharing state between machines](#sharing-state-between-machines)
- [Checklist](#checklist)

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
   steps](#passing-data-between-steps)).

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

You rarely need to write a step type: [the executors](#the-executors) make steps from shell
commands, SQL, HTTP requests and SSH commands, and [script steps](#script-steps) make one from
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

The action belongs to a resource of a system, and `cli.New` turns the systems into the tool's
commands. The tool's `main` exits with the code `cli.ExitCode` gives the run's error (see
[Running from CI, cron and bots](#running-from-ci-cron-and-bots)):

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
			Actions: []cli.Action{deployAction(root)},
		}},
	}
	return cli.New("guide", site)
}
```

The rest of this guide goes through each part. First, see it run. These commands run from the
repository root; the example works in `$TMPDIR/zoidberg-guide`. A dry run calls only the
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
cron and bots](#running-from-ci-cron-and-bots).)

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

## Parameters

`Params` declares the action's parameters; each one becomes a flag, here `--version`. Before
`Build` runs, the cli checks every value, so a bad one never reaches a step:

- `Required` parameters must be given and non-empty; the others take their `Default`.
- `Type` is `cli.String` (any text, and the default), `cli.Int` (a whole number, which
  `Build` gets in its plain form: `05` and `+5` arrive as `5`) or `cli.Bool`
  (a switch: `--force` turns it on, `--force=false` off).
- `Choices`, if set, are the only values allowed, such as `[]string{"dev", "staging", "prod"}`.
  An optional parameter left out takes its `Default`, but an empty value given on the command
  line, as `--env=` or `--env "$ENV"` with `ENV` unset, is refused unless `""` is a choice.
  An empty `cli.Int` or `cli.Bool` given that way is refused too: only an untyped parameter
  can be set to `""`.
- `Validate`, if set, gets the value and returns an error saying what is wrong with it. It
  isn't called for an optional parameter left empty.
- `SameRun` marks a parameter that doesn't change which run this is; see below.

The example's version becomes part of a path, so its `Validate` accepts only digits and dots:

```go
// checkVersion accepts digits and dots, such as 1.4.0: the version becomes
// part of a path.
func checkVersion(version string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("%q: use digits and dots, such as 1.4.0", version)
	}
	return nil
}
```

A value that fails stops the run, dry runs included, before anything is checked or changed,
with a message naming the flag and exit code 2:

```console
$ go run ./examples/guide site release deploy --version ../1.4
Error: --version: "../1.4": use digits and dots, such as 1.4.0
exit status 2
```

`--help` shows each parameter's type, choices and default, and `docs` puts them in a table:

```console
$ go run ./examples/guide site release deploy --help
Build a release, upload it and make it current

Usage:
  guide site release deploy [flags]

Flags:
      --allow-changed     with --resume: continue even though the action's steps changed since the run started
      --dry-run           run each step's Check only and print the plan; change nothing
      --explain           same as --dry-run
  -h, --help              help for deploy
      --non-interactive   never ask: a manual step or gate that needs an answer fails (exit code 3); the default when stdin is not a terminal
      --notice int        minutes of notice the announcement gives (default 5)
      --output string     text, or json for one JSON event per line on stdout (default "text")
      --resume            continue the last run of this action, skipping steps it completed
      --version string    the release, such as 1.4.0 (required)
      --yes               pass confirmation gates without asking; manual steps still need a person

Global Flags:
      --state-dir string   directory for run state and audit logs (default $XDG_STATE_HOME/guide)
```

`Build` still gets every value as a string; `v.Int(name)` and `v.Bool(name)` convert the
values of `Int` and `Bool` parameters.

- **A check that needs the outside world goes in a step.** `Validate` looks at the value
  alone. "This release exists in the artifact store" or "this database exists" need the
  network, so they belong in a step's `Check`, first in the list: it runs in dry runs too,
  stops the run before anything changes, and its error says what it found.
- **`Build` rejects nothing.** `docs` calls it with placeholder values, such as `<version>`,
  and doesn't validate them. A `Build` that rejected them would leave the action's
  documentation without its steps.
- **`Build` has no side effects:** no connections, files or commands. `docs` calls it with
  placeholder values to list the steps, and `--help` must work without a server. Open
  connections in the steps; the PostgreSQL example connects on a step's first use (see
  `connectOnUse` in [`examples/postgres/main.go`](../examples/postgres/main.go)).
- **`Build` reads no secrets.** `docs` shows what `Build` put in each step (see
  [Documenting an action](#documenting-an-action)), on whatever machine writes `DOCS.md`, so a
  secret `Build` read there would end up in the file. Give the step a reference, as
  `script.Step`'s `Secrets` and `httpexec`'s `SecretHeaders` take, and let it resolve it.
- **Values aren't secret.** They come from the command line, so they show up in shell
  history, the `with notice=5 version=1.4.0` line and every audit line. Pass a secret as a
  [reference](#secrets) instead.
- **Each set of values has its own run.** State, the lock and `--resume` are kept per set of
  values, so deploying 1.4.0 and 1.5.0 never resume each other's runs, and can run at once.
- **Mark the parameters that only adjust a run with `SameRun`.** The notice is one: a deploy
  of 1.4.0 with 10 minutes of notice is still the deploy of 1.4.0. Runs that differ only in
  `SameRun` parameters are one run, so they share state and the lock, and
  `--resume --notice 10` continues a run started with `--notice 5`, using 10 from then on.
  `Build`, the audit log, `--help` and `docs` still get the value. A [gate](#manual-steps-and-gates)
  the run passed with other values asks again, since the plan the person confirmed may have
  shown the old ones; manual steps already done stay done.

  Adding `SameRun` to a parameter, or removing it, changes which values name a run, so
  `--resume` doesn't find a run started before the change, just as it refuses one a
  different [fingerprint](#passing-data-between-steps) started. Finish or restart such runs.

  **Never mark a parameter that changes what the run touches**, such as a version, path, host
  or name. Two deploys of different versions are different runs; with `SameRun` on
  `--version` they would share one state, so a resume could skip steps that were done for
  the other version, and the cli can't tell. Mark only values that adjust how the run goes.

## Passing data between steps

A step saves an output with `env.SetOutput(key, value)`, and a later step reads it with
`env.Output(step, key)`. The build step outputs the directory it built (see its code
[above](#steps-check-then-apply)), and the last step points the `current` link at it:

```go
func (s *currentStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	dir, err := env.Output(s.from, "dir")
	if err != nil {
		return false, err
	}
	return pointsAt(s.link, dir)
}

// pointsAt reports whether link is a symbolic link to dir. A link that
// doesn't exist is false; any other error, such as link being a directory,
// is an error.
func pointsAt(link, dir string) (bool, error) {
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return target == dir, nil
}
```

- **A check that says done sets the outputs too.** A run that skips the build step still
  needs its `dir`, so the build step's check sets it from the directory that is already
  there.
- **A check sets outputs only from what already exists.** A gate's plan, and `--dry-run`, run
  checks before their step's turn.
- **In a dry run, only outputs that checks set exist.** A step whose check needs an output
  that only an apply would set shows as `unknown`. Here, with the token set, for a version
  that hasn't been built:

  ```console
  $ go run ./examples/guide site release deploy --version 1.5.0 --dry-run
  with notice=5 version=1.5.0
  would-skip  releases-dir
  would-apply build
  would-apply upload
  would-ask   go-live
  would-ask   announce
      Post in #releases that 1.5.0 goes live in 5 minutes.
  unknown     make-current (step "build" has not set output "dir" yet)
  ```

  Reading an output that isn't set fails the step with an error naming the step and the key.
- **Outputs are IDs, names, paths and references, never secret values.** They are saved in the
  state file, which is plain text, so that `--resume` has the outputs of the steps it skips.
  To pass a secret on, output its reference and let the step that needs it resolve it.
- **Keep them small.** The state is rewritten after every step, and every output reaches
  every later [script step](#script-steps) as an environment variable. A run that finishes
  drops them from the state.

The state and every audit line also record the process's **fingerprint**: a hash of the step
names, in order, and the action's `Version`. `--resume` refuses to continue a run that a
different fingerprint started, because the steps it would skip as completed may not be the
ones that ran. Change `Version` when steps keep their names but change what they do. When you
know the change is safe for a run that is already halfway, `--resume --allow-changed`
continues it anyway.

## Manual steps and gates

Not every step can be automated today. A runbook can still become a process: write the steps
nobody has automated yet as `engine.Manual`, and replace them one at a time. If the runbook is
already written down in Markdown, [`zoidberg new ... --from`](../README.md#start-from-a-runbook)
makes the action with one manual step per runbook step. Ask before
anything important with `engine.Gate`. From the example:

```go
&engine.Gate{StepName: "go-live"},
&engine.Manual{
	StepName:    "announce",
	Instruction: "Post in #releases that " + version + " goes live in " + v["notice"] + " minutes.",
	// A release that is already current was announced.
	Done: func(context.Context, *engine.Env) (bool, error) {
		return pointsAt(current, dir)
	},
},
```

- A **manual step** shows its `Instruction` and waits for the operator to type `yes`. `Done`
  is its check: when it reports done, the step is skipped without asking. Give every manual
  step a `Done` you can check, so a run that finds the work done doesn't ask for it again.
- A **gate** shows its `Summary` or, when that is empty as here, the plan of the steps up to
  the next gate, from their checks. It asks on every run, except a resumed run that already
  passed it with the same parameter values (they can differ only in [`SameRun`](#parameters)
  parameters).
- Any answer but `yes` (or `y`) stops the run as a failure, and `--resume` asks again.
  Anything typed before the question appears is thrown away, so a `yes` typed early can't
  answer it.
- Questions, instructions and plans go to stderr, and the results to stdout, so `guide ... >
  run.log` still shows the operator what they are confirming.
- `--yes` passes every gate without asking. It never answers a manual step: that takes a person
  or a `Done` that passes.
- `--dry-run` never asks. It shows `would-ask` and the instruction.
- When nobody can answer, because stdin isn't a terminal (a pipe, cron, CI) or the run was
  given `--non-interactive`, a gate without `--yes` and a manual step without a passing `Done`
  fail at once, and the tool exits with code 3. The run never waits for an answer that can't
  come.
- The audit log records who answered (the OS user), whether the step was a `manual` step or a
  `gate`, and, for gates passed by `--yes`, `"yes":true`. It doesn't record what was typed.
  `<tool> runs report` ranks the manual steps by the time people spent on them, so you know
  which to [replace](../README.md#which-manual-step-to-automate-next) first.

## Timeouts and retries

A step can hang a run: an SSH command that never returns, a statement stuck on a lock. And a
one-second network blip can fail one. `engine.Limit` gives any step a timeout, retries, or
both:

```go
upload := engine.Limit(&shell.Step{
	StepName:  "upload",
	ApplyArgv: []string{"rsync", "-a", "site/", "web1:/srv/site/"},
}, engine.Limits{
	Timeout:  5 * time.Minute,  // for each check and each apply
	Attempts: 3,                // in all
	Wait:     10 * time.Second, // before the second attempt; 20s before the third
})
```

- **`Timeout`** bounds each check and each apply. When it runs out, the step's context ends,
  and the step fails with `timed out after 5m`: the run stops with exit code 1, as for any
  failed step, and `--resume` continues from that step. Ending the context stops a shell
  command or script with what it started (except processes the tool can't signal, such as
  what `sudo` runs, and ones that left its process tree), cancels a SQL statement on the
  server, closes an SSH session, which stops the command on OpenSSH servers, and stops an
  HTTP request. A Go step stops only if it watches its context. The checks a gate runs to
  show its plan get the timeout too.
- **`Attempts`** is how many times the step is tried in all. Before each attempt after the
  first, the run waits, `Wait` and then twice as long each time (up to an hour), and **runs
  the check again**. If it now says done, the failed apply made its change after all: the
  step counts as applied, and its apply isn't repeated. That is what makes retrying safe, so
  give a retried step a check that sees its whole effect. A check that fails is tried again
  too. Every error is retried, including one that won't go away, such as a missing secret, so
  keep `Attempts` small.
- The output shows each attempt that failed, and the attempt that ended it:

  ```text
  retrying    upload (attempt 1 failed: connection reset by peer; next in 10ms)
  applied     upload (attempt 2)
  ```

  With `--output json`, step events carry `attempt`, and a `retrying` event carries `error`
  and `wait`. The audit log has a line for every attempt, and `runs show` lists them.
- Ctrl-C or SIGTERM during a wait stops the run at once, with the usual exit code (130 or
  143), and `--resume` tries the step again.
- `--dry-run` tries each check once, and never waits.
- `<tool> docs` lists each step's limits.
- A step of your own can return `engine.NoRetry(err)` for an error another attempt can't
  fix, or one that would repeat a change: the step isn't tried again.
- A manual step or a gate can't have limits, since a person answers them: `Limit` panics when
  the program builds one.
- An error can say how long to wait before the next attempt: an HTTP step's 429 Too Many
  Requests, or 503 with `Retry-After`, waits as long as the server says, in seconds or until
  a date, instead of `Wait`, at most an hour. A step of your own can return
  `engine.RetryAfter(err, d)`.

### Waiting for a job to finish

Many APIs answer "202 Accepted" and do the work in the background: a deployment, an export,
a new database. Give the step that waits `Poll` and `Within`: when its check says not done,
the run checks again every `Poll` until it says done, and fails if `Within` has passed. Such
a step never applies anything, so start the job in a step of its own:

```go
// exportSteps start a data export and wait for it to finish. The API
// answers the POST at once with the export's ID and does the work in the
// background, so a second step checks the export until it is done. Two
// steps, so that a rerun, or --resume after the wait ran out, finds the
// export started and only waits. exec sends the requests: nil for the real
// API, a fake in tests.
func exportSteps(name string, exec httpexec.Executor) ([]engine.Step, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	api := "https://data.example.com/v1/exports"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DATA_TOKEN"}}
	exportURL := func(env *engine.Env, r *httpexec.Request) error {
		id, err := env.Output("start-export", "id")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(id)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName:     "start-export",
			CheckRequest: httpexec.Request{URL: api + "?name=" + url.QueryEscape(name), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "id", JSON: "/items/0/id"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: body},
			Outputs:      []httpexec.Output{{Key: "id", JSON: "/id"}},
			Exec:         exec,
		},
		engine.Limit(&httpexec.Step{
			StepName:     "wait-export",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: exportURL},
			Done: func(_ int, body []byte) (bool, error) {
				var export struct {
					State string `json:"state"`
				}
				if err := json.Unmarshal(body, &export); err != nil {
					return false, err
				}
				if export.State == "failed" {
					return false, engine.NoRetry(errors.New("the export failed"))
				}
				return export.State == "done", nil
			},
			Exec: exec,
		}, engine.Limits{
			Poll:     10 * time.Second, // check every 10s
			Within:   30 * time.Minute, // fail if it isn't done by then
			Attempts: 5,                // a check that fails is tried again
			Wait:     10 * time.Second,
		}),
	}, nil
}
```

- The run shows that it is waiting, and how it ended; with the limits above, a job done
  after two minutes reads:

  ```text
  applied     start-export
  waiting     wait-export (not done; checking every 10s for up to 30m)
  waited      wait-export (done after 2m10s, 14 checks)
  ```

  The audit log and `runs show` record the checks and how long the step waited; with
  `--output json`, the `waiting` event has `wait` and `within`, and `waited` has `checks` and
  `waited`.
- When `Within` passes, the step fails with `not done after 30m (181 checks)`. `--resume`
  doesn't start the export again, and waits again; so does a new run, whose check finds it.
- Waiting isn't an attempt. A check that fails, such as on a network blip or a 429, is an
  attempt: give the step `Attempts` too, as above, or the first failure ends the wait.
  `Attempts` counts failures in a row: after a check that answers, they start again from one,
  and so does `Wait`. A `Retry-After` or `Wait` pause never goes past `Within`.
- A check that sees the job failed should say so with an error, as `Done` above does;
  `engine.NoRetry` ends the wait at once instead of trying again.
- Ctrl-C or SIGTERM while waiting stops the run at once. `--dry-run` checks once and shows
  `would-wait`, without waiting; it doesn't count as a change.

## Script steps

`script.Step` turns a script you already have into a step, in any language, as long as it
answers `check` and `apply`. In the example:

```go
engine.Purpose(&script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
}, "the CDN serves the release from its upload"),
```

(`engine.Purpose` gives the step a line on why it is there, for the
[docs](#documenting-an-action).)

The step runs `Path`, then `Args`, then the word `check` or `apply`. For a script that needs an
interpreter, set `Path: "python3", Args: []string{"rotate.py"}`. The script is
[`examples/guide/steps/upload.sh`](../examples/guide/steps/upload.sh):

```sh
#!/bin/sh
# Uploads the release the build step made. A real script would send it with
# curl and the token; this one copies it to $TMPDIR/zoidberg-guide/uploaded.
set -eu
dest="${TMPDIR:-/tmp}/zoidberg-guide/uploaded/$ZOIDBERG_PARAM_VERSION"
case "$1" in
check)
	[ -f "$dest/index.html" ] || exit 1
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
apply)
	: "${UPLOAD_TOKEN:?set GUIDE_UPLOAD_TOKEN}"
	mkdir -p "$dest.tmp"
	cp "$ZOIDBERG_OUTPUT_BUILD_DIR/index.html" "$dest.tmp/"
	rm -rf "$dest" && mv "$dest.tmp" "$dest"
	echo "uploaded $ZOIDBERG_PARAM_VERSION"
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
esac
```

**Exit codes.** `check` exits 0 when the step is done and 1 when it isn't; anything else is an
error that fails the step. `apply` exits 0 on success; anything else is an error. The script
above reads the build step's output only in `apply`: in a dry run, `check` runs before the
build has made one.

**Environment.** The script gets the tool's environment, without any `ZOIDBERG_` variables
it inherited, plus:

| Variable | Value |
|---|---|
| `ZOIDBERG_PARAM_<NAME>` | each of the action's parameters |
| `ZOIDBERG_OUTPUT_<STEP>_<KEY>` | each output earlier steps set |
| `ZOIDBERG_OUTPUT_FILE` | a file to write this step's outputs to |
| each name in `Secrets` | the secret its reference resolves to |

Names are upper-cased, with every character other than letters, digits and `_` replaced by
`_`: the build step's output `dir` is `ZOIDBERG_OUTPUT_BUILD_DIR`, and the parameter `version` is
`ZOIDBERG_PARAM_VERSION`. Two names that end up the same are an error.

**Outputs.** Write `KEY=VALUE` lines to `$ZOIDBERG_OUTPUT_FILE`, in `apply` or in a `check` that
exits 0 or 1; the script above writes `url` in both, as a check that says done should. A value
runs to the end of its line. An output is refused when it contains one of the step's secrets,
a NUL byte, or more than 64 KiB: later scripts get each output as an environment variable,
and Linux limits one to 128 KiB.

**Secrets** reach the script only in its environment, never its command line, which other users
of the machine can see. They are resolved on every run of the script, `check` included, which
is why the dry run above failed without the token.

**Output.** The script's stdout goes to the tool's stdout (stderr with `--output json`) and its
stderr to the tool's stderr, both after it exits, with its secrets replaced by `[redacted]`;
so do errors. Only the first 1 MiB of each is kept, followed by `[output cut at 1 MiB]` when it
reached that.

**Stopping.** A Ctrl-C typed on the terminal reaches the script and everything it runs, since
scripts stay in the tool's process group (so that `sudo` and `ssh` in them can still ask for a
password). A SIGINT, SIGTERM or SIGHUP sent only to the tool, or the step's timeout, stops the
script and everything it started that is still running under it, background processes
(`cmd &`) included, except processes it can't signal, such as what `sudo` runs, and ones that
left its process tree, such as a daemon.

[`examples/script`](../examples/script) has a second example, with two scripts that pass an
output from one to the other.

## Secrets

A process never holds a secret in its code, config, parameters, outputs or state. It holds a
**reference** that names where the secret lives, and a step resolves it when it needs the
value:

| Reference | Where the secret lives |
|---|---|
| `env:GUIDE_UPLOAD_TOKEN` | the environment variable `GUIDE_UPLOAD_TOKEN` |
| `keychain:pgops/admin` | the macOS Keychain item with service `pgops`, account `admin` |
| `op://Ops/pg-admin/password` | a 1Password item, read with the `op` CLI |
| `vault:secret/pgops/admin#password` | the field `password` of the HashiCorp Vault secret at `secret/pgops/admin`, read with the `vault` CLI |

- **Resolve in `Check` or `Apply`**, never when the action is registered or built, so `docs`,
  `--help` and `config show` never ask for Keychain, 1Password or Vault access.
- **Resolve only when you need the value.** The PostgreSQL example's `createUser` step reads the
  new user's password in `Apply` only, so a dry run, or a resume past it, doesn't need one.
- **Keep the value out of everything the run records.** A reference may appear in errors,
  output and state; the value must not. The executors take references, not values, and redact
  them: script steps take `Secrets`, HTTP steps `SecretHeaders`, `SecretRefs` and `OAuth2`,
  SSH clients a `PassphraseRef`. A Go step that resolves a secret itself must keep it out of
  its errors and output.
- **`secret.Local`** resolves all four kinds and is what steps use when you don't set a
  resolver. Tests pass a `secret.Fake` instead, a map from reference to value (see [Testing a
  process](#testing-a-process)).
- `Config` on a system is shown by `config show`: put only non-secret settings there.

### Secrets in Vault

A `vault:` reference is `vault:mount/path#field`: the path as `vault kv get` takes it, then `#`
and the name of one field. `vault:secret/pgops/admin#password` is what
`vault kv get -field=password secret/pgops/admin` prints. It works for a KV version 2 mount
(`secret/` in a dev server) and for version 1; write the path without `data/`, which the CLI adds
for version 2. A path that starts with `-` or `/`, ends with `/`, has `//` or a space in it, or a control
character anywhere is refused. Writing the path with `data/` after the mount (the API form, which
policies use) finds no secret; the error says to leave it out. The field must hold a string or a
number: a field that holds an object, a list, `true`, `false` or `null` is refused, not used as
the secret in whatever form the CLI prints it. A secret deleted
with `vault kv delete` is reported as deleted. Other engines (database, AWS, transit) aren't covered, only KV.

zoidberg runs the `vault` CLI and adds nothing of its own, so Vault's own settings apply:
`VAULT_ADDR`, `VAULT_NAMESPACE`, the TLS variables, and the login, whether from `vault login`
(the token helper's file, `~/.vault-token`) or `VAULT_TOKEN`. The call asks for JSON itself
(`vault kv get -format=json`), so a `VAULT_FORMAT` in your shell changes nothing, and the value is
taken from the JSON exactly, with no newline added or removed and control characters kept.
`VAULT_WRAP_TTL` makes a read fail, because the CLI then returns a wrapping token, not the secret. Like every secret it is kept out of
errors, output, the audit log and plans. The errors that name Vault's answer say so in plain
words: no CLI (`the Vault CLI (vault) is not installed`), a path with no secret, a secret with no
such field, a login Vault doesn't accept (expired or wrong), and access denied. Vault answers a
missing login and a path the policy forbids in the same words, so that error names both.

A dry run or a plan resolves `vault:` references when a step's check needs them, as it does for
`op://` and `keychain:`, so an operator who plans needs a login that can read them.

To set it up for a team, give the people who run the tool one policy that lets them read only the
paths the tool needs, and have each of them log in as usual. For `secret/pgops/*` on a KV version 2
mount that is:

```hcl
path "secret/data/pgops/*" {
  capabilities = ["read"]
}
```

(The policy names the API path, with `data/`; the reference doesn't.) Keep one path per
environment, such as `secret/pgops/prod` and `secret/pgops/staging`, and give each target its
own reference in the targets file, so a policy per path decides who can reach prod.

## Targets

Most processes run against more than one environment. A **target** names one, and the tool's
targets file, `~/.config/<tool>/targets.json` (or `$XDG_CONFIG_HOME/<tool>/targets.json`, or
`--config FILE`), says what each one means:

```json
{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"notice": "0"}},
    "prod": {"confirm": true, "settings": {"notice": "30"}}
  }
}
```

- **A target gives parameters their values.** Each key in `settings` or `secrets` gives the
  action's parameter of the same name its value, so `Build` and the steps read it like any
  value, and `docs` already lists what an action needs: its parameters. Hosts, URLs and
  names go in `settings`. Secrets go in `secrets`, as [references](#secrets) only, which the
  steps resolve when they need them; a value there that isn't a reference is refused.
- **Every key must name a parameter** of one of the tool's actions, so a misspelled key is
  an error, not a parameter quietly left at its default.
- **A target's values are the target's.** A flag for a parameter the target sets is refused,
  so `--target staging` can't run with prod's host and skip prod's confirmation. Flags give
  the other parameters their values.
- **`"confirm": true`** makes every run against the target ask first, as a gate does, showing
  the target's values and the plan. To show the plan, it runs the steps' read-only checks
  before asking, which resolves the target's secrets and connects. A run that can't ask
  stops at once with exit code 3, before any check; `--yes` answers for it.
- **Each target has its own runs.** State, the lock and `--resume` are kept per target, under
  `target-<name>/`, and the audit log and the JSON start event record the target. Target
  names are lowercase letters, digits and `-`.
- **No target, no change.** Without `--target` and without a default target, or without the
  file, an action runs as it always has.

`--target` picks a target, and the default one is used without it:

```console
$ go run ./examples/guide site release deploy --version 1.4.0 --dry-run
with notice=0 version=1.4.0
on target staging
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 0 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --dry-run
with notice=30 version=1.4.0
on target prod
would-ask   target prod
    Run against target prod: notice=30
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 30 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
```

Without a person to ask, prod's run stops before checking anything, and a flag can't change
what a target sets:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --non-interactive
with notice=30 version=1.4.0
on target prod
failed      target prod
Error: step "target prod": ask: a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates
exit status 3
$ go run ./examples/guide --target staging site release deploy --version 1.4.0 --notice 30
Error: --notice: target staging sets notice; leave the flag out, or use another target
exit status 2
```

A file with a misspelled key is refused, for every action and for `config show`:

```console
$ go run ./examples/guide --config ~/typo.json --target prod site release deploy --version 1.4.0
Error: ~/typo.json: target prod: notise is not a parameter of any action (did you mean notice?)
exit status 2
```

The checks on settings also refuse one that looks like it holds a password, such as a URL
with `user:password@` or a connection string with `password=`. That check is a guard, not a
proof: the rule is that a secret goes in `secrets`, as a reference.

### Reasons and webhooks

Every action takes `--reason`: why you run it, such as a change ticket, in one line of at most
500 bytes, without control or format characters (a reason with a newline, or with U+202E,
which shows the rest of a line reversed, is refused with exit code 2). The audit log records
it on the start line of each run and each resume, and so do the JSON start event, `runs`,
`runs show` and the target's webhook. Two keys in a target build on it:

```json
{
  "targets": {
    "prod": {"require_reason": true, "webhook": "env:GUIDE_RUN_WEBHOOK", "settings": {"notice": "30"}}
  }
}
```

- **`"require_reason": true`** refuses a run against the target without `--reason`, with exit
  code 2, before anything is checked. A dry run doesn't need one, since it changes nothing; a
  `--resume` does, and records its own.
- **`"webhook"`** is a [reference](#secrets) to a URL that gets a JSON message when a run
  against the target starts and when it ends. The URL is a secret, since whoever has a chat
  service's webhook URL can post to it, so it must be a reference.

With that target:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0
Error: target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
exit status 2
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --yes --reason "CHG-1234 release 1.4.0"
with notice=30 version=1.4.0
on target prod
applied     releases-dir
applied     build
uploaded 1.4.0
applied     upload
confirmed   go-live
failed      announce
Error: step "announce": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
exit status 3
```

The webhook got these two messages (your login appears where these show `you`):

```json
{"v":1,"event":"start","text":"guide: site release deploy on prod (notice=30 version=1.4.0): started by you: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","time":"2026-11-22T18:39:51Z"}
{"v":1,"event":"end","text":"guide: site release deploy on prod (notice=30 version=1.4.0): needs-person at announce: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","result":"needs-person","failed_step":"announce","time":"2026-11-22T18:39:51Z"}
```

- **The fields:** `v` (1), `event` (`start` or `end`), `text` (all of it in one line, for a
  person), `tool`, `action`, `target`, `values`, `reason`, `user`, `resume` on a resume's
  messages, and on `end` the `result`, as the [JSON output's](#running-from-ci-cron-and-bots)
  end event says it (`ok`, `failed`, `needs-person`, `interrupted`, ...), with
  `failed_step` when a step stopped the run. `time` is UTC.
- **No secrets:** `values` are the action's parameters, with a target's secrets as their
  references. The run's error is left out, since it can quote what a step printed;
  `failed_step` says where to look, and `runs show` has the rest.
- **It never fails the run.** The reference is resolved first, which can wait for a password
  manager to be unlocked; then each message is a POST of at most 5 seconds, and redirects are
  followed only to the same host. One that fails, takes longer or can't be sent leaves a
  warning on stderr that says why, never with the URL, and the run goes on. Ctrl-C or SIGTERM
  while the start message is being sent stops it, and the run, at once, and no end message
  is sent. A run that doesn't start sends none: a dry run, one that finds another run in progress (exit code 4),
  or a `--resume` that is refused.
- It is one generic message, not an integration with a chat service: Slack's and Teams'
  webhooks each want a format of their own, so point the webhook at something that reshapes
  it, such as a small relay or a workflow that reads JSON.

### Maintenance windows

Production changes often may only happen in agreed windows. A target can say when runs that
change things are allowed, with `windows`, next to `confirm`, `require_reason` and `webhook`:

```json
{
  "targets": {
    "prod": {
      "require_reason": true,
      "windows": [
        {"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"},
        {"days": "sat,sun", "from": "08:00", "to": "12:00", "zone": "Europe/Berlin"}
      ]
    }
  }
}
```

- **`days`** are the days a window starts on: a list (`sat,sun`), a range (`mon-fri`, and
  `sat-mon` runs over the weekend into Monday), or both (`mon-wed,fri`), by their three-letter
  English names in any case. Left out, it is every day.
- **`from` and `to`** are 24-hour times in `zone`, such as `22:00`. `to` is when the window
  ends, so the last minute is the one before it, and `24:00` is the end of the day. A `to`
  before `from` runs past midnight: with `fri` and `22:00` to `05:00`, the window is open until
  Saturday 05:00. The two can't be the same; for the whole day, write `00:00` to `24:00`.
- **`zone`** is an IANA time zone name, written exactly as the database does, such as
  `Europe/Berlin` or `America/New_York`, or `UTC`. It is required, since a window without a
  zone means whatever the machine's is. A name in the wrong case (`europe/berlin`), which a
  Mac loads and Linux doesn't, is refused on both with the right one suggested, and so is a
  name with no region (`CET`, `EST`), which is a fixed offset with no summer time. The program
  carries the time zone database, so a container without one works.
- **Summer and winter time follow the zone.** A window is a time on the wall clock there: on
  the night the clocks go back, a window from 22:00 to 05:00 is an hour longer, and an hour
  shorter on the night they go forward. An hour that comes twice is in the window both times,
  and one that is skipped never is.
- **The file is checked when it is read**, so a bad day, time or zone, a `from` and `to` that
  are the same, a missing zone or a misspelled key is an error that names the target and the
  window, and exit code 2, before any run starts.

Outside every window, a run against the target is refused before any step is checked, with exit code 7 (its own, so cron and CI can tell it from a wrong command line) and a message that names
the windows and says when the next one opens, in the window's zone and, when it differs, in
yours:

```console
$ ./guide --target prod site release deploy --version 1.4.0 --reason "CHG-1234 release 1.4.0"
Error: target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Tue 2026-11-24 22:00 CET; to run now anyway, give --outside-window and --reason
```

- **`--outside-window` runs anyway,** and only together with `--reason`, which says why the run
  can't wait for the window (`--outside-window` alone is refused with exit code 2). The
  override is recorded: the audit log's start line has `"outside_window":true`, `runs` shows
  `[outside the window]` before the reason, `runs show` says it in a line of its own, the
  [change record](#run-history) has a `Window` row, the JSON start event has `outside_window`,
  and the target's webhook message says "started by you outside the maintenance window". Given
  inside the window, the flag changes nothing and isn't recorded.
- **Only a run that changes things is held to the window.** A dry run, `check`, `runs`, `docs`
  and `config show` are always allowed; `config show` lists each target's windows.
- **The window counts at the start.** A run that starts inside the window isn't stopped when
  the window ends. `--resume` is a new start: outside the window it needs the override and a
  reason, which is recorded for that resume and not for the run's first start.

### Approved plans

Some changes need a second pair of eyes before they happen. A plan is a dry run saved to a
file: someone else approves it, and `apply` runs that plan and nothing else.

```console
$ tool --target prod notes site publish --reason "CHG-1234 publish the notes"
Error: target prod needs an approved plan: make one with the same values and --plan FILE, have someone else approve it with tool plan approve FILE, then run tool apply FILE
exit 8
$ tool --target prod notes site publish --reason "CHG-1234 publish the notes" --plan change.plan
on target prod
would-skip  create-dir
would-apply write-page
would-apply publish
saved plan 27fe2babec41 to change.plan, good until 2026-11-25 19:00:00 UTC; someone other than alice approves it with: tool plan approve change.plan
$ tool plan approve change.plan
Error: plan 27fe2babec41 was made by alice: a plan is approved by someone else
exit 8
$ tool plan show change.plan
plan 27fe2babec41: notes site publish on target prod
planned by alice at 2026-11-24 19:00:00 UTC: CHG-1234 publish the notes
not approved yet; the plan is good until 2026-11-25 19:00:00 UTC
process a5d3e85416315390
would-skip  create-dir
would-apply write-page
would-apply publish
$ tool plan approve change.plan
approved plan 27fe2babec41 as bob; apply it with: tool apply change.plan
$ tool apply change.plan
on target prod
skipped     create-dir
applied     write-page
applied     publish
$ tool apply change.plan
Error: plan 27fe2babec41 is applied by bob at 2026-11-24 19:22:00 UTC; make a new plan
exit 8
```

1. **Plan.** `--plan FILE` on any action does the dry run, as `--dry-run` does, and saves what
   would happen: the action, the target, the values (secret references, never secrets), the
   steps' fingerprint, each step's result and what it would change, who planned it and when,
   and the `--reason`. It doesn't overwrite a file, since that may be an approved plan, and it
   can't be used with `--resume`. Planning needs no window and no approval: it changes nothing.
2. **Show and approve.** `<tool> plan show FILE` prints the plan as a dry run prints one, with
   who planned it, when it expires and whether it is approved (`--output json` prints the
   file). `<tool> plan approve FILE` records who approved it and when. The person who planned
   it can't approve it; an approved, expired or applied plan can't be approved again.
3. **Apply.** `<tool> apply FILE` takes no values: it runs the plan's action with the plan's
   values against the plan's target, and with the plan's `--reason` unless it is given its own.
   It refuses, with exit code 8, a plan that isn't approved, has expired, was edited or was
   applied; one whose target's setting for a value is not what the plan was made with; and one
   whose steps are not the same (the fingerprint changed). Then it runs the checks again
   before it changes anything: a step the plan found already done that would change something
   now stops it before any step runs ("the systems changed since the plan was made: make the
   plan again"), and so does a step that would now make another change than the one the plan
   shows, since what was approved is that diff, that SQL or that change. (A step with nothing
   to describe is compared as it is: it changes something, or it doesn't.) A step planned to change that is done by now is skipped, as in any run. And the
   run itself won't apply a step the plan found done: one that stops being done while the run
   goes on fails at its check, exit code 8, having changed nothing. Manual steps still ask,
   gates still ask or take `--yes`, and the maintenance window and `require_reason` apply to
   `apply` as to any run (`--outside-window` with a `--reason` works).
4. **After it ran.** The plan file records who applied it and the run's ID, and the run's audit
   log names the plan, so it can't be applied twice: not from the file, and not from a copy of
   it or a file with its marks deleted, which `apply` refuses when the target's audit log on
   this machine already holds a run of that plan. (A copy applied on another machine, or with another `--state-dir`, isn't seen until
   the history is shared, and `runs clean` removes what it reads.) If an apply fails part-way, or its process is killed, the plan records
   the run it started as the run begins: fix the cause and run
   `<tool> apply FILE --resume`, which continues that run (the plan's own, not another one's)
   with the same checks, including the comparison of what each step would change (steps the
   failed run finished are done now and aren't compared; one it left part-done needs a new
   plan). A plain `apply` of a started plan is refused, with that hint. The plan's expiry binds
   a resume too: once it has expired, the rest needs a new plan and a new approval.

A target can ask for all of this, and set how long a plan can be used:

```json
{"targets": {"prod": {"require_plan": true, "require_reason": true, "plan_expires_after": "8h"}}}
```

`"require_plan": true` makes a plain run, or a `--resume`, against the target exit with code 8 and
a hint; a dry run and `--plan` are allowed. `"plan_expires_after"` is a duration between a minute
and 90 days, written in hours or minutes (`"36h"`, `"2160h"`; there is no `d`); a day when left out. The audit log's start line has a `plan` object (`id`,
`planned_by`, `planned_at`, `approved_by`, `approved_at`) for a run that carried out a plan, the JSON
start event has it too, `runs show` has a `plan` line and the [change record](#run-history) a
`Plan` row; who applied it is the run's user.

**What this is, and isn't.** It is a process control and an evidence trail on machines the
team trusts. User names come from the operating system: nothing proves a person is who the
file says, and a second user account on the same machine is a second pair of eyes only if
people use them so. A digest and sums make a plan edited by hand refuse to run, but anyone who
can write the file can recompute them. So keep plans where only the team can write: attach
them to the change ticket, or commit them to a repository with review, and treat the approval
in the file as one record next to the ticket's own.

### Who may change what

A target can say who may change things on it, with `rules`:

```json
{"targets": {"prod": {"rules": {
  "run": [
    {"actions": ["postgres role"], "users": ["alice"], "groups": ["dba"]},
    {"groups": ["ops"]}
  ],
  "approve": {"groups": ["leads"]},
  "override_window": {"users": ["alice"]}
}}}}
```

- **`run`** lists who may run actions. A grant has `users` and `groups` (the operating system's
  names; a person in a listed group counts) and, to limit it to some actions, `actions`: each is
  a command path such as `postgres role`, which covers `postgres role create` and every other
  action below it, whole words only (`postgres roles` is not under `postgres role`). A grant
  with no `actions` covers every action. Without `run` anyone may run; with it, only what a
  grant allows is allowed. It covers a run, `--resume`, `apply`, `--revert` and the undo of
  `--undo-on-failure`, all of which change the target, and it is checked before any step.
- **`approve`** is who may `plan approve` a plan of the target, besides never the person who made
  it. `apply` checks it again: a plan whose approver isn't in `approve` now is refused (exit code 9).
- **`override_window`** is who may run outside the target's maintenance window with
  `--outside-window`. Without it anyone may, as before. It matters only when the window is closed.

Reading stays open to everyone: a dry run, `--plan`, `plan show`, `check`, `runs`, `docs` and
`config show` change nothing, and `config show` lists the rules. A target without `rules` behaves as it did.

A refused person gets exit code 9, and the message names the rule and the user:

```
$ tool --target prod postgres role create
Error: rules.run of target prod doesn't let carol run postgres role create: it allows user alice and group dba; group ops
exit 9
```

The refusal is written to the action's audit log first, with no run, lock or state: who tried
what, which rule stopped them and why, as a line with `"run":"refused"`. `runs` lists it with the
result `refused`. A refused `plan approve` is recorded in the audit log of the plan's action, in the
target's directory. The target's webhook isn't sent, as for any run that doesn't start.

The file is checked when it is read. A rule that can't mean what it says is an error, with exit
code 2: an empty `run` list (nobody could run anything), a grant or `approve` with no user or
group, a name with a `*`, a comma or surrounding spaces, an unknown member, or an action no action
starts with (a typo would otherwise grant nothing, quietly). A user or group the machine doesn't
know is a **warning**, not an error, because a targets file is often shared by machines with
different people: `config show` prints it, and so does a refusal. A typo in a name then shows up
where it locks someone out.

Rules apply to a run against a target, as `require_plan`, `require_reason` and `windows` do. A run
without `--target` (and with no default target) isn't covered by any target's rules, whatever flags
or environment variables it is given instead, such as a connection string in `PGOPS_DSN`. So give
operators targets, not raw connection strings, and keep the production credentials behind the
target's secret references (a [Vault](#secrets-in-vault) path whose policy only the right people
can read), so that the rules and the credentials say the same thing.

**What this is, and isn't.** The names come from the operating system and the targets file is a
file on the machine, so this is a guard rail and an audit on machines the team trusts, like
approved plans: it stops mistakes and leaves a record of who tried. It isn't access control.
`runs clean` isn't held to the rules and removes audit logs, the refusals in them included. Anyone who can edit the targets file, or run the tool as another user, or run the steps' commands
themselves, is not stopped.

**Linux builds without cgo.** Names and groups are read with Go's `os/user`. A tool built with
`CGO_ENABLED=0` on Linux reads only `/etc/passwd` and `/etc/group`, so:

- Groups that come from a directory service (LDAP, SSSD) aren't seen: a grant by group refuses
  those people, and `approve` and `override_window` too.
- When the user's uid isn't in `/etc/passwd`, the name falls back to `$USER`, which anyone can set,
  so on such a machine the name is whatever the person says it is.

macOS is not affected: Go reads its accounts and groups without cgo. The release setup that
`zoidberg init` writes (`.goreleaser.yaml`) builds the tool for Linux and macOS with
`CGO_ENABLED=0`, so a Linux release has these limits. A team whose Linux users come from a directory
service should either grant by user name (a name in `users` needs no group lookup), or build the
Linux tool with cgo: remove `CGO_ENABLED=0` from the Linux build, build each architecture on a
machine of its own, and expect the binary to depend on that machine's C library. Either way the
name is the operating system's word, and the check a guard rail. Real access control is the systems' own credentials: the database's
roles, the cloud's policies, and a [Vault](#secrets-in-vault) policy per path, which decide what
a person can actually reach.

### Undoing a run

A change that went wrong, or turned out to be unwanted, can be undone by the same tool: each
step says how to undo what it does, and `--revert RUN` runs those undos, in reverse order, for
the steps that run changed.

A step's undo is an ordinary step. `engine.Undo(step, undo)` gives a step its undo; the undo has
its own `Check` ("is it undone?") and `Apply`, so undoing is safe to repeat, shows in a dry run, and
can be any executor's step. These steps of the demo publish a site, and each says how to take its
part down:

```go
					engine.Undo(files.Dir("create-dir", dir), files.Absent("remove-dir", dir)),
					engine.Undo(files.File("write-page", page, "<h1>notes</h1>\n"), files.Absent("remove-page", page)),
					engine.Undo(&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"sh", "-c",
							`[ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1"`,
							"sh", published},
					}, files.Absent("unpublish", published)),
```

An undo's `Check` must say "undone" when the step never ran ("the role is absent", "the file isn't
there"), which is what `files.Absent` does. A step that is done by a person can be undone by a person: give
a `Manual` step its undo in its `Undo` field, and an undo can be a `Manual` step too, whose instruction
the revert shows and waits for. A step with no undo isn't a problem until a run is reverted. `docs` lists each
step's undo.

```console
$ tool --target prod notes site publish --reason "CHG-1235 publish the notes"
on target prod
skipped     create-dir
applied     write-page
applied     publish
$ tool runs --limit 1
STARTED              ACTION              TARGET  RESULT  USER   RUN       VALUES  REASON
2026-11-24 19:00:00  notes site publish  prod    ok      alice  3f2a9c1d          CHG-1235 publish the notes
$ tool --target prod notes site publish --revert 3f2a9c1d --dry-run
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
would-apply undo publish
would-apply undo write-page
$ tool --target prod notes site publish --revert 3f2a9c1d --reason "CHG-1236 take the notes down again"
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
applied     undo publish
applied     undo write-page
$ tool runs --limit 2
STARTED              ACTION              TARGET  RESULT                USER   RUN       VALUES  REASON
2026-11-24 19:10:00  notes site publish  prod    ok (undoes 3f2a9c1d)  alice  8b41e6a0          CHG-1236 take the notes down again
2026-11-24 19:00:00  notes site publish  prod    ok                    alice  3f2a9c1d          CHG-1235 publish the notes
```

- **What is undone.** `--revert RUN` takes the ID of a run (or the start of it) from `runs`, with the
  target and the values the run had, since each has its own history. It undoes only the steps that run
  *changed*: the ones it applied, and the manual steps a person did in it. A step the run found already done
  wasn't its change, and is left alone (`create-dir` above). A step whose apply failed isn't undone either: nobody
  can know what it did, so the revert says so (`note: ... failed in that run and may have changed
  something`), and you check it by hand. The undos run in the reverse of the order the run changed the steps in, as its audit log
  records it, even if the process has been reordered since; a step the process no longer has is reported as
  not undone. The steps are named `undo <step>`. `--revert RUN --dry-run` shows what would be undone and changes
  nothing. The revert replaces the state a failed run left, so that run can't be resumed after it is reverted;
  the revert says so.
- **A step with no undo** is reported, as `not-undone`, and the revert goes on with the others. It ends with
  exit code 1 and says which steps it couldn't undo, since a revert that left changes behind is not a
  success.
- **A revert is a run.** It takes the action's lock, keeps its state, writes the audit log, and shows in `runs`
  and `runs show`, which say which run it undoes and which runs undid a run (and the [change
  record](#run-history) has an `Undoes` and an `Undone by` row). The target's window, `require_reason`,
  `confirm` and webhook apply as for any change. A revert that stops part-way is continued with
  `--revert RUN --resume`, which asks the manual undos again and skips the undos already done. A plain
  `--resume` refuses to continue a revert, and says how. Reverting twice finds everything undone and
  skips it; a revert can't be reverted (run the action again).
- **Newest first.** A revert undoes what the run changed, so it is refused (before anything changes) when a
  later run changed any of the same steps: what is there now is the later run's, and the message names it
  (`run 8b41e6a0 changed write-page after run 3f2a9c1d ...; revert run 8b41e6a0 instead`). Revert the
  runs newest first. A later run that only found the steps done changed nothing, and doesn't stand in the way.
- **With approved plans.** A target that needs a plan needs one for a revert as well: `--revert RUN
  --plan FILE` saves the revert as a plan, `plan show` says which run it undoes, `plan approve` and `apply FILE`
  work as for any plan, and `apply` undoes that run and nothing else. A plain `--revert` is refused with
  the same hint as a plain run.

**Undo on failure.** `--undo-on-failure` (on an action, and on `apply`) makes a run that fails at a step undo
the steps it changed so far, in reverse order, as a revert of that run, which is a run of its own in the history.
It is off by default, since a half-done change is often better fixed forward: fix the cause and `--resume`, which
continues the run and doesn't redo what it did. Use the flag when a half-done state is worse than none, such as a
rollout that must not be left on half the servers, and the steps have undos. A run that was undone can't be
resumed (the revert replaced its state): run the action again. A refused manual step or gate, a run that
couldn't ask, a stop by a signal, and a failure before any step changed something don't undo anything. If an undo
fails, the error says so, and `--revert RUN --resume` continues it. The undo is a run of its own: the target's
webhook gets the failed run's end, and then the undo's start and end (with `reverts`). An approved plan whose
apply failed and was undone is spent: `apply` says so and to make a new plan. `--undo-on-failure` doesn't apply to a dry
run, a plan or a revert.

Undoing is only as good as the undos: a step that deletes data can't always bring it back, and the undo of a
database change is a new change. Write undos for the steps that can have them, and use the revert for a
change that is wrong now. A change that is half-done is often better fixed forward and continued with
`--resume`: revert when the change itself is unwanted.

### Targets from an inventory

A team with forty hosts or twelve client databases already has the list somewhere: a cloud API, a CMDB, a
Terraform output, a script. The targets file can name a command that prints it, an **inventory**, so those
targets are used as the hand-written ones are (`--target`, `--targets` and a fleet, `--resume --fleet`,
plans, `check`). There are no vendor integrations: the command is the team's.

```json
{
  "inventories": {
    "hosts": {
      "command": ["./hosts.sh", "--env", "prod"],
      "output_settings": ["host", "region"],
      "timeout": "30s",
      "defaults": {
        "require_reason": true,
        "windows": [{"days": "sat", "from": "02:00", "to": "06:00", "zone": "Europe/Berlin"}],
        "rules": {"run": [{"actions": ["web hosts patch"], "groups": ["ops"]}]},
        "settings": {"port": "22"},
        "secrets": {"token": "vault:secret/hosts/{target}#token"}
      }
    }
  },
  "targets": {"ops-box": {"settings": {"host": "10.9.9.9"}}}
}
```

The command prints JSON, a name and the **settings** of each target, nothing else:

```json
{"targets": {
  "web-1": {"settings": {"host": "10.0.0.1"}},
  "web-2": {"settings": {"host": "10.0.0.2"}}
}}
```

**The command.** `command` is a list, run with no shell; `shell` is a string run by `sh -c`, for a pipeline
such as `aws ec2 describe-instances ... | jq -c '{targets: ...}'`, and is used only when written so. Give one of the two.
It runs in the directory of the targets file (so `./hosts.sh` beside it works), with the tool's environment (the
credentials the command needs are the person's own), no input, and at most `timeout` (30 seconds unless the file says
so, at most 10 minutes), after which it and what it started are stopped; Ctrl-C (or SIGTERM or SIGHUP) while it runs stops it and what it started the same way, and the tool ends with the signal's exit code. When it fails, the error shows its exit status and
the last 2 KiB of what it wrote to standard error; a command that prints a secret there prints it, so don't.

**What an inventory can say is where a run goes, not whether it may.** The output holds names and `settings`,
and only the settings the inventory's **`output_settings`** lists (required: `["host", "region"]`, or `[]` for an inventory that gives only names), so a CMDB entry or an
instance tag can't set a parameter such as `force` or `skip_backup` for its host; any other key in the output is refused by
name (the file's `defaults.settings` can set anything). Each one names a parameter of some action. The file's `defaults` for the inventory give every one of its targets the rest:
`confirm`, `require_reason`, `require_plan`, `plan_expires_after`, `windows`, `rules` and `webhook`, as for a hand-written target,
checked when the file is read. Output that tries to set one of those, or `secrets`, is refused, naming the target and
the field. Why: the list of hosts often comes from a place that more people can write than the targets file (instance tags,
a CMDB), and it must not be able to loosen who may run what, or when. Output can't tighten either: one source for policy
keeps "who may patch web-9" answerable from the file alone. A target that needs a stricter rule is a hand-written one.
Secrets are the file's too: `defaults.secrets` holds references, and `{target}` in one is the target's name (`{TARGET}`: in
capitals with `-` as `_`, for an environment variable), so the file's author fixes the path and the output only picks the
name. Say it plainly: the secrets of the defaults are sent wherever the inventory points `host`, and a name picks which of
the secrets that match the reference's pattern is used, so the inventory is trusted for *where*, and a reference should be
no wider than the targets are.

**The output is checked as untrusted input,** before anything starts, and an error names the inventory and the target and
never shows a value: JSON of that shape only, less than 1 MiB, at most 10 000 targets, 50 settings each, values of at most 4 KiB
with no control characters, names such as a hand-written target's (`web-1`, lowercase, at most 100 bytes), each setting a
parameter of some action (with a `did you mean`), no setting that holds a password, and no name twice in one output. Several
problems are named together, up to five.

**Names have one source.** A target in the file and in an inventory, or in two inventories, is an error naming both, not an
override (a change to that host in the inventory would be silently ignored) and not a merge. Rename or remove one.

**When it runs.** Only when a run needs a target the file doesn't have, **once per command**, and nothing is kept: a fleet runs
the command once, and every one of its targets runs with what that list said, even if the list changes while the fleet goes on. `--target web-1`
(or the `default`) when `web-1` isn't in the file's `targets`; `--targets` when an item is a pattern or a name the file
doesn't have (`--targets ops-box,db-1` with both hand-written never runs it); `--resume --fleet` always, since it must
know what exists; applying or approving a plan for an inventory target (the approver's command runs it, as the approver); `check`
and `config show`. `runs` never runs it. There is no cache: a stored list is a list of hosts that may be wrong, and the cost of
the command, paid once per command, is small beside a change that goes to the wrong host. If it fails, is slow, or the network is
down, only the runs that need it stop: exit code 2, its error, nothing started. A hand-written `--target` works as ever. A name in
the file that an inventory also lists is found when the command runs, not for a hand-written `--target` that never runs it.

**Seeing the targets.** `tool <system> config show` lists the file's targets and the inventories', each inventory target with where it
came from: `web-1 (from inventory hosts, needs --reason): host=10.0.0.1`. If an inventory fails, the file's targets are shown and
the error comes after, with exit code 2.

**A fleet and an inventory that changed.** A fleet records the targets it selected (see [resuming](#resuming-a-fleet)), and a resume
with another selection is refused. With an inventory that happens when the list moves under the same `--targets 'web-*'`:
a host that appeared (`fleet ab12 didn't select web-9, which is new in inventory hosts: name the fleet's targets, such as
--targets web-1,web-2, to resume it, or start a new fleet run`), a host that is gone (`the fleet also ran on web-3, which is no longer in
the targets file or its inventories`: a new fleet run over what remains, since targets that already succeeded check as done), and a target to be
resumed whose values changed, such as a replaced host with a new address (`web-2: host changed since the fleet ran it, so a run now is
another run than the fleet's: start a new fleet run, or --target web-2 without --resume`): it would run the steps still to do on the new
machine and never the ones already done on the old one. A value that doesn't decide which run it is (a `SameRun` parameter) is
checked the same way. A plan is made with the target's values and refuses to apply when they changed.

A plain `--target web-2 --resume` has no such check, and the two don't disagree: a changed value that decides which run it is
gives another state directory, so there is no run to resume, and a `SameRun` parameter is documented to take the value it is
given on a resume. A fleet is stricter because it resumes many targets at once from a list that moves under it, where a
replaced host would be continued on the new machine without anyone having chosen that.

**Dry runs and plans** of an inventory target run the command like any run; a dry run of a hand-written target doesn't.

The example in `examples/script` has an inventory made of a plain script, `people.sh`, and a `targets.json` that names it:
`go run ./examples/script --config examples/script/targets.json files greeting send --targets "*" --reason "CHG-1 greet"`.

### Running on many targets

`--targets` runs one action on several targets with one command, such as a patch on forty hosts or a
migration on twelve client databases, and ends with one summary:

```sh
tool web hosts patch --targets 'web-*' --concurrency 4 --reason "CHG-1234 patch"
tool db clients migrate --targets acme,globex,initech
```

`--targets` takes target names and patterns, separated by commas. A pattern is a shell's: `*`,
`?` and `[a-z]`, so `web-*` is every target whose name starts with `web-`. The targets are the
union of the items, each once, in name order. A name or pattern that matches no target stops the
command before anything runs (`nothing matches "wbe-*"`), so a typo can't leave one host out
without a word. `--targets` can't be given with `--target`.

**Each target's run is the run `--target` makes**, by the same code: its own lock, state, run ID
and history (in the state directory or the shared store), and its own settings, secrets,
`confirm`, `require_reason`, `require_plan`, maintenance window and `rules`. Nothing a target
refuses is passed because it is one of many: a target whose window is closed, or whose rules
don't let you run the action, is refused (exit codes 7 and 9, and the refusal is recorded in its
history), and the others go on. So does a target whose run failed: **one failing target doesn't
stop the others.** `--reason`, `--yes`, `--outside-window` and the action's own flags are given
once and apply to each target (a target that needs an override you may not give still refuses).
A target's webhook gets its own start and end messages. With the shared store each target opens
its own connection to it, so one target's trouble with the bucket isn't another's.

`--concurrency N` is how many targets run at once; the default, 1, is one after another, in
name order. A run needs a person only at a gate or a manual step. With `--concurrency 1`
it asks as it does for one target, one target at a time, and each question starts with the
target's name. With more than one, no run can ask: two questions at once would race for the
terminal. So the command is refused before any target starts when a selected target asks for
confirmation or an action has a `Gate` and `--yes` isn't given, or has a manual step without a
`Done` check, since each of those would stop that target halfway after the steps before it had
changed things (`--concurrency 1`, or `--yes` for confirmations, runs them). A manual step with
a `Done` check that says it isn't done fails its target with exit code 3, the others go on.
`--dry-run` asks nothing and works with any `--concurrency`.

**Steps run at once on different targets**, so they must not share what they change: the
executors (shell, SQL, HTTP, SSH) and the ready-made steps don't, but a step of your own that
keeps data in a field of its struct does, when the action lists its steps with `Steps`. An
action that makes its steps with `Build` gets new steps for each target. A step finds out its
target with `env.Target()`.

**Output.** In text, each target's lines start with its name, `web-1 | applied  restart`, and a
line is written whole, so the lines of targets that run at once don't mix. At the end the
summary says how each target ended:

- `ok`, or what the single run's exit code means: `failed`, `locked` (another run of the action
  holds that target's lock), `needs-person`, `outside-window`, `plan-refused`, `not-allowed`,
  `usage` (a missing value for that target, `require_reason` without `--reason`, or a state store that
  didn't answer), counted on its own in the summary,
  `interrupted`;
- `not-started`: the target never started, because the command was stopped first, by Ctrl-C or by one
  of the stopping rules below; its detail says which. (A step line `web-2 | skipped create-dir` is
  something else: that step was already done.)

The summary ends with `fleet` and the fleet's ID, which `--resume --fleet` and `runs --fleet` take.

With `--output json`, stdout is JSON lines as before: every event of a target's run, with the
target's name in `target`, then each target's own `end` event (with `target`), then one `fleet`
event with the fleet's ID and a result for every target (`target`, `result`, `exit_code`, `run_id`,
`error`, and a `note` for a target that wasn't started, saying why, or that was left alone by a resume; a target that
never started has no `exit_code`), the counts `ok`, `failed`, `refused`, `usage`, `interrupted` and `not_started`, and
`stopped`, the reason when a stopping rule ended the fleet early (absent when it ran to the end), and last the command's `end` event,
which has no `target`. A script that selects `end` events gets one per target and the command's:
take the last one, or the ones without a `target`.

**The exit code** says how the targets that didn't succeed ended; the summary, or the `fleet`
event, says which ran and which didn't:

- 0 when every target succeeded;
- the code every target that didn't succeed ended with, when they all ended the same way: a fleet
  of one exits as its run does, and thirty-nine successes and one failure exit 1, and forty
  targets all refused by the rules exit 9;
- 10 when they ended in different ways, such as one failed and one refused;
- 130, 143 or 129 when a signal stopped the command.

A fleet that was stopped by a rule (below) never exits 0: a rule fires only after a target did not succeed.
The targets that were not started because of it aren't counted in the code; the targets that did not succeed,
and stopped it, are. So a canary that failed and nothing else exits 1, and a fleet stopped after two failures
and a refusal exits 10.

**Ctrl-C** (SIGINT; SIGTERM and SIGHUP the same) stops starting targets and stops the ones that
run, as it stops a single run: their steps are cancelled, each says how it ended in its history,
and the summary lists the targets that never started as `not-started`. A second Ctrl-C ends the tool
at once, as it does for one run.

**How a fleet is recorded.** Every target's run has the same fleet ID on its start line in the
history, which `runs show` and `runs --output json` give as `fleet`, so the runs of one command
can be found together (`runs --fleet`). A target that was refused by its rules also has the ID on its refusal line. A target
that never started (`not-started`) has no run, so the summary, and the `fleet` event in JSON, are what say which
targets were in it.

#### A safe rollout: a canary, a failure limit

A rollout over forty hosts shouldn't find out on the fortieth that the change is wrong. Two flags
decide when targets start; each target's run is still the run `--target` makes.

**`--canary N` or `--canary a,b`** runs some targets first and the rest only if every one of them
succeeded. A number is always a count: `--canary 2` is the first two targets in name order. Anything
else is names and patterns from the selection, as for `--targets`: `--canary web-1,web-2`, because name
order isn't always the order of risk. (A target whose name is a number is written as a pattern, `[2]`.)
The canary targets run at most `--concurrency` at a time, and the fleet waits until all of them have
ended. A canary that failed, was refused by its rules, window or plan, was locked or needed a person
did not succeed: the rest are `not-started`, and the summary says `canary web-1 did not succeed`. A
canary that fails stops the canary targets that hadn't started, too.

**`--max-failures N` or `--max-failures N%`** stops starting targets once more than N have failed. `0`
stops at the first failure and `3` tolerates three. A percentage is of the targets selected, **rounded
down**: `10%` of 40 targets is 4, and 10% of fewer than 10 targets is 0, which is the strict setting, so
the first failure stops it. Targets that are running when the limit is passed finish as they are; the
rest are `not-started`. There is no limit unless you give one.

What counts as a failure, side by side:

| How the target ended | Counts toward `--max-failures` | As a canary |
|---|---|---|
| `failed`, `locked`, `needs-person`, `usage` | yes | stops the fleet |
| `outside-window`, `plan-refused`, `not-allowed` (refused before it began) | no: nothing ran, and it can't hurt the others | stops the fleet: a canary must succeed |
| `interrupted` (Ctrl-C) | no: Ctrl-C stops the fleet anyway | stops the fleet |

A refused target is still listed as refused in the summary and makes the exit code; it only doesn't
count toward the limit.

**A state store that stops answering** (the shared one) stops the fleet whatever the flags: each target
opens the store itself, and one that finds it not answering (after the store's 30 seconds for its first
request) ends as `usage`, and the targets that haven't started, which share the store and would wait the same
30 seconds each, are `not-started`: `the state store failed for web-3 (...), and the other targets use it`.
Only a store that doesn't answer does this, not every error of opening it (a wrong setting is the same
for all, and said once, before anything starts). Ctrl-C ends the command at once.

#### Resuming a fleet

```sh
tool web hosts patch --targets 'web-*' --canary 1 --max-failures 2     # stopped: web-1 failed
tool web hosts patch --targets 'web-*' --canary 1 --max-failures 2 --resume --fleet 3f2a9c1e
```

`--resume --fleet ID` with the same `--targets` finishes a fleet that stopped or partly failed. `ID` is
the fleet's ID or the start of it, from the end of the summary, the `fleet` event or `runs --fleet`.
`--fleet` is required, since "the latest fleet" would be a guess about which rollout you mean. For each
selected target, from the history (the state directory, or the shared store, so another operator can
resume it, and the resumed runs are recorded as them):

- its run in that fleet succeeded: **left alone** (`ok`, with `succeeded in this fleet already`);
- its run failed, was interrupted or never finished: **that run resumes**, as `--target T --resume` does
  (completed steps are skipped, and the steps must be those that ran: `--allow-changed` isn't offered);
- it has no run in the fleet (it never started, or its rules refused it then): **it starts**, in the same fleet.

`--canary`, `--max-failures` and `--concurrency` work as for a first run, over the targets that have
work to do: give `--canary` again, and a fleet stopped by a failed canary resumes the canary first and starts the rest
when it succeeds. Failures are counted in this command. Each target's rules, window and plan requirement
apply as ever.

A resume that can't be done safely is refused, with exit code 2 and nothing started, naming
every problem at once: a fleet that isn't in the history (a fleet is found under the values it was run with,
so give the same values), or an ID that is the start of several; a selection that isn't the
fleet's (the start and refusal lines of a fleet's runs record the targets it selected, so a `--targets` that is
wider, such as one that now matches hosts added since, is refused naming them: `fleet 3f2a9c1e didn't select web-4`,
and one that leaves a target out is too, whether or not that target started (a target taken out of the targets file since
can't be named, so that fleet can't be resumed: put the target back, or start a new fleet run over the remaining targets without `--resume`, which finds what succeeded done); a fleet from before the names were
recorded is only checked for the targets it ran on); a target whose run can't be continued because its state no longer holds it (a later run was made,
or it was undone); a target that would start but has a run made since the fleet began; and a target that would
start while its state holds an unfinished run that isn't the fleet's, which a new run would replace
(`resume it with --target T --resume, or leave it out`). A run made before the fleet began is no problem.
`--resume` with `--targets` needs `--fleet`, and `--fleet` needs `--resume`.

It reads the history of the whole action (with the shared store, a listing and a read for each target's log)
and, for each target that would start, its newest run. A step that asks a person is still refused up front
with `--concurrency` above 1 on a resume, even if a manual step was done already.

#### Seeing a fleet

`runs --fleet ID` lists the runs of a fleet (the ID or its start), newest first, as `runs` does, and with
`--output json` the same objects. A fleet's ID has no time in it, so it reads every log unless
`--action`, `--target` or `--limit` narrow it. A start that is the start of several fleets lists them all and
warns. `runs show RUN` says which fleet a run was part of. A target that never started has no run: the summary
and the `fleet` event say which targets were in the fleet.

**Not yet.** `--plan`, `--revert`, `--unlock` and `--exit-code` are refused with `--targets`: a plan is for
one target's values, and the others work on one target at a time (`--target`). Undoing a whole fleet comes later.

## Ready-made steps

Some steps are the same in every process. Package `files` makes the most common file-system
ones in a line each, and package `sqlexec` the most common PostgreSQL ones:

```go
steps := []engine.Step{
	files.Dir("site-dir", site),
	files.File("maintenance-page", filepath.Join(site, "maintenance.html"), "<h1>Back soon</h1>\n"),
	files.Absent("old-cache", filepath.Join(root, "cache")),
}
```

- `files.Dir` makes sure a directory exists, with its parents. It fails if something else is
  there.
- `files.File` makes sure a file holds exactly the given content. It writes a temporary file
  and renames it into place, so the file never holds part of it. A new file gets mode 0644
  less the umask; a replaced file keeps its mode, owner and group, and when the owner can't
  be kept (the tool isn't root, and the file is another user's), the step fails and the file
  stays as it was. `.WithMode(0o600)` sets the mode exactly instead, on a new file and an
  existing one; use 0600 for anything that holds
  credentials. The content is never in a file readable by more users than the final one. Through a symbolic link, it
  replaces the file the link points to and keeps the link. Put a `files.Dir` step before it.
- `files.Absent` makes sure nothing is at a path, removing a file or a whole directory.
- In a dry run, and in a gate's plan, each says what it would change: the directory to
  create, what would be removed, or for a file a diff of its content and a change of mode.
  A file's content is shown only when the file lets everyone read it before and after, so a
  file with mode 0600, or one about to be made 0644 from 0600, shows only that it changes.
- `sqlexec.Role("readers-role", db, "readers")` makes sure a group role (one that can't log in)
  exists, and `sqlexec.Grant("grant-readers", db, "readers", user)` that a role is a member of
  another. They are ordinary `sqlexec.Step`s, built as the [SQL](#sql) section shows, and a
  dry run shows the statement each would run. A `sqlexec.Step` of your own shows its `Change`,
  if you set one; it is shown as it is, so never put a secret in it.

They use Go's `os` package rather than commands, so they need no shell and no quoting. Their
checks only read, and they are ordinary steps: they take parameters' values like any other,
and [timeouts and retries](#timeouts-and-retries). A step that needs more, such as a file built
from an earlier step's output, implements `engine.Step` itself, as `buildStep` does. Such a
step can also implement `engine.Describer`: `Describe(ctx, env) (string, error)` returns what
its `Apply` would change, one line each, and the dry run shows it under the step. Like
`Check`, it must only read, and it must not show content that may be secret: say that it
changes instead. The postgres example's `createUser` describes the user it would create and
says the password isn't shown.

## The executors

Each executor makes a step from two operations: one that checks and one that applies. All of
them take a fake for tests, in their `Exec` field.

### Shell commands

`shell.Step` runs commands as argument lists, passed straight to the operating system:
`CheckArgv` exits 0 when the step is done and non-zero when it isn't, and `ApplyArgv` makes the
change. Nothing goes through a shell unless the step asks for one. When it needs one, for `&&`,
a pipe or a redirect, call `sh -c` explicitly, and pass values as arguments rather than writing
them into the script:

```go
// archiveStep archives dir into file. The shell is explicit, for && and the
// rename, and the paths reach the script as arguments, never inside it.
func archiveStep(dir, file string) *shell.Step {
	return &shell.Step{
		StepName:  "archive",
		CheckArgv: []string{"test", "-f", file},
		ApplyArgv: []string{"sh", "-c", `tar -czf "$2.tmp" -C "$1" . && mv "$2.tmp" "$2"`, "sh", dir, file},
	}
}
```

- A check command that can't start (not found, for example) is an error, not "not done".
- Only the first 1 MiB of each of a command's stdout and stderr is kept.
- A command can start a service and leave it running, but redirect the service's output, for
  example to a log file: its pipes close when the step ends, and a process that writes to a
  closed pipe is killed.

### SQL

A `sqlstep.Step` runs a check query, done when it returns a row, and an apply statement, on
PostgreSQL with `sqlexec`, on MySQL and MariaDB with [`mysqlexec`](#mysql-and-mariadb), or on SQL
Server with [`mssqlexec`](#sql-server). Package `sqlstep` has the steps and the fake with no
database driver in it, and each executor package has its own database's driver, so a process
that uses one database never downloads the others' drivers. `sqlexec.Step`, `Query`, `Executor`
and `Fake` are the same types under their old names, so PostgreSQL code is unchanged. Never write
a value into SQL text as it is:

```go
func grantStep(db sqlexec.Executor, role, user string) *sqlexec.Step {
	return &sqlexec.Step{
		StepName: "grant-" + role,
		CheckQuery: sqlexec.Query{
			SQL: `SELECT 1 FROM pg_auth_members m
				JOIN pg_roles r ON r.oid = m.roleid
				JOIN pg_roles u ON u.oid = m.member
				WHERE r.rolname = $1 AND u.rolname = $2`,
			Args: []any{role, user},
		},
		ApplyQuery: sqlexec.Query{SQL: "GRANT " + sqlexec.Ident(role) + " TO " + sqlexec.Ident(user)},
		Exec:       db,
	}
}
```

- In queries and DML (`SELECT`, `INSERT`, `UPDATE`, `DELETE`), pass values as bind parameters:
  `$1`, `$2` and `Args`.
- Names (roles, databases, tables) can never be bound. Quote them with `sqlexec.Ident`.
- PostgreSQL doesn't take bind parameters in DDL, such as `CREATE ROLE ... PASSWORD`. Quote
  those values with `sqlexec.Literal`. For a password, store a verifier instead, with
  `sqlexec.ScramSHA256`, so the password never reaches the server's log; the PostgreSQL
  example's `createUser` does both.
- `sqlexec.Grant` builds the step above, and `sqlexec.Role` a group role's; see
  [Ready-made steps](#ready-made-steps).
- Checks run in a read-only transaction, so a check can't write data or schema. Functions with
  other side effects still run, so keep checks to plain queries.
- `sqlexec.Open(dsn)` connects on first use; open it from a step, not in `Build`. PostgreSQL
  keeps only the first 63 bytes of a name, in statements and in checks alike, so two longer
  names that start the same are one role; reject such names in `Build`, as the PostgreSQL
  example's `checkName` does.

[`examples/postgres`](../examples/postgres) is a complete tool for roles, users and extensions,
with tests against a real server.

#### MySQL and MariaDB

`mysqlexec.Open(dsn)` opens a MySQL or MariaDB server, with a DSN in the driver's form
(`user:password@tcp(host:3306)/dbname`). Its `DB` is a `sqlstep.Executor`, so the steps are
`sqlstep.Step` values, as for PostgreSQL. The driver is in `mysqlexec` alone, and a process that
imports only `mysqlexec` and `sqlstep` doesn't download the PostgreSQL driver, nor does one that
imports only `sqlexec` download this one.

```go
func databaseStep(db sqlstep.Executor, name string) *sqlstep.Step {
	return &sqlstep.Step{
		StepName:   "database-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM information_schema.schemata WHERE schema_name = ?", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE DATABASE " + mysqlexec.Ident(name)},
		Exec:       db,
	}
}
```

- Pass values as `?` and `Args`, in every statement: `CREATE USER ?@? IDENTIFIED BY ?` works.
  The driver puts each value into the statement, quoted for the connection's `sql_mode`
  (`NO_BACKSLASH_ESCAPES` and `ANSI_QUOTES` included), so there is no `Literal` to call.
  Because the values are in the statement, MySQL can quote them in an error, such as a syntax
  error near a password; so when a statement has values, a server error's message is cut at
  its first quote, keeping its number. The server's own statement logs, such as the general
  log, still hold the values.
- Quote names with `mysqlexec.Ident`, which uses backticks.
- Checks run in a read-only transaction on a read-only session. A read-only transaction alone
  isn't enough in MySQL: it commits before `CREATE TABLE` or `CREATE USER` and runs them outside.
  `SET GLOBAL`, `FLUSH` and stored procedures still run, so keep checks to plain queries. Each
  check has a connection of its own, closed afterwards, so nothing it sets on its session, such
  as `autocommit`, reaches a later statement. An apply statement that sets something on its
  session (`SET SESSION ...`) leaves it on a connection later statements may get.
- When a step's timeout or Ctrl-C ends a statement, it is stopped on the server with
  `KILL QUERY`, so a statement waiting for a lock doesn't run once it gets it. The call returns
  once the server has ended the statement, which can take a moment after the kill is sent; if
  the server hasn't ended it within 5 seconds, the error says the statement may still be
  running.
- `Open` turns the driver's `interpolateParams` on and `multiStatements` off, whatever the DSN
  says. Character sets in which quoting values isn't safe (`big5`, `cp932`, `gb18030`, `gbk`,
  `sjis`) are refused, however the session gets one: the DSN's `charset`, a parameter such as
  `character_set_client`, or `SET NAMES` in an earlier statement. Use `utf8mb4`.
- The tests run against MySQL 8.4, from the official tarball, which they download once.
  MariaDB has the same statements but isn't tested.

#### SQL Server

`mssqlexec.Open(dsn)` opens a Microsoft SQL Server, with a DSN that is a URL
(`sqlserver://user:password@host:1433?database=app`) or an ADO connection string. Its `DB` is a
`sqlstep.Executor` too, and the driver is in `mssqlexec` alone.

```go
func loginStep(db sqlstep.Executor, name, password string) (*sqlstep.Step, error) {
	pw, err := mssqlexec.Literal(password)
	if err != nil {
		return nil, err
	}
	return &sqlstep.Step{
		StepName:   "login-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM sys.server_principals WHERE name = @p1", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE LOGIN " + mssqlexec.Ident(name) + " WITH PASSWORD = " + pw},
		Exec:       db,
	}, nil
}
```

- Pass values as bind parameters, `@p1`, `@p2` and `Args`; the server gets them apart from the
  statement. Where SQL Server takes no parameters, as in `CREATE LOGIN ... WITH PASSWORD`, quote
  the value with `mssqlexec.Literal`. Quote names with `mssqlexec.Ident`, which uses brackets.
- A password with characters outside the Basic Multilingual Plane, such as emoji, can be set
  with `CREATE LOGIN`, but can't be used to log in through this driver: it sends the user name,
  password and database name with their length counted in characters, where SQL Server counts
  UTF-16 units. So `Open` refuses a connection string with such a character in one of those,
  naming the field. Other Unicode, such as `ž` or `日本`, works.
- SQL Server has no read-only transaction. A check runs in a transaction that is always rolled
  back, on a connection that is closed afterwards. That undoes what a check changes in data,
  schema, users and logins, and SQL Server refuses statements that can't run in a transaction,
  such as `CREATE DATABASE`, `BACKUP` and `RECONFIGURE`. It doesn't undo what isn't
  transactional: sequence and identity values a check uses up, or procedures with effects
  outside the database, such as `xp_cmdshell` and `sp_send_dbmail`.
- So on SQL Server a check that commits can write: SQL Server runs a batch of statements, so a
  check can `COMMIT` the transaction itself, and what it changed is then kept. zoidberg can't
  prevent that; it detects it, and the step fails with an error saying the check's changes may
  be kept, even when the check failed for another reason too.
- For a guarantee, run checks with a login that can only read, such as a member of
  `db_datareader`: open a second `DB` with it, and give the steps an executor that sends checks
  to that one, as `splitExecutor` does:

```go
type splitExecutor struct {
	checks, apply sqlstep.Executor
}

func (s splitExecutor) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	return s.checks.Exists(ctx, query, args...)
}

func (s splitExecutor) Exec(ctx context.Context, stmt string, args ...any) error {
	return s.apply.Exec(ctx, stmt, args...)
}
```

- SQL Server quotes values in some errors, bound or not (`The duplicate key value is (...)`).
  When a statement has parameters or a quote (`'`, or `"` for a string with
  `QUOTED_IDENTIFIER OFF`), a server error's message is cut at its first quote or parenthesis,
  keeping its number.
- When a step's timeout or Ctrl-C ends a statement, the driver asks the server to stop it and
  waits up to 5 seconds for the server to confirm, so a statement waiting for a lock doesn't
  run once it gets it.
- SQL Server doesn't run on macOS, so its tests run in CI, against SQL Server 2022 in a
  container; elsewhere they skip unless `ZOIDBERG_TEST_MSSQL_DSN` names a server.

### HTTP

`httpexec.Step` sends a check request and an apply request. By default a 2xx check response
means done, 404 means not done, and anything else fails the step. Give it a `Done` function
when "exists" isn't enough:

```go
// dnsStep points name at ip through a DNS provider's API. The token is a
// secret reference, resolved each time a request is sent.
func dnsStep(name, ip string) (*httpexec.Step, error) {
	body, err := json.Marshal(dnsRecord{Type: "A", Value: ip})
	if err != nil {
		return nil, err
	}
	url := "https://dns.example.com/v1/records/" + name
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DNS_TOKEN"}}
	return &httpexec.Step{
		StepName:     "dns-" + name,
		CheckRequest: httpexec.Request{URL: url, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           url,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          body,
		},
		// Done only when the record points at ip: one that exists with
		// another address still needs the PUT.
		Done: func(status int, body []byte) (bool, error) {
			if status == http.StatusNotFound {
				return false, nil
			}
			if status != http.StatusOK {
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: url, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
			}
			var rec dnsRecord
			if err := json.Unmarshal(body, &rec); err != nil {
				return false, err
			}
			return rec.Type == "A" && rec.Value == ip, nil
		},
	}, nil
}
```

- A check may only use GET or HEAD. For an API that answers a read only to POST, set
  `UnsafeCheck`; the check must still change nothing.
- Put tokens in `SecretHeaders`, never in `Header` or a URL written into the step. Header
  values and secrets never appear in errors, and response text in errors and output has the
  request's secrets replaced by `[redacted]`. For a secret in the URL, the query or the body,
  or an OAuth2 token, see [API tokens and secrets](#api-tokens-and-secrets).
- The apply fails unless the response is 2xx, and its body goes to the run's output.
- 429 Too Many Requests, and 503 Service Unavailable with `Retry-After`, fail the check or the
  apply even with a `Done`; with [retries](#timeouts-and-retries), the next attempt waits as
  long as `Retry-After` says.
- By default, redirects are followed only to the same scheme and host, and each request times
  out after 30 seconds. A step with its own `Exec` gets that executor's behaviour instead.
- Build bodies with a JSON encoder, as above, not by joining strings, so a value can't change
  the request's structure.

#### API tokens and secrets

An API that takes OAuth2's client credentials grant gives out short-lived tokens for a client
ID and secret. Set a step's `OAuth2`, and it gets a token from the token URL before its first
request and sends it as `Authorization: Bearer <token>`:

```go
// flagSteps turn feature flags on through an API that takes OAuth2 client
// credentials. The steps share one ClientCredentials, so the run asks for
// one token, and for another only when that one expires.
func flagSteps(flags ...string) []engine.Step {
	creds := &httpexec.ClientCredentials{
		TokenURL:        "https://auth.example.com/oauth2/token",
		ClientIDRef:     "env:FLAGS_CLIENT_ID",
		ClientSecretRef: "env:FLAGS_CLIENT_SECRET",
		Scopes:          []string{"flags:write"},
	}
	var steps []engine.Step
	for _, flag := range flags {
		u := "https://flags.example.com/v1/flags/" + url.PathEscape(flag)
		steps = append(steps, &httpexec.Step{
			StepName:     "enable-" + flag,
			CheckRequest: httpexec.Request{URL: u},
			Done: func(status int, body []byte) (bool, error) {
				if status != http.StatusOK {
					return false, &httpexec.StatusError{Method: http.MethodGet, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
				}
				var f struct {
					Enabled bool `json:"enabled"`
				}
				err := json.Unmarshal(body, &f)
				return f.Enabled, err
			},
			ApplyRequest: httpexec.Request{
				Method: http.MethodPatch,
				URL:    u,
				Header: map[string]string{"Content-Type": "application/json"},
				Body:   []byte(`{"enabled":true}`),
			},
			OAuth2: creds,
		})
	}
	return steps
}
```

- **One `ClientCredentials` for the steps that share an API**, as above: the run then asks
  for one token, keeps it, and asks for another when it is within 10 seconds of its
  `expires_in`. A token without `expires_in` is kept for the run. When the API answers 401
  Unauthorized, as for a revoked token, the step fails and the token is dropped: the next
  [attempt](#timeouts-and-retries), or the next step, gets a new one.
- The client ID and secret are secret references, sent as HTTP Basic authentication; set
  `CredentialsInBody` for a server that wants them in the form instead. `Scopes` are asked
  for, separated by spaces.
- A server that refuses fails the step before the API request, with what it said and nothing
  secret: `get an OAuth2 token from https://auth.example.com/oauth2/token: 401
  Unauthorized: invalid_client`.
- The token and both credentials, also as the token request's Basic header, are secrets of
  every request the step sends: `[redacted]` in errors, output, the audit log and JSON events,
  like `SecretHeaders`.
- The token request goes through the step's `Exec`, with its redirect rule and timeout, so
  tests can fake the token server too.
- A dry run asks for a token too: the checks need it to read the API. It changes nothing.

Some secrets aren't headers. A chat service's incoming webhook URL is itself the secret, and
some APIs want a key in the query or the body. Name them in `SecretRefs`, and put them in
place in `Prepare` with `r.Secret(name)` when the step runs:

```go
// announceStep posts text to a chat channel's incoming webhook. The
// webhook's URL is the secret: it comes from SecretRefs, and Prepare puts
// it in place when the step runs.
func announceStep(text string) (*httpexec.Step, error) {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, err
	}
	return &httpexec.Step{
		StepName: "announce",
		ApplyRequest: httpexec.Request{
			Method:     http.MethodPost,
			Header:     map[string]string{"Content-Type": "application/json"},
			Body:       body,
			SecretRefs: map[string]string{"webhook": "env:CHAT_WEBHOOK_URL"},
			Prepare: func(_ *engine.Env, r *httpexec.Request) error {
				r.URL = r.Secret("webhook")
				return nil
			},
		},
	}, nil
}
```

- A secret goes in through `url.Values` for a query (`url.Values{"key": {r.Secret("key")}}.Encode()`)
  and a JSON encoder for a body, as for any value, so it can't change the request's structure.
- Every value `SecretRefs` resolves is a secret of the request: in errors, the URL included,
  in output, the audit log and JSON events it shows as `[redacted]`. `announce` failing reads
  `POST [redacted]: 404 Not Found: ...`.
- Every error httpexec returns shows the request's URL without its user name and password,
  its query values and its fragment, whatever the error is: a status, the HTTP client's own
  error for a dropped connection, a refused redirect or a timeout, or an `Executor`'s error that
  quotes the URL. The query keeps its keys, as `Doc` shows it:
  `https://api.example.com/items?page=...&limit=...`. What a server echoes of the URL, as in
  `Cannot GET /items?access_token=...`, loses the password, the fragment and the query's values
  too, raw and percent-decoded, when they are four characters or longer, so `page=2` stays. A word in an
  error that equals such a value, such as `open` for `?state=open`, shows as `[redacted]` too.
  So a token httpexec doesn't know, such as one in a next link a server sent or an API key
  typed into a URL setting, doesn't reach stderr, the audit log or the run's state. A
  `StatusError`'s `URL` holds the URL in that form; `errors.As` and `errors.Is` still reach
  it and the underlying error. An error that wraps the client's deeper than its top keeps the
  original under `Unwrap`, so code that walks the chain and prints a `*url.Error`'s `URL` gets
  the whole URL. The request itself is sent with the whole URL.
- `docs` shows the reference, never the value: `secret: webhook from env:CHAT_WEBHOOK_URL`.
- `SecretRefs` without a `Prepare` to use them fail the step at its check, before it sends
  anything. So does `r.Secret` with a name `SecretRefs` doesn't have, such as a misspelling:
  `prepare the apply request: Secret("hok"): SecretRefs has no such name`.

An internal API may use a certificate from the company's own CA, and want a client
certificate (mutual TLS). That needs no setting on the step: give it a client that has them,
as its `Exec`.

```go
// internalClient is for an internal API whose server certificate comes
// from the company's own CA, and which wants a client certificate (mutual
// TLS). It is NewClient's client, keeping its timeout and redirect rule,
// with Go's default transport set up for both.
func internalClient(caFile, certFile, keyFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New(caFile + ": no certificates")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{cert}}
	client := httpexec.NewClient()
	client.Transport = transport
	return client, nil
}
```

Set the step's `Exec` to the client, for example `step.Exec, err =
internalClient("/etc/ssl/corp-ca.pem", "/etc/deploy/client.pem", "/etc/deploy/client.key")`.
Starting from `httpexec.NewClient()` keeps the 30-second timeout and the redirect rule, and
cloning Go's default transport keeps its proxy settings. Keep the key file readable only by
the user that runs the tool.

#### Using what an API returns

An API often makes up what a later request needs: a ticket's key, a job's ID. A step saves
such values from a response as [outputs](#passing-data-between-steps), and a later step
fills its request in from them when it runs. These steps open a ticket for an incident and
then assign it, at the key the tracker gave:

```go
// incidentSteps opens a ticket for an incident and then assigns it. The
// tracker makes up the ticket's key when it creates it, so the first step
// saves the key as an output and the second builds its URL from it when it
// runs.
func incidentSteps(title, assignee string) ([]engine.Step, error) {
	create, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return nil, err
	}
	assign, err := json.Marshal(map[string]string{"assignee": assignee})
	if err != nil {
		return nil, err
	}
	api := "https://tickets.example.com/v1/tickets"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:TICKETS_TOKEN"}}
	// ticketURL is the URL of the ticket open-ticket created or found.
	ticketURL := func(env *engine.Env, r *httpexec.Request) error {
		key, err := env.Output("open-ticket", "key")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(key)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName: "open-ticket",
			// Done when a ticket with this title is open already; then its
			// key comes from the search.
			CheckRequest: httpexec.Request{URL: api + "?state=open&title=" + url.QueryEscape(title), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "key", JSON: "/items/0/key"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: create},
			Outputs:      []httpexec.Output{{Key: "key", JSON: "/key"}},
		},
		&httpexec.Step{
			StepName:     "assign-ticket",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: ticketURL},
			Done: func(_ int, body []byte) (bool, error) {
				var t struct {
					Assignee string `json:"assignee"`
				}
				err := json.Unmarshal(body, &t)
				return t.Assignee == assignee, err
			},
			ApplyRequest: httpexec.Request{Method: http.MethodPatch, SecretHeaders: auth, Body: assign, Prepare: ticketURL},
		},
	}, nil
}
```

- **`Outputs`** are saved from the apply response: `JSON` is a JSON Pointer (RFC 6901) into
  the body, such as `/key` or `/data/items/0/id`, and `Header` a response header, such as
  `Location`. A string is saved as it is, a number or a boolean as its JSON text, exactly
  (`12345678901234567890` stays that). A part that isn't there fails the step with a message
  naming it, such as `output "key": the apply response: no /data/key: the object at /data
  has no member "key"`, and the step saves none of its outputs. The request succeeded, so
  the step isn't tried again even with [retries](#timeouts-and-retries): another attempt
  would open a second ticket.
- **`CheckOutputs`** are saved from the check response when the check finds the step done.
  When the ticket is open already, from an earlier run or from one that failed after opening
  it, `open-ticket` is skipped and `assign-ticket` still needs the key. Give a step that
  saves outputs a check that saves them too. A resumed run has the outputs from its state.
  A step that creates something and has `Attempts` needs such a check in any case: when an
  attempt fails after the server made the change, as on a timeout, the next attempt's check
  must find it, or the step creates it again.
- **`Prepare`** fills a request in when the step sends it: it gets a copy of the request and
  the run's `Env`, so it can read earlier steps' outputs and the parameters. Escape what you
  put in: `url.PathEscape` for a path, `url.QueryEscape` for a query, a JSON encoder for a
  body. It runs for the check too, so a dry run, or a gate's plan, before `open-ticket` has
  applied can't know the key, and shows `assign-ticket` as unknown:

  ```text
  would-apply open-ticket
  unknown     assign-ticket (prepare the check request: step "open-ticket" has not set output "key" yet)
  ```

- **Outputs are never secrets:** they are kept in the run's state as plain text. A value that
  holds a secret the request sent is refused. So is an output from a header that carries
  credentials, such as `Set-Cookie` or `Authorization`: the step fails at its check, before
  it sends anything. Nothing can tell a token in the body, such as `/access_token`, from an
  ID: never point an output at one. The apply's response body is printed with those
  secrets redacted, as before.
- `docs` lists each step's outputs, and says which URLs are filled in when the step runs.
- Member names in JSON match exactly, as `encoding/json/v2` matches them: give a struct
  field a tag, as `Done` above does, when the API's names are lower case.

#### Lists that come in pages

A check sees one response. When the API can filter, ask for the one item, as `open-ticket`
does with `?title=`, and one page decides. When it can only list, in pages, write a step that
reads them: embed the `httpexec.Step`, which keeps its apply, and give it a `Check` that
sends one check request per page through a copy of the step, so every page gets its secrets,
redaction and retry rules. These are from the guide example: a step that adds a user to a
group whose members come 100 to a page, each page naming the next.

```go
type pagedStep struct {
	*httpexec.Step
	has func(item jsontext.Value) (bool, error)
}

// maxPages stops a check whose API keeps sending a next page.
const maxPages = 1000

func (s *pagedStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	// Go's parse error quotes the whole URL, token and all: say only that
	// it doesn't parse.
	first, err := url.Parse(s.CheckRequest.URL)
	if err != nil {
		return false, errors.New("the check URL doesn't parse")
	}
	page := *s.Step // each page's request goes through a copy of the step
	here := first
	for n := 1; n <= maxPages; n++ {
		page.CheckRequest.URL = here.String()
		var next string
		page.Done = func(status int, body []byte) (bool, error) {
			if status != http.StatusOK {
				return false, fmt.Errorf("%d %s", status, http.StatusText(status))
			}
			var p struct {
				Items []jsontext.Value `json:"items"`
				Next  string           `json:"next"`
			}
			if err := json.Unmarshal(body, &p); err != nil {
				return false, fmt.Errorf("read the page: %w", err)
			}
			next = p.Next
			for _, item := range p.Items {
				if found, err := s.has(item); err != nil || found {
					return found, err
				}
			}
			return false, nil
		}
		if done, err := page.Check(ctx, env); err != nil {
			// httpexec's errors show a URL without its query values, so
			// a next link's token isn't in them. %w keeps the error's kind,
			// such as a 429's wait, for the run.
			return false, fmt.Errorf("page %d: %w", n, err)
		} else if done {
			return true, nil
		}
		if next == "" {
			return false, nil
		}
		// Every request carries the step's token: follow a next page only
		// on the server the first one came from. A relative next, such as
		// /members?page=2, is relative to the page that named it.
		u, err := url.Parse(next)
		if err != nil {
			return false, fmt.Errorf("page %d: the next link doesn't parse", n)
		}
		if here = here.ResolveReference(u); here.Scheme != first.Scheme || here.Host != first.Host {
			return false, errors.New("the next page is on another server than the first")
		}
	}
	return false, errors.New("the list has more than 1000 pages")
}
```

```go
return &pagedStep{
	Step: &httpexec.Step{
		StepName:     "member-" + user,
		CheckRequest: httpexec.Request{URL: members + "?per_page=100", SecretHeaders: auth},
		ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: members, SecretHeaders: auth, Body: body},
	},
	has: func(item jsontext.Value) (bool, error) {
		var m struct {
			User string `json:"user"`
		}
		err := json.Unmarshal(item, &m)
		return m.User == user, err
	},
}, nil
```

- **Follow a next page only on the first page's server.** The step sends its token with
  every request, and the next page's URL comes from the response. A relative URL, such as
  `/v1/groups/ops/members?page=2`, is resolved against the page that sent it. An error names
  the page by number. httpexec's errors show the URL without its query values, which an API's
  next links may use for a token, so the example adds nothing to hide one: `%w` keeps the
  error's kind, such as a 429's wait. A URL that doesn't parse is the exception: Go's parse error
  quotes the whole URL, so the example says only that it doesn't.
- **Stop after a limit,** as `maxPages` does, so an API that keeps answering with a next page
  can't keep the check going.
- Adjust the page's shape to the API, such as a cursor in the body to add to the next
  request. `Done` sees the body, not the headers: for an API that names the next page only in
  a `Link` header, send the requests in your check yourself, with `httpexec.NewClient()` and
  the token from a secret. Each page is at most 1 MiB, as for any check.
- `docs` shows the first page's request and the apply, from the embedded step.

### Other databases

A database that answers HTTP, such as Elasticsearch, OpenSearch or CouchDB, takes an
`httpexec.Step`, as any API does. Creating an index needs no `Done`: GET on an index answers
200 when it exists and 404 when it doesn't, which is what a check without one expects.

```go
func indexStep(index string, settings []byte) *httpexec.Step {
	u := "https://search.example.com:9200/" + url.PathEscape(index)
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "ApiKey ", Ref: "env:SEARCH_API_KEY"}}
	return &httpexec.Step{
		StepName:     "index-" + index,
		CheckRequest: httpexec.Request{URL: u, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           u,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          settings,
		},
	}
}
```

A CouchDB database is the same step: `PUT /<db>` and `GET /<db>`, with `Authorization: Basic`
from a secret.

Other databases have a command-line client, and a [shell step](#shell-commands) runs it.
DynamoDB's API wants every request signed with AWS's scheme; the `aws` CLI signs them with the
credentials it finds itself, from the environment, a profile or the machine's role:

```go
func tableStep(table string) *shell.Step {
	return &shell.Step{
		StepName:  "table-" + table,
		CheckArgv: []string{"aws", "dynamodb", "describe-table", "--table-name", table},
		ApplyArgv: []string{"sh", "-c", `aws dynamodb create-table --table-name "$1" \
	--attribute-definitions AttributeName=id,AttributeType=S \
	--key-schema AttributeName=id,KeyType=HASH \
	--billing-mode PAY_PER_REQUEST >/dev/null &&
aws dynamodb wait table-exists --table-name "$1"`, "sh", table},
	}
}
```

- The table name goes in as an argument, never inside the command line's text. The apply waits
  until the table is ready, so the step is done when it returns.
- A shell step's check is "not done" on any non-zero exit, so a `describe-table` that fails
  for another reason, such as no credentials, reads as not done too; the `create-table` then
  fails with the real error and the run stops. A dry run calls only the check, so it shows such
  a step as `would-apply`, and `--dry-run --exit-code` exits 5, as for a change, not 1.
- MongoDB and Redis work the same way with `mongosh` and `redis-cli`. When the client needs a
  password, use a [script step](#script-steps), which gets secrets as environment variables:
  `redis-cli` reads its password from `REDISCLI_AUTH`, and the script can pass `mongosh` a
  connection string from one. Pass values the same way, as arguments or environment variables,
  and read them in `--eval` code with `process.env`, rather than writing them into the code.
- Or use the database's Go driver in a step of your own, as the build step in
  [Steps: check, then apply](#steps-check-then-apply) is written, opening the client in the
  step rather than in `Build`.

### SSH

`sshexec.Step` runs a check command and an apply command on a remote host. SSH hands a command
to the remote user's shell as one string, so build it with `sshexec.Quote`, which quotes every
argument:

```go
func enableStep(host sshexec.Executor, unit string) *sshexec.Step {
	return &sshexec.Step{
		StepName:     "enable-" + unit,
		CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
		ApplyCommand: sshexec.Quote("sudo", "systemctl", "enable", "--now", unit),
		Exec:         host,
	}
}
```

In production, `host` is a client for one host:

```go
func webHost() *sshexec.Client {
	return &sshexec.Client{Addr: "web-1.example.com", User: "deploy", KnownHosts: "/etc/ops/known_hosts"}
}
```

- Host keys are checked against `KnownHosts` (default `~/.ssh/known_hosts`). An unknown or
  changed key is an error; zoidberg never adds or accepts a key on its own. Ship a
  `known_hosts` file with the team's hosts.
- The login uses the keys in ssh-agent first, then `KeyFile`, whose passphrase can come from
  `PassphraseRef`.
- Commands and the remote stderr appear in errors and the audit log: never put a secret in a
  command.
- The client connects on its first command and keeps the connection; a run can share one
  client across its steps for a host.

## Documenting an action

`<tool> docs` writes the tool's documentation as Markdown, from the code alone: for every
action its command line, its parameters, its examples, and its steps. Each step is listed
with why it is there, its timeout and retries, and what it does, so a colleague can follow
`DOCS.md` like the runbook it replaces. These are the deploy action's steps in
[`examples/guide/DOCS.md`](../examples/guide/DOCS.md), up to the gate:

````markdown
1. `releases-dir`

   ```
   directory: $TMPDIR/zoidberg-guide/releases
   ```

2. `build`

   ```
   writes: $TMPDIR/zoidberg-guide/releases/<version>/index.html
   output: dir, the release's directory
   ```

3. `upload`: the CDN serves the release from its upload

   ```
   check: examples/guide/steps/upload.sh check
   apply: examples/guide/steps/upload.sh apply
   secret: UPLOAD_TOKEN from env:GUIDE_UPLOAD_TOKEN
   ```
````

Where each part comes from:

- **What a step does** comes from the step, when it is an `engine.Documented`: a `Doc()
  string` method. The ready-made steps and the executors' steps are: `shell` and `sshexec`
  show their check and apply commands, and `sshexec` the host; `sqlexec` its query and
  statement, with bind parameters as `$1`; `httpexec` the method and URL of each request,
  without the URL's user, password, query values or fragment; `script` its command lines;
  `files` the path, and the mode `WithMode` sets, never the content. A step of your own can
  say what it does too, as `buildStep` does (below). A step without a `Doc` is listed by its
  name.
- **Why it is there** is a line you give any step, your own or a ready-made one, with
  `engine.Purpose(step, "...")`, as the deploy action does for `upload`. It keeps the
  step's [limits](#timeouts-and-retries), and `Limit` keeps its purpose. A manual step or a
  gate says what it is for in its `Instruction` or `Summary` instead: `Purpose` panics on
  one.
- **Secrets** show only as references: script `Secrets`, `httpexec` secret headers and an
  SSH key's `PassphraseRef`. A `Doc` must never hold a secret's value, and `Build` must not
  read one (see [Parameters](#parameters)).
- **Examples** are the action's `Examples`: each `Args` follows the action's command, and its
  `Text` says what it does. `--help` shows them too. Each flag an example names must be one
  the action takes, or the tool panics when it starts, so renaming a parameter can't leave
  an example that no longer works.
- **Paths** under the temporary directory show as `$TMPDIR`, and under your home directory
  as `~`, so `DOCS.md` is the same on every machine and doesn't name whose home it was made
  in. `/tmp` always shows as `$TMPDIR`.

`buildStep` says what it does with a `Doc` method. `docs` calls it on the steps `Build` made
from placeholder values, so it must only read the step's own fields:

```go
// Doc says what the step does, for docs.
func (s *buildStep) Doc() string {
	return "writes: " + filepath.Join(s.dir, "index.html") + "\noutput: dir, the release's directory"
}
```

`DOCS.md` opens with a table of the flags every action takes and one of the exit codes. A
tool with six actions or more also gets a table of contents.

## Testing a process

Test a process the way it runs: with `engine.Runner`, and with fakes in place of the
commands, databases, APIs and hosts. Every executor has one, and each records what it was
asked to do. A runner without `StatePath` and `AuditPath` keeps no state and writes no log:

```go
func TestGrantStep(t *testing.T) {
	db := &sqlexec.Fake{} // every check finds no row; every statement succeeds
	r := &engine.Runner{Steps: []engine.Step{grantStep(db, "readers", `ada"; DROP TABLE x; --`)}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []any{"readers", `ada"; DROP TABLE x; --`}) {
		t.Fatalf("calls: %+v", calls)
	}
	if want := `GRANT "readers" TO "ada""; DROP TABLE x; --"`; calls[1].SQL != want {
		t.Errorf("apply ran %q, want %q", calls[1].SQL, want)
	}
}
```

A fake's `Func` decides the answers, and `secret.Fake` stands in for the secret store:

```go
api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return httpexec.Response(200, `{"type":"A","value":"192.0.2.99"}`), nil // the old address
	}
	return httpexec.Response(200, ""), nil
}}
step.Exec = api
step.Secrets = secret.Fake{"env:DNS_TOKEN": "tok-dns"}
```

- `shell.Fake` answers commands, `sqlstep.Fake` queries, `httpexec.Fake` requests and
  `sshexec.Fake` remote commands. A script step takes a `shell.Fake` in its `Exec`.
- Test checks both ways: one test where the work is already done (expect no apply), and one
  where it isn't. Test a `Done` function on its own, with each response it can get, as
  `TestDNSStepDone` does.
- Steps that work on files can run for real in a temporary directory. `TestDeploy` runs the
  whole deploy, script included, and answers the gate and the manual step from a string:

```go
func deploy(t *testing.T, state, answers string, args ...string) (string, error) {
	t.Helper()
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(answers))
	root.SetArgs(append([]string{"--state-dir", state, "site", "release", "deploy"}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}
```

### Testing a whole action

Package `processtest` runs an action the way its command does, in a Go test: through the real
`cli` and `engine`, in a temporary state directory, so a failure and the `--resume` after it see
each other's state. The values are checked as on the command line (`Required`, `Type`, `Choices`,
`Validate`), a target's settings give the values of the same name (`Target` sets settings only, not a target's `confirm`
or `windows`), the tool reads no targets file of yours, and the result has the exit code a script would see. Its
messages name the action as `test process <action>`. Steps run for real, so give them fakes or a temporary directory as above, or
use `processtest.NewStep`, a step the test scripts, for what has no fake.

A first test of a new action is a few lines: build the tool from the action, run it, and say what each step
should have done. Here the action comes from a helper that gives it a temporary directory; for yours, pass the
action itself (`processtest.New(t, backupCreate())`):

```go
// siteAction is the notes action called name, working in a new temporary
// directory, which is returned too.
func siteAction(t *testing.T, name string) (cli.Action, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	for _, act := range notesSystem(dir).Resources[0].Actions {
		if act.Name == name {
			return act, dir
		}
	}
	t.Fatalf("no action %q", name)
	return cli.Action{}, ""
}

func TestPublishProcess(t *testing.T) {
	t.Setenv("DEMO_PUBLISH_OK", "1")
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("create-dir applied", "write-page applied", "publish applied")
	if _, err := os.Stat(filepath.Join(dir, "PUBLISHED")); err != nil {
		t.Error("the site wasn't published:", err)
	}

	// A second run finds everything in place.
	tool.Run(nil).AssertSteps("create-dir skipped", "write-page skipped", "publish skipped")
}
```

A failure and the `--resume` after it use the same tool, so they share its state:

```go
func TestPublishFailsThenResumes(t *testing.T) {
	act, _ := siteAction(t, "publish")
	tool := processtest.New(t, act)

	// The publish step fails until DEMO_PUBLISH_OK is set.
	res := tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertFailed("publish", "publish target unavailable")
	res.AssertSteps("create-dir applied", "write-page applied", "publish failed")

	t.Setenv("DEMO_PUBLISH_OK", "1")
	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("create-dir resumed", "write-page resumed", "publish applied")
}
```

- `processtest.New(t, action)` makes the tool. `Run(values)` runs the action, `DryRun(values)` does a
  dry run, `Resume(values)` continues the last run with those values, and `Args(values, "--reason", "CHG-1")` runs it
  with other flags of its command. `Target("prod", settings)` runs against a target.
- A manual step or gate asks, and the test answers it by step name with `Answer("confirm", true)`: yes passes
  it, and no refuses it, which stops the run, as a person's would. A step that asks and has no answer
  fails the test. `NonInteractive()` makes runs nobody can answer, which stop at the first question with exit
  code 3.
- A result says what happened: `AssertOK()`, `AssertCode(code)`, `AssertFailed(step, text)`,
  `AssertSteps("create-dir skipped", "write-page applied")` (each step's result, in order: applied,
  skipped, resumed, failed, retrying, would-apply, and so on), `AssertAsked(steps...)`. A failed
  assertion shows the steps the run took and its exit code, so the message says what happened instead.
  `Revert(values, runID)` undoes a run, with the `RunID()` of its result, and `ResumeRevert` continues it.
  `Steps()`, `Result(step)`, `StepError(step)`, `Changes(step)` and `Events` give the same to your own checks, and
  `tool.Audit()` is what the audit log holds.
- `processtest.NewStep(name)` is a scripted step: not done until applied, `Done()` makes it done already,
  `FailApply(n, err)` fails its first n applies, `FailCheck(n, err)` its first n checks, `SetDone(bool)` changes
  what the system is like between runs, and `Checks()` and `Applies()` count the calls. With `engine.Limit`,
  it tests retries:

```go
func TestRetriesAFlakyStep(t *testing.T) {
	busy := processtest.NewStep("start-job").FailApply(2, errors.New("429 Too Many Requests"))
	step := engine.Limit(busy, engine.Limits{Attempts: 3, Wait: time.Millisecond})
	tool := processtest.New(t, cli.Action{Name: "run-job", Steps: []engine.Step{step}})

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("start-job retrying", "start-job retrying", "start-job applied")
	if busy.Applies() != 3 {
		t.Errorf("the step was applied %d times, want 3", busy.Applies())
	}
}
```

[`examples/demo/process_test.go`](../examples/demo/process_test.go) tests the demo's three kinds of
action this way: a run and a second one that finds everything done, a failure and its resume, a dry run that
changes nothing, a gate and a manual step answered yes and no, and a run in a job that stops at the gate.

**Keep the docs current.** `guide docs` prints the Markdown documentation
[described above](#documenting-an-action). This is why `Build` rejects nothing (see [Parameters](#parameters)): `docs` builds each action
with placeholder values, and an action whose `Build` fails is documented without its steps.
Commit the output, and add a test that fails when it no longer matches the code:

```go
// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/guide docs > examples/guide/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
```

A tool made by `zoidberg init` comes with this test. See
[`examples/guide/DOCS.md`](../examples/guide/DOCS.md) for what `docs` writes.

## Running from CI, cron and bots

A tool runs the same without a person at the terminal, and its exit code says how the run
ended. To see the codes, build the tool rather than using `go run`:

| Code | Meaning | What to do |
|---|---|---|
| 0 | The run succeeded. | |
| 1 | A step failed or was refused. | Read the error and fix the cause, then `--resume`. |
| 2 | A wrong command line: an unknown flag, a parameter value that fails its check, or `--resume` with nothing to resume or with changed steps. | Fix the command. |
| 3 | A manual step or gate needed a person, and the run couldn't ask. | Have a person run it, or give the step a `Done`. |
| 4 | Another run of the same action, with the same parameters (`SameRun` ones aside), is in progress. | Try again later. |
| 129, 130, 143 | SIGHUP, SIGINT or SIGTERM stopped the run. | `--resume`. |

`--output json` writes the run to stdout as JSON, one event per line, and everything a person
reads to stderr. Here a CI job deploys 1.5.0 and passes the gate with `--yes`. The manual
step still needs a person, so the run stops there with code 3, and its `ask` event says what
the person has to do:

```console
$ go build -o guide ./examples/guide
$ ./guide site release deploy --version 1.5.0 --yes --output json </dev/null; echo "exit $?"
{"v":1,"event":"start","run_id":"b938e19f-447c-4243-b0a5-39f461e3ba8d","process":"c257c95194b011f0","params":{"notice":"5","version":"1.5.0"}}
{"v":1,"event":"step-start","step":"releases-dir"}
{"v":1,"event":"step","step":"releases-dir","result":"skipped"}
{"v":1,"event":"step-start","step":"build"}
{"v":1,"event":"step","step":"build","result":"applied"}
{"v":1,"event":"step-start","step":"upload"}
{"v":1,"event":"step","step":"upload","result":"applied"}
{"v":1,"event":"step-start","step":"go-live"}
{"v":1,"event":"step","step":"go-live","result":"confirmed"}
{"v":1,"event":"step-start","step":"announce"}
{"v":1,"event":"ask","step":"announce","kind":"manual","text":"Post in #releases that 1.5.0 goes live in 5 minutes."}
{"v":1,"event":"step","step":"announce","result":"failed","error":"a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)"}
{"v":1,"event":"end","result":"needs-person","exit_code":3,"error":"step \"announce\": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)"}
exit 3
```

The same run as text:

```console
$ ./guide site release deploy --version 1.5.0 --yes </dev/null; echo "exit $?"
with notice=5 version=1.5.0
skipped     releases-dir
skipped     build
skipped     upload
confirmed   go-live
failed      announce
Error: step "announce": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
exit 3
```

- Stdin that isn't a terminal already means nobody can answer; `--non-interactive` says so
  explicitly, for a job that does have a terminal.
- Pass `--yes` only from a job that is meant to go past gates unattended. It never answers
  manual steps.
- The last JSON line is always the `end` event, unless the command line couldn't be parsed.
  The [README](../README.md#automation) lists every event and field.
- A run started with `nohup`, or in the background of a script, keeps the signals it was
  started with ignored, so it isn't stopped when the session ends.

### Checking for drift

Someone edits a server by hand, a file is deleted, a role is dropped: the system no longer
is what the process leaves. `--dry-run --exit-code` finds that without changing anything: it
exits 0 when no step would change anything, 5 when one would, and 1 when a check fails, as
any run does. After the 1.4.0 deploy above, nothing has drifted. The gate still would ask,
since a gate asks on every run, but that isn't a change, and neither is a manual step that
would ask. Then a release directory is deleted:

```console
$ ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-skip  build
would-skip  upload
would-ask   go-live
would-skip  announce
would-skip  make-current
exit 0
$ rm -r "$TMPDIR/zoidberg-guide/releases/1.4.0"
$ ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-apply build
would-skip  upload
would-ask   go-live
would-skip  announce
unknown     make-current (step "build" has not set output "dir" yet)
2 steps would change something
exit 5
```

An `unknown` step counts as a change: it can't be known not to be one. A check that can't run
is a failure, not drift:

```console
$ GUIDE_UPLOAD_TOKEN= ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-apply build
failed      upload
Error: step "upload": check: env:GUIDE_UPLOAD_TOKEN: the secret is empty
exit 1
```

A cron job or a scheduled CI job can then tell the three apart:

```sh
./guide site release deploy --version 1.4.0 --dry-run --exit-code > drift.log 2>&1
case $? in
0) ;;
5) mail -s "deploy 1.4.0 drifted" ops@example.com < drift.log ;;
*) mail -s "drift check failed" ops@example.com < drift.log ;;
esac
```

With `--output json`, the `end` event's `result` is `would-change` and its `exit_code` 5, and
each `would-apply` step event carries `changes`.

#### Every action at once

With more than one action, or more than one target, scripting a dry run for each is a chore.
`./guide check` runs the checks of every action, changes nothing, asks nothing, and says which
actions are in place, which would change and which steps, and which couldn't be checked. An
action's values come from the target, as a run would get them, so a tool with many actions
gives its targets the settings they need. `deploy` needs `--version`, which no flag can give
a check, so without a target it is reported as not checked. That isn't a failure of the
action, so beside actions that were checked it leaves the exit code alone; but a check that
verified nothing exits 6, so a job can't pass on it. With a
targets file that gives the `prod` target `{"settings": {"version": "1.4.0"}}`, the same
check, before 1.4.0 was deployed:

```console
$ ./guide check; echo "exit $?"
site release deploy  not checked: needs --version
1 action: 0 in place, 0 would change, 0 couldn't be checked, 1 not checked
nothing was checked: every action needs a value; give --target, or set a default target in the targets file
exit 6
$ ./guide check --target prod; echo "exit $?"
on target prod
site release deploy  would change: releases-dir, build, upload, make-current (a person would do go-live, announce)
1 action: 0 in place, 1 would change, 0 couldn't be checked, 0 not checked
1 action would change something
exit 5
```

The exit code is the one `--dry-run --exit-code` gives, with one more: 0 when everything is in
place, 5 when anything would change, 6 when an action couldn't be checked, such as a host that
is down or a secret that isn't set, or one whose run is in progress, or when nothing was
checked at all. Its error is listed with
the action and the others are still checked; 6 wins over 5 because the report is incomplete.
`--action "site release"` checks only that system, resource or action, and `--output json`
writes one object per action, with `status` `in-place`, `would-change`, `could-not-check` or
`not-checked`, and for the steps that would change or ask, `steps`. A check keeps no record:
no state, no audit log, so `runs` doesn't list it, and its checks hold no lock, so it doesn't
wait for a deploy. To see whether a run holds an action's lock it takes a shared lock for an
instant, which another check doesn't conflict with; a run that starts then waits a few
milliseconds for it. A step with `Limits.Poll` that isn't done counts as in place, as in
`--dry-run`: it would wait, which changes nothing. The cron job above becomes
`./guide check --target prod`.

### Many items

An action works on one thing per run: one release, one user, one host. For many, run the tool
once per item from a script. Each run keeps its own state and lock, so a failure on one item
doesn't hold up the others, and its exit code says how that item went.
[`examples/guide/drift-each.sh`](../examples/guide/drift-each.sh) checks several releases for
drift this way:

```sh
#!/bin/sh
# Checks each release named on the command line for drift: one run of the
# tool per release. The runs' JSON events go to drift.json, each run's
# start event naming its release, and what the tool says to a person to
# drift.log. Exits 1 if any release would change or its check failed,
# and 2 when no release is named.
set -u
if [ $# -eq 0 ]; then
	echo "usage: $0 release..." >&2
	exit 2
fi
: >drift.json
: >drift.log
status=0
for release in "$@"; do
	./guide site release deploy --version "$release" --dry-run --exit-code --output json \
		>>drift.json 2>>drift.log </dev/null
	code=$?
	case $code in
	0) printf '%s: as deployed\n' "$release" ;;
	5) printf '%s: would change\n' "$release"; status=1 ;;
	*) printf '%s: failed with exit code %s, see drift.log\n' "$release" "$code"; status=1 ;;
	esac
done
exit $status
```

With 1.4.0 deployed:

```console
$ examples/guide/drift-each.sh 1.4.0 1.5.0 ../1.4; echo "exit $?"
1.4.0: as deployed
1.5.0: would change
../1.4: failed with exit code 2, see drift.log
exit 1
```

- Pass each item as one argument, quoted (`"$release"`), never pasted into a command line, so
  an item can't become a flag or a second command; the tool checks its value, as it refused
  `../1.4` here.
- Name output files after the run, not the item: an item such as `../1.4` isn't a safe file
  name. Each run's `start` event has its `params`, so one file of JSON lines says which run is
  which. An item the tool refuses, as `../1.4` here, starts no run: `drift.json` gets only an
  `end` event with `result` `usage`, whose `error` quotes the item but which has no `params`,
  so match it by its error, or by the script's own line.
- Print items with `printf '%s'`, not `echo`, which some shells let turn a backslash in an item
  into a line break.
- Runs with different parameters don't share a lock, so a script may run them side by side.
  Two runs that apply with the same parameters do, and the second exits 4; a dry run takes no
  lock.
- To apply rather than check, drop `--dry-run --exit-code`: a run that fails exits 1 and keeps
  its state, so the next run of that item, with `--resume`, carries on where it stopped. Pass
  `--yes` only if the script is meant to go past gates.

## Run history

Every run of every action is in its audit log, and `runs` lists them, newest first. Here are
two failed deploys, each started with a `--reason`: a run that failed at `upload` and was
resumed with the token and `--yes`, and a deploy of 1.3.9 (your login appears where these show
`you`):

```console
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
2026-11-22 19:39:20  site release deploy  -       failed at announce  you   d2e68430  notice=5 version=1.4.0  CHG-1234 release 1.4.0
$ go run ./examples/guide runs show d2e68430
run      d2e68430-b18a-4eb1-938d-ed6d7c50db72
action   site release deploy
values   notice=5 version=1.4.0
started  2026-11-22 19:39:20 by you
reason   CHG-1234 release 1.4.0
result   failed at announce
steps:
  19:39:20  started     by you: CHG-1234 release 1.4.0
  19:39:20  applied     releases-dir
  19:39:20  applied     build
  19:39:20  failed      upload: env:GUIDE_UPLOAD_TOKEN: the variable is not set
  19:39:20  ended       failed
  19:39:21  resumed     by you: CHG-1234 with the token
  19:39:21  resumed     releases-dir
  19:39:21  resumed     build
  19:39:21  applied     upload
  19:39:21  confirmed   go-live (--yes, you)
  19:39:21  failed      announce: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
  19:39:21  ended       failed
continue it with: guide site release deploy --notice=5 --version=1.4.0 --resume
```

- **`runs`** shows when each run started, the action, the target, the result and the step it
  failed at, who started it, the start of its ID, its values and its first `--reason`.
  `--action` keeps the runs of one action, or of all actions under a system or resource
  (`--action "site release"`); `--target` and `--result` (`ok`, `failed` or `unfinished`)
  filter too, and `--limit` (20 by default, 0 for all) caps the list.
- **`runs show RUN`** takes an ID, or enough of its start to name one run. It shows each
  invocation's start (who started it, and why), every step's result with its error and who
  answered, and how each invocation ended. When the run's state still holds it, it ends with
  the command that continues it: the run's values as flags, except those its target sets,
  and the `--state-dir` and `--config` that `runs` was given.
- **A run is `unfinished`** when its last invocation started and wrote no end: it is still
  running, or it was killed. Runs from before the audit log had start and end lines list with
  the user blank, and with no result unless a step failed.
- **`runs show RUN --output markdown`** (or `md`) writes the run as a Markdown change record
  for a ticket, a wiki or a postmortem. It has the action and target, who started the run and
  why (`--reason`), when it started and ended (in UTC), its result, the run's ID and the
  fingerprint of its steps, and the values. Each step is a row: its result in words (`done`,
  `already done`, `done in an earlier attempt`, `failed`, `refused`, `confirmed`), how long it
  took, and who confirmed a manual step or gate. A resumed run has a section for each attempt,
  with who started or resumed it and when, and the errors are listed at the end. For a change
  ticket, run `./guide runs show d2e68430 --output markdown` after the deploy and paste the
  output. The audit log has no step outputs, so the record has none, and a dry run writes no
  audit log, so it has no record. What came from the log is shown, not interpreted: names,
  values and errors are code spans, the rest is escaped, and invisible characters are escapes,
  so a step name or an error can't add a heading, a link or a table cell. The README shows a
  record.
- **Both take `--output json`**: `runs` writes one object per run, `runs show` the run with its
  audit lines. A line in an audit log that isn't an audit record, or a log that can't be read,
  is skipped with a warning on stderr, and the rest still list.

They read the audit logs and state files and nothing else, so they show only what the audit
log holds: parameter values and secret references. An error or value there can hold a remote server's text;
both print its control characters as escapes such as `\x1b`, so it can't move the cursor,
change colours or retitle the terminal. So are the characters that print as nothing or change
how the text around them reads: the zero-width and bidirectional controls such as `\u200b` and
`\u202e`, the other Unicode format characters, and the line and paragraph separators. A manual
step's instruction, a gate's plan and the text of `docs` are printed the same way, so text
copied from a runbook can't hide anything. The zero-width joiner and non-joiner (`\u200d`,
`\u200c`) stay, since emoji sequences and Persian and Indic scripts need them. `--output json` keeps the text exact.

### Removing old runs

Audit logs and state grow with every run. `runs clean` removes old runs, their audit lines and
their state: `--older-than 90d` (or a duration such as `12h`) removes the runs that ended longer
ago than that, and `--keep 50` keeps the newest 50 and removes the rest. Given both, a run goes
only when it is old and not among the newest. `--action` and `--target` pick the runs it looks
at, as for `runs`, and `--keep` counts only those. `--dry-run` lists what would go and changes
nothing. Here, with the two failed deploys above, keeping the newer one:

```console
$ go run ./examples/guide runs clean --keep 1 --dry-run
would remove 0 runs
kept 1 run that --resume can continue; --include-resumable removes them too
$ go run ./examples/guide runs clean --keep 1 --include-resumable
STARTED              ACTION               TARGET  RESULT              RUN
2026-11-22 19:39:20  site release deploy  -       failed at announce  d2e68430
removed 1 run
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
```

- **A run `--resume` can continue stays**, and so does its state, unless `--include-resumable`
  is given: above, the 1.4.0 deploy could still be resumed.
- **An action that is running is left alone.** `runs clean` takes the lock a run holds, one run
  directory at a time, and skips a directory whose lock a run holds, with a warning. A run
  started in the moment its directory is being cleaned fails at once with exit code 4, as when
  another run is in progress, and changes nothing; start it again. When `runs clean` is
  scheduled next to scheduled runs, run it when they don't, or have the runs retry on exit
  code 4.
- **The audit log stays whole.** A run only appends to its log, and only while holding its
  lock. `runs clean` holds the same lock while it writes a new log without the removed runs'
  lines and renames it over the old one, so no line a run writes is lost, and a reader sees the
  old log or the new one, never part of each. The new log keeps the old one's owner, group and
  mode, so the runs can go on writing it; a clean that can't give it them (run by another user,
  not root) leaves that log alone. A line that isn't an audit record stays. A directory left with no runs
  is removed.
- **A directory it can't clean** is reported with a warning, the others are still cleaned, and
  `runs clean` exits with code 1. Two cleans at once each leave the other's directories alone,
  as they would a running action's, and between them remove everything.

## Sharing state between machines

By default each machine keeps its own state, locks and history (`--state-dir`). A team that runs
the same tool from several machines can keep them in one S3 bucket instead (AWS S3, or a
server that speaks its API, such as MinIO or Cloudflare R2). Then, across machines:

- the lock is shared: two people can't run the same action against the same target at once;
- `runs`, `runs show`, `runs report` and the change records show everyone's runs, and a run
  that someone started can be continued with `--resume` by someone else, recorded as theirs;
- an approved plan is applied once whichever machine applies it, and `--revert` sees a later run
  from any machine that changed what it would undo.

### Turn it on

The tool is built with the store, which keeps the AWS SDK out of tools that don't use it: its
main package imports it, for its effect only: the line `import _ "github.com/TheLoomLabs/zoidberg/s3store"`.

The team's targets file says where the bucket is. It is shared with the team already, so keep
it in the repository; it holds no credential.

```json
{
  "state": {
    "s3": {
      "bucket": "acme-ops-state",
      "prefix": "pgops",
      "region": "eu-west-1"
    }
  },
  "targets": {"prod": {"require_reason": true}}
}
```

| Setting | |
|---|---|
| `bucket` | The bucket (required). |
| `prefix` | A folder in it, so several tools or teams can share a bucket (no `..` in it). |
| `region` | The bucket's region, when the AWS settings on the machine don't say. |
| `endpoint` | The URL of a server that isn't AWS, such as `https://<account>.r2.cloudflarestorage.com` or `http://minio.internal:9000`. |
| `path_style` | `true` for servers that want the bucket in the path (MinIO and most others). |

Credentials come from the AWS SDK's own chain on each machine: `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` in the environment, a profile (`AWS_PROFILE`), SSO, or an instance or
task role. They can't be in the targets file, and a setting that isn't in the table is refused.
`--state-dir`, when given, means a directory again, whatever the file says, and the tool warns
on stderr that it is not using the team's history; without a `state` section nothing changes. A tool built without the store that finds `state.s3` in its file says so
and doesn't run, rather than keep a separate history without telling anyone. A targets file that
can't be read at all stops `runs`, `runs clean`, `runs report`, `check` and the actions for the
same reason.

### The bucket

Make it private, with Block Public Access on and default encryption (SSE-S3, or SSE-KMS with a
key your team's role may use). Give the team's role a policy for the prefix and nothing else:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
      "Resource": "arn:aws:s3:::acme-ops-state/pgops/*"
    },
    {
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::acme-ops-state",
      "Condition": {"StringLike": {"s3:prefix": ["pgops/*", "pgops"]}}
    }
  ]
}
```

The tool checks, when it first needs the store, that it can list the prefix, which needs `s3:ListBucket`. The
locks use conditional writes (`If-None-Match` and `If-Match` on a `PutObject`, and `If-Match` on
a `DeleteObject`), which need no permission beyond these.

**What is stored there**, under `<prefix>/<system>/<resource>/<action>/[target-<name>/…]/`:

- `lock`: who holds the lock (their login name and host name, from the machine they run on),
  since when, and a counter the holder bumps as it renews.
- `state.json`: a line naming the lease that wrote it, then the run's state, which is what
  `--resume` continues. **It holds the saved outputs of the steps that have run**, unredacted,
  exactly as the local `state.json` does, until the run finishes (a finished run's outputs are
  removed). A step that passes a value to a later step with an output puts that value in the
  bucket. Keep secrets out of outputs, as the guide says elsewhere, and keep the bucket
  private and encrypted: whoever can read the prefix can read them.
- `audit/yyyy/mm/dd/…jsonl`: the audit lines, one object for each time a run was started,
  resumed, or refused. The lines are the redacted text the local audit log holds, nothing more:
  secret references, never the values, and an error with a secret's text in it is cut as it is
  locally.

Nothing is copied from a machine's local history, and nothing writes to it while the store is
on. The runs already in a state directory stay where they are; `--state-dir` shows them. Finish
what is running before you switch, so nothing is half done in a place the team can't see.

### How the lock works, and what it doesn't promise

The lock is a lease on the `lock` object, made with a conditional write that only one of any
number of runs can win. Its holder renews it every 30 seconds. With the defaults:

- A holder that has not **renewed for a minute stops**: its run ends with exit code 4 and
  "the lock was lost", the step in progress is cancelled, no state it writes after that lands (its
  audit lines still do, so the history says what it was doing), and `--undo-on-failure` does not run. `--resume` continues the run.
- Another run may **take the lock over** only when it is more than **two and a half minutes**
  old, by the bucket server's own clock (not the clocks of the machines, which may be wrong
  by any amount). So a holder has stopped at least a minute and a half before anyone else
  starts.
- A holder that was only slow, or whose laptop slept, and wakes up after another run took the
  lock, finds that its writes are refused: the state is written only on the version the holder
  last saw, and whoever takes a lock writes the state again under its own name first. A laptop
  that sleeps for more than the minute ends its run, as a holder that lost its network does.

**When the store stops answering**, a run ends a few seconds after it has to: the lock is lost
after a minute without a renewal, as above; the history lines still to be written, and the release of the lock, then
share three seconds, not a minute each, and the tool says on stderr which lines couldn't be
written (`runs` then lists the run as `unfinished`, or `failed` without its end); Ctrl-C ends
the tool within about three seconds whatever the store does, writing what it can in that time.
That holds for a tool that gets the signal: one started with SIGINT ignored, as a shell does
for a background job (`tool &`) and `nohup` does for hangups, ignores Ctrl-C and ends as it
would without it. A store that
accepts the connection and never answers is said at the first request: "the store didn't answer
within 30s".

**What is not promised.** A step that doesn't watch its context (a Go step written without
one) goes on running after its run has been told to stop, until it returns; the shell, HTTP
and SQL steps stop. A process a step started that outlives it keeps running. The one-minute
margin is measured by the holder's own clocks, so a holder that is frozen without its clocks
(some virtual machine pauses) learns it has lost the lock when it is running again, not
before, and the state write that follows is refused. Servers other than AWS differ in how they
treat conditional writes: this tool was tested against versitygw, which answers them as AWS
documents; AWS itself, Cloudflare R2 and MinIO have not been tried. If one of them ignored
`If-Match` on a delete, a lock that was let go would wait out the lease instead of freeing
at once; if one ignored it on a write, the lock would not hold. Try your own server with two
machines before you rely on it.

### Breaking a lock

A run that crashed leaves its lock until the lease runs out (two and a half minutes), and
that is usually all there is to do. When you know the holder is gone and can't wait,
`--unlock` on the action breaks the lock now: give the action's command with the same target
and values, and `--unlock --reason "CHG-1240 the deploy host was rebuilt"`. It says
`unlocked <action> on <target>: it was held by <who>, since <time>`.

It needs `--reason`, starts no run, is checked by the target's `rules` as a run of that action
is (see [Who may change what](#who-may-change-what)), and is written to the history as a run
of its own with the result `unlocked`, so `runs` shows who broke whose lock and why. The
holder, if it wasn't dead, is cut off at once: its next write is refused and its run ends as
above. A directory that nobody has locked says so and writes nothing. A local state directory
has no lock to break and says that.

### History, cleaning and cost

`runs` reads the newest day's objects first and stops when it has enough, so it stays quick on a
long history, which `--limit 0` of course reads in full. `runs clean` works as it does locally,
through the store, one action at a time under its lock. A bucket **lifecycle rule** can expire
old `audit/` objects too, but keep it well past the longest plan you allow (`plan_expires_after`
is at most 90 days): a plan's "applied once" is remembered by the history, and a plan applied
whose record had expired could be applied again.

A run costs a handful of requests. For a run of N steps that takes T seconds, about 2N+6
writes (the lock, the state before and after each step, the audit lines) and one more every 30
seconds, with two or three reads. A ten-step run of five minutes is about 36 writes: at S3
Standard's list price in us-east-1 at the time of writing, $0.005 per thousand, that is less than
a fiftieth of a cent, and storage is a few kilobytes a run. `runs` is a few list requests and
the objects it shows. Prices differ by provider and region: check yours.

## Checklist

Before a process goes into use:

- [ ] Every check changes nothing, and reports done only when the whole effect is in place.
- [ ] Every apply that can fail halfway builds its result somewhere else and moves it into
      place last.
- [ ] A check that finds its step done sets the step's outputs.
- [ ] Parameters declare what they take, with `Type`, `Choices` and `Validate`; checks that
      need the outside world are a first step. `Build` only puts the steps together: it
      rejects nothing and has no side effects.
- [ ] No secret is in code, `Config`, a parameter, an output or a command line: only
      references, resolved in steps.
- [ ] Values reach SQL as bind parameters or through `Ident` and `Literal`, remote commands
      through `Quote`, and request bodies through an encoder.
- [ ] Every manual step has a `Done`, if there is any way to check the work.
- [ ] A step that can hang, such as one over the network, has a `Timeout`; one that a blip can
      fail has a few `Attempts`, and a check that sees its whole effect.
- [ ] Anything that changes production is behind a gate, or a target with `"confirm": true`.
- [ ] What differs between environments, such as hosts and secret references, comes from
      targets, not from flags typed each time.
- [ ] `Version` changed if steps kept their names but changed what they do.
- [ ] Tests run each step's check both ways, with fakes or in a temporary directory.
- [ ] Steps of your own say what they do with a `Doc`, a step whose reason isn't obvious
      has a `Purpose`, and actions have `Examples`.
- [ ] `DOCS.md` is regenerated, and its test passes.
- [ ] `--dry-run` was run against the real target, and the plan is what you expect.
