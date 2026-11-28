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
  done, up to a deadline. See [the guide](docs/guides/timeouts-and-retries.md#timeouts-and-retries).
- **Automation.** `--output json` writes the run to stdout as JSON events, one per line, and
  the exit code says how it ended: a failed step, a wrong command line, a step that needed a
  person, or another run holding the lock. `--non-interactive` never asks. See
  [Automation](docs/guides/automation.md#automation).
- **Run history.** `<tool> runs` lists recent runs, newest first: when each started, the
  action, target, result and failed step, who started it and why (`--reason`), its ID and its
  values, with filters for the action, target and result. `<tool> runs show RUN` shows one
  run's steps and, when it can be continued, the command that resumes it; with
  `--output markdown` it writes the run as a change record for a ticket (see [Automation](docs/guides/automation.md#automation)). Both read the audit
  logs, and both take `--output json`. `<tool> runs clean` removes old runs, by age
  (`--older-than 90d`) or by keeping the newest (`--keep 50`), with a dry run; it keeps the
  runs `--resume` can continue and leaves an action that is running alone.
  `<tool> runs report` ranks the manual steps by the time people spent on them, to show which
  one to [automate next](docs/getting-started.md#which-manual-step-to-automate-next).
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
  [Sharing state between machines](docs/guides/teams.md#sharing-state-between-machines).
- **Audit log.** Every step outcome is appended to a JSON Lines file with the time, run ID,
  step name, result and error, between a line for the run's start, with who started it, and
  one for its end, with how it ended. A run only ever appends to the file; `runs clean`
  removes old runs from it while holding the run's lock.
- **Ready-made steps.** `files.Dir`, `files.File` and `files.Absent` make sure a directory
  exists, a file holds given content (written atomically, keeping its owner and group, with an
  optional mode such as 0600) or nothing is at a path, in one line each; `sqlexec.Role` and
  `sqlexec.Grant` do the same for PostgreSQL group roles and memberships. See
  [the guide](docs/guides/ready-made-steps.md#ready-made-steps).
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
  [PostgreSQL example](docs/guides/example-postgresql.md#example-postgresql) and [the
  guide](docs/guides/targets.md#reasons-and-webhooks).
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
  See [the guide](docs/guides/testing.md#testing-a-whole-action) and
  [`examples/demo/process_test.go`](examples/demo/process_test.go).
- **Generated docs.** `<tool> docs` prints Markdown documentation for the whole tool that
  reads like the runbook: every action's command line, parameters and examples, and each
  step with why it is there, its timeout and retries, and what it does: the commands, the
  SQL, the request, the path, and the secret references it uses, never their values. It is
  taken from the code and never from config, so it is the same on every machine.
  `<tool> docs --check DOCS.md` fails when a committed copy is out of date, so a test can
  keep it current. See [`examples/postgres/DOCS.md`](examples/postgres/DOCS.md) and
  [the guide](docs/guides/documenting-actions.md#documenting-an-action).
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

## Documentation

- [Documentation index](docs/README.md)
- [Getting started](docs/getting-started.md): start a new tool, write a first process, import a runbook
- [Guides](docs/README.md#guides): writing actions, targets, safe production changes, teams, fleets, CI
- [Known limitations](docs/reference/limitations.md)
- [Upgrading](docs/upgrading.md)

## Status

zoidberg has the step engine with dry-run, resume, locking and the audit log; manual steps
and gates; outputs between steps; shell, script, SQL, HTTP and SSH steps; typed parameters and
targets; run history; drift checks; timeouts and retries; and ready-made steps. The API can still change between releases: [Upgrading](docs/upgrading.md) lists what
each one breaks or needs.

## License

zoidberg is licensed under the [Apache License 2.0](LICENSE).
