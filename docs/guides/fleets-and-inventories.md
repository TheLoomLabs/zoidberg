# Fleets and inventories

## Targets from an inventory

A team with forty hosts or twelve client databases already has the list somewhere: a cloud API, a CMDB, a
Terraform output, a script. The targets file can name a command that prints it, an **inventory**, so those
targets are used as the hand-written ones are (`--target`, `--targets` and a fleet, `--resume --fleet`,
plans, `check`). There are no vendor integrations: the command is the team's.

```json
{
  "inventories": {
    "hosts": {
      "command": ["./hosts.sh", "--env", "prod"],
      "output_settings": ["host", "region"],
      "timeout": "30s",
      "defaults": {
        "require_reason": true,
        "windows": [{"days": "sat", "from": "02:00", "to": "06:00", "zone": "Europe/Berlin"}],
        "rules": {"run": [{"actions": ["web hosts patch"], "groups": ["ops"]}]},
        "settings": {"port": "22"},
        "secrets": {"token": "vault:secret/hosts/{target}#token"}
      }
    }
  },
  "targets": {"ops-box": {"settings": {"host": "10.9.9.9"}}}
}
```

The command prints JSON, a name and the **settings** of each target, nothing else:

```json
{"targets": {
  "web-1": {"settings": {"host": "10.0.0.1"}},
  "web-2": {"settings": {"host": "10.0.0.2"}}
}}
```

**The command.** `command` is a list, run with no shell; `shell` is a string run by `sh -c`, for a pipeline
such as `aws ec2 describe-instances ... | jq -c '{targets: ...}'`, and is used only when written so. Give one of the two.
It runs in the directory of the targets file (so `./hosts.sh` beside it works), with the tool's environment (the
credentials the command needs are the person's own), no input, and at most `timeout` (30 seconds unless the file says
so, at most 10 minutes), after which it and what it started are stopped; Ctrl-C (or SIGTERM or SIGHUP) while it runs stops it and what it started the same way, and the tool ends with the signal's exit code. When it fails, the error shows its exit status and
the last 2 KiB of what it wrote to standard error; a command that prints a secret there prints it, so don't.

