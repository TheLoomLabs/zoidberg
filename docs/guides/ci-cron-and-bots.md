# Running from CI, cron and bots

A tool runs the same without a person at the terminal, and its exit code says how the run
ended. To start one from a schedule or an alert, see [Running from a schedule or an alert](schedules-and-alerts.md). To see the codes, build the tool rather than using `go run`:

| Code | Meaning | What to do |
|---|---|---|
| 0 | The run succeeded. | |
| 1 | A step failed or was refused. | Read the error and fix the cause, then `--resume`. |
| 2 | A wrong command line: an unknown flag, a parameter value that fails its check, or `--resume` with nothing to resume or with changed steps. | Fix the command. |
| 3 | A manual step or gate needed a person, and the run couldn't ask. | Have a person run it, or give the step a `Done`. |
| 4 | Another run of the same action, with the same parameters (`SameRun` ones aside), is in progress. | Try again later. |
| 129, 130, 143 | SIGHUP, SIGINT or SIGTERM stopped the run. | `--resume`. |

Codes 5 to 10 are for drift, a failed check, a closed maintenance window, a refused plan or rule, and a
fleet that ended in different ways: [Exit codes](../reference/exit-codes.md) lists them all.

`--output json` writes the run to stdout as JSON, one event per line, and everything a person
reads to stderr. Here a CI job deploys 1.5.0 and passes the gate with `--yes`. The manual
step still needs a person, so the run stops there with code 3, and its `ask` event says what
the person has to do:

```console
$ go build -o guide ./examples/guide
$ ./guide site release deploy --version 1.5.0 --yes --output json </dev/null; echo "exit $?"
{"v":1,"event":"start","run_id":"b938e19f-447c-4243-b0a5-39f461e3ba8d","process":"c257c95194b011f0","params":{"notice":"5","version":"1.5.0"}}
{"v":1,"event":"step-start","step":"releases-dir"}
{"v":1,"event":"step","step":"releases-dir","result":"skipped"}
{"v":1,"event":"step-start","step":"build"}
{"v":1,"event":"step","step":"build","result":"applied"}
{"v":1,"event":"step-start","step":"upload"}
{"v":1,"event":"step","step":"upload","result":"applied"}
{"v":1,"event":"step-start","step":"go-live"}
{"v":1,"event":"step","step":"go-live","result":"confirmed"}
{"v":1,"event":"step-start","step":"announce"}
{"v":1,"event":"ask","step":"announce","kind":"manual","text":"Post in #releases that 1.5.0 goes live in 5 minutes."}
{"v":1,"event":"step","step":"announce","result":"failed","error":"a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)"}
{"v":1,"event":"end","result":"needs-person","exit_code":3,"error":"step \"announce\": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)"}
exit 3
```

The same run as text:

```console
$ ./guide site release deploy --version 1.5.0 --yes </dev/null; echo "exit $?"
with notice=5 version=1.5.0
skipped     releases-dir
skipped     build
skipped     upload
confirmed   go-live
failed      announce
Error: step "announce": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
exit 3
```

- Stdin that isn't a terminal already means nobody can answer; `--non-interactive` says so
  explicitly, for a job that does have a terminal.
- Pass `--yes` only from a job that is meant to go past gates unattended. It never answers
  manual steps.
- The last JSON line is always the `end` event, unless the command line couldn't be parsed.
  [JSON events](../reference/json-events.md) lists every event and field.
- A run started with `nohup`, or in the background of a script, keeps the signals it was
  started with ignored, so it isn't stopped when the session ends.

## Checking for drift

Someone edits a server by hand, a file is deleted, a role is dropped: the system no longer
is what the process leaves. `--dry-run --exit-code` finds that without changing anything: it
exits 0 when no step would change anything, 5 when one would, and 1 when a check fails, as
any run does. Once 1.4.0 is deployed, nothing has drifted. The gate still would ask,
since a gate asks on every run, but that isn't a change, and neither is a manual step that
would ask. Then a release directory is deleted:

```console
$ ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-skip  build
would-skip  upload
would-ask   go-live
would-skip  announce
would-skip  make-current
exit 0
$ rm -r "${TMPDIR:-/tmp}/zoidberg-guide/releases/1.4.0"
$ ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-apply build
would-skip  upload
would-ask   go-live
would-skip  announce
unknown     make-current (step "build" has not set output "dir" yet)
2 steps would change something
exit 5
```

An `unknown` step counts as a change: it can't be known not to be one. A check that can't run
is a failure, not drift:

```console
$ GUIDE_UPLOAD_TOKEN= ./guide site release deploy --version 1.4.0 --dry-run --exit-code; echo "exit $?"
with notice=5 version=1.4.0
would-skip  releases-dir
would-apply build
failed      upload
Error: step "upload": check: env:GUIDE_UPLOAD_TOKEN: the secret is empty
exit 1
```

A cron job or a scheduled CI job can then tell the three apart:

```sh
./guide site release deploy --version 1.4.0 --dry-run --exit-code > drift.log 2>&1
case $? in
0) ;;
5) mail -s "deploy 1.4.0 drifted" ops@example.com < drift.log ;;
*) mail -s "drift check failed" ops@example.com < drift.log ;;
esac
```

With `--output json`, the `end` event's `result` is `would-change` and its `exit_code` 5, and
each `would-apply` step event carries `changes`.

### Every action at once

With more than one action, or more than one target, scripting a dry run for each is a chore.
`./guide check` runs the checks of every action, changes nothing, asks nothing, and says which
actions are in place, which would change and which steps, and which couldn't be checked. An
action's values come from the target, as a run would get them, so a tool with many actions
gives its targets the settings they need. `deploy` needs `--version`, which no flag can give
a check, so without a target it is reported as not checked. That isn't a failure of the
action, so beside actions that were checked it leaves the exit code alone; but a check that
verified nothing exits 6, so a job can't pass on it. With a
[targets file](targets.md) that gives the `prod` target `{"settings": {"version": "1.4.0"}}`, the same
check, before 1.4.0 was deployed:

```console
$ ./guide check; echo "exit $?"
site release deploy  not checked: needs --version
site release hotfix  not checked: needs --version
2 actions: 0 in place, 0 would change, 0 couldn't be checked, 2 not checked
nothing was checked: every action needs a value; give --target, or set a default target in the targets file
exit 6
$ ./guide check --target prod; echo "exit $?"
on target prod
site release deploy  would change: releases-dir, build, upload, make-current (a person would do go-live, announce)
site release hotfix  would change: hotfixes-dir, release/releases-dir, release/build, release/upload, release/make-current, note-hotfix (a person would do release/go-live, release/announce)
2 actions: 0 in place, 2 would change, 0 couldn't be checked, 0 not checked
2 actions would change something
exit 5
```

The exit code is 0 when everything is in place and 5 when anything would change, as for
`--dry-run --exit-code`. It is 6 when an action couldn't be checked, such as a host that is down or a
secret that isn't set, or when nothing was checked at all. A dry run exits 1 for a check that can't run,
where `check` exits 6. An action whose run is in progress is one `check` can't check (6), while a dry run takes
no lock and exits 0 or 5. The error is listed with the action and the others are still checked; 6 wins over 5
because the report is incomplete.
`--action "site release"` checks only that system, resource or action, and `--output json`
writes one object per action, with `status` `in-place`, `would-change`, `could-not-check` or
`not-checked`, and for the steps that would change or ask, `steps`. A check keeps no record:
no state, no audit log, so `runs` doesn't list it, and its checks hold no lock, so it doesn't
wait for a deploy. To see whether a run holds an action's lock it takes a shared lock for an
instant, which another check doesn't conflict with; a run that starts then waits a few
milliseconds for it. A step with `Limits.Poll` that isn't done counts as in place, as in
`--dry-run`: it would wait, which changes nothing. The cron job above becomes
`./guide check --target prod`.

## Rehearsing on staging

`check` only looks. To find out that a process no longer works, run it, on a target where that doesn't matter, on a
quiet night. `<tool> rehearse` runs, unattended, the actions whose author set the `Rehearse` field on them
(`Rehearse: &cli.Rehearsal{Undo: true}`), against one target. The author decides: an action that sends mail or pages people doesn't set it, and is never rehearsed. A cron line and the
morning report:

```sh
0 2 * * *  ops --target staging rehearse --output json > /var/log/ops/rehearse.json
30 2 * * * ops rot --exit-code
```

```console
$ ops --target staging rehearse
rehearsed on target staging
site release deploy  ok, undone
db replica rebuild   BROKE at step restore: connection refused (run 1a2b3c4d, left as it stopped; see runs show)
site cert renew      needs a person at step approve; the target is left as the run stopped
db users sync        skipped: busy: a run of it is in progress, so it is left alone
4 actions: 1 ok, 1 broke, 1 needed a person, 1 skipped
```

