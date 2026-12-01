# Documentation

## Start here

- [Install](install.md): the command, and the release archives with the commands to check them.
- [Try the demo](try-the-demo.md): run a finished tool, see a failed run and a resume.
- [Getting started](getting-started.md): make a tool, write its first steps, run it, resume it, read its history.
- [Concepts](concepts.md): the model in one page, with a link to the guide for each part.
- [The gallery](gallery.md): seven finished processes to start from, each with its diagram.
- [How zoidberg compares](comparison.md): Terraform, Ansible, Rundeck, workflow engines, scripts and runbooks.
- [Organising your work](organising-work.md): one repository or many, shared steps, targets, and a team.

## Guides

Commands in the guides that start with `go run ./examples/...` run in a clone of zoidberg
(`git clone https://github.com/TheLoomLabs/zoidberg.git`): the example tools are in its `examples` folder.

Writing a process:

- [Writing actions](guides/writing-actions.md): steps that check, then apply, and an action from start to finish.
- [Parameters and passing data](guides/parameters-and-data.md)
- [Manual steps and gates](guides/manual-steps.md)
- [A step another person confirms](guides/second-person.md): hand a manual step or gate to a second person, who confirms it from their own terminal.
- [Starting from a runbook](guides/from-a-runbook.md): one manual step for each step of a Markdown runbook.
- [Starting from a script](guides/from-a-script.md): one step for each command of a shell script, with its parameters, and no checks yet.
- [Recording a session](guides/recording-a-session.md): do the work in a shell, and have the commands become an action, with the secrets on them cleaned.
- [Timeouts and retries](guides/timeouts-and-retries.md)
- [Script steps](guides/script-steps.md)
- [Secrets](guides/secrets.md)
- [Ready-made steps](guides/ready-made-steps.md)
- [The executors](guides/executors.md): shell commands; then [SQL and other databases](guides/sql.md), [HTTP](guides/http.md) and [SSH](guides/ssh.md).
- [Composing processes](guides/composing-processes.md): an action made of other actions, as one run.
- [Documenting an action](guides/documenting-actions.md)
- [Linting a tool](guides/linting.md): what is wrong with how the actions are written, before any run.
- [Testing a process](guides/testing.md)
- [Checklist](guides/checklist.md)

Running it:

- [Targets](guides/targets.md): environments, reasons and webhooks.
- [Safe production changes](guides/safe-production-changes.md): maintenance windows and approved plans.
- [Undoing a run](guides/rollback.md)
- [Working in a team](guides/teams.md): who may change what, and sharing state between machines.
- [Fleets and inventories](guides/fleets-and-inventories.md): one action on many targets, and targets from a command.
- [Running from CI, cron and bots](guides/ci-cron-and-bots.md)
- [Run history](guides/run-history.md)
- [Automation](guides/automation.md): exit codes, JSON events, drift checks, change records, rollback and plans, in short.
- [Example: PostgreSQL](guides/example-postgresql.md)

## Reference

- [Commands and flags of a tool](reference/commands.md): what every tool has.
- [The zoidberg command](reference/zoidberg-command.md): `init`, `new` and `release-setup`.
- [Exit codes](reference/exit-codes.md)
- [The targets file](reference/targets-file.md): every field.
- [JSON events](reference/json-events.md): what `--output json` writes.
- [The audit log](reference/audit-log.md): what a run records.
- [Secret references](reference/secret-references.md)
- [Inventory output](reference/inventory-output.md): what an inventory command prints.
- [Known limitations](reference/limitations.md)
- [Upgrading](upgrading.md): what each release breaks or needs.
