# Documentation

zoidberg turns an operational runbook into a tool you write in Go: it checks before it changes anything, can be
stopped and resumed, and records who ran what and why.

New here? [Try the demo](try-the-demo.md) to see one run, then [Getting started](getting-started.md) to make your own.
Looking for a particular job? The guides below are grouped by what you are doing, and the reference at the end lists every flag and field.

## Start here

- [Install](install.md): the command, and the release archives with the commands to check them.
- [Try the demo](try-the-demo.md): run a finished tool, see a failed run and a resume.
- [Getting started](getting-started.md): make a tool, write its first steps, run it, resume it, read its history.
- [Concepts](concepts.md): the model in one page, with a link to the guide for each part.
- [The gallery](gallery.md): eight finished processes to start from, each with its diagram.
- [How zoidberg compares](comparison.md): Terraform, Ansible, Rundeck, workflow engines, scripts and runbooks.
- [Organising your work](organising-work.md): one repository or many, shared steps, targets, and a team.

## Guides

Commands in the guides that start with `go run ./examples/...` run in a clone of zoidberg
(`git clone https://github.com/TheLoomLabs/zoidberg.git`): the example tools are in its `examples` folder.

Writing a process:

- [Writing actions](guides/writing-actions.md): steps that check, then apply, and an action from start to finish.
- [Parameters and passing data](guides/parameters-and-data.md): a flag for each parameter, checked before the run, and values one step passes to the next.
- [Manual steps and gates](guides/manual-steps.md): a step a person does, and a question before the first change.
- [A step another person confirms](guides/second-person.md): hand a manual step or gate to a second person, who confirms it from their own terminal.
- [Starting from a runbook](guides/from-a-runbook.md): one manual step for each step of a Markdown runbook.
- [Starting from a script](guides/from-a-script.md): one step for each command of a shell script, with its parameters, and no checks yet.
- [Recording a session](guides/recording-a-session.md): do the work in a shell, and have the commands become an action, with the secrets on them cleaned.
- [Timeouts and retries](guides/timeouts-and-retries.md): give a step a timeout, retries, or both.
- [Script steps](guides/script-steps.md): a script you already have, in any language, as a step.
- [Secrets](guides/secrets.md): a process holds a reference to a secret, never the secret.
- [Ready-made steps](guides/ready-made-steps.md): files and PostgreSQL steps in a line each.
- [The executors](guides/executors.md): shell commands; then [SQL and other databases](guides/sql.md), [HTTP](guides/http.md) and [SSH](guides/ssh.md).
- [Composing processes](guides/composing-processes.md): an action made of other actions, as one run.
- [Documenting an action](guides/documenting-actions.md): `<tool> docs` writes the tool's documentation from its code.
- [Linting a tool](guides/linting.md): what is wrong with how the actions are written, before any run.
- [Testing a process](guides/testing.md): run it in a Go test, with fakes in place of real systems.
- [Checklist](guides/checklist.md): what to check before a process goes into use.

Running it:

- [Targets](guides/targets.md): environments, reasons and webhooks.
- [Safe production changes](guides/safe-production-changes.md): maintenance windows and approved plans.
- [Undoing a run](guides/rollback.md): `--revert RUN` runs each step's undo, in reverse order.
- [Working in a team](guides/teams.md): who may change what, and sharing state between machines.
- [Fleets and inventories](guides/fleets-and-inventories.md): one action on many targets, and targets from a command.
- [Running from CI, cron and bots](guides/ci-cron-and-bots.md): the exit code of a run nobody watches, and what to do for each.
- [Running from a schedule or an alert](guides/schedules-and-alerts.md): what a cron line, a timer or an alert-started job passes, and how an alert's fields get into a command safely.
- [Run history](guides/run-history.md): every run is in the audit log, and `runs` lists them.
- [Automation](guides/automation.md): exit codes, JSON events, drift checks, change records, rollback and plans, in short.
- [Example: PostgreSQL](guides/example-postgresql.md): a small tool that manages roles, users and extensions.

## Reference

- [Commands and flags of a tool](reference/commands.md): what every tool has.
- [The zoidberg command](reference/zoidberg-command.md): `init`, `new` and `release-setup`.
- [Exit codes](reference/exit-codes.md): what each exit code of a tool means.
- [The targets file](reference/targets-file.md): every field.
- [JSON events](reference/json-events.md): what `--output json` writes.
- [The audit log](reference/audit-log.md): what a run records.
- [Secret references](reference/secret-references.md): the forms a reference can take, and where each looks.
- [Inventory output](reference/inventory-output.md): what an inventory command prints.
- [Known limitations](reference/limitations.md): the systems it runs on, what an interrupt does, and its other limits.
- [Upgrading](upgrading.md): what each release breaks or needs.