- **Where.** It refuses a target marked `"production": true`, a target the targets file doesn't name, and a file in
  which no target is marked production (it couldn't tell staging from production). Nothing is overridden: `--outside-window`
  and `--reason` aren't offered, and a closed window, a target that requires a plan, rules that don't let the cron user
  run the action, or a lock a person's run holds each make the action `skipped`, with the reason.
- **What it does.** Each action runs as `run --yes --non-interactive` does, with the reason `rehearsal`, so it is an ordinary
  run: `runs` lists it, `rot` counts it (the process stops being stale, and is still `staging-only`), and the target's webhook,
  if it has one, hears of every rehearsal and every undo. A gate is passed. A manual step can't be done by nobody, so the action is
  reported as needing a person at that step: not a break. With `Undo` the steps after it are never rehearsed.
- **After.** With `Undo: true` a rehearsal that worked, or that stopped at a manual step, is undone with the process's own
  undos, so tomorrow starts from the same place; one that found everything in place changed nothing, is reported
  `ok, nothing to do`, and has nothing to undo. `Undo: true` says the process can be undone, so a step with no undo (other than a gate or a manual step) is a break, reported every
  night before anything runs, and so is an undo that fails: staging is left half undone, and the report names the undo's step and its run.
  Without `Undo` staging stays as the run left it, which a process that is safe to repeat finds in place. A rehearsal that
  **broke** is never undone: the unfinished run is the evidence. `runs show` reads it, and `--resume` or `--revert` settles it.
  Until then `rehearse` doesn't start the action again, and every night it reports it `still broken since <time>, run <id>`
  and exits 1, so a break isn't forgotten after the first night. A rehearsal that stopped at a manual step is not broken: it is reported
  `still waiting for a person at step X since <time>` every night, with exit 0, until a person resumes or reverts it. A person's own unfinished run is left alone too, and reported
  `skipped`: it doesn't change the exit code. A signal stops `rehearse` after the action it is running, and the report of the actions
  done so far is printed.
- **Exit code.** 0 when something was rehearsed and nothing broke, 1 when any action broke or is still broken, 6 when every action was
  skipped (a job doesn't pass having rehearsed nothing), and 2 when it wasn't allowed to start. `--output json` writes one
  object per action (`action`, `target`, `status` of `ok`, `broke`, `needs-person` or `skipped`, `step`, `error`, `run_id`,
  `reverted`) and a `summary` line.

## Many items

An action works on one thing per run: one release, one user, one host. For many, run the tool
once per item from a script. Each run keeps its own state and lock, so a failure on one item
doesn't hold up the others, and its exit code says how that item went.
[`examples/guide/drift-each.sh`](../../examples/guide/drift-each.sh) checks several releases for
drift this way:

```sh
#!/bin/sh
# Checks each release named on the command line for drift: one run of the
# tool per release. The runs' JSON events go to drift.json, each run's
# start event naming its release, and what the tool says to a person to
# drift.log. Exits 1 if any release would change or its check failed,
# and 2 when no release is named.
set -u
if [ $# -eq 0 ]; then
	echo "usage: $0 release..." >&2
	exit 2
fi
: >drift.json
: >drift.log
status=0
for release in "$@"; do
	./guide site release deploy --version "$release" --dry-run --exit-code --output json \
		>>drift.json 2>>drift.log </dev/null
	code=$?
	case $code in
	0) printf '%s: as deployed\n' "$release" ;;
	5) printf '%s: would change\n' "$release"; status=1 ;;
	*) printf '%s: failed with exit code %s, see drift.log\n' "$release" "$code"; status=1 ;;
	esac
done
exit $status
```

With 1.4.0 deployed:

```console
$ examples/guide/drift-each.sh 1.4.0 1.5.0 ../1.4; echo "exit $?"
1.4.0: as deployed
1.5.0: would change
../1.4: failed with exit code 2, see drift.log
exit 1
```

- Pass each item as one argument, quoted (`"$release"`), never pasted into a command line, so
  an item can't become a flag or a second command; the tool checks its value, as it refused
  `../1.4` here.
- Name output files after the run, not the item: an item such as `../1.4` isn't a safe file
  name. Each run's `start` event has its `params`, so one file of JSON lines says which run is
  which. An item the tool refuses, as `../1.4` here, starts no run: `drift.json` gets only an
  `end` event with `result` `usage`, whose `error` quotes the item but which has no `params`,
  so match it by its error, or by the script's own line.
- Print items with `printf '%s'`, not `echo`, which some shells let turn a backslash in an item
  into a line break.
- Runs with different parameters don't share a lock, so a script may run them side by side.
  Two runs that apply with the same parameters do, and the second exits 4; a dry run takes no
  lock.
- To apply rather than check, drop `--dry-run --exit-code`: a run that fails exits 1 and keeps
  its state, so the next run of that item, with `--resume`, carries on where it stopped. Pass
  `--yes` only if the script is meant to go past gates.
