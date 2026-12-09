# Safe production changes

## Maintenance windows

Production changes often may only happen in agreed windows. A target can say when runs that
change things are allowed, with `windows`, next to `confirm`, `require_reason` and `webhook`:

```json
{
  "targets": {
    "prod": {
      "require_reason": true,
      "windows": [
        {"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"},
        {"days": "sat,sun", "from": "08:00", "to": "12:00", "zone": "Europe/Berlin"}
      ]
    }
  }
}
```

- **`days`** are the days a window starts on: a list (`sat,sun`), a range (`mon-fri`, and
  `sat-mon` runs over the weekend into Monday), or both (`mon-wed,fri`), by their three-letter
  English names in any case. Left out, it is every day.
- **`from` and `to`** are 24-hour times in `zone`, such as `22:00`. `to` is when the window
  ends, so the last minute is the one before it, and `24:00` is the end of the day. A `to`
  before `from` runs past midnight: with `fri` and `22:00` to `05:00`, the window is open until
  Saturday 05:00. The two can't be the same; for the whole day, write `00:00` to `24:00`.
- **`zone`** is an IANA time zone name, written exactly as the database does, such as
  `Europe/Berlin` or `America/New_York`, or `UTC`. It is required, since a window without a
  zone means whatever the machine's is. A name in the wrong case (`europe/berlin`), which a
  Mac loads and Linux doesn't, is refused on both with the right one suggested, and so is a
  name with no region (`CET`, `EST`), which is a fixed offset with no summer time. The program
  carries the time zone database, so a container without one works.
- **Summer and winter time follow the zone.** A window is a time on the wall clock there: on
  the night the clocks go back, a window from 22:00 to 05:00 is an hour longer, and an hour
  shorter on the night they go forward. An hour that comes twice is in the window both times,
  and one that is skipped never is.
- **The file is checked when it is read**, so a bad day, time or zone, a `from` and `to` that
  are the same, a missing zone or a misspelled key is an error that names the target and the
  window, and exit code 2, before any run starts.

Outside every window, a run against the target is refused before any step is checked, with exit code 7 (its own, so cron and CI can tell it from a wrong command line) and a message that names
the windows and says when the next one opens, in the window's zone and, when it differs, in
yours:

```console
$ ./guide --target prod site release deploy --version 1.4.0 --reason "CHG-1234 release 1.4.0"
Error: target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin; sat,sun 08:00-12:00 Europe/Berlin); the next one opens Tue 2026-11-24 22:00 CET; to run now anyway, give --outside-window and --reason
```

