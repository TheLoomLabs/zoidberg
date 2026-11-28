# Concepts

zoidberg is a Go library for turning an operational process into a command-line tool. You write
the process in Go, and the library gives it the parts that make it safe to run on production: a
check before every change, a saved position to resume from, a lock, a record of every run, and
the controls a team needs. This page is the model in one place. Each section links the guide that
goes into detail.

## A tool, and the shape of its commands

A tool is a Go program that calls `cli.New` with one or more systems. Its commands have one
shape:

```text
<tool> <system> <resource> <action>
```

A system is a thing you operate (`postgres`, `app`), a resource is a kind of thing in it (`role`,
`backup`), and an action is something you do to it (`create`, `restore`). A process is what a runbook
describes; an action is that process written in the tool, as an ordered list of steps. Because the command
line is built from the code, the code is the process, and `<tool> docs` prints the process as
Markdown that reads like a runbook. See [Getting started](getting-started.md) and
[Documenting an action](guides/documenting-actions.md).

## Steps: check, then apply

An action is an ordered list of steps. A step has two methods. `Check` says whether its effect
is already in place; `Apply` makes it happen. The run calls `Check` first and calls `Apply` only
when the check says the work is not done. A step that is already done is skipped, which is what
makes a process safe to run again, and safe to stop halfway. The contract, and how to keep it, is
in [Writing actions](guides/writing-actions.md).

You rarely write a step from scratch. Steps come ready-made for [files and PostgreSQL
roles](guides/ready-made-steps.md), and from [shell commands, SQL, HTTP requests and SSH
commands](guides/executors.md). [Script steps](guides/script-steps.md) wrap a script you already
have.

## Dry runs

`--dry-run` runs only the checks. It prints which steps would run and which would be skipped,
and for many steps what would change, and it changes nothing. The check commands do run, so they
must be read-only. With `--exit-code` a dry run exits 5 when anything would change, so a
scheduled job can tell when a system has drifted. See [Running from CI, cron and
bots](guides/ci-cron-and-bots.md).

## Outputs

A step can save a named output, such as the ID of something it created, and a later step can
read it. Outputs are kept with the run's state, so a resumed run still has them. See [Passing
data between steps](guides/parameters-and-data.md#passing-data-between-steps).

## Manual steps and gates

Not every step is automated, and a process can start as a runbook. A manual step shows an
instruction and waits for the operator to type `yes`. A gate shows what is about to happen and
asks before the run goes on. With no terminal to ask on, both stop the run at once instead of
waiting. Manual steps can be replaced one at a time by automated ones, and `<tool> runs report`
shows which manual step costs the most time. See [Manual steps and gates](guides/manual-steps.md)
and [Which manual step to automate next](guides/run-history.md#which-manual-step-to-automate-next).

## Parameters

An action can declare parameters. Each becomes a flag, is checked before any step runs, and gives
the action's steps their values. Different values of the parameters that name a run are a
different run, with its own state and lock; a parameter marked `SameRun` only adjusts a run. See
[Parameters](guides/parameters-and-data.md#parameters).

## State, locks and resume

A run saves its progress after every step, in a state directory (`--state-dir`, by default
`$XDG_STATE_HOME/<tool>`, or `~/.local/state/<tool>` when that is unset). If a run fails,
`--resume` skips the steps that were done and carries on from the one that failed. A second run of the same action on the same target while one is in
progress fails at once with a clear message, instead of interleaving with the first.

## History and audit

Every run appends to an audit log: who started it, why (`--reason`), each step's result and how
the run ended. `<tool> runs` lists recent runs, `runs show` shows one run and the command that
resumes it, and `--output markdown` writes it as a change record for a ticket. See [Run
history](guides/run-history.md) and [Automation](guides/automation.md).

## Targets

A target names an environment. The tool's targets file says what each one means: its settings,
references to its secrets, and what a run against it must do first. A target can ask before every
run, need a `--reason`, tell a webhook when a run starts and ends, allow runs only in maintenance
windows, and need an approved plan. Each target keeps its own state and lock. Secrets are never
written in the file, only references such as `env:NAME` or `op://vault/item/field`. See
[Targets](guides/targets.md) and [Secrets](guides/secrets.md).

## Plans, windows and rules

A [plan](guides/safe-production-changes.md#approved-plans) is a dry run saved to a file. Someone
other than its author approves it, and `apply` then runs that plan and nothing else. A [maintenance
window](guides/safe-production-changes.md#maintenance-windows) limits when a target can be
changed. [Rules](guides/teams.md#who-may-change-what) say who may run an action on a target, who
may approve a plan, and who may run outside a window.

## Undoing a run

A step can say how to undo what it does, and `--revert RUN` runs those undos in reverse order for
the steps that run changed. An undo is an ordinary step, so it is safe to repeat and shows in a
dry run. See [Undoing a run](guides/rollback.md).

## Shared state

By default state lives on one machine. A team can keep state, locks and history in one S3 bucket
instead (AWS S3, MinIO, Cloudflare R2). Then two operators can't run the same action on the same
target at once, everyone sees everyone's runs, and a run one person started can be resumed by
another. See [Sharing state between machines](guides/teams.md#sharing-state-between-machines).

## Fleets and inventories

`--targets 'web-*' --concurrency 4` runs one action on many targets. Each target's run is its own
run, with its own lock, state and rules, and the command ends with a summary of how each one
ended. A canary and a failure limit make a rollout safe, and `--resume --fleet` finishes one that
stopped. Targets can also come from a command the team owns, such as a cloud API or a script. See
[Fleets and inventories](guides/fleets-and-inventories.md).

## Testing

Package `processtest` runs an action inside a Go test the way its command runs it, in a temporary
state directory, with no real database, host or API. See [Testing a
process](guides/testing.md).

## Where to go next

- [Getting started](getting-started.md) writes a first tool.
- [How zoidberg compares](comparison.md) with Terraform, Ansible and the like.
- The [guides](README.md#guides) cover each part in depth.
