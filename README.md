# zoidberg

Process as Code for Go. Some operational processes are too odd for infrastructure as code
and too rare for anyone to remember the runbook. zoidberg turns them into a CLI shaped
`<tool> {system} {resource} {action}`, so the code is the process and its documentation.
Each action is an ordered list of steps that check before they change anything, so a run is
safe to repeat, and a failed run can continue where it stopped.

The idea comes from Maximos Nikiforakis's post
[Process as Code](https://maximosnikiforakis.gr/posts/process-as-code.html).

## Features

- **Check before apply.** Every step has a `Check` and an `Apply`. A step whose check says
  it's already done is skipped, so re-running a process is safe.
- **`--dry-run` (or `--explain`).** Runs each step's check only and prints what would run or
  be skipped, and what each step that can say so would change: a diff of a file, a directory
  to create, the SQL a role or grant would run. A file's content is shown only when everyone
  can read the file, so a credential never appears. It never applies a step and writes no
  state or audit log. Note that the check commands themselves do run, so keep them
  read-only. With `--exit-code` it exits 5 when anything would change, so cron or CI can
  tell when a system has drifted from what the process leaves.
  `<tool> check` does this for every action at once; see Automation.
- **`--resume`.** Progress is saved to a state file after every step. After a failure,
  `--resume` skips the steps the failed run completed and carries on from the step that
  failed. Without `--resume`, a run starts fresh and checks every step again. If the action's
  steps changed since the run started, `--resume` refuses unless given `--allow-changed`.
- **Outputs between steps.** A step can save named outputs, such as an ID it created, for
  later steps to read. They are kept with the run's state, so `--resume` still has them.
- **Manual steps and confirmations.** `engine.Manual` prints an instruction and waits for the
  operator to type yes, so a runbook can become a process before every step is automated.
  `engine.Gate` shows what is about to happen and asks before going on. `--yes` passes gates,
  never manual steps. Without a terminal to ask on, both fail at once instead of waiting.
- **Timeouts and retries.** `engine.Limit` gives any step a timeout, which stops what the
  step was running, and retries with growing waits, or as long as a server's `Retry-After`
  says. Before each retry the step's check runs again, so an apply that failed but made its
  change isn't repeated. A step can also wait for a job to finish, checking until it says
  done, up to a deadline. See [the guide](docs/writing-processes.md#timeouts-and-retries).
- **Automation.** `--output json` writes the run to stdout as JSON events, one per line, and
  the exit code says how it ended: a failed step, a wrong command line, a step that needed a
  person, or another run holding the lock. `--non-interactive` never asks. See
  [Automation](#automation).
- **Run history.** `<tool> runs` lists recent runs, newest first: when each started, the
  action, target, result and failed step, who started it and why (`--reason`), its ID and its
  values, with filters for the action, target and result. `<tool> runs show RUN` shows one
  run's steps and, when it can be continued, the command that resumes it; with
  `--output markdown` it writes the run as a change record for a ticket (see [Automation](#automation)). Both read the audit
  logs, and both take `--output json`. `<tool> runs clean` removes old runs, by age
  (`--older-than 90d`) or by keeping the newest (`--keep 50`), with a dry run; it keeps the
  runs `--resume` can continue and leaves an action that is running alone.
  `<tool> runs report` ranks the manual steps by the time people spent on them, to show which
  one to [automate next](#which-manual-step-to-automate-next).
- **Run locking.** A second run of the same action while one is in progress fails at once
  with a clear message instead of interleaving with the first.
- **Shared state.** A team can keep the state, locks and run history in one S3 bucket (AWS S3,
  MinIO, Cloudflare R2) by importing `s3store` in the tool and naming the bucket in the
  targets file. Then two operators can't run the same action on the same target at once, `runs`
  and the change records show everyone's runs, a run someone started can be resumed by someone
  else (recorded as theirs), an approved plan is applied once from any machine, and
  `<tool> ... --unlock --reason "..."` breaks the lock of a holder that is gone, recorded in
  the history. The lock is a lease that a run that stops renewing loses within a minute. The
  bucket must be private and encrypted, since saved step outputs are stored in it. See
  [Sharing state between machines](docs/writing-processes.md#sharing-state-between-machines).
- **Audit log.** Every step outcome is appended to a JSON Lines file with the time, run ID,
  step name, result and error, between a line for the run's start, with who started it, and
  one for its end, with how it ended. A run only ever appends to the file; `runs clean`
  removes old runs from it while holding the run's lock.
- **Ready-made steps.** `files.Dir`, `files.File` and `files.Absent` make sure a directory
  exists, a file holds given content (written atomically, keeping its owner and group, with an
  optional mode such as 0600) or nothing is at a path, in one line each; `sqlexec.Role` and
  `sqlexec.Grant` do the same for PostgreSQL group roles and memberships. See
  [the guide](docs/writing-processes.md#ready-made-steps).
- **Shell executor.** `shell.Step` builds a step from a check command and an apply command.
  Commands are argument lists passed straight to the OS; nothing goes through a shell
  unless a step asks for one explicitly with `sh -c`. A check that exits 0 means done; a
  non-zero exit means not done.
- **Parameters.** An action can declare parameters, which become flags on its command, and
  build its steps from their values. Each set of values gets its own state and lock.
- **Targets.** `--target prod` runs an action against a named environment from the tool's
  targets file, `~/.config/<tool>/targets.json`. A target's settings and secret references
  give the action's parameters their values, so one file says what "prod" means. A target
  can ask before every run, need a `--reason` such as a change ticket, tell a webhook
  when each run starts and ends, allow runs only in maintenance windows, need an approved
  plan, and say who may run, approve and override a window (`rules`); each target keeps its own state and lock. `--targets 'web-*' --concurrency 4` runs one action on many
  targets, each its own run, and ends with a summary of how each ended; `--canary` and `--max-failures` make a rollout safe, and `--resume --fleet` finishes one that stopped; an `inventories` command in the targets file lists targets from a cloud API, a CMDB or a script (only the settings it names: policy stays in the file). See the
  [PostgreSQL example](#example-postgresql) and [the
  guide](docs/writing-processes.md#reasons-and-webhooks).
- **Script steps.** `script.Step` turns any executable that answers `check` and `apply` into a
  step, so existing Bash, Python or PowerShell scripts keep working. Parameters, earlier steps'
  outputs and secrets reach the script as environment variables, and its output is redacted.
- **SQL executor.** `sqlstep.Step` builds a step from a check query (done when it returns a
  row) and an apply statement; `sqlexec` runs it on PostgreSQL through `database/sql` and pgx
  (`sqlexec.Step` is the same type). In queries,
  values go as bind parameters. PostgreSQL doesn't take bind parameters in DDL such as
  `CREATE ROLE ... PASSWORD`, so quote those values with `sqlexec.Literal`; quote
  identifiers such as role names with `sqlexec.Ident`. Checks run in a read-only
  transaction, so they can't write data or schema. `mysqlexec` runs the same steps on MySQL
  and MariaDB, with `?` values in every statement and `mysqlexec.Ident` for names, and
  `mssqlexec` on SQL Server, where a check runs in a transaction that is always rolled back.
  Each driver is downloaded only by processes that import its package: a MySQL or SQL Server
  tool that builds its steps with `sqlstep` neither compiles nor downloads pgx.
- **HTTP executor.** `httpexec.Step` builds a step from a check request (by default done on
  2xx, not done on 404) and an apply request (fails unless 2xx). Checks may only use GET or
  HEAD unless a step says otherwise. Headers can come from secret references, and neither
  header values nor secrets appear in errors. A step can get an OAuth2 token with client
  credentials, and put secrets in the URL, the query or the body, as for a webhook URL that is
  itself the secret. A step can save what the API returns, such as a created ticket's key, as
  outputs, and a later step can build its requests from them.
- **SSH executor.** `sshexec.Step` runs a check command and an apply command on a remote host
  over SSH, with host keys checked against `known_hosts`, and ssh-agent or a key file for the
  login. `sshexec.Quote` quotes arguments for the remote shell.
- **`config show`.** Every system gets a built-in `<system> config show` that prints its
  non-secret configuration and the targets.
- **Tests for a process.** Package `processtest` runs an action in a Go test the way its command
  runs it, in a temporary state directory, with no real database, host or API: a run, a dry run or a `--resume`;
  manual steps and gates answered by name, yes or no; steps scripted to fail a number of times (for retries); and
  asserts on each step's result, the exit code and the audit log, with messages that say what the run did instead.
  See [the guide](docs/writing-processes.md#testing-a-whole-action) and
  [`examples/demo/process_test.go`](examples/demo/process_test.go).
- **Generated docs.** `<tool> docs` prints Markdown documentation for the whole tool that
  reads like the runbook: every action's command line, parameters and examples, and each
  step with why it is there, its timeout and retries, and what it does: the commands, the
  SQL, the request, the path, and the secret references it uses, never their values. It is
  taken from the code and never from config, so it is the same on every machine.
  `<tool> docs --check DOCS.md` fails when a committed copy is out of date, so a test can
  keep it current. See [`examples/postgres/DOCS.md`](examples/postgres/DOCS.md) and
  [the guide](docs/writing-processes.md#documenting-an-action).
- **Secret references.** `secret.Local` resolves `env:NAME`, `keychain:service/account`
  (macOS Keychain), `op://vault/item/field` (1Password CLI) and `vault:mount/path#field`
  (HashiCorp Vault CLI) to the secret they name. Resolve them in a step's `Check` or `Apply`, so
  `docs`, `--help` and `config show` never prompt for Keychain, 1Password or Vault access, and
  keep the value out of errors, output and state.

State and the audit log live in `<state-dir>/<system>/<resource>/<action>/` as `state.json`
and `audit.jsonl`. The state directory defaults to `$XDG_STATE_HOME/<tool>`, or
`~/.local/state/<tool>` when `XDG_STATE_HOME` is unset. The `--state-dir` flag overrides it. With a `state` section in the targets file the tool keeps all of
this in the bucket instead (the Shared state feature above); `--state-dir` then means a directory again.
An action with parameters keeps each set of values in its own subdirectory of that, named by
a hash of the values; its `state.json` records the values. A run against a target keeps its
state under `target-<name>/` in the action's directory.

## Quick start

You need Go 1.27.4 or later and a Unix-like OS (Linux or macOS).

```sh
git clone https://github.com/TheLoomLabs/zoidberg.git
cd zoidberg
```

The repository includes a small demo tool. `demo notes site publish` creates a directory,
writes a page into it and publishes it. The publish step fails unless `DEMO_PUBLISH_OK` is
set, so you can see a failure and a resume. The demo works in `zoidberg-demo` under your
temporary directory, so the paths you see may differ from the ones below.

See its configuration:

```console
$ go run ./examples/demo notes config show
dir=/tmp/zoidberg-demo
```

Preview the run. It shows what each step would change, and changes nothing:

```console
$ go run ./examples/demo notes site publish --dry-run
would-apply create-dir
    create directory /tmp/zoidberg-demo
would-apply write-page
    create /tmp/zoidberg-demo/index.html (1 line)
    @@ -0,0 +1,1 @@
    +<h1>notes</h1>
would-apply publish
```

Run it. The first two steps succeed and the publish step fails:

```console
$ go run ./examples/demo notes site publish
applied     create-dir
applied     write-page
failed      publish
Error: step "publish": apply: sh -c [ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1" sh /tmp/zoidberg-demo/PUBLISHED: exit status 1: publish target unavailable (set DEMO_PUBLISH_OK=1)
exit status 1
```

Fix the cause and resume. The completed steps aren't run again:

```console
$ DEMO_PUBLISH_OK=1 go run ./examples/demo notes site publish --resume
resumed     create-dir
resumed     write-page
applied     publish
```

Run it again. Every check now says done, so nothing changes:

```console
$ go run ./examples/demo notes site publish
skipped     create-dir
skipped     write-page
skipped     publish
```

The audit log of all three runs is in
`${XDG_STATE_HOME:-$HOME/.local/state}/demo/notes/site/publish/audit.jsonl`.

Take the site down again with `demo notes site unpublish`. It asks before changing anything,
showing the plan of its steps, and one step is done by hand: it waits until you say it's done.
Any answer but `yes` stops the run, and `--resume` asks again:

```console
$ go run ./examples/demo notes site unpublish
asking      confirm
    would-ask   tell-readers
    would-apply unpublish
        remove file /tmp/zoidberg-demo/PUBLISHED (0 bytes)
    would-apply delete-dir
        remove directory /tmp/zoidberg-demo and the 2 entries in it
Proceed? Type yes to go on; anything else stops the run: yes
confirmed   confirm
asking      tell-readers
    Post a notice that the notes site is going away.
    Link to the archive at https://example.com/notes-archive.
Type yes when this is done; anything else stops the run: yes
confirmed   tell-readers
applied     unpublish
applied     delete-dir
```

That deletes the `zoidberg-demo` directory too, so `publish` starts over from the beginning.

## Install

zoidberg runs on Linux and macOS, on amd64 and arm64; other systems aren't supported. The
`zoidberg` command starts new tools. While the repository is private, every way of
installing it needs your GitHub access, and Go needs to know the module is private. This adds
it to your `GOPRIVATE` and keeps what is already there:

```sh
go env -w GOPRIVATE="$(go env GOPRIVATE),github.com/TheLoomLabs/*"
```

Install it with Go:

```sh
go install github.com/TheLoomLabs/zoidberg/cmd/zoidberg@latest
```

Or, once a release exists, download the archive for your OS and architecture (Linux or
macOS, amd64 or arm64) from the repository's Releases page, check it against
`checksums.txt`, and put the `zoidberg` binary on your `PATH`. With the GitHub CLI:

```sh
gh release download --repo TheLoomLabs/zoidberg --pattern '*_darwin_arm64.tar.gz' --pattern checksums.txt
shasum -a 256 --ignore-missing -c checksums.txt
tar -xzf zoidberg_*_darwin_arm64.tar.gz zoidberg
```

`zoidberg --version` prints the installed version, and `zoidberg init` requires that version
in the projects it creates. Before moving a tool to a newer release, read
[Upgrading](docs/upgrading.md): what each release breaks or needs.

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
[Install](#install); git fetches with your own GitHub access.

To release, push a tag: `git tag v1.0.0 && git push origin v1.0.0`. A project made before
`init` wrote the release setup gets it with `zoidberg release-setup`, which leaves the
project's own CI alone and replaces no file:

```console
$ zoidberg release-setup
created .goreleaser.yaml and .github/workflows/release.yml
next: commit them, then release with: git tag v1.0.0 && git push origin v1.0.0
```

With the command installed as in [Install](#install), `zoidberg init ops` without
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

[Writing processes](docs/writing-processes.md) is the full guide: the check and apply contract,
parameters, outputs, manual steps, scripts, secrets, each executor and other databases,
testing, and running from CI and over many items, with a worked example. This section is the short version.

A tool is a Go `main` package that registers systems, resources and actions and hands them to
`cli.New`. This one becomes `ops app backup create` (the same code
is in [`examples/readme`](examples/readme/main.go)):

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
`files.Dir` above is one of the [ready-made steps](docs/writing-processes.md#ready-made-steps).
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
[`examples/script`](examples/script/main.go):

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

[`examples/script`](examples/script) sends a greeting with two scripts: `write-greeting.sh`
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
never one keystroke away. From [`examples/guide`](examples/guide/main.go), a gate before a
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
tab are removed. For retries, give the step [limits](docs/writing-processes.md#timeouts-and-retries).

A step can save parts of a response as outputs, by a JSON Pointer into the body or by
header, and a later step can build its URL, headers and body from them with `Prepare` when it
runs, so "create a ticket, then assign it" needs no Go step of your own. See
[Using what an API returns](docs/writing-processes.md#using-what-an-api-returns).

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
secrets](docs/writing-processes.md#api-tokens-and-secrets).

The guide also shows a check that reads [a list that comes in
pages](docs/writing-processes.md#lists-that-come-in-pages), databases that answer HTTP or have a
command-line client, such as OpenSearch, DynamoDB, MongoDB and Redis ([Other
databases](docs/writing-processes.md#other-databases)), and a script that runs a tool once per
item ([Many items](docs/writing-processes.md#many-items)).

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

## Automation

Every tool runs the same from CI, cron or a chat bot as from a terminal. Three things make
that work:

- **Exit codes.** Pass the error from `Execute` to `cli.ExitCode`, as the `main.go` that `zoidberg init`
  writes does:
  `os.Exit(cli.ExitCode(root.Execute()))`. A script can then tell the outcomes apart:

  | Code | Meaning |
  |---|---|
  | 0 | The run succeeded, or a dry run, `--help` or `docs` printed what was asked. |
  | 1 | A step failed or was refused, or the run couldn't keep its state. `--resume` continues it. `docs --check` also exits 1 when the file is out of date. |
  | 2 | A wrong command line: an unknown flag or command, a missing parameter, `--resume` with nothing to resume or with steps that changed. |
  | 3 | A manual step or gate needed a person, and the run couldn't ask. |
  | 4 | Another run of the same action is in progress. |
  | 5 | A dry run with `--exit-code`, or `check`, found a step that would change something. A gate or manual step that would ask doesn't count. |
  | 6 | `check` couldn't check an action (a check failed, or a run of it is in progress), or checked none. |
  | 7 | The target's maintenance window is closed, and `--outside-window` wasn't given. |
  | 8 | A plan can't be used: it isn't approved, has expired, was applied, was edited or is out of date; or the target needs a plan. |
  | 9 | The target's rules don't let this user do it: run, resume, apply, revert, run outside the window, or approve a plan. |
  | 129 | SIGHUP stopped the run, as when an ssh session drops. `--resume` continues it. |
  | 130 | SIGINT (Ctrl-C) stopped the run. `--resume` continues it. |
  | 143 | SIGTERM stopped the run. `--resume` continues it. |

- **`--non-interactive`.** The run never asks: a gate without `--yes`, or a manual step whose
  `Done` doesn't pass, fails at once with code 3. This is the default when stdin isn't a
  terminal, so a cron job never hangs on a question.
- **`--output json`.** stdout carries one JSON object per line and nothing else. Everything a
  person reads (the steps' own output, questions, the error) goes to stderr. Here, after a
  publish, a run with nobody to ask stops at the demo's confirmation. It stops before
  building the plan the confirmation would show, since that runs the following steps'
  checks, which may resolve secrets and connect, for a question nobody can answer. (The
  demo is built first, since `go run` exits 1 whatever the tool's exit code.)

  ```console
  $ go build -o demo ./examples/demo
  $ ./demo notes site unpublish --output json 2>/dev/null </dev/null; echo "exit $?"
  {"v":1,"event":"start","run_id":"21b646f3-f095-4dfd-912a-1b08aca341cb","process":"924008f5399bc9cd"}
  {"v":1,"event":"step-start","step":"confirm"}
  {"v":1,"event":"ask","step":"confirm","kind":"gate"}
  {"v":1,"event":"step","step":"confirm","result":"failed","error":"a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates"}
  {"v":1,"event":"end","result":"needs-person","exit_code":3,"error":"step \"confirm\": ask: a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates"}
  exit 3
  ```

  Each object has `v`, the schema version, and `event`, its kind:

  | Event | Fields | When |
  |---|---|---|
  | `start` | `run_id`, `process` (the steps' fingerprint), `dry_run`, `resume`, `params`, `target`, `reason` | The run began. `reason` is `--reason`'s. |
  | `step-start` | `step` | A step is about to be checked. Steps a resumed run skips have none. |
  | `ask` | `step`, `kind` (`manual` or `gate`), `text` | A step needs the operator's answer: before the question, or when the run can't ask. `text` is the instruction or summary; for a gate without a summary, the plan of the steps up to the next gate, when the run can ask. |
  | `step` | `step`, `result`, `error`, `text`, `changes`, `attempt`, `wait`, `within`, `checks`, `waited` | A step's result, the same words the text output uses. `error` when it failed; `text` for a dry run's `would-ask`; `changes`, what a dry run's `would-apply` would change, when the step says. A step with [retries](docs/writing-processes.md#timeouts-and-retries) has `attempt`, and a `retrying` result with `error` and `wait` for each attempt that failed but the last. A step that [waits](docs/writing-processes.md#waiting-for-a-job-to-finish) has a `waiting` result with `wait` and `within`, then `waited` with `checks` and `waited`, or `failed` with `checks`; a dry run's is `would-wait`. |
  | `end` | `result`, `exit_code`, `error` | Always the last line, unless the command line couldn't be parsed. `result` is `ok`, `failed`, `usage`, `needs-person`, `locked`, `would-change`, `hangup`, `interrupted` or `terminated`, matching the exit code. `would-change` has no `error`. |

  Fields with no value are left out. `v` changes only when a change could break a reader: a
  field removed, renamed or given a new meaning. New fields and events don't change it.
  Errors are the same text as in the text output, with secrets redacted the same way.
  For example, with [jq](https://jqlang.org):

  ```console
  $ ./demo notes site publish --dry-run --output json 2>/dev/null |
      jq -r 'select(.event == "step") | "\(.step): \(.result)"'
  create-dir: would-apply
  write-page: would-apply
  publish: would-apply
  ```

- **`check`.** `--dry-run --exit-code` answers for one action; `<tool> check` answers for all of
  them. It runs each action's checks, changes nothing and asks nothing, and says which actions
  are in place, which would change something and which steps, and which couldn't be checked and
  why. An action with parameters is checked with the values the target gives it (`--target`, or
  the targets file's default) and its parameters' defaults; one that needs a value neither gives
  is listed as not checked, which isn't a failure. A manual step or gate is listed as
  something a person would do; it isn't a change. `--action "notes site"` narrows it to a
  system, a resource or one action, and `--output json` writes one object per action. After
  the demo's site is published, someone deletes its `PUBLISHED` file:

  ```console
  $ ./demo check; echo "exit $?"
  notes site publish    in place
  notes site unpublish  would change: unpublish, delete-dir (a person would do confirm, tell-readers)
  notes site archive    would change: archive, link-latest
  3 actions: 1 in place, 2 would change, 0 couldn't be checked, 0 not checked
  2 actions would change something
  exit 5
  $ rm /tmp/zoidberg-demo/PUBLISHED
  $ ./demo check --action "notes site publish"; echo "exit $?"
  notes site publish  would change: publish
  1 action: 0 in place, 1 would change, 0 couldn't be checked, 0 not checked
  1 action would change something
  exit 5
  ```

  The exit code is 0 when everything is in place, 5 when anything would change, and 6 when an
  action couldn't be checked (a check failed, or a run of it is in progress), or when every
  action was only "not checked", since a job mustn't pass having verified nothing. 6 wins over
  5, since the report is then incomplete; the drift is still listed. So a cron job can tell
  the three apart:

  ```sh
  for target in staging prod; do
    ./tool check --target "$target" > drift.log 2>&1
    case $? in
    0) ;;
    5) mail -s "$target drifted" ops@example.com < drift.log ;;
    *) mail -s "$target drift check failed" ops@example.com < drift.log ;;
    esac
  done
  ```

  A check keeps no record of its own: the job's output and exit code are the record.

  A check writes no state, audit log or run history, so `runs` doesn't list it, and its checks
  hold no lock, so it doesn't wait for a deploy or make one wait. To see whether a run holds an
  action's lock it takes a shared lock for an instant, which another check doesn't conflict
  with; a run that starts at that instant waits a few milliseconds for it, and isn't refused.
  An action whose run is in progress is one it couldn't check, because that run has changed
  some steps and not others yet. A step that waits for something (a step with `Limits.Poll`)
  and isn't done counts as in place, as in `--dry-run`: waiting changes nothing.

- **Change records.** Companies with change management want every production change in a ticket,
  and an incident wants a timeline. `<tool> runs show RUN --output markdown` (or `md`) writes the
  run as Markdown to paste into either: the action and target, who started it and why
  (`--reason`), when it started and ended, its result, the run's ID and the fingerprint of its
  steps, the values it ran with, and each step's result, time taken and, for a manual step or gate, who
  confirmed it. A resumed run has a section for each attempt, with who resumed it and when, and the
  errors are listed at the end. Times are UTC. It reads the audit log, so it shows what `runs show`
  shows (values and secret references, not secrets), and not the steps' outputs, which the audit
  log never holds. Text from the log can't make Markdown of its own: names, values and errors are
  code spans, prose is escaped, and the invisible characters are shown as escapes. A dry run
  writes no audit log, so it has no record. Here, a publish that failed and was resumed:

  ```markdown
  # Change record: notes site publish

  | | |
  |---|---|
  | Action | `notes site publish` |
  | Started | 2026-03-02 14:05:12 UTC by `you` |
  | Reason | CHG-1234 publish the notes |
  | Ended | 2026-03-02 14:19:44 UTC |
  | Result | `ok` |
  | Run | `d2e68430-5d1e-4a0b-9c7a-3f1b9f6c2a10` |
  | Process | `a5d3e85416315390` |

  ## Attempt 1

  2026-03-02 14:05:12 UTC by `you`: CHG-1234 publish the notes

  | Time | Step | Result | Took | By |
  |---|---|---|---|---|
  | 14:05:13 | `create-dir` | done | under 1s |  |
  | 14:05:14 | `write-page` | done | 1s |  |
  | 14:05:17 | `publish` | failed | 4s |  |
  | 14:05:17 | | ended: failed | | |

  ## Attempt 2, resumed

  2026-03-02 14:19:40 UTC by `you`: CHG-1234 publish target is up

  | Time | Step | Result | Took | By |
  |---|---|---|---|---|
  | 14:19:40 | `create-dir` | done in an earlier attempt | under 1s |  |
  | 14:19:40 | `write-page` | done in an earlier attempt | under 1s |  |
  | 14:19:44 | `publish` | done | 5s |  |
  | 14:19:44 | | ended: ok | | |

  ## Errors

  - 14:05:17, `publish`: `publish target unavailable (set DEMO_PUBLISH_OK=1)`

  ```

- **Maintenance windows.** A target can say when runs that change things are allowed, next to
  `confirm` and `require_reason`. Here `prod` takes runs on weeknights from 22:00 until 05:00
  the next morning, Berlin time:

  ```json
  {"targets": {"prod": {"windows": [
    {"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}
  ]}}}
  ```

  `days` are the days a window starts on (`mon-fri`, `sat,sun`, a range such as `sat-mon`; every
  day when left out), `from` and `to` are 24-hour times in the `zone` (an IANA name written
  exactly, such as `Europe/Berlin`, or `UTC`), and a `to`
  before `from` runs past midnight. A target can have several windows. The zone's own summer
  and winter time is followed: a window is a time on the wall clock there. The file is
  checked when it is read, with an error for a bad day, time or zone. Outside the window, a
  run against the target is refused before any step runs, with exit code 7 and a message that
  says when the next window opens, there and where you are:

  ```console
  $ ./tool --target prod site release deploy --version 1.4.0 --reason "CHG-1234 release 1.4.0"
  Error: target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Tue 2026-11-24 22:00 CET; to run now anyway, give --outside-window and --reason
  ```

  `--outside-window`, with a `--reason`, runs anyway; the audit log, `runs` (the reason shows
  as `[outside the window]`), `runs show`, the change record, the JSON start event and the
  target's webhook all say it was outside. A dry run, `check`, `runs`, `docs` and `config show`
  are always allowed, and `config show` lists the windows. A run that starts in the window
  isn't stopped when the window ends. `--resume` is a new start: outside the window it needs
  the override too, and the override is recorded for that resume alone.

- **Who may change what.** A target's `rules` say which users and OS groups may run actions on it
  (all, or by action prefix such as `postgres role`), approve its plans, and run outside its
  window. They are checked before any step of a run, `--resume`, `apply`, `--revert` or the undo
  of `--undo-on-failure`; a dry run, `--plan`, `check`, `runs`, `docs` and `config show` stay open.
  A refusal exits with code 9, names the rule and the user, and is recorded in the audit log without
  starting a run. User and group names come from the operating system and the targets file is
  local, so this is a guard rail and an audit on machines the team trusts, not access control: the
  systems' own credentials are that. See [the guide](docs/writing-processes.md#who-may-change-what).

- **Rollback.** A step can say how to undo what it does (`engine.Undo`), and `--revert RUN` runs those undos,
  in reverse order, for the steps that run changed (never the ones it found already done). It is itself a
  run: locked, resumable, recorded in the audit log, `runs`, `runs show` and the change record, held to the
  target's window, reason and plan rules:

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

  `--undo-on-failure` does the same when a step fails (off by default: a half-done change is often better fixed
  forward with `--resume`). A revert is refused when a later run changed the same steps: revert runs newest first.
  `--revert RUN --dry-run` shows what would be undone. A step without an undo is reported as `not-undone`,
  and the revert goes on with the others and exits 1. A step whose apply failed isn't undone, since nobody
  can know what it did. See [the guide](docs/writing-processes.md#undoing-a-run).
- **Approved plans.** For changes that need a second pair of eyes, as with Terraform's plan and
  apply but with no server. The planner does a dry run that is saved to a file, someone else reads
  it and approves it, and `apply` carries out that plan and nothing else:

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

  `<action> --plan FILE` (with the usual values, `--target` and `--reason`) saves the dry run: the
  action, target, values (secret references, never secrets), the steps' fingerprint, each step's
  result, who planned it and when, and the reason. `plan show FILE` prints it as a dry run does.
  `plan approve FILE` records who approved it, and refuses the person who planned it. `apply FILE`
  runs the plan's action with its values, against its target, if the steps are as they were; before
  changing anything it checks every step again, and refuses (exit code 8) when a step the plan
  found already done would change something now, or a step would now make another change than
  the one the plan shows (what was approved is the diff, the SQL or the change in the plan, not
  just that the step changes something); a step that stops being done while the run goes on
  stops the run before it changes anything. A step planned to change that is done by now is
  skipped, as in any run. Manual steps still ask, and the target's maintenance window
  and `--reason` rules still apply. A plan expires after a day, or after the target's
  `plan_expires_after` (`"8h"`); an expired, unapproved, edited or applied plan is refused, with
  exit code 8, so cron and CI can tell it from a failed step. A target with `"require_plan": true`
  refuses a plain run, with a hint. The audit log, `runs show` and the change record say who
  planned, approved and applied it. If an apply fails part-way, `apply FILE --resume` continues that run, with the same checks (the
  plan is approved, unedited and the run is its own, and what each step would change is compared again),
  and the plan's expiry still binds it: once the plan has expired, the rest needs a new plan and a
  new approval. A plan whose apply finished is used up, and so is a copy of it: `apply` refuses a plan that this
  machine's audit log already shows a run of. A copy applied on another machine isn't seen until the
  history is shared. A process killed mid-apply leaves a plan that `--resume` continues.

  This is a process control and an evidence trail on machines the team trusts, not a
  cryptographic guarantee. User names are the operating system's. A digest and sums catch a plan
  file that was edited by hand, but anyone who can write the file can recompute them, so keep
  plans where only the team can write: a ticket's attachments, or a repository with review.

## Example: PostgreSQL

[`examples/postgres`](examples/postgres/main.go) is a small tool, `pgops`, that manages
PostgreSQL group roles, login users and extensions. Its `main.go` is the process: each
action's steps, checks and SQL are written out there.

Each server it manages is a **target** in `~/.config/pgops/targets.json`. A target's `dsn` is
a secret reference to the server's connection string, so the file holds no secret:

```sh
go build -o pgops ./examples/postgres
mkdir -p ~/.config/pgops
cat > ~/.config/pgops/targets.json <<'JSON'
{
  "default": "local",
  "targets": {
    "local": {"secrets": {"dsn": "env:LOCAL_DSN"}},
    "prod": {"confirm": true, "secrets": {"dsn": "keychain:pgops/prod"}}
  }
}
JSON
export LOCAL_DSN='postgres://admin@localhost:5432/app'
```

`local` is the default target, and `--target prod` picks the other one. `LOCAL_DSN` leaves the
password out: the driver reads it from `PGPASSWORD` or `~/.pgpass`. `prod`'s connection string
stays in the macOS Keychain, and `"confirm": true` makes every run against it ask first.
`config show` prints the targets, with references, never secrets. Its `connection` line is
the fallback for a run without a target, `PGOPS_DSN`:

```console
$ ./pgops postgres config show
connection=not set (PGOPS_DSN or PGOPS_DSN_REF)
targets from ~/.config/pgops/targets.json:
  local (default): dsn=env:LOCAL_DSN
  prod (asks before each run): dsn=keychain:pgops/prod
```

Create a group role, after previewing it. The target's `dsn` becomes the action's `--dsn`
parameter, which takes only a secret reference:

```console
$ ./pgops postgres role create --name app --dry-run
with dsn=env:LOCAL_DSN name=app
on target local
would-apply create-role
    run: CREATE ROLE "app" NOLOGIN
$ ./pgops postgres role create --name app
with dsn=env:LOCAL_DSN name=app
on target local
applied     create-role
```

Create a login user in that role. The password comes from `PGOPS_PASSWORD`, never from a
flag, so it stays out of shell history, the output and the audit log; `read -rs` asks for
it without echoing. pgops sends the server only a SCRAM-SHA-256 verifier computed from the
password, so the password can't end up in the server's log either:

```console
$ read -rs PGOPS_PASSWORD && export PGOPS_PASSWORD
$ ./pgops postgres user create --name alice --role app
with dsn=env:LOCAL_DSN name=alice role=app
on target local
skipped     require-role
applied     create-user
applied     grant-role
```

Without a target, pgops connects with `PGOPS_DSN`. `PGOPS_DSN` and `PGOPS_PASSWORD` are always
used as they are. To keep either secret somewhere else, set `PGOPS_DSN_REF` or
`PGOPS_PASSWORD_REF` instead, to a secret reference (`env:NAME`, `keychain:service/account`,
`op://vault/item/field` or `vault:mount/path#field`); setting both a variable and its `_REF` is an error. To keep a new
user's password in the macOS Keychain, store it once, with Keychain Access or with
`security add-generic-password -s pgops -a alice -w` (`-w` given last makes `security` ask for
the password), then refer to it:

```sh
unset PGOPS_PASSWORD
export PGOPS_PASSWORD_REF=keychain:pgops/alice
./pgops postgres user create --name alice --role app
```

Only the step that creates the user reads the password, and only a step that connects reads
the connection string.

Enable an extension in the connected database, and see that running an action again
changes nothing:

```console
$ ./pgops postgres extension enable --name pgcrypto
with dsn=env:LOCAL_DSN name=pgcrypto
on target local
applied     create-extension
$ ./pgops postgres user create --name alice --role app
with dsn=env:LOCAL_DSN name=alice role=app
on target local
skipped     require-role
skipped     create-user
skipped     grant-role
```

`require-role` only checks: it makes the run fail, before anything changes, when the group
role is missing or is a login role. Creating the user and granting the role are separate
steps, so if the grant fails, `--resume` continues from it. A dry run, or a resume past
`create-user`, doesn't need the password.

```console
$ ./pgops postgres user create --name bob --role readers
with dsn=env:LOCAL_DSN name=bob role=readers
on target local
failed      require-role
Error: step "require-role": check: group role "readers" doesn't exist; create it first with: pgops postgres role create --name readers
$ ./pgops postgres user create --name bob --role alice
with dsn=env:LOCAL_DSN name=bob role=alice
on target local
failed      require-role
Error: step "require-role": check: role "alice" is a login role, not a group role; grant users a role that can't log in
```

A run against `prod` asks first. At a terminal, it shows the target's values and the plan,
then waits for `yes`. To show the plan it runs the steps' read-only checks first, so it reads
`prod`'s connection string from the Keychain and connects before you answer. Without a
terminal to ask on, it stops at once with exit code 3, before reading any secret or
connecting. `--yes` answers for it. A flag can't change a value the target sets, so
`--target local --dsn keychain:pgops/prod` is refused rather than reaching prod without
the question.

Runs against different targets keep separate state and locks, and every audit line records
the target.

`user create` doesn't change the password of a user that already exists, and accepts ASCII
passwords only: PostgreSQL clients normalize other passwords before hashing them, not all
in the same way.

The example's integration tests start real PostgreSQL servers with
[embedded-postgres](https://github.com/fergusstrange/embedded-postgres), which downloads
the PostgreSQL binaries on first use and caches them in `~/.embedded-postgres-go`. They are
behind a build tag, so `go test ./...` doesn't run them:

```sh
go test -tags integration ./...
```

## Known limitations

- **Linux and macOS only.** Other systems aren't supported or tested: the run lock uses
  `flock`, and commands and scripts run through a Unix shell.
- **Interrupts.** The first SIGINT (Ctrl-C), SIGTERM or SIGHUP (a dropped ssh session) cancels
  the run's context: a running shell command is killed, the step is recorded as failed, the
  tool exits 130, 143 or 129, and `--resume` continues from it. A Go step stops only if it
  watches its context. A second signal kills the tool at once; the step it interrupted gets no
  audit line, and `--resume` checks it again. A signal the tool started with ignored stays ignored:
  `nohup tool ...` keeps running when the ssh session drops, and so does a background job
  (`tool &`) in a script on SIGINT.
- **Child processes.** Commands run in the tool's process group, so a terminal Ctrl-C reaches
  them and their children, and terminal prompts such as `sudo` and `ssh` work. A signal sent
  only to the tool's process, or a step's timeout, stops the running command and every
  process it started that is still its descendant. Two kinds keep running: processes the
  tool can't signal, such as what `sudo` runs, and ones that left the tree, such as a daemon.
- **Starting services.** A step may start a background process; the step finishes at most
  one second after its command exits, and the process keeps running. Its output pipes are
  closed at that point, so a leftover process that writes to stdout or stderr is killed by
  SIGPIPE. Redirect a service's output, for example to a log file.
- **Secrets.** `Config` is for non-secret settings only; resolve secrets from references in
  steps. `op://` references need the 1Password CLI (`op`), and have only been tested against
  a stand-in for it so far. `vault:` references need the Vault CLI (`vault`) and are tested
  against a real Vault dev server.

- **Shared state** is tested against versitygw, an S3 server that answers the conditional
  writes the lock needs as AWS documents. AWS S3, Cloudflare R2 and MinIO themselves have not
  been tried; the guide says what to check on yours.

## Status

zoidberg has the step engine with dry-run, resume, locking and the audit log; manual steps
and gates; outputs between steps; shell, script, SQL, HTTP and SSH steps; typed parameters and
targets; run history; drift checks; timeouts and retries; and ready-made steps. The API can still change between releases: [Upgrading](docs/upgrading.md) lists what
each one breaks or needs.

## License

zoidberg is licensed under the [Apache License 2.0](LICENSE).
