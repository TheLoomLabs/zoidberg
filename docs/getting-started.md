# Getting started

This page makes a tool, gives it a first process, and runs it: a dry run, a failure, a resume and the
history. It takes about ten minutes. You need Go and the `zoidberg` command ([Install](install.md)).
`go install` puts `zoidberg` in `$(go env GOPATH)/bin`; if the shell says `zoidberg: command not found`,
add that folder to your `PATH`:

```sh
export PATH="$PATH:$(go env GOPATH)/bin"
```

A tool is a small Go program that you own and build: zoidberg writes the project and a file for each action, and you
write the steps in it, in Go. [Concepts](concepts.md) is the short version of the ideas behind it. If the process
already exists as a shell script, [start from your script](guides/from-a-script.md) instead of from an empty
action: `zoidberg new <system> <resource> <action> --from script.sh`, or [record a session](guides/recording-a-session.md).

## Make a tool

`zoidberg init` creates a project for a tool called `ops`, and `go mod tidy` fetches what it needs:

<!-- stranger: gs-init -->
```console
$ zoidberg init ops
created ops
next: cd ops && go mod tidy
then add an action: zoidberg new <system> <resource> <action>
or let Claude Code or Codex write it from a description: zoidberg skill install
$ cd ops
$ go mod tidy
```

The module path is `ops` unless you give one with `--module`, such as
`--module github.com/acme-consulting/ops` for a tool you will share: a path with no dot can't be imported by another
module or installed with `go install`, and init says so; `go mod edit -module github.com/you/ops` in the tool's folder sets one later.

An action is one process, such as taking a backup. It has a three-word name: a system (what you
operate: `app`), a resource (a kind of thing in it: `backup`) and the action itself (what you do:
`run`). `zoidberg new` adds one as a stub whose single step fails until you replace it, so that an
unfinished process can't succeed by accident:

<!-- stranger: gs-new -->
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

## Write its steps

Replace everything in `app_backup_run_action.go` with this. It makes a `backups` folder and archives a
`data` folder into it. Keep the `// zoidberg:action` line: `registry.go` is made from it.

<!-- stranger: gs-action -->
```go
package main

import (
	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// zoidberg:action app backup run

// appBackupRun archives the data directory into backups/.
func appBackupRun() cli.Action {
	const archive = "backups/data.tar.gz"
	return cli.Action{
		Name:  "run",
		Short: "Archive the data directory",
		Steps: []engine.Step{
			files.Dir("backups-dir", "backups"),
			&shell.Step{
				StepName:  "archive",
				CheckArgv: []string{"test", "-f", archive},
				// Write to a temporary file and rename it only on success, so a
				// failed tar never leaves a file the check accepts.
				ApplyArgv: []string{"sh", "-c", `tar -czf "$1.tmp" data && mv "$1.tmp" "$1"`, "sh", archive},
			},
		},
	}
}
```

Each step has a check and an apply. A step whose check says the work is already done is skipped, so
running the action again is safe. `files.Dir` makes sure a folder exists. The `shell.Step` runs `tar`
unless `backups/data.tar.gz` is there; it writes to a temporary file and renames it only when `tar`
succeeded, so a failed `tar` never leaves a file that the check would accept.

The project has a test that fails when `DOCS.md`, the tool's documentation made from its code, is out of
date. Make it again:

<!-- stranger: gs-docs -->
```console
$ go run . docs > DOCS.md
```

## Run it

`--dry-run` runs each step's check and says what would happen, without changing anything:

<!-- stranger: gs-dry -->
```console
$ go run . app backup run --dry-run
would-apply backups-dir
    create directory backups
would-apply archive
```

Run it. There is no `data` folder yet, so `tar` fails, after the first step made its folder. The rest of
the error line, and the lines after it, are what your `tar` said, and they differ between systems, so they are
left out here:

<!-- stranger: gs-run -->
```console
$ go run . app backup run
applied     backups-dir
failed      archive
Error: step "archive": apply: sh -c tar -czf "$1.tmp" data && mv "$1.tmp" "$1" sh backups/data.tar.gz: ...
...
exit status 1
```

Make the folder, and continue the run that failed. `--resume` skips the steps that run completed and
carries on from the one that failed:

<!-- stranger: gs-resume -->
```console
$ mkdir data && echo hello > data/notes.txt
$ go run . app backup run --resume
resumed     backups-dir
applied     archive
```

A run without `--resume` checks every step again, and both are done:

<!-- stranger: gs-again -->
```console
$ go run . app backup run
skipped     backups-dir
skipped     archive
```

`runs` lists what ran, newest first: the run that skipped everything, the run that failed and was
resumed (one run, with two attempts), and the stub's failed run from the start:

<!-- stranger: gs-runs -->
```console
$ go run . runs
STARTED              ACTION          TARGET  RESULT          USER  RUN       VALUES  REASON
2026-11-24 19:03:02  app backup run  -       ok              you   f3332bee
2026-11-24 19:02:11  app backup run  -       ok              you   ae85cf4e
2026-11-24 19:00:20  app backup run  -       failed at todo  you   eff1eca7
```

`runs show` takes a run's ID, or the start of it, and shows each step's result and who started the run.

## What is in the project

- `main.go` is yours: it holds the descriptions of systems and resources, and zoidberg never edits it.
- Each action has a file of its own, `<system>_<resource>_<action>_action.go`, where you write its steps.
- `registry.go` lists the actions. `zoidberg new` makes it again from the `// zoidberg:action` lines of
  the action files, so don't edit it. To remove an action, delete its file and its line in
  `registry.go`. If an action's file exists but the registry lacks it, running the same `zoidberg new`
  again adds it.
- `todo.go` is the failing stand-in step of a new action.
- `DOCS.md` and its test, as above. After adding or changing actions, make it again with
  `go run . docs > DOCS.md`.
- GitHub Actions workflows and a release setup: see [Building and releasing](organising-work.md#building-and-releasing).

Every tool has `--version`: the tag of a release build, the version `go install` was given, the version Go made
from the commit when it was built in a git checkout, or `(development build)` for a plain `go build` with none
of those.

## Where next

- Already have a shell script? [Start from your script](guides/from-a-script.md) (`zoidberg new ... --from script.sh`):
  one step for each command, then a check for each step, written in the script's own shell. Or [record a session](guides/recording-a-session.md)
  as you do the work.
- Already have a runbook? [Start from it](guides/from-a-runbook.md): one manual step for each step of it,
  automated one at a time.
- [Writing actions](guides/writing-actions.md) is the guide to what you just did, and the next ones are
  [Parameters](guides/parameters-and-data.md), [Manual steps and gates](guides/manual-steps.md),
  [Timeouts and retries](guides/timeouts-and-retries.md), [Secrets](guides/secrets.md) and
  [Testing a process](guides/testing.md).
- Steps that call a database, an API or another machine: [the executors](guides/executors.md).
- Environments such as staging and prod: [Targets](guides/targets.md).
- The whole list: [Documentation](README.md).
