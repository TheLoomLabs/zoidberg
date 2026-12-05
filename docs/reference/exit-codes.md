# Exit codes

A tool built with zoidberg ends with an exit code that says how the command ended, so a script,
a CI job or a cron job can tell the outcomes apart. A tool's `main` passes the error from
`Execute` to `cli.ExitCode`, as the `main.go` that `zoidberg init` writes does:
`os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))`.

`go run` hides the code: it prints `exit status N` and exits 1 itself. To read a tool's exit code, build it (`go build`) and run the binary.

With `--output json` a run of an action, and `apply`, ends with an [`end` event](json-events.md), unless
the command line couldn't be parsed, and its `result` names the code and its `exit_code` is the code
itself. `check`, `runs`, `runs show`, `runs report` and `plan show` write no `end` event: their exit code is the
only word on how they ended.

## The codes

| Code | Constant | `result` | Meaning |
|---|---|---|---|
| 0 | `ExitOK` | `ok` | The run succeeded, or a dry run, `--help` or `docs` printed what was asked. |
| 1 | `ExitFailed` | `failed` | A step failed or was refused, or the run couldn't keep its state. `--resume` continues it. `docs --check` also exits 1 when the file is out of date, `lint` when it found something, and `rehearse` when an action broke. |
| 2 | `ExitUsage` | `usage` | A wrong command line: an unknown flag or command, a missing parameter, `--resume` with nothing to resume or with steps that changed. |
| 3 | `ExitNeedsPerson` | `needs-person` | A manual step or gate needed a person, and the run couldn't ask. |
| 4 | `ExitLocked` | `locked` | Another run of the same action is in progress. |
| 5 | `ExitWouldChange` | `would-change` | A dry run with `--exit-code`, or `check`, found a step that would change something. A gate or manual step that would ask doesn't count. |
| 6 | `ExitCouldntCheck` | `could-not-check` | `check` couldn't check an action (a check failed, or a run of it is in progress), or checked none; `lint` could build the steps of none; `rehearse` ran none of its actions (all were skipped). |
| 7 | `ExitOutsideWindow` | `outside-window` | The target's maintenance window is closed, and `--outside-window` wasn't given. |
| 8 | `ExitPlanRefused` | `plan-refused` | A plan can't be used: it isn't approved, has expired, was applied, was edited or is out of date; or the target needs a plan. |
| 9 | `ExitNotAllowed` | `not-allowed` | The target's rules don't let this user do it: run, resume, apply, revert, run outside the window, or approve a plan. |
| 10 | `ExitFleet` | `mixed` | A fleet run (`--targets`): the targets that didn't succeed ended in different ways, such as one failed and one refused. When they all ended the same way, the run exits with that code, so one failure among forty exits 1; the summary says which targets succeeded. Targets that were not started because `--canary`, `--max-failures` or a store that didn't answer stopped the fleet don't change the code: the ones that did not succeed do, so a fleet that was stopped never exits 0. |
| 11 | `ExitRotted` | `rotted` | `rot --exit-code` found a process that may have rotted: the report lists it. Without the flag `rot` exits 0 when it made the report. |
| 12 | `ExitParked` | `parked` | The run is parked: a step waits for a time, and the process ended. Not a failure: `--resume` goes on once the time has come, and before then it exits 12 again, saying when. A cron line can treat 12 as fine. A new run over a parked one is refused with 4, and a resume is held to the target's window, reason and rules as any resume is, so it can also exit 7, 2 or 9. See [parking a run](../guides/timeouts-and-retries.md#parking-a-run-for-hours-or-days). |
| 129 | `ExitHangup` | `hangup` | SIGHUP stopped the run, as when an ssh session drops. `--resume` continues it. |
| 130 | `ExitInterrupted` | `interrupted` | SIGINT (Ctrl-C) stopped the run. `--resume` continues it. |
| 143 | `ExitTerminated` | `terminated` | SIGTERM stopped the run. `--resume` continues it. |

An error that the tool doesn't give a code of its own comes from reading the command line, and
exits 2.

## Using them

- A cron job or CI step that only needs to know whether something is wrong can test for non-zero.
  One that reacts differently can test for 5 (drift), 7 (outside the window) or 8 and 9 (a plan or
  the rules refused it); see [Automation](../guides/automation.md#automation) and
  [Running from CI, cron and bots](../guides/ci-cron-and-bots.md).
- Codes 1, 3, 129, 130 and 143 leave a run that `--resume` can continue.
- Every tool prints this table in its own `docs` output.