**What an inventory can say is where a run goes, not whether it may.** The output holds names and `settings`,
and only the settings the inventory's **`output_settings`** lists (required: `["host", "region"]`, or `[]` for an inventory that gives only names), so a CMDB entry or an
instance tag can't set a parameter such as `force` or `skip_backup` for its host; any other key in the output is refused by
name (the file's `defaults.settings` can set anything). Each one names a parameter of some action. The file's `defaults` for the inventory give every one of its targets the rest:
`confirm`, `require_reason`, `require_plan`, `plan_expires_after`, `windows`, `rules` and `webhook`, as for a hand-written target,
checked when the file is read. Output that tries to set one of those, or `secrets`, is refused, naming the target and
the field. Why: the list of hosts often comes from a place that more people can write than the targets file (instance tags,
a CMDB), and it must not be able to loosen who may run what, or when. Output can't tighten either: one source for policy
keeps "who may patch web-9" answerable from the file alone. A target that needs a stricter rule is a hand-written one.
Secrets are the file's too: `defaults.secrets` holds references, and `{target}` in one is the target's name (`{TARGET}`: in
capitals with `-` as `_`, for an environment variable), so the file's author fixes the path and the output only picks the
name. Say it plainly: the secrets of the defaults are sent wherever the inventory points `host`, and a name picks which of
the secrets that match the reference's pattern is used, so the inventory is trusted for *where*, and a reference should be
no wider than the targets are.

**The output is checked as untrusted input,** before anything starts, and an error names the inventory and the target and
never shows a value: JSON of that shape only, less than 1 MiB, at most 10 000 targets, 50 settings each, values of at most 4 KiB
with no control characters, names such as a hand-written target's (`web-1`, lowercase, at most 100 bytes), each setting a
parameter of some action (with a `did you mean`), no setting that holds a password, and no name twice in one output. Several
problems are named together, up to five.

**Names have one source.** A target in the file and in an inventory, or in two inventories, is an error naming both, not an
override (a change to that host in the inventory would be silently ignored) and not a merge. Rename or remove one.

**When it runs.** Only when a run needs a target the file doesn't have, **once per command**, and nothing is kept: a fleet runs
the command once, and every one of its targets runs with what that list said, even if the list changes while the fleet goes on. `--target web-1`
(or the `default`) when `web-1` isn't in the file's `targets`; `--targets` when an item is a pattern or a name the file
doesn't have (`--targets ops-box,db-1` with both hand-written never runs it); `--resume --fleet` always, since it must
know what exists; applying or approving a plan for an inventory target (the approver's command runs it, as the approver); `check`
and `config show`. `runs` never runs it. There is no cache: a stored list is a list of hosts that may be wrong, and the cost of
the command, paid once per command, is small beside a change that goes to the wrong host. If it fails, is slow, or the network is
down, only the runs that need it stop: exit code 2, its error, nothing started. A hand-written `--target` works as ever. A name in
the file that an inventory also lists is found when the command runs, not for a hand-written `--target` that never runs it.

**Seeing the targets.** `tool <system> config show` lists the file's targets and the inventories', each inventory target with where it
came from: `web-1 (from inventory hosts, needs --reason): host=10.0.0.1`. If an inventory fails, the file's targets are shown and
the error comes after, with exit code 2.

**A fleet and an inventory that changed.** A fleet records the targets it selected (see [resuming](#resuming-a-fleet)), and a resume
with another selection is refused. With an inventory that happens when the list moves under the same `--targets 'web-*'`:
a host that appeared (`fleet ab12 didn't select web-9, which is new in inventory hosts: name the fleet's targets, such as
--targets web-1,web-2, to resume it, or start a new fleet run`), a host that is gone (`the fleet also ran on web-3, which is no longer in
the targets file or its inventories`: a new fleet run over what remains, since targets that already succeeded check as done), and a target to be
resumed whose values changed, such as a replaced host with a new address (`web-2: host changed since the fleet ran it, so a run now is
another run than the fleet's: start a new fleet run, or --target web-2 without --resume`): it would run the steps still to do on the new
machine and never the ones already done on the old one. A value that doesn't decide which run it is (a `SameRun` parameter) is
checked the same way. A plan is made with the target's values and refuses to apply when they changed.

A plain `--target web-2 --resume` has no such check, and the two don't disagree: a changed value that decides which run it is
gives another state directory, so there is no run to resume, and a `SameRun` parameter is documented to take the value it is
given on a resume. A fleet is stricter because it resumes many targets at once from a list that moves under it, where a
replaced host would be continued on the new machine without anyone having chosen that.

**Dry runs and plans** of an inventory target run the command like any run; a dry run of a hand-written target doesn't.

The example in `examples/script` has an inventory made of a plain script, `people.sh`, and a `targets.json` that names it:
`go run ./examples/script --config examples/script/targets.json files greeting send --targets "*" --reason "CHG-1 greet"`.

## Running on many targets

`--targets` runs one action on several targets with one command, such as a patch on forty hosts or a
migration on twelve client databases, and ends with one summary:

```sh
tool web hosts patch --targets 'web-*' --concurrency 4 --reason "CHG-1234 patch"
tool db clients migrate --targets acme,globex,initech
```

`--targets` takes target names and patterns, separated by commas. A pattern is a shell's: `*`,
`?` and `[a-z]`, so `web-*` is every target whose name starts with `web-`. The targets are the
union of the items, each once, in name order. A name or pattern that matches no target stops the
command before anything runs (`nothing matches "wbe-*"`), so a typo can't leave one host out
without a word. `--targets` can't be given with `--target`.

**Each target's run is the run `--target` makes**, by the same code: its own lock, state, run ID
and history (in the state directory or the shared store), and its own settings, secrets,
`confirm`, `require_reason`, `require_plan`, maintenance window and `rules`. Nothing a target
refuses is passed because it is one of many: a target whose window is closed, or whose rules
don't let you run the action, is refused (exit codes 7 and 9, and the refusal is recorded in its
history), and the others go on. So does a target whose run failed: **one failing target doesn't
stop the others.** `--reason`, `--yes`, `--outside-window` and the action's own flags are given
once and apply to each target (a target that needs an override you may not give still refuses).
A target's webhook gets its own start and end messages. With the shared store each target opens
its own connection to it, so one target's trouble with the bucket isn't another's.

`--concurrency N` is how many targets run at once; the default, 1, is one after another, in
name order. A run needs a person only at a gate or a manual step. With `--concurrency 1`
it asks as it does for one target, one target at a time, and each question starts with the
target's name. With more than one, no run can ask: two questions at once would race for the
terminal. So the command is refused before any target starts when a selected target asks for
confirmation or an action has a `Gate` and `--yes` isn't given, or has a manual step without a
`Done` check, since each of those would stop that target halfway after the steps before it had
changed things (`--concurrency 1`, or `--yes` for confirmations, runs them). A manual step with
a `Done` check that says it isn't done fails its target with exit code 3, the others go on.
`--dry-run` asks nothing and works with any `--concurrency`.

**Steps run at once on different targets**, so they must not share what they change: the
executors (shell, SQL, HTTP, SSH) and the ready-made steps don't, but a step of your own that
keeps data in a field of its struct does, when the action lists its steps with `Steps`. An
action that makes its steps with `Build` gets new steps for each target. A step finds out its
target with `env.Target()`.

**Output.** In text, each target's lines start with its name, `web-1 | applied  restart`, and a
line is written whole, so the lines of targets that run at once don't mix. At the end the
summary says how each target ended:

- `ok`, or what the single run's exit code means: `failed`, `locked` (another run of the action
  holds that target's lock), `needs-person`, `outside-window`, `plan-refused`, `not-allowed`,
  `usage` (a missing value for that target, `require_reason` without `--reason`, or a state store that
  didn't answer), counted on its own in the summary,
  `interrupted`;
- `not-started`: the target never started, because the command was stopped first, by Ctrl-C or by one
  of the stopping rules below; its detail says which. (A step line `web-2 | skipped create-dir` is
  something else: that step was already done.)

The summary ends with `fleet` and the fleet's ID, which `--resume --fleet` and `runs --fleet` take.

With `--output json`, stdout is JSON lines as before: every event of a target's run, with the
target's name in `target`, then each target's own `end` event (with `target`), then one `fleet`
event with the fleet's ID and a result for every target (`target`, `result`, `exit_code`, `run_id`,
`error`, and a `note` for a target that wasn't started, saying why, or that was left alone by a resume; a target that
never started has no `exit_code`), the counts `ok`, `failed`, `refused`, `usage`, `interrupted` and `not_started`, and
`stopped`, the reason when a stopping rule ended the fleet early (absent when it ran to the end), and last the command's `end` event,
which has no `target`. A script that selects `end` events gets one per target and the command's:
take the last one, or the ones without a `target`.

**The exit code** says how the targets that didn't succeed ended; the summary, or the `fleet`
event, says which ran and which didn't:

- 0 when every target succeeded;
- the code every target that didn't succeed ended with, when they all ended the same way: a fleet
  of one exits as its run does, and thirty-nine successes and one failure exit 1, and forty
  targets all refused by the rules exit 9;
- 10 when they ended in different ways, such as one failed and one refused;
- 130, 143 or 129 when a signal stopped the command.

A fleet that was stopped by a rule (below) never exits 0: a rule fires only after a target did not succeed.
The targets that were not started because of it aren't counted in the code; the targets that did not succeed,
and stopped it, are. So a canary that failed and nothing else exits 1, and a fleet stopped after two failures
and a refusal exits 10.

**Ctrl-C** (SIGINT; SIGTERM and SIGHUP the same) stops starting targets and stops the ones that
run, as it stops a single run: their steps are cancelled, each says how it ended in its history,
and the summary lists the targets that never started as `not-started`. A second Ctrl-C ends the tool
at once, as it does for one run.

**How a fleet is recorded.** Every target's run has the same fleet ID on its start line in the
history, which `runs show` and `runs --output json` give as `fleet`, so the runs of one command
can be found together (`runs --fleet`). A target that was refused by its rules also has the ID on its refusal line. A target
that never started (`not-started`) has no run, so the summary, and the `fleet` event in JSON, are what say which
targets were in it.

### A safe rollout: a canary, a failure limit

A rollout over forty hosts shouldn't find out on the fortieth that the change is wrong. Two flags
decide when targets start; each target's run is still the run `--target` makes.

**`--canary N` or `--canary a,b`** runs some targets first and the rest only if every one of them
succeeded. A number is always a count: `--canary 2` is the first two targets in name order. Anything
else is names and patterns from the selection, as for `--targets`: `--canary web-1,web-2`, because name
order isn't always the order of risk. (A target whose name is a number is written as a pattern, `[2]`.)
The canary targets run at most `--concurrency` at a time, and the fleet waits until all of them have
ended. A canary that failed, was refused by its rules, window or plan, was locked or needed a person
did not succeed: the rest are `not-started`, and the summary says `canary web-1 did not succeed`. A
canary that fails stops the canary targets that hadn't started, too.

**`--max-failures N` or `--max-failures N%`** stops starting targets once more than N have failed. `0`
stops at the first failure and `3` tolerates three. A percentage is of the targets selected, **rounded
down**: `10%` of 40 targets is 4, and 10% of fewer than 10 targets is 0, which is the strict setting, so
the first failure stops it. Targets that are running when the limit is passed finish as they are; the
rest are `not-started`. There is no limit unless you give one.

What counts as a failure, side by side:

| How the target ended | Counts toward `--max-failures` | As a canary |
|---|---|---|
| `failed`, `locked`, `needs-person`, `usage` | yes | stops the fleet |
| `outside-window`, `plan-refused`, `not-allowed` (refused before it began) | no: nothing ran, and it can't hurt the others | stops the fleet: a canary must succeed |
| `interrupted` (Ctrl-C) | no: Ctrl-C stops the fleet anyway | stops the fleet |

A refused target is still listed as refused in the summary and makes the exit code; it only doesn't
count toward the limit.

**A state store that stops answering** (the shared one) stops the fleet whatever the flags: each target
opens the store itself, and one that finds it not answering (after the store's 30 seconds for its first
request) ends as `usage`, and the targets that haven't started, which share the store and would wait the same
30 seconds each, are `not-started`: `the state store failed for web-3 (...), and the other targets use it`.
Only a store that doesn't answer does this, not every error of opening it (a wrong setting is the same
for all, and said once, before anything starts). Ctrl-C ends the command at once.

### Resuming a fleet

```sh
tool web hosts patch --targets 'web-*' --canary 1 --max-failures 2     # stopped: web-1 failed
tool web hosts patch --targets 'web-*' --canary 1 --max-failures 2 --resume --fleet 3f2a9c1e
```

`--resume --fleet ID` with the same `--targets` finishes a fleet that stopped or partly failed. `ID` is
the fleet's ID or the start of it, from the end of the summary, the `fleet` event or `runs --fleet`.
`--fleet` is required, since "the latest fleet" would be a guess about which rollout you mean. For each
selected target, from the history (the state directory, or the shared store, so another operator can
resume it, and the resumed runs are recorded as them):

- its run in that fleet succeeded: **left alone** (`ok`, with `succeeded in this fleet already`);
- its run failed, was interrupted or never finished: **that run resumes**, as `--target T --resume` does
  (completed steps are skipped, and the steps must be those that ran: `--allow-changed` isn't offered);
- it has no run in the fleet (it never started, or its rules refused it then): **it starts**, in the same fleet.

`--canary`, `--max-failures` and `--concurrency` work as for a first run, over the targets that have
work to do: give `--canary` again, and a fleet stopped by a failed canary resumes the canary first and starts the rest
when it succeeds. Failures are counted in this command. Each target's rules, window and plan requirement
apply as ever.

A resume that can't be done safely is refused, with exit code 2 and nothing started, naming
every problem at once: a fleet that isn't in the history (a fleet is found under the values it was run with,
so give the same values), or an ID that is the start of several; a selection that isn't the
fleet's (the start and refusal lines of a fleet's runs record the targets it selected, so a `--targets` that is
wider, such as one that now matches hosts added since, is refused naming them: `fleet 3f2a9c1e didn't select web-4`,
and one that leaves a target out is too, whether or not that target started (a target taken out of the targets file since
can't be named, so that fleet can't be resumed: put the target back, or start a new fleet run over the remaining targets without `--resume`, which finds what succeeded done); a fleet from before the names were
recorded is only checked for the targets it ran on); a target whose run can't be continued because its state no longer holds it (a later run was made,
or it was undone); a target that would start but has a run made since the fleet began; and a target that would
start while its state holds an unfinished run that isn't the fleet's, which a new run would replace
(`resume it with --target T --resume, or leave it out`). A run made before the fleet began is no problem.
`--resume` with `--targets` needs `--fleet`, and `--fleet` needs `--resume`.

It reads the history of the whole action (with the shared store, a listing and a read for each target's log)
and, for each target that would start, its newest run. A step that asks a person is still refused up front
with `--concurrency` above 1 on a resume, even if a manual step was done already.

### Seeing a fleet

`runs --fleet ID` lists the runs of a fleet (the ID or its start), newest first, as `runs` does, and with
`--output json` the same objects. A fleet's ID has no time in it, so it reads every log unless
`--action`, `--target` or `--limit` narrow it. A start that is the start of several fleets lists them all and
warns. `runs show RUN` says which fleet a run was part of. A target that never started has no run: the summary
and the `fleet` event say which targets were in the fleet.

**Not yet.** `--plan`, `--revert`, `--unlock` and `--exit-code` are refused with `--targets`: a plan is for
one target's values, and the others work on one target at a time (`--target`). Undoing a whole fleet comes later.
