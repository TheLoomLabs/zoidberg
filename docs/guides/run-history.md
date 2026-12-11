# Run history

Every run of every action is in its audit log, and `runs` lists them, newest first. Here are
two failed deploys, each started with a `--reason`: a run that failed at `upload` and was
resumed with the token and `--yes`, and a deploy of 1.3.9 (your login appears where these show
`you`):

```console
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
2026-11-22 19:39:20  site release deploy  -       failed at announce  you   d2e68430  notice=5 version=1.4.0  CHG-1234 release 1.4.0
$ go run ./examples/guide runs show d2e68430
run      d2e68430-b18a-4eb1-938d-ed6d7c50db72
action   site release deploy
values   notice=5 version=1.4.0
started  2026-11-22 19:39:20 by you
reason   CHG-1234 release 1.4.0
result   failed at announce
steps:
  19:39:20  started     by you: CHG-1234 release 1.4.0
  19:39:20  applied     releases-dir
  19:39:20  applied     build
  19:39:20  failed      upload: env:GUIDE_UPLOAD_TOKEN: the variable is not set
  19:39:20  ended       failed
  19:39:21  resumed     by you: CHG-1234 with the token
  19:39:21  resumed     releases-dir
  19:39:21  resumed     build
  19:39:21  applied     upload
  19:39:21  confirmed   go-live (--yes, you)
  19:39:21  failed      announce: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
  19:39:21  ended       failed
continue it with: guide site release deploy --notice=5 --version=1.4.0 --resume
```

- **`runs`** shows when each run started, the action, the target, the result and the step it
  failed at, who started it, the start of its ID, its values and its first `--reason`.
  `--action` keeps the runs of one action, or of all actions under a system or resource
  (`--action "site release"`); `--target` and `--result` (`ok`, `failed` or `unfinished`)
  filter too, and `--limit` (20 by default, 0 for all) caps the list. `--change CHG-1234` keeps the
  runs made under that [change ticket](targets.md#reasons-and-webhooks), as it was given: a run counts if any of its
  invocations did, and the REASON column starts with `[CHG-1234]` for a run that has one.
- **`runs show RUN`** takes an ID, or enough of its start to name one run. It shows each
  invocation's start (who started it, and why), every step's result with its error and who
  answered, and how each invocation ended. When the run's state still holds it, it ends with
  the command that continues it: the run's values as flags, except those its target sets,
  and the `--state-dir` and `--config` that `runs` was given.
- **A run is `unfinished`** when its last invocation started and wrote no end: it is still
  running, or it was killed. A log written by an old version of zoidberg, before audit logs had start and end lines, lists with
  the user blank, and with no result unless a step failed.
- **`runs show RUN --output markdown`** (or `md`) writes the run as a Markdown change record
  for a ticket, a wiki or a postmortem. It has the action and target, who started the run and
  why (`--reason`), when it started and ended (in UTC), its result, the run's ID and the
  fingerprint of its steps, and the values. Each step is a row: its result in words (`done`,
  `already done`, `done in an earlier attempt`, `failed`, `refused`, `confirmed`), how long it
  took, and who confirmed a manual step or gate. A resumed run has a section for each attempt,
  with who started or resumed it and when, and the errors are listed at the end. For a change
  ticket, run `./guide runs show d2e68430 --output markdown` after the deploy and paste the
  output. The audit log has no step outputs, so the record has none, and a dry run writes no
  audit log, so it has no record. What came from the log is shown, not interpreted: names,
  values and errors are code spans, the rest is escaped, and invisible characters are escapes,
  so a step name or an error can't add a heading, a link or a table cell. [A change record](#a-change-record)
  shows one.
- **Both take `--output json`**: `runs` writes one object per run, `runs show` the run with its
  audit lines. A line in an audit log that isn't an audit record, or a log that can't be read,
  is skipped with a warning on stderr, and the rest still list. A half-written line, which is what a crash leaves
  (see [the audit log](../reference/audit-log.md)), is skipped with a warning of its own.

They read the audit logs and state files and nothing else, so they show only what the audit
log holds: parameter values and secret references. An error or value there can hold a remote server's text;
both print its control characters as escapes such as `\x1b`, so it can't move the cursor,
change colours or retitle the terminal. So are the characters that print as nothing or change
how the text around them reads: the zero-width and bidirectional controls such as `\u200b` and
`\u202e`, the other Unicode format characters, and the line and paragraph separators. A manual
step's instruction, a gate's plan and the text of `docs` are printed the same way, so text
copied from a runbook can't hide anything. The zero-width joiner and non-joiner (`\u200d`,
`\u200c`) stay, since emoji sequences and Persian and Indic scripts need them. `--output json` keeps the text exact, and writes those characters as `\uXXXX` escapes, so a line that is printed as it is shows them too ([JSON events](../reference/json-events.md)).

