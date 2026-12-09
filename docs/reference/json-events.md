# JSON events

With `--output json` a command writes one JSON object per line to stdout and nothing else. Everything a
person reads (the steps' own output, questions, the error) goes to stderr. [Running from CI, cron and
bots](../guides/ci-cron-and-bots.md) shows a run in use. In a shell, [jq](https://jqlang.org) picks out
what you need, such as each step's result of a dry run:

```sh
./tool notes site publish --dry-run --output json 2>/dev/null |
  jq -r 'select(.event == "step") | "\(.step): \(.result)"'
```

Each object has `v`, the schema version, and `event`, its kind. Fields with no value are left out.
`v` changes only when a change could break a reader: a field removed, renamed or given a new meaning.
New fields and events don't change it. Errors are the same text as in the text output, with secrets
redacted the same way.

A string that holds a character that prints as nothing or reorders the text around it (the zero-width and
bidirectional controls such as `\u200b` and `\u202e`, the other Unicode format characters, the line and paragraph separators), or a
control character such as `\u009b`, is written with a `\uXXXX` escape, in every `--output json` of every command. A reader that
decodes the line gets the exact text, so a program that compares or stores a field is not affected. A
field that a person will read, in a CI log or a chat message, still holds the text as it is once it is
decoded (`jq -r .step` prints the raw U+202E): escape it before showing it, as the text output does.

## The events

| Event | When |
|---|---|
| `start` | The run began. Fields: `run_id`, `process` (the steps' fingerprint), `dry_run`, `resume`, `params`, `target`, `reason`, `outside_window`, `plan`, `reverts`, `fleet`. |
| `step-start` | A step is about to be checked. Steps a resumed run skips have none. Field: `step`. |
| `ask` | A step needs the operator's answer: before the question, or when the run can't ask and the step fails. Fields: `step`, `kind` (`manual` or `gate`), `text`. |
| `credential` | A [credential made for the run](../guides/secrets.md#credentials-made-for-a-run) was made or ended. Fields: `result` (`credential-made`, `credential-revoked`, `credential-not-revoked` with `error`, or `credential-expired`), `lease`, `path`, `expires`. Never what the credential holds. |
| `step` | A step's result, with the same words the text output uses. Fields: `step`, `result`, and the others in [the fields](#the-fields-of-a-run-event). |
| `fleet` | A fleet run's summary, after the targets' own events and before `end`. See [the fleet event](#the-fleet-event). |
| `end` | The last line of a run of an action and of `apply`, unless the command line couldn't be parsed. `check`, `runs`, `runs show`, `runs report` and `plan show` write none. See [the end event](#the-end-event). |

## The fields of a run event

These are the fields of `start`, `step-start`, `ask` and `step`. In a fleet run the events of the
targets interleave, and every one carries `target`.

| Field | Meaning |
|---|---|
| `v` | The schema version. |
| `event` | The kind: `start`, `step-start`, `ask` or `step`. |
| `run_id` | The run's ID, on `start`. |
| `process` | A fingerprint of the action's steps, on `start`. |
| `dry_run` | `true` on `start` of a dry run. |
| `resume` | `true` on `start` of a resumed run. |
| `params` | The action's parameter values, on `start`. A target's secrets show as their references. |
| `target` | The target, on `start`, and on every event of a run that is one target of a fleet. |
| `reason` | Why the run was started (`--reason`), on `start`. |
| `change` | The change ticket the run was made under (`--change`), on `start`. |
| `standard` | `true` on `start` of a run made as a [standard change](../guides/safe-production-changes.md#standard-changes): its target lists the action, so it needed no plan. |
| `outside_window` | `true` on `start` of a run that began outside its target's maintenance window, by an override. |
| `plan` | On `start` of a run that carries out an approved plan: see [the plan](#the-plan). |
| `reverts` | The run an undo run reverts, on `start`. |
| `fleet` | The fleet run this run is one target of, on `start`. |
| `step` | The step's name, on `step-start`, `ask` and `step`. |
| `result` | The step's [result](#step-results), on `step`. |
| `kind` | `manual` or `gate`, on `ask`. |
| `lease` | The credential's ID, on `credential`. |
| `path` | Where the credential was made, such as `database/creds/app-prod`, on `credential`. |
| `expires` | When the credential ends by itself, on `credential`. |
| `handed_off` | `true` on an `ask` event, and on a dry run's `would-ask`, of a step [handed to another person](../guides/second-person.md). |
| `who` | With `handed_off`: who may confirm it. |
| `command` | With `handed_off`, on `ask`: what that person types to answer. |
| `text` | The instruction of a manual step or the summary of a gate, on `ask`; for a gate without a summary, the plan of the steps up to the next gate, when the run can ask. On `step`, the question of a dry run's `would-ask`. |
| `error` | Why a step failed, or why an attempt that will be repeated failed, on `step`; why a step is `unknown`, that is, what output its check is waiting for. |
| `changes` | What a dry run's `would-apply` would change, one change a line, when the step can say. |
| `attempt` | The number of the attempt, from 1, on a step whose [retries](../guides/timeouts-and-retries.md#timeouts-and-retries) allow more than one. Each attempt that failed but the last has a `retrying` result with `error` and `wait`. |
| `wait` | How long the runner waits before the next attempt, on `retrying`; how often it checks, on `waiting` and `would-wait`. |
| `within` | How long a step that [waits for a job](../guides/timeouts-and-retries.md#waiting-for-a-job-to-finish) waits at most, on `waiting` and `would-wait`. |
| `checks` | How many times a step that waits was checked, on `waited` and on its `failed` result. |
| `waited` | How long it waited, on `waited`. |
| `due` | When a parked step is due (UTC), on `parked` and `would-park`. |
| `scope` | On the events of a step of a process that another process [uses](../guides/composing-processes.md): the name the outer process gave the use, such as `standby` (`outer/inner` when uses nest). The step's name starts with it. |
| `scope_path` | With `scope`: the command path of the process the step is of, such as `db replica rebuild`. |

## The plan

The `plan` of a `start` event names the approved plan the run carries out.

| Field | Meaning |
|---|---|
| `id` | The plan's ID. |
| `planned_by` | Who made the plan. |
| `planned_at` | When, in UTC. |
| `approved_by` | Who approved it. |
| `approved_at` | When, in UTC. |

## Step results

The `result` of a `step` event, and of the same line in the [audit log](audit-log.md), except that a dry run
(`would-apply`, `would-skip`, `would-ask`, `would-wait`, `would-park`, `unknown`) writes no audit log, and `waiting` is an event only.

| Result | Meaning |
|---|---|
| `applied` | The check said not done, and the apply succeeded. |
| `skipped` | The check said done. |
| `resumed` | Recorded as completed by an earlier run, so not checked. |
| `not-undone` | A revert's result for a step that has no undo: the run changed it, and the revert can't change it back. |
| `failed` | The check or the apply returned an error. |
| `retrying` | An attempt failed and the step's limits allow another: the runner waits and tries again. |
| `would-apply` | A dry run: the check said not done. |
| `waiting` | A step that waits for a job: the check said not done, and the runner checks again. An event, not a line of the audit log. |
| `waited` | A step that waits for a job: the check said done after it said not done. |
| `would-wait` | A dry run of a step that waits for a job: the check said not done. |
| `parked` | A step that waits for a time with the process ended: the run is parked until `due`, and `--resume` goes on from there. The run's end is `parked`, not a failure. |
| `would-park` | A dry run of a step that would park the run. |
| `would-skip` | A dry run: the check said done. |
| `unknown` | A dry run of a step whose check needs an output that only an earlier step's apply would set. |
| `confirmed` | The operator answered yes, or `--yes` passed a gate. |
| `refused` | The operator answered something else, and the run stopped. |
| `would-ask` | A dry run: the step would ask the operator. |
| `credential-made` | A credential was made for the run. A line of the audit log; the event is `credential`. |
| `credential-revoked` | A credential was revoked: at the end of the run that made it, or by a later run for one that was left behind. |
| `credential-not-revoked` | Revoking a credential failed: it ends by itself at its `expires`, and the next run of the action on the target with the same values tries again. |
| `credential-expired` | A credential an earlier run left had ended by itself, so the next run only dropped its note. |
| `awaiting` | A step handed to another person: the run waits for them. A line of the audit log; the event is `ask`. |

## The end event

| Field | Meaning |
|---|---|
| `v` | The schema version. |
| `event` | `end`. |
| `result` | How the command ended: the word that goes with the [exit code](exit-codes.md). |
| `exit_code` | The exit code. |
| `error` | The error, when there is one. A `would-change` has none. |
| `target` | The target, on the `end` event of one target's run in a fleet run. |

## The fleet event

A fleet run writes one `fleet` event when its targets are done. See
[Running on many targets](../guides/fleets-and-inventories.md#running-on-many-targets).

| Field | Meaning |
|---|---|
| `v` | The schema version. |
| `event` | `fleet`. |
| `fleet_id` | The fleet run's ID, which `--resume --fleet` takes. |
| `results` | One [result](#a-fleet-result) for each target of the fleet. |
| `ok` | How many targets succeeded. |
| `failed` | How many failed. |
| `parked` | How many are parked: waiting for a time, not failed. |
| `refused` | How many were refused (a window, a plan or the rules). |
| `usage` | How many had a wrong command line. |
| `interrupted` | How many a signal stopped. |
| `not_started` | How many were not started because the fleet stopped. |
| `stopped` | Why the rest were not started, when a rule stopped the fleet: a failed canary, too many failures, or a store that didn't answer. |

### A fleet result

| Field | Meaning |
|---|---|
| `target` | The target. |
| `result` | How its run ended, with the same words as the `end` event's `result`. |
| `exit_code` | Its exit code. Left out for a target that never started. |
| `run_id` | Its run's ID. |
| `error` | Its error. |
| `note` | Why the target didn't start, or didn't run again. |
