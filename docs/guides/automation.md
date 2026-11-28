# Automation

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
  | `step` | `step`, `result`, `error`, `text`, `changes`, `attempt`, `wait`, `within`, `checks`, `waited` | A step's result, the same words the text output uses. `error` when it failed; `text` for a dry run's `would-ask`; `changes`, what a dry run's `would-apply` would change, when the step says. A step with [retries](timeouts-and-retries.md#timeouts-and-retries) has `attempt`, and a `retrying` result with `error` and `wait` for each attempt that failed but the last. A step that [waits](timeouts-and-retries.md#waiting-for-a-job-to-finish) has a `waiting` result with `wait` and `within`, then `waited` with `checks` and `waited`, or `failed` with `checks`; a dry run's is `would-wait`. |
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
  systems' own credentials are that. See [the guide](teams.md#who-may-change-what).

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
  can know what it did. See [the guide](rollback.md#undoing-a-run).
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
