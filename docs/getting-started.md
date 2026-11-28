# Getting started

This page is the tour that used to be in the README: starting a tool, then writing a process. The [guides](README.md#guides) go deeper.

## Start a new tool

`zoidberg init` creates a project for a new tool, and `zoidberg new` adds an action to it,
either a stub or, from a runbook you already have, [one manual step per runbook
step](#start-from-a-runbook).
To try changes to zoidberg itself, install the command from a clone and build new projects
against that clone with `--replace`. It writes the clone's absolute path into the project's
`go.mod`, so that `go.mod` is for local testing, not for sharing:

```sh
git clone https://github.com/TheLoomLabs/zoidberg.git
cd zoidberg && go install ./cmd/zoidberg && cd ..
```

Create a tool called `ops`, next to the clone:

```console
$ zoidberg init ops --replace ./zoidberg
created ops
next: cd ops && go mod tidy
then add an action: zoidberg new <system> <resource> <action>
$ cd ops
$ go mod tidy
```

The module path defaults to the tool's name. Some names can't be one: those that mean
something else to the go command (`all`, `cmd`, `main`, `std`, `tool` and `work`), and those
of standard library packages, such as `log` or `time`, which `init` asks the go command for.
`init` refuses them; give a path with `--module` instead. A module path typed where the tool's
name goes is refused with that command:

```console
$ zoidberg init example.com/ops
Error: tool name "example.com/ops": use lower-case letters, digits and single hyphens, starting with a letter; the tool's name is one word, and a module path goes after --module: zoidberg init ops --module example.com/ops
```

For the reserved names:

```console
$ zoidberg init tool --replace ./zoidberg
Error: module path "tool" is a name the go command reserves (see go help packages), so go build and go test would refuse it; give a module path, such as --module example.com/tool
$ zoidberg init tool --module example.com/tool --replace ./zoidberg
created tool
next: cd tool && go mod tidy
then add an action: zoidberg new <system> <resource> <action>
$ zoidberg init log --replace ./zoidberg
Error: module path "log" is a standard library package, so go build would find two packages log and refuse both; give a module path, such as --module example.com/log
```

Add an action. Each action gets its own file with a stub whose one step fails until you
replace it, so an unfinished process can't succeed by accident:

```console
$ zoidberg new app backup run
created app_backup_run_action.go and updated registry.go
next: write its steps, then update the docs: go run . docs > DOCS.md
$ go run . app backup run --dry-run
would-apply todo
$ go run . app backup run
failed      todo
Error: step "todo": apply: app backup run is not implemented yet
exit status 1
```

The project has:

- `main.go`, which is yours: it holds the descriptions of systems and resources, and
  zoidberg never edits it;
- one `<system>_<resource>_<action>_action.go` per action, where you write its steps;
- `registry.go`, which `zoidberg new` regenerates from the `// zoidberg:action` lines in the
  action files. Don't edit it: to remove an action, delete its file and its line in
  `registry.go`. If an action's file exists but the registry lacks it, running the same
  `zoidberg new` again registers it;
- `todo.go`, the failing stand-in step;
- `--version`, which every tool has: the tag of a release build, the version `go install` was
  given, the version Go made from the commit when it was built in a git checkout, or
  `(development build)` for a plain `go build` with none of those;
- `DOCS.md` and a test that fails when it no longer matches the code. After adding or
  changing actions, regenerate it with `go run . docs > DOCS.md`.
- GitHub Actions workflows and a release setup like zoidberg's own.
  `.github/workflows/ci.yml` runs `go vet` and the tests on every push to `main` and every
  pull request. `.github/workflows/release.yml` tests a pushed tag such as `v1.0.0` and
  publishes a GitHub release with GoReleaser: `.goreleaser.yaml` builds the tool for Linux
  and macOS, amd64 and arm64, with `checksums.txt`, and makes its `--version` print the tag.
  They pin their actions and GoReleaser as zoidberg's own workflows do. If you ship the
  tool another way, delete `release.yml` and `.goreleaser.yaml`.

zoidberg is a private module, so the workflows need a token to fetch it. In the tool's
GitHub repository, add a secret named `ZOIDBERG_READ_TOKEN` (Settings, Secrets and
variables, Actions) holding a fine-grained personal access token with TheLoomLabs as its
resource owner, access to the `TheLoomLabs/zoidberg` repository only, and one permission:
Contents, read-only. Each workflow's first step gives git that token for zoidberg's
repository alone and sets `GOPRIVATE`; without the secret, it stops there and says which
secret to add. A fine-grained token expires: once it has, CI fails at `go vet` with a git
error instead, so note when to renew it. Pull requests from forks get no secrets and can't
fetch zoidberg; Dependabot's get only Dependabot secrets, so if you use Dependabot, add the
same secret there too. Publishing the release uses the default `GITHUB_TOKEN`, as before. If
zoidberg becomes public, the secret isn't needed: delete the step "Access to the private
zoidberg module" from both workflows. On your own machine, set `GOPRIVATE` as in
[Install](../README.md#install); git fetches with your own GitHub access.

To release, push a tag: `git tag v1.0.0 && git push origin v1.0.0`. A project made before
`init` wrote the release setup gets it with `zoidberg release-setup`, which leaves the
project's own CI alone and replaces no file:

```console
$ zoidberg release-setup
created .goreleaser.yaml and .github/workflows/release.yml
next: commit them, then release with: git tag v1.0.0 && git push origin v1.0.0
```

With the command installed as in [Install](../README.md#install), `zoidberg init ops` without
`--replace` makes a project you can share: its `go.mod` requires the zoidberg version you
installed.

### Start from a runbook

You don't have to write the first steps. Most teams already have a runbook, in Markdown or
exported to it from a wiki. `zoidberg new` with `--from` makes the action from it, with one
manual step for each step of the runbook, each showing the runbook's text. On the first day the
team has a tool that walks someone through the runbook, records who confirmed each step,
continues after an interruption and keeps an audit log. Then you replace the manual steps with
automated ones, one at a time.

A runbook, `restore-orders.md`:

````markdown
# Restore the orders database

Use this when the primary is lost.

1. **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).
2. Stop the writers:

   ```sh
   systemctl stop orders-api
   ```

   Wait for the queue to drain.
3. Restore the latest snapshot with `pg_restore`.
   - check the `--jobs` flag
4. Confirm the row count looks right.
````

```console
$ zoidberg new db orders restore --from restore-orders.md
created db_orders_restore_action.go with 4 manual steps from restore-orders.md and updated registry.go
next: check the instructions for anything that must not be committed, then update the docs: go run . docs > DOCS.md
$ go run . db orders restore
asking      page-the-on-call
    Use this when the primary is lost.

    **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).
Type yes when this is done; anything else stops the run: yes
confirmed   page-the-on-call
asking      stop-the-writers
    Stop the writers:

    ```sh
    systemctl stop orders-api
    ```

    Wait for the queue to drain.
Type yes when this is done; anything else stops the run: yes
confirmed   stop-the-writers
asking      restore-the-latest-snapshot
    Restore the latest snapshot with `pg_restore`.
    - check the `--jobs` flag
Type yes when this is done; anything else stops the run: no
refused     restore-the-latest-snapshot
Error: step "restore-the-latest-snapshot": ask: not confirmed
$ go run . db orders restore --resume
resumed     page-the-on-call
resumed     stop-the-writers
asking      restore-the-latest-snapshot
    Restore the latest snapshot with `pg_restore`.
    - check the `--jobs` flag
Type yes when this is done; anything else stops the run: yes
confirmed   restore-the-latest-snapshot
asking      confirm-the-row-count
    Confirm the row count looks right.
Type yes when this is done; anything else stops the run: yes
confirmed   confirm-the-row-count
```

The generated file is plain, gofmt'd Go. Each step is an `engine.Manual` with a comment saying
which line of the runbook it came from, so you can turn it into a real step in place. Nothing
in the runbook is run or evaluated; its text is only copied into the instructions.

The steps come from these rules:

- **A numbered list.** Every numbered item (`1.` or `1)`) that isn't indented under another
  item is a step, in order, even when the list is split by headings. Its instruction is the
  item's text up to the next numbered item or heading: nested lists, paragraphs and code
  blocks are part of it, as written. This is the rule that fits how runbooks are written: each step is one thing to do.
- **Headings, when there is no numbered list.** The steps are the top-level headings: the
  shallowest level the runbook uses, except that level 1 is for titles and sections such as an
  appendix when there are level 2 headings (the steps are then the level 2 ones), and the next
  level down when a single title stands above all
  the others. A step is the heading's text and what is under it, down to the next heading of
  that level.
- Lines inside fenced code blocks are never read as items or headings.
- **Nothing is left out.** Text that no step holds goes into a step: an introduction, or a
  heading with the warning under it, in front of the next step's instruction, and text after
  the last step, such as a `## Rollback` section, at the end of the last step's. The operator
  sees it when they reach that step. Only the first heading isn't repeated, since it is the
  action's description.

Step names are short and unique, and follow the text, not the number: the first four words
of the step in lower case with hyphens (`stop-the-writers`), then `-2`, `-3` for a name that
repeats. Words are letters and digits of any alphabet, so `Déployer la base` is
`déployer-la-base`. A step with no words, such as one that is only a code block, is called
`step-3` for its position. Adding a step above doesn't
rename the others, except the steps named by position, which renumber; changing a step's
words does rename it. Give those steps words of your own in the action's file. The
action's `--help` text is the runbook's first heading.

Some shapes don't split the way you'd expect. A front matter block (`---`) goes into the first
step. Setext headings (`Title` over `====`), tables, HTML and an item written `1.` then a tab
aren't read as steps, so a runbook made only of them is refused: turn its steps into a numbered
list or `##` headings first. A runbook whose steps are level 1 headings, with a level 2 heading
under one of them, is split at the level 2 headings: use one heading level for the steps.

A runbook with nothing to split into steps, an empty one, one that isn't UTF-8 text or has a
NUL byte, one over 1 MiB or with more than 500 steps, is refused with a message, and nothing
is written. The instructions are the runbook's own words and end up in the Go source, in
`DOCS.md` and in the `ask` events a run emits, so read them before you commit: a runbook may hold a
password or a token.

## Write your own process

[Writing processes](writing-processes.md) is the full guide: the check and apply contract,
parameters, outputs, manual steps, scripts, secrets, each executor and other databases,
testing, and running from CI and over many items, with a worked example. This section is the short version.

A tool is a Go `main` package that registers systems, resources and actions and hands them to
`cli.New`. This one becomes `ops app backup create` (the same code
is in [`examples/readme`](../examples/readme/main.go)):

```go
package main

import (
	"os"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func main() {
	const dir = "/var/backups/app"
	archive := dir + "/data.tar.gz"

	app := cli.System{
		Name:   "app",
		Short:  "The application server",
		Config: map[string]string{"backup_dir": dir},
		Resources: []cli.Resource{{
			Name:  "backup",
			Short: "Backups of the app's data",
			Actions: []cli.Action{{
				Name:  "create",
				Short: "Archive the data directory",
				Steps: []engine.Step{
					files.Dir("backup-dir", dir),
					&shell.Step{
						StepName:  "archive",
						CheckArgv: []string{"test", "-f", archive},
						// Write to a temporary file and rename it only on success,
						// so a failed tar never leaves a file the check accepts.
						ApplyArgv: []string{"sh", "-c",
							`tar -czf "$1.tmp" -C /srv/app data && mv "$1.tmp" "$1"`,
							"sh", archive},
					},
				},
			}},
		}},
	}

	os.Exit(cli.ExitCode(cli.New("ops", app).Execute()))
}
```

A check must only report done when the step's result is complete. If an apply can fail
halfway, as `tar` can, make it build the result somewhere else and move it into place last;
otherwise the next run sees the partial result and skips the step.

Step names must be unique within an action, because `--resume` finds steps by name.
`files.Dir` above is one of the [ready-made steps](guides/ready-made-steps.md#ready-made-steps).
For a step that neither they nor the executors cover, implement `engine.Step` directly:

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
`engine.Env`.

Tests can set a `shell.Step`'s `Exec` field to `&shell.Fake{}` to record commands instead
of running them.

### Passing data between steps

A step saves an output with `env.SetOutput(key, value)`, and a later step reads it with
`env.Output(step, key)`. The demo's `notes site archive` copies the page to a file named by a
hash of its content and outputs its path. The end of its `Apply`:

```go
if err := os.Rename(path+".tmp", path); err != nil {
	return err
}
env.SetOutput("path", path)
return nil
```

`link-latest` reads it, from the step named in `from` (`archive`), and writes it into `LATEST`:

```go
func (s *latestStep) Apply(_ context.Context, env *engine.Env) error {
	path, err := env.Output(s.from, "path")
	if err != nil {
		return err
	}
	return os.WriteFile(s.file, []byte(path+"\n"), 0o644)
}
```

- Outputs are saved in the state file after each step, so `--resume` has the outputs of the
  steps it skips.
- A run that isn't resumed skips a done step after its `Check`, so a `Check` that reports
  done should set the step's outputs from what is already there. The archive step's `Check`
  does: it sets `path` when the copy exists.
- Reading an output that isn't set fails the step with an error naming the step and the key.
- A dry run has only the outputs that checks set. A step whose check needs an output that
  only an apply would set shows as `unknown`:

  ```console
  $ go run ./examples/demo notes site archive --dry-run
  would-apply archive
  unknown     link-latest (step "archive" has not set output "path" yet)
  $ go run ./examples/demo notes site archive
  applied     archive
  applied     link-latest
  $ go run ./examples/demo notes site archive
  skipped     archive
  skipped     link-latest
  ```

- Outputs carry IDs, names, paths and secret references, never secret values: the state file
  is plain text. Output a reference such as `keychain:service/account` and resolve it in the
  step that needs the secret.
- Only a resume needs the outputs, so a run that finishes removes them from the state file.
  Keep them small (IDs and paths, not file contents): the state is rewritten after every step.
  Any string round-trips, including file names that aren't valid UTF-8.

The state and every audit line also record the process's fingerprint: a hash of the step
names in order and the action's `Version`, if set. `--resume` refuses to continue a run that
a different fingerprint started, unless given `--allow-changed`, since the completed steps it
skips may no longer be the ones that ran. Change `Version` when steps keep their names but
change what they do.

### Script steps

`script.Step` runs a script that you already have, given its path. From
[`examples/script`](../examples/script/main.go):

```go
&script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"API_TOKEN": "env:GREET_TOKEN"},
},
```

The contract:

- `<script> check` exits 0 when the step is done and 1 when it isn't; any other exit is an
  error. `<script> apply` exits 0 on success; any other exit is an error. `Args` go between
  the path and the word, as in `Path: "python3", Args: []string{"rotate.py"}`.
- The script gets the tool's environment, without any `ZOIDBERG_` variables it inherited, plus
  these:

  | Variable | Value |
  |---|---|
  | `ZOIDBERG_PARAM_<NAME>` | each of the action's parameters |
  | `ZOIDBERG_OUTPUT_<STEP>_<KEY>` | each output earlier steps set |
  | `ZOIDBERG_OUTPUT_FILE` | a file to write this step's outputs to |
  | each name in `Secrets` | the secret its reference resolves to |

  Names are upper-cased, with any character other than letters, digits and `_` replaced by
  `_`: the output `id` of the step `create-db` is `ZOIDBERG_OUTPUT_CREATE_DB_ID`. Two names that
  end up the same are an error.
- To set outputs, write `KEY=VALUE` lines to `$ZOIDBERG_OUTPUT_FILE`, in `check` (when it
  exits 0 or 1) or `apply`. A value runs to the end of its line. A check that says done should
  write the outputs too, as any check should. An output that contains one of the step's
  secrets, a NUL byte, or more than 64 KiB is refused: later scripts get each output as an
  environment variable, and Linux limits one to 128 KiB. Every earlier output goes to every
  later script step, so keep them few and small.
- Secrets reach the script only through its environment, never its command line, which other
  users of the machine can see. Once it exits, its stdout goes to the tool's stdout (stderr with
  `--output json`) and its stderr to the tool's stderr, with its secrets replaced by `[redacted]`, and so do errors.
- Cancelling works as for shell commands. A Ctrl-C typed in the terminal reaches the script
  and the commands it runs. A SIGINT, SIGTERM or SIGHUP sent only to the tool, or the step's
  timeout, stops the script and everything it started that is still running under it,
  background processes (`cmd &`) included, except processes it can't signal, such as what
  `sudo` runs, and ones that left its process tree, such as a daemon. Scripts stay in the
  tool's process group so that `sudo` or `ssh` in them can still ask for a password on the
  terminal.
- Only the first 1 MiB of a script's stdout and of its stderr is kept and shown, followed by
  `[output cut at 1 MiB]` when it reached the limit.

[`examples/script`](../examples/script) sends a greeting with two scripts: `write-greeting.sh`
outputs the file it wrote, and `upload.sh` reads that output and an API token:

```console
$ export GREET_TOKEN=tok-123
$ go run ./examples/script files greeting send --name ada
with name=ada
wrote /tmp/zoidberg-script-demo/ada.txt
applied     write-greeting
uploading /tmp/zoidberg-script-demo/ada.txt with token [redacted]
applied     upload
$ go run ./examples/script files greeting send --name ada
with name=ada
skipped     write-greeting
skipped     upload
```

### Manual steps and confirmations

Not every step can be automated today. Write those as `engine.Manual`: the run prints the
instruction and waits for the operator to type `yes`. Replace them with real steps one at a
time. An `engine.Gate` asks before the steps after it run, so a run that changes production is
never one keystroke away. From [`examples/guide`](../examples/guide/main.go), a gate before a
release goes live, and a manual step whose `Done` skips the question once the release is
current:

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

- A gate shows its `Summary`, or when that's empty, the plan of the steps up to the next gate,
  from their checks, as `--dry-run` shows it.
- Any answer but `yes` (or `y`) stops the run as a failure; `--resume` comes back to the same
  step. Anything typed before the question appears is discarded, so a `yes` typed while an
  earlier step ran can't answer it. A resumed run doesn't ask again for gates and manual steps it already got past. A
  manual step whose `Done` reports done is skipped without asking.
- The question, the instruction and the plan go to stderr; stdout gets only the step results.
  So `ops db restart > run.log` still shows the operator what they are confirming.
- `--yes` passes every gate without asking. It doesn't answer manual steps: those always need
  a person, or a `Done` that passes.
- `--dry-run` never asks; it prints `would-ask` and the instruction.
- When stdin isn't a terminal (a pipe, a file, a cron job), or with `--non-interactive`, a gate
  without `--yes` and a manual step without a passing `Done` fail at once with a message saying
  so, and the tool exits with code 3; the run never waits.
- The audit log records each answer with the OS user who gave it, `"kind"` as `manual` or
  `gate`, and `"yes":true` when `--yes` passed a gate. It doesn't record what was typed.
  [`runs report`](#which-manual-step-to-automate-next) ranks the manual steps by the time spent.
- `docs` lists manual steps and gates with their text, so `DOCS.md` reads as the runbook.

### Which manual step to automate next

Once a runbook is a process, the audit log knows which steps still wait for a person, how
often they run and how long people take. `<tool> runs report` ranks the manual steps of all
actions by the time spent on them, over the last 30 days unless you say otherwise, so you
automate the one that costs the most first:

```console
$ ops runs report
ACTION             STEP                         RUNS  TOTAL    TYPICAL  LONGEST  CONFIRMED BY
db orders restore  restore-the-latest-snapshot  9     4h20m0s  30m0s    40m0s    ana (5), ben (2), carl (2)
db orders restore  stop-the-writers             9     34m0s    3m40s    5m0s     ana (5), ben (2), carl (2)
db orders restore  confirm-the-row-count        9     18m0s    2m0s     3m0s     carl (9)
db orders restore  page-the-on-call             9     15m0s    1m40s    2m20s    ana (5), ben (2), carl (2)
```

- A step's time is how long after the audit line before it, the previous step's result or the
  run's start, the operator confirmed it. A resumed run starts with a line of its own, so the
  pause between an interruption and the resume isn't counted. A person who leaves the prompt
  open is: the total includes such a wait, and the typical time, the median, doesn't. Rows are
  ranked by total time, then by how often the step was confirmed.
- A row is a step of an action: its runs, how many times it was confirmed, the total, typical
  and longest time, and who confirmed it and how often. A step is in the window when its
  confirmation is: `--since` and `--until` take a date (`2026-10-01`), an RFC 3339 time, or how
  long ago (`30d`, `2w`, `36h`); `--since all` reads the whole history. A start given as how long ago counts back from
  `--until`, so `--until 2026-10-01` alone reports the 30 days before it. `--action`, `--target`
  and `--limit` work as in `runs`.
- Only steps that asked a person count: a manual step confirmed, not one whose `Done` said it
  was done, one that was refused, or a gate. Steps you have automated since stop appearing
  once the window has passed them.
- `--output json` writes one object per step: `action`, `step`, `runs`, `confirmed`,
  `total_seconds`, `typical_seconds`, `longest_seconds`, `users` (each with `user` and `count`),
  `first` and `last`.
- Audit lines record whether a step was a manual step or a gate (`"kind"`) from this release on.
  In older lines a gate is told apart only by `"yes":true`; the others are read as manual steps,
  so a gate you answered at the prompt can be among them. The report says so on stderr, and
  marks those rows `assumed_manual` in JSON. A run from before audit logs had start lines has no
  line to time its first step from, so that step counts as taking no time.
- The window rests on the clock, as `runs` does: lines written after the clock was set back
  are placed by their time, so a window can miss runs written then; `--since all` finds them.
- It reads the audit logs as `runs` does, from the end of each log, and stops at the first run
  from before the window, so a long history costs only the window.

### Parameters

An action that needs input declares `Params` and builds its steps from the values in
`Build`, instead of setting `Steps`. Each parameter becomes a flag, so this action runs as
`ops app tenant add --name acme`:

```go
var tenantAdd = cli.Action{
	Name:  "add",
	Short: "Create a tenant's data directory",
	Params: []cli.Param{
		{Name: "name", Usage: "tenant name", Required: true, Validate: func(n string) error {
			if n == "." || n == ".." || strings.Contains(n, "/") {
				return fmt.Errorf("%q is not a tenant name: it would leave the root", n)
			}
			return nil
		}},
		{Name: "root", Usage: "directory that holds tenants", Default: "/srv/app/tenants"},
		{Name: "quota", Usage: "disk quota in GiB", Type: cli.Int, Default: "10"},
		{Name: "tier", Usage: "service tier", Choices: []string{"free", "pro"}, Default: "free"},
	},
	Build: func(v cli.Values) ([]engine.Step, error) {
		dir := filepath.Join(v["root"], v["name"])
		return []engine.Step{files.Dir("tenant-dir", dir)}, nil
	},
}
```

Before `Build` runs, the cli checks every value: a missing required one, a value that isn't
its `Type` (`cli.Int`, `cli.Bool`; the default is any text), one that isn't among its
`Choices`, or one its `Validate` function refuses. A bad value stops the run with a message
naming the flag and exit code 2, before any step is checked, such as
`--name: "../etc" is not a tenant name: it would leave the root`. `--help` and `docs` show
each parameter's type, choices and default.

`Build` still gets every value as a string; `v.Int("quota")` and `v.Bool(name)` convert them.
An error from `Build` also stops the run. Every run prints the values it uses (`with name=acme root=/srv/app/tenants`), and
each set of values has its own state, lock and `--resume`: runs for two tenants can go at
the same time, and resuming one doesn't touch the other. The values are recorded in every
audit line and end up in shell history, so don't pass secrets as parameters.

Values are used exactly as given: `--root /srv/x` and `--root /srv/x/` are different sets,
with separate state and locks. Every parameter counts, so a resume must repeat the values
of the run that failed. `Build` gets a copy of the values, so changing them there doesn't
change which set a run belongs to.

`Build` must not have side effects. `docs` calls it with placeholder values to list an
action's steps, so connecting, reading files or running commands belongs in the steps. Nor
should it read a secret: `docs` shows what `Build` put in the steps, so a secret it read on
the machine that writes `DOCS.md` would end up in the file. Pass a reference to the step, as
`script.Step`'s `Secrets` and `httpexec`'s `SecretHeaders` take, and resolve it there.

### HTTP steps

An `httpexec.Step` calls an API: its check request decides whether the change is done, and
its apply request makes it. This one creates a DNS record unless it exists, with a token
read from the Keychain when the step runs:

```go
auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "keychain:dns-api/ops"}}
record := "https://dns.example.com/v1/zones/example.com/records/www"

steps := []engine.Step{
	&httpexec.Step{
		StepName:     "create-www-record",
		CheckRequest: httpexec.Request{URL: record, SecretHeaders: auth}, // 200: done, 404: not yet
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           record,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          []byte(`{"type":"A","value":"203.0.113.10"}`),
		},
	},
}
```

Set `Done` to decide from the status and body instead, for example to wait for a field to
read `"ready"`. Each request times out after 30 seconds, and cancelling the run aborts it.
Redirects are followed only to the same scheme and host, at most 9 as in Go's default
client; a redirect anywhere else, even from `http` to `https` on the same host, is an error,
so headers such as an API key never reach another host. Use the final URL instead. That rule
is in the default client: a step with its own `Exec` follows whatever that executor does.

A failed request's error has the status and the start of the body, and an apply prints the
response body. In both, every secret the request sent is replaced by `[redacted]`, also in its
common escaped forms (JSON, Go-quoted, URL-escaped), and terminal control characters other than newline and
tab are removed. For retries, give the step [limits](guides/timeouts-and-retries.md#timeouts-and-retries).

A step can save parts of a response as outputs, by a JSON Pointer into the body or by
header, and a later step can build its URL, headers and body from them with `Prepare` when it
runs, so "create a ticket, then assign it" needs no Go step of your own. See
[Using what an API returns](guides/http.md#using-what-an-api-returns).

For an API that takes OAuth2's client credentials, set the step's `OAuth2`: it gets a token
with a client ID and secret from secret references, keeps it for the run, and gets a new one
when it expires or the API refuses it. A secret that isn't a header, such as a webhook URL, a
key in the query or a token in the body, comes from `SecretRefs` and goes in place in
`Prepare`. Every such secret is `[redacted]` in errors, the URL included, output, the audit log
and JSON events. Every error shows a request's URL without its user information, query values
and fragment, and what a server echoes of them, so a token the step doesn't know, such as one
in a next link, isn't shown either. That holds for httpexec's own errors, the HTTP client's and
an `Executor`'s error that quotes the URL; `Unwrap` keeps the original error. A word in an error that equals a query value of four characters or more shows as
`[redacted]` too. A custom CA or a client certificate needs no setting: give the step a client
that has them. See [API tokens and
secrets](guides/http.md#api-tokens-and-secrets).

The guide also shows a check that reads [a list that comes in
pages](guides/http.md#lists-that-come-in-pages), databases that answer HTTP or have a
command-line client, such as OpenSearch, DynamoDB, MongoDB and Redis ([Other
databases](guides/sql.md#other-databases)), and a script that runs a tool once per
item ([Many items](guides/ci-cron-and-bots.md#many-items)).

### SSH steps

An `sshexec.Step` runs commands on a remote host. Like `shell.Step`, a check that exits 0
means done:

```go
web1 := &sshexec.Client{
	Addr:          "web1.example.com",
	User:          "ops",
	KeyFile:       "/home/ops/.ssh/id_ed25519",
	PassphraseRef: "keychain:ssh/id_ed25519",
}
unit := "nginx.service"

steps := []engine.Step{
	&sshexec.Step{
		StepName:     "enable-nginx",
		CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
		ApplyCommand: sshexec.Quote("sudo", "-n", "systemctl", "enable", "--now", unit),
		Exec:         web1,
	},
}
```

SSH runs a command as one string, through the remote user's shell, so build every command
with `sshexec.Quote`: it quotes each argument, and a value such as a file name can't run as
shell code. The host key must already be in `~/.ssh/known_hosts` (or the file named by
`KnownHosts`); an unknown or changed key is an error, and zoidberg never adds one. The login
offers the keys in ssh-agent (`SSH_AUTH_SOCK`) first, then `KeyFile`, so a key file still
works when the agent holds other keys (unless it holds more keys than the server allows
attempts: OpenSSH allows 6). An encrypted key's passphrase is read from `PassphraseRef` only when the server
accepts that key. A client connects on its first command and reuses the connection; `DialTimeout` (15 seconds by default) bounds connecting and the
handshake. Cancelling the run closes the session, which stops the command on OpenSSH servers,
and also gives up on a connection that stopped answering. A non-zero exit gives an
`*sshexec.ExitError` with the remote stderr. Run keeps the first 1 MiB of each of stdout and
stderr. The command and the remote stderr appear in errors and in the audit log, so don't put
secrets in commands. Not supported yet: copying files (SFTP), jump hosts, and reading
`~/.ssh/config`.