- **`--outside-window` runs anyway,** and only together with `--reason`, which says why the run
  can't wait for the window (`--outside-window` alone is refused with exit code 2). The
  override is recorded: the audit log's start line has `"outside_window":true`, `runs` shows
  `[outside the window]` before the reason, `runs show` says it in a line of its own, the
  [change record](run-history.md#run-history) has a `Window` row, the JSON start event has `outside_window`,
  and the target's webhook message says "started by you outside the maintenance window". Given
  inside the window, the flag changes nothing and isn't recorded.
- **Only a run that changes things is held to the window.** A dry run, `check`, `runs`, `docs`
  and `config show` are always allowed; `config show` lists each target's windows.
- **The window counts at the start.** A run that starts inside the window isn't stopped when
  the window ends. `--resume` is a new start: outside the window it needs the override and a
  reason, which is recorded for that resume and not for the run's first start.

## Approved plans

Some changes need a second pair of eyes before they happen. A plan is a dry run saved to a
file: someone else approves it, and `apply` runs that plan and nothing else.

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

1. **Plan.** `--plan FILE` on any action does the dry run, as `--dry-run` does, and saves what
   would happen: the action, the target, the values (secret references, never secrets), the
   steps' fingerprint, each step's result and what it would change, who planned it and when,
   and the `--reason`. It doesn't overwrite a file, since that may be an approved plan, and it
   can't be used with `--resume`. Planning needs no window and no approval: it changes nothing.
2. **Show and approve.** `<tool> plan show FILE` prints the plan as a dry run prints one, with
   who planned it, when it expires and whether it is approved (`--output json` prints the
   file). `<tool> plan approve FILE` records who approved it and when. The person who planned
   it can't approve it; an approved, expired or applied plan can't be approved again.
3. **Apply.** `<tool> apply FILE` takes no values: it runs the plan's action with the plan's
   values against the plan's target, and with the plan's `--reason` unless it is given its own.
   It refuses, with exit code 8, a plan that isn't approved, has expired, was edited or was
   applied; one whose target's setting for a value is not what the plan was made with; and one
   whose steps are not the same (the fingerprint changed). Then it runs the checks again
   before it changes anything: a step the plan found already done that would change something
   now stops it before any step runs ("the systems changed since the plan was made: make the
   plan again"), and so does a step that would now make another change than the one the plan
   shows, since what was approved is that diff, that SQL or that change. (A step with nothing
   to describe is compared as it is: it changes something, or it doesn't.) A step planned to change that is done by now is skipped, as in any run. And the
   run itself won't apply a step the plan found done: one that stops being done while the run
   goes on fails at its check, exit code 8, having changed nothing. Manual steps still ask,
   gates still ask or take `--yes`, and the maintenance window and `require_reason` apply to
   `apply` as to any run (`--outside-window` with a `--reason` works).
4. **After it ran.** The plan file records who applied it and the run's ID, and the run's audit
   log names the plan, so it can't be applied twice: not from the file, and not from a copy of
   it or a file with its marks deleted, which `apply` refuses when the target's audit log on
   this machine already holds a run of that plan. (A copy applied on another machine, or with another `--state-dir`, isn't seen until
   the history is shared, and `runs clean` removes what it reads.) If an apply fails part-way, or its process is killed, the plan records
   the run it started as the run begins: fix the cause and run
   `<tool> apply FILE --resume`, which continues that run (the plan's own, not another one's)
   with the same checks, including the comparison of what each step would change (steps the
   failed run finished are done now and aren't compared; one it left part-done needs a new
   plan). A plain `apply` of a started plan is refused, with that hint. The plan's expiry binds
   a resume too: once it has expired, the rest needs a new plan and a new approval.

A target can ask for all of this, and set how long a plan can be used:

```json
{"targets": {"prod": {"require_plan": true, "require_reason": true, "plan_expires_after": "8h"}}}
```

`"require_plan": true` makes a plain run, or a `--resume`, against the target exit with code 8 and
a hint; a dry run and `--plan` are allowed. `"plan_expires_after"` is a length of time between a minute
and 90 days (`"36h"`, `"30d"`; see [lengths of time](../reference/commands.md#lengths-of-time)); a day when left out. The audit log's start line has a `plan` object (`id`,
`planned_by`, `planned_at`, `approved_by`, `approved_at`) for a run that carried out a plan, the JSON
start event has it too, `runs show` has a `plan` line and the [change record](run-history.md#run-history) a
`Plan` row; who applied it is the run's user.

### Standard changes

A routine action that is the same every time, such as a nightly backup, needn't wait for someone to
approve a plan each night. A target can list it:

```json
{"targets": {"prod": {"require_plan": true, "standard": ["db backup run"]}}}
```

On that target `db backup run` runs without a plan; every other action still needs one. The list is
exact: `"db backup run"` is that one action, and `"db backup"` is refused when the file is read,
since a part of a path would also cover an action added next month, and a new action must be listed
on purpose. A path that names no action is refused too, so a typo can't leave an action needing a
plan with no word said. An action made of others is standard only when it and each action it uses
are listed. A resume or a revert of a listed action needs no plan, as the run didn't; a fleet judges
each target by its own list.

Only the plan is skipped. Who may run it (`rules.run`), the maintenance window, `require_reason`,
`require_change`, `confirm`, `rules.confirm` and the webhook all apply. The run is recorded as a
standard change: `"standard": true` on the audit log's start line and the JSON start event, `standard`
in `runs --output json`, a `standard` line in `runs show`, a `Standard` row in the change record
and the webhook message's `standard` field, so an auditor can list the standard runs and compare them
with the target's list.

**Standard and `require_plan` protect as much as the targets file is shared and reviewed.** Where
the file is committed and reviewed by the people who keep the list of standard changes, a listed
action is one that someone besides its author decided needs no approval. Where each operator keeps
their own file, listing an action is approving it yourself, which is no weaker than deleting
`require_plan` from that file, but it is not another person's approval.

**What this is, and isn't.** It is a process control and an evidence trail on machines the
team trusts. User names come from the operating system: nothing proves a person is who the
file says, and a second user account on the same machine is a second pair of eyes only if
people use them so. A digest and sums make a plan edited by hand refuse to run, but anyone who
can write the file can recompute them. So keep plans where only the team can write: attach
them to the change ticket, or commit them to a repository with review, and treat the approval
in the file as one record next to the ticket's own.
