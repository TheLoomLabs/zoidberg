# Commands and flags of a tool

This page lists what every tool built with zoidberg has: its built-in commands and their flags, and the
flags every action takes. The actions themselves, and the parameter flags each declares, are the tool's
own: `<tool> docs` prints them, and the tool's `--help` shows them. [The zoidberg command](zoidberg-command.md)
is the one that starts tools.

A tool's commands have the shape `<tool> <system> <resource> <action>`. In the tables, `<system>` stands for
the name of one of the tool's systems.

## Commands

| Command | What it does |
|---|---|
| `apply` | Run an approved plan, and nothing else. |
| `check` | Check that every action's steps are still in place, changing nothing. |
| `docs` | Print Markdown documentation for every command, with a diagram of each action's steps ([documenting actions](../guides/documenting-actions.md#the-diagram)). |
| `lint` | Say what is wrong with how the actions are written, before any run. |
| `plan` | Show and approve a saved plan. |
| `plan approve` | Approve a plan, as someone other than the person who planned it. |
| `plan show` | Show a plan: what was planned, by whom, and what the steps would do. |
| `rehearse` | Run the actions that set `Rehearse` on a target that isn't production, unattended, and say which broke: [Rehearsing on staging](../guides/ci-cron-and-bots.md#rehearsing-on-staging). Exits 2 when it isn't allowed to start: a production target, a target the file doesn't name, or no target marked production. |
| `rot` | Say which processes may have rotted, from their history: [Which processes may have rotted](../guides/run-history.md#which-processes-may-have-rotted). Exits 2 when the report can't be made: a bad flag, a store that can't be opened, a targets file that is wrong. |
| `rules` | Ask what the targets' rules allow. |
| `rules explain` | Say who may run an action on a target, and which rule stops whom, before anyone tries: [Asking before you try](../guides/teams.md#asking-before-you-try). |
| `runs` | List recent runs, newest first. |
| `runs clean` | Remove old runs from the history. |
| `runs confirm` | Confirm a manual step or gate that the target's rules hand to another person than the one running it: [A step another person confirms](../guides/second-person.md). The arguments are the run's ID or the start of it, and the step. |
| `runs due` | List the [parked runs](../guides/timeouts-and-retries.md#parking-a-run-for-hours-or-days) and when each is due, those overdue first. Changes nothing. |
| `runs resume-due` | Go on with every parked run that is due, as `--resume` of its action would, for one cron or CI line. Runs not yet due are left alone and write nothing. |
| `runs decline` | Decline such a step with a reason, which stops the run as failed. Arguments as for `runs confirm`. |
| `runs report` | Rank the manual steps by the time people spent on them. |
| `runs show` | Show one run's steps; the argument is its ID or the start of it. |
| `runs export` | Write every run of a period as CSV or JSON, for an audit: see [exporting runs](../guides/run-history.md#exporting-runs-for-an-audit). |
| `<system> config` | Inspect the system's configuration. |
| `<system> config show` | Print the non-secret configuration and the targets. |

## Names a tool can't use

A system, a resource or an action can't be named like a command the tool already has at that level: `zoidberg new` refuses the
name, and a tool that registers one stops at start.

- A **system** can't be `help`, `completion`, `docs`, `runs`, `check`, `lint`, `rot`, `rehearse`, `plan`, `apply` or `rules`.
- A **resource** can't be `config`.
- An action's parameter can't be named like one of [the flags every action takes](#flags-of-an-action).

The way out is a more specific name, such as `checks` or `config-files`: the names are the words a person types, so they can be
longer than the built-in one.

## Flags on every command

| Flag | Meaning |
|---|---|
| `--config` | The targets file. By default `$XDG_CONFIG_HOME/<tool>/targets.json`, or `~/.config/<tool>/targets.json`: see [The targets file](targets-file.md). |
| `--state-dir` | The directory for run state and audit logs. By default `$XDG_STATE_HOME/<tool>`, or `~/.local/state/<tool>`. |
| `--target` | The target to run against, from the targets file. The file's `default` when left out. |

## Flags of an action

Every action takes these, besides its own parameters. A parameter can't have one of these names.

| Flag | Meaning |
|---|---|
| `--allow-changed` | With `--resume`: continue even though the action's steps changed since the run started. |
| `--canary` | With `--targets`: run these targets first, and the rest only if all of them succeeded. A number (the first N in name order), or names and patterns from the selection. |
| `--concurrency` | With `--targets`: how many targets run at once. 1 when left out: one after another, and a person can be asked. |
| `--dry-run` | Run each step's check only and print the plan; change nothing. |
| `--exit-code` | With `--dry-run`: exit with code 5 when a step would change something, 0 when none would. |
| `--confirm-wait` | How long to wait for a manual step or gate that the target's rules hand to another person ([`rules.confirm`](targets-file.md#a-confirm-rule)): they confirm it with [`runs confirm`](../guides/second-person.md). When nobody does in time the run stops with exit code 3, and `--resume` goes on; `0` stops at once. 15 minutes when left out. |
| `--explain` | The same as `--dry-run`. |
| `--fleet` | With `--targets` and `--resume`: the fleet run to continue, by ID or the start of one. |
| `--max-failures` | With `--targets`: stop starting targets once more than this many failed. A number, or a percentage of the targets such as `10%`, which is rounded down. 0 means the first failure stops it. |
| `--non-interactive` | Never ask: a manual step or gate that needs an answer fails with exit code 3. The default when stdin is not a terminal. |
| `--output` | `text`, or `json` for one JSON event per line on stdout: see [JSON events](json-events.md). |
| `--outside-window` | Run although the target's maintenance window is closed. Needs `--reason`, and is recorded. |
| `--plan` | Do a dry run and save what would happen to this file, as a plan for someone else to approve and apply. |
| `--reason` | Why you run it, such as a change ticket. One line of at most 500 bytes. The audit log, `runs` and the target's webhook record it. |
| `--change` | The ID of the change ticket the run is made under, such as `CHG-1234`. One line of at most 500 bytes. Recorded apart from the reason, in the audit log, `runs`, the change record and the webhook. A target with `require_change` needs it. |
| `--resume` | Continue the last run of this action, skipping the steps it completed. |
| `--revert` | Undo what this run changed, in reverse order. The argument is an ID from `runs`, or the start of one; give the target and the values the run had. With `--dry-run` it shows what would be undone. |
| `--targets` | Run the action on each of these targets, one run apiece: names and patterns separated by commas, such as `web-1,web-2` or `'web-*'`. A summary says how each ended. |
| `--undo-on-failure` | When a step fails, undo the steps this run changed, in reverse order, as `--revert` does. Off by default, since a half-done change is often better fixed forward with `--resume`. |
| `--abandon` | End the parked run of this action and target: it can't be resumed, and a new run may start. Starts no run, needs `--reason`, refuses while a process holds the lock, and the history records who ended it, and why. |
| `--unlock` | Break the lock held on this action and target, for a run that crashed or a machine that is gone, in a store that is shared. Starts no run, needs `--reason`, and the history records who broke whose lock. |
| `--yes` | Pass confirmation gates without asking. Manual steps still need a person. |

## Flags of the other commands

| Command and flag | Meaning |
|---|---|
| `apply --confirm-wait` | As for an action. The plan's approver is not the person who confirms a step handed to another person. |
| `apply --non-interactive` | As for an action. |
| `apply --output` | As for an action. |
| `apply --outside-window` | As for an action; needs `--reason`. |
| `apply --change` | The plan's own change ticket is used; a different one is refused. |
| `apply --reason` | Why you apply it. The plan's own reason is used when this is left out. |
| `apply --resume` | Continue the plan's own apply, which stopped part-way, while the plan is still good. |
| `apply --undo-on-failure` | When a step fails, undo the steps this apply changed. The plan can't be resumed after that, since its run was undone. |
| `apply --yes` | As for an action. |
| `check --action` | Only this action, such as `"site release deploy"`, or all the actions under `"site release"` or `"site"`. |
| `check --output` | `text`, or `json` for one JSON object per action. |
| `docs --check` | Compare with this file instead of printing, and fail if they differ. |
| `lint --action` | Only this action, such as `"site release deploy"`, or all the actions under `"site release"` or `"site"`. |
| `lint --output` | `text`, or `json` for one JSON object per finding and a summary. |
| `plan show --output` | `text`, or `json` for the plan file's content. |
| `rehearse --action` | Only this action, such as `"site release deploy"`, or all the actions under `"site release"` or `"site"`; only those that set `Rehearse` are run. |
| `rehearse --output` | `text`, or `json` for one JSON object per action and a summary. |
| `rot --action` | Only this action, such as `"site release deploy"`, or all the actions under `"site release"` or `"site"`. |
| `rot --all` | List the processes found fine too, with no reasons. |
| `rot --exit-code` | Exit with code 11 when any process is listed, 0 when none is. |
| `rot --older-than` | A process whose last successful run ended longer ago than this is listed: a [length of time](#lengths-of-time) such as `30d`, `2w` or `12h`. `30d` when left out. |
| `rot --output` | `text`, or `json` for one JSON object per process and a summary. |
| `rules explain --exit-code` | For one action on one target, exit with the code a run would give at its first stop (9, 8, 7 or 2); for more, 9 when any is stopped, then 6 when any can't be told. 0 when it answers, without this flag. |
| `rules explain --groups` | With `--user`: the groups that user is in, as `a,b`, for a user the machine doesn't know. |
| `rules explain --output` | `text`, or `json` for one JSON object per answer. |
| `rules explain --targets` | Explain for these targets: names and patterns separated by commas, such as `'prod-*,staging'`, or `'*'` for all. |
| `rules explain --user` | Ask about this user instead of yourself, with the groups the machine finds for them. |
| `runs --action` | Only runs of this action, or of the actions under a system or resource. |
| `runs --change` | Only runs made under this change ticket, as it was given: a run counts if any of its invocations (a resume has its own) was made under it. |
| `runs --fleet` | Only the runs of this fleet run, by ID or the start of one. |
| `runs --limit` | Show at most this many runs. 20 when left out; 0 shows all. |
| `runs --output` | `text`, or `json` for one JSON object per run. |
| `runs --result` | Only runs with this result: `ok`, `failed` or `unfinished`. |
| `runs --target` | Only runs against this target. |
| `runs export --action` | Only runs of this action, or of the actions under a system or resource. |
| `runs export --change` | Only runs made under this change ticket, as it was given: any invocation of a run counts. |
| `runs export --output` | `csv` (the default), or `json` for one JSON object per run. |
| `runs export --result` | Only runs with this result: `ok`, `failed`, `parked`, `abandoned`, `unfinished`, `refused` or `unlocked`; another value is refused. |
| `runs export --since` | The start of the period. Needed: a date (midnight in your time zone), an RFC 3339 time, how long before `--until` (`90d`, `2w`), or `all`. |
| `runs export --target` | Only runs against this target. |
| `runs export --until` | The end of the period, not included: a date, an RFC 3339 time, how long ago, or `now` (the default). |
| `runs clean --action` | Only runs of this action, or of the actions under a system or resource. |
| `runs clean --dry-run` | Show the runs that would be removed; change nothing. |
| `runs clean --include-resumable` | Also remove runs that `--resume` could continue. |
| `runs clean --keep` | Keep the newest runs, this many, and remove the others. |
| `runs clean --older-than` | Remove the runs that ended longer ago than this, a [length of time](#lengths-of-time) such as `90d`, `2w` or `12h`. |
| `runs clean --target` | Only runs against this target. |
| `runs report --action` | Only steps of this action, or of the actions under a system or resource. |
| `runs due --output` | `text`, or `json` for one JSON object per run. |
| `runs resume-due --output` | `text`, or `json` for one JSON object per run and a summary. |
| `runs resume-due --change` | The change ticket the resumes are made under: given to each resume, for the targets that require one. There is no default. |
| `runs resume-due --reason` | Why these runs are resumed, such as `CHG-1234 scheduled cut-over`: given to each resume, for the targets that require a reason. There is no default. |
| `runs confirm --reason` | A note for the history, such as a ticket: one line. |
| `runs confirm --yes` | Don't ask for the yes. The checks still apply: who you are, that the run waits for the step, and that this tool's action is the one that waits. |
| `runs decline --reason` | Why the step is declined, one line, shown to the person running it. Required. |
| `runs report --limit` | Show at most this many steps. 20 when left out; 0 shows all. |
| `runs report --output` | `text`, or `json` for one JSON object per step. |
| `runs report --since` | From this time: a date, an RFC 3339 time, how long before `--until` (`30d`, `2w`, `36h`), or `all`. 30 days (`30d`) when left out. |
| `runs report --target` | Only runs against this target. |
| `runs report --until` | Up to this time: a date, an RFC 3339 time, how long ago, or `now`. `now` when left out. |
| `runs show --output` | `text`, `json` for the run as one JSON object, or `markdown` (`md`) for a change record to paste into a ticket. |

## Lengths of time

Wherever a flag or a field of the targets file takes a length of time (`runs clean --older-than`, `rot --older-than`, `runs report --since` when
given as how long ago, `--confirm-wait`, `plan_expires_after`, an inventory's `timeout`), it is written the same way: a whole number of days or
weeks, such as `30d` or `2w` (a day is 24 hours, a week 7 days), or a Go duration such as `36h`, `90m` or `30s`. A length such
as `1d12h` isn't read; write `36h`. Each flag and field has its own range, in its own row. `runs report --since` counts days and
weeks as calendar days, so `30d` ago is the same time of day across a clock change.