## A change record

Change management wants every production change in a ticket, and an incident wants a timeline.
Here is the record of a publish that failed and was resumed:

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

## Measuring a recovery

A recovery drill (restore from a backup, fail over) is judged against a recovery time objective. A
target can say how long an action should take, in the targets file, which is where the owner of the
objective sets it:

```json
{"targets": {"prod": {"recovery_time": {"db restore run": "30m"}}}}
```

A run of `db restore run` on `prod` is then recorded with that `recovery_time` on its start line, so
a drill keeps the objective it was made under even if the file is edited later. The time is
measured from the run's first start to its final end, as `runs` shows them: it includes manual steps,
gates, waits, and the gap between a stop and the `--resume` that continued it, as a real recovery
would have. A run that ended `ok` is judged `within` the time (or exactly on it) or `over` it; one
that failed, parked or hasn't ended shows its time so far and is not judged. A resumed run is judged
by the objective its first start had.

- **`runs`** says it in the RESULT column: `ok in 22m0s (target 30m)`, or `ok in 41m0s (over target 30m)`.
  The result stays `ok`, so `runs --result ok` finds it. A run with no recovery time shows `ok` as before.
- **`runs show`** has a `recovery` line, and `--output markdown` a Recovery row in the change record.
- **`runs --output json`** has `recovery_time`, `elapsed_seconds` and, for a run that ended ok,
  `recovery` (`"within"` or `"over"`).
- **When it was last drilled** is the newest `ok` run of the action on the target: `runs --action "db restore run" --target prod`,
  or `last_ok` in `rot --output json`.

To measure a recovery, resume a stopped run rather than starting it again: a new run counts only its
own time. Any `ok` run of a listed action is judged, a real recovery as much as a drill, and so is a
`rehearse` run on a target that lists it (the cheapest drill). A fleet judges each target's run by
that target's own entry, and an `apply` is measured from the apply's start, not from when the plan was
made. An undo is no recovery: a `--revert`, the undo of `--undo-on-failure` and a rehearsal's undo are recorded with no recovery time and are never judged. Recovery point objectives (how much data may be lost) and a schedule for drills are not measured or kept.

## Exporting runs for an audit

An audit asks for the evidence of a period: every change made in the quarter, who ran it, under which
ticket, who confirmed it, how it ended. `runs export` writes one row for each run:

```sh
mytool runs export --since 2026-10-01 --until 2027-01-01 > q4.csv
mytool runs export --since all --change CHG-1234 --output json
```

- **The period.** `--since` is needed, so that a file is never quietly a partial one. A date is
  midnight in your time zone, and `--until` is not included, so `--until 2027-01-01` ends with
  31 December. The window is printed on stderr in UTC, and every time in the file is UTC (RFC 3339).
  A run is in the period when **any record of it** is: a run begun on 30 September, stopped, and resumed
  on 2 October, when the change was made, is in both quarters' files. Its `started` is still its first
  start.
- **The columns** (`--output csv` has a header row and RFC 4180 rows): `run_id`, `action`, `target`,
  `run_by` (everyone who started or resumed it, in order), `started`, `ended` (empty for a run that
  hasn't ended), `result`, `reason`, `change` (every ticket), `standard`, `plan_id`, `planned_by`,
  `approved_by`, `approved_at`, `confirmed_by` (those who confirmed a step, not those who declined one),
  `outside_window`, `recovery_time`, `elapsed_seconds`, `recovery`, `fleet` and `reverts`. Several people
  or tickets in one cell are joined by `; `. A run from before a column was recorded leaves it empty. The
  runs' values are not written: `runs show` has them. `--output json` writes the same fields, one object a
  line, with the lists as lists.
- **A refusal is a row** (`result` `refused`), as is a broken lock (`unlocked`): the history keeps attempts,
  and an auditor may want them.
- **Text in a spreadsheet.** A cell that begins with `=`, `+`, `-` or `@` gets a `'` in front, so that a
  spreadsheet shows a reason or a ticket that looks like a formula as text, and doesn't run it: the ticket
  `-5` reads `'-5` in the file. Invisible and bidirectional characters are written as escapes, as in every
  other output.
- **Order and memory.** It reads one audit log at a time and writes its rows before reading the next, so
  the file is never held whole, and the most it holds is the runs of the busiest one log in the period. The
  rows go log by log, the newest run first within one: sort by `started` in the spreadsheet.
- **A file that isn't whole says so.** A log that can't be read (a permission), or that has a line that isn't
  a record (damage: text that isn't JSON, a record with a wrong field, bytes that aren't valid UTF-8; the run on it could be missing, with its ticket), is named on stderr
  with how many lines were left out, the command exits with code 1, and the rows it could read are still
  written: check the exit code before an audit file is handed over. A half-written line, the front of a record cut short, which is what a crash or
  a full disk leaves, is not damage: the export warns on stderr, naming the file and the line, skips it and exits 0 when
  nothing else is wrong. The run it belonged to may read as unfinished, so look at the warning when a run you expect is not there. `--result` takes one of `ok`, `failed`, `parked`,
  `abandoned`, `unfinished`, `refused` or `unlocked`; another word is refused, so a typo isn't an empty file.
- **Not covered:** each step (`runs show`), the values, a PDF, and a signature or checksum of the file
  (`sha256sum` it, and keep the sum with it).

## Which manual step to automate next

Once a runbook is a process, the audit log knows which steps still wait for a person, how
often they run and how long people take. `<tool> runs report` ranks the manual steps of all
actions by the time spent on them, over the last 30 days unless you say otherwise, so you
automate the one that costs the most first:

```console
$ ops runs report
ACTION             STEP                         RUNS  TOTAL    TYPICAL  LONGEST  CONFIRMED BY
db orders restore  restore-the-latest-snapshot  9     4h20m0s  30m0s    40m0s    ana (5), ben (2), carl (2)
db orders restore  stop-the-writers             9     34m0s    3m40s    5m0s     ana (5), ben (2), carl (2)
db orders restore  confirm-the-row-count        9     18m0s    2m0s     3m0s     carl (9)
db orders restore  page-the-on-call             9     15m0s    1m40s    2m20s    ana (5), ben (2), carl (2)
```

- A step's time is how long after the audit line before it, the previous step's result or the
  run's start, the operator confirmed it. A resumed run starts with a line of its own, so the
  pause between an interruption and the resume isn't counted. A person who leaves the prompt
  open is: the total includes such a wait, and the typical time, the median, doesn't. Rows are
  ranked by total time, then by how often the step was confirmed.
- A row is a step of an action: its runs, how many times it was confirmed, the total, typical
  and longest time, and who confirmed it and how often. A step is in the window when its
  confirmation is: `--since` and `--until` take a date (`2026-10-01`), an RFC 3339 time, or how
  long ago (`30d`, `2w`, `36h`); `--since all` reads the whole history. A start given as how long ago counts back from
  `--until`, so `--until 2026-10-01` alone reports the 30 days before it. `--action`, `--target`
  and `--limit` work as in `runs`.
- Only steps that asked a person count: a manual step confirmed, not one whose `Done` said it
  was done, one that was refused, or a gate. Steps you have automated since stop appearing
  once the window has passed them.
- `--output json` writes one object per step: `action`, `step`, `runs`, `confirmed`,
  `total_seconds`, `typical_seconds`, `longest_seconds`, `users` (each with `user` and `count`),
  `first` and `last`.
- Audit lines record whether a step was a manual step or a gate (`"kind"`). In a log written by an
  old version of zoidberg, a gate is told apart only by `"yes":true`; the others are read as manual steps,
  so a gate you answered at the prompt can be among them. The report says so on stderr, and
  marks those rows `assumed_manual` in JSON. An old log without start lines has no
  line to time its first step from, so that step counts as taking no time.
- The window rests on the clock, as `runs` does: lines written after the clock was set back
  are placed by their time, so a window can miss runs written then; `--since all` finds them.
- It reads the audit logs as `runs` does, from the end of each log, and stops at the first run
  from before the window, so a long history costs only the window.

## Which processes may have rotted

A process nobody has run for months has probably drifted from the systems it touches. `<tool> rot` reads the
history and lists the processes you would hesitate to run tonight, with the reason for each:

```console
$ ops rot
ACTION               LAST OK                WHY
db replica rebuild   never                  never run
site release deploy  2026-09-02 on staging  last succeeded 90 days ago, more than 30 days; only ever succeeded on staging, never on a production target
site cert renew      2026-11-28 on prod-1   the last run failed on prod-2 (run 1a2b3c4d, 2 days ago)
3 of 40 processes may have rotted
```

- **Why a process is listed**, as `reasons` in JSON: `never-run`; `never-succeeded`; `stale`, when its last successful
  run ended longer ago than `--older-than` (30 days when left out); `last-failed`, when the newest run on some target
  failed, or was stopped and never resumed or reverted (a run that is still going isn't); `parked-overdue`, when the newest
  run on some target is [parked](timeouts-and-retries.md#parking-a-run-for-hours-or-days) and was due more than a moment ago
  (a park that isn't due yet is waiting, not rot); `staging-only`; and `changed`,
  when its steps or Version differ from those of its last successful run, so that run no longer proves the process.
- **`staging-only`** needs a target marked `"production": true` in [the targets file](../reference/targets-file.md).
  Nothing is guessed from names. With no target marked, the reason is never given and the report says so. A run on a
  target the file doesn't know, or with no target at all, isn't shown to be on staging, so it blocks the reason.
- **A process another process uses** counts through the runs of the one that uses it, and the report says `via`. The run
  counts as ok when the outer run ended ok, and as failed or stopped only when that is where the outer run stopped.
  A run that fails elsewhere says nothing about it. Reverting the outer run undoes its uses too.
- **A fleet** counts as a run on each target. A revert, a refused run and a dry run aren't runs of the process.
- `--exit-code` exits with 11 when any process is listed, so cron or CI can tell "rotted" from 2, "couldn't report".
  `--action` narrows the report, `--all` lists the healthy processes too, and `--output json` writes one object per
  process (`action`, `reasons`, `runs`, `last_ok` with the newest successful run on each target) and a last `summary` line.
- It reads the whole history once, through the same reading as `runs`, so a long history costs time: `runs clean` keeps
  it short. A log it can't read is warned about on stderr and the summary says the report may be incomplete.
  The history of an action the tool no longer has is left out.

## Removing old runs

Audit logs and state grow with every run. `runs clean` removes old runs, their audit lines and
their state: `--older-than 90d` (or a duration such as `12h`) removes the runs that ended longer
ago than that, and `--keep 50` keeps the newest 50 and removes the rest. Given both, a run goes
only when it is old and not among the newest. `--action` and `--target` pick the runs it looks
at, as for `runs`, and `--keep` counts only those. `--dry-run` lists what would go and changes
nothing. Here, with the two failed deploys above, keeping the newer one:

```console
$ go run ./examples/guide runs clean --keep 1 --dry-run
would remove 0 runs
kept 1 run that --resume can continue; --include-resumable removes them too
$ go run ./examples/guide runs clean --keep 1 --include-resumable
STARTED              ACTION               TARGET  RESULT              RUN
2026-11-22 19:39:20  site release deploy  -       failed at announce  d2e68430
removed 1 run
$ go run ./examples/guide runs
STARTED              ACTION               TARGET  RESULT              USER  RUN       VALUES                  REASON
2026-11-22 19:39:22  site release deploy  -       failed at announce  you   fc2b0a17  notice=5 version=1.3.9  CHG-1230 roll back
```

- **A run `--resume` can continue stays**, and so does its state, unless `--include-resumable`
  is given: above, the 1.4.0 deploy could still be resumed.
- **An action that is running is left alone.** `runs clean` takes the lock a run holds, one run
  directory at a time, and skips a directory whose lock a run holds, with a warning. A run
  started in the moment its directory is being cleaned fails at once with exit code 4, as when
  another run is in progress, and changes nothing; start it again. When `runs clean` is
  scheduled next to scheduled runs, run it when they don't, or have the runs retry on exit
  code 4.
- **The audit log stays whole.** A run only appends to its log, and only while holding its
  lock. `runs clean` holds the same lock while it writes a new log without the removed runs'
  lines and renames it over the old one, so no line a run writes is lost, and a reader sees the
  old log or the new one, never part of each. The new log keeps the old one's owner, group and
  mode, so the runs can go on writing it; a clean that can't give it them (run by another user,
  not root) leaves that log alone. A line that isn't an audit record stays. A directory left with no runs
  is removed.
- **A directory it can't clean** is reported with a warning, the others are still cleaned, and
  `runs clean` exits with code 1. Two cleans at once each leave the other's directories alone,
  as they would a running action's, and between them remove everything.
