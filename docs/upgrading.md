# Upgrading

What each release breaks or needs when a tool built with zoidberg moves to it. Releases are
listed newest first; to skip versions, go through each section between yours and the new one.

To upgrade a tool, from its module:

```sh
go get github.com/TheLoomLabs/zoidberg@latest   # or the version you're moving to
go mod tidy
go run . docs > DOCS.md   # if the tool keeps generated docs
go test ./...
```

Runs that a tool started before an upgrade can be continued with `--resume` after it: every
release so far reads the state and audit files the earlier ones wrote. The exceptions are
listed below.

## Unreleased

**Fixed:** a log that a crash left in the middle of a line no longer loses the next record. The first record a run wrote after the crash was glued
onto the half line, so the run lost its start line (its user, ticket and reason) and the log held a damaged line from then on; it now starts on a line of its own. Logs already glued stay
damaged: `runs export` exits 1 for them, as for any damaged line, until the line is repaired or removed.

**Fixed:** `runs export` exits 1 for a damaged line, since v0.21.0, and that included the half-written line a crash leaves, so every export that read the log failed until someone edited it. A
half-written line (the front of a record, cut short, with or without the zero bytes a power loss leaves after it) is now skipped with a warning that names the file and the line, in `runs export` and in the
commands that list runs, and the export exits 0 when nothing else is wrong. A whole record in front of such zero bytes is read as the record. Any other line that isn't a record still makes the export exit 1.

## v0.21.0

From v0.20.0.

**New:** `--change ID` records the change ticket a run is made under, apart from `--reason`, on the start line of the audit log, in the JSON start event, in `runs --output json` (`change`, and `changes` for a run resumed under another ticket), in `runs show` and its Markdown change record, and in the target's webhook message (a `change` field, and "(change ID)" in its text). `runs --change ID` lists the runs made under a ticket, by any of their invocations. Two target fields use it: `require_change` refuses a run without it, and `change_pattern` is a regular expression the whole ID must match. `apply` uses the plan's ticket and refuses a different `--change`; `runs resume-due` takes `--change` as it takes `--reason`. Nothing changes until a target uses the fields or a run is given the flag.

**New:** a target's `standard` lists the actions, by their whole command path, that run without an approved plan on a target with `require_plan`: standard changes. Everything else a run is held to still applies, and the run is recorded as standard (`standard` on the audit log's start line and the JSON start event, in `runs --output json`, `runs show`, the change record and the webhook). A path that names no action is refused when the file is read. An older tool refuses a targets file that holds `standard`. Nothing changes until a target lists an action. ([Standard changes](guides/safe-production-changes.md#standard-changes))

**New:** `runs export --since TIME` writes one row for every run in a period, as CSV (a header row, RFC 4180, times in UTC) or JSON, for an audit: who ran it (every person who started or resumed it), the tickets, the plan and its approver, who confirmed a step, standard, outside-window, recovery and fleet. A run is in the period when any record of it is. A text cell that begins with `=`, `+`, `-` or `@` has a `'` in front, so that a spreadsheet doesn't run it. `runs --output json` has `confirmed_by`. A log that can't be read in full (a permission, a line that isn't a record) is named on stderr and makes the command exit with code 1, the rows that could be read still written. ([Exporting runs for an audit](guides/run-history.md#exporting-runs-for-an-audit))

**Fixed:** a filter on `runs` (`--change`, `--result`, `--fleet`) judged only the part of a run that came after another person's line split it (a refusal takes no lock, so it can be written between a run's lines), and could hide the run: `runs --change CHG-1` found nothing for a run listed with `[CHG-1]`. It now judges the whole run. `runs report` read the same lines and counted the confirmations on them the same way, so its counts for a period could be short too; they are right now.

**New:** a target's `recovery_time` gives how long an action should take, by its whole command path (`{"db restore run": "30m"}`). A run of a listed action is recorded with it on its audit start line, and `runs`, `runs show`, `runs --output json` (`recovery_time`, `elapsed_seconds`, `recovery`) and the change record show the time from its first start to its final end and, for a run that ended ok, whether it was within or over. The result stays `ok`. A path that names no action is refused when the file is read, and an older tool refuses a targets file that holds `recovery_time`. Nothing changes until a target lists an action. ([Measuring a recovery](guides/run-history.md#measuring-a-recovery))

**Changed:** `change` is now a flag every action takes, so a parameter can't be called `change`: `New` panics for one, and `new --from` names the parameter of a `$CHANGE` variable `--change-name`. Rename the parameter before you upgrade.

**Changed:** a targets file that holds `require_change` or `change_pattern`, and a plan file that holds `change`, is refused by a tool built with an earlier version ("unknown field"). Update the tool first.

## v0.20.0

From v0.19.0.

**Changed:** `mysqlexec` uses version 1.11.0 of the MySQL driver, which needs MySQL 8.0 or later, or MariaDB 10.11 or later: a tool
whose SQL steps talk to MySQL 5.7 or an older MariaDB can no longer connect to it. Keep the tool on v0.19.0 until the server is upgraded.

**Changed:** every `--output json` writes a character that prints as nothing or reorders the text around it (the zero-width and bidirectional controls such as `\u200b` and `\u202e`, the other Unicode format characters, the line and paragraph separators, DEL and the C1 controls) as a `\uXXXX` escape, as the text output shows them; before, they were written as they are, so a CI job or a chat bot that printed the line could show a step name or an error that read differently from what it was. A reader that decodes the line gets the same text; one that compares the raw line to a string with such a character in it sees the escape. The zero-width joiner and non-joiner stay. A decoded field is still the exact text: escape it before showing it to a person. ([JSON events](reference/json-events.md))

**Changed:** a target's webhook message shows a character that prints as nothing or reorders the text around it (a zero-width space, a right-to-left override), and a control character, as an escape such as `\u202e` in the fields a person reads in a chat: `text`, `reason`, `user`, `failed_step`, `step`, `who` and `command`. The chat decodes the JSON, so before, a step name or a value with such a character read differently there than it was. `values` and the other fields stay exact. ([A target's webhook](guides/targets.md#reasons-and-webhooks))

**Changed:** a parameter's `Usage`, `Default` and `Choices`, and an example's `Text`, show an invisible or bidirectional character (and a control character) as an escape such as `\u202e` in the action's `--help` and in `docs`, as the descriptions and the steps' text already did; before, they reached the terminal or the rendered page as they are. A `DOCS.md` whose parameters held such a character needs regenerating: `go run . docs > DOCS.md`.

## v0.19.0

From v0.18.0.

**Changed:** a secret a server or a command echoes back is taken out of the output and the errors in more forms than before: in lower or upper case, as ASCII-only JSON (each non-ASCII character as a `\uXXXX` escape), as Go writes JSON (`&`, `<` and `>` as `\u0026`, `\u003c`, `\u003e`), in either
case of hex, and percent-encoded with lower-case hex. It applies wherever a tool redacts a secret it resolved (script steps, steps with `Secrets`, credentials) and to the query values an HTTP error hides. Text that equals the
secret in another case is shown as `[redacted]` too, so a short secret takes a word of the same letters with it.

**Fixed:** when a command's output reaches the 1 MiB limit in the middle of a secret, the longest start of any of the tool's secrets at the cut is taken out; before, the start of the first secret in the list that matched was, and a longer start of another could stay.

**Changed:** a step name in a target's `rules.confirm` that matches no step is refused, before any step, for an action that takes parameters as well as for one with fixed steps; before, an action built from parameters was never judged, so a typo dropped the two-person rule without a word. A name counts as a step of an action when the run has it, or when the action builds it with the values `lint` uses, with each yes/no parameter on, or with each of a parameter's other `Choices`. A step that only a free-text value makes (named from a `--host`, say) can no longer be named in a rule: give the parameter `Choices`, or name a step the action has with its default values. `check` and `rules explain` say the same, with the nearest name. Where an action can't be built for those values, the run goes on with a warning. ([A step another person confirms](guides/second-person.md))

**Changed:** the check that refuses a password in a target's `settings` also refuses `passphrase=`, `api-key=` (`api_key=`, `apikey=` too), `authorization=`, and a header written `Authorization: Bearer ...` or `X-Api-Key: ...`. A setting that held one now fails with the error on the file; move the value to `secrets`, as a reference.

**Changed:** `zoidberg init` prints a note when the first element of the module path has no dot (the default, the tool's name, has none; `acme/ops` has none either): another module can't import such a path and `go install` can't fetch it, so the note says to run `go mod edit -module github.com/you/<tool>` in the tool's folder if the tool will be shared that way (or to give `--module github.com/you/<tool>` to `init`). Nothing else about init changes.

**Fixed:** `new --from` a zsh or ksh script no longer makes parameters of the variables its shell sets (`ZSH_VERSION`, `KSH_VERSION`, `BASHPID`; and, in a script of the shell that sets them, `ERRNO`, `HISTCMD`, and in a zsh script `HOST`, `GID`, `path`, `status`...) or of an array (`${m[a]}`, `m[a]=1`, `typeset -A m`): a step used to get `KSH_VERSION=""` and the script took another branch. An element assignment is state for the steps after it. A `#!` line naming `ksh93`, `mksh` or `pdksh` is accepted as a shell, and the steps run in it; it was refused as "not a shell". `function name { ...; }` is accepted wherever a command may start (one line or several, after `;`, `then` or `&&`, inside another function, with a comment after the name); before it was refused with "a closing fi, done, esac or } with nothing open". A function defined inside another command (`true && function f { ...; }`, in an `if` or a loop) is refused with its line and "put the definition on a line of its own", since the steps after it could not call it; before, the same message was a confusing one about a closing `}`. A one-line group written without the `;` before its `}` is refused with the line and how to write it. ([Starting from a shell script](guides/from-a-script.md))

## v0.18.0

From v0.17.0.

**Changed:** `lint` on a tool with no actions yet says "no actions yet" and exits 0 (it was a usage error, exit 2), so the CI step a new tool has is not red before its first action is written.
**Changed:** `--confirm-wait` (on an action and on `apply`) takes a length of time written as every other flag and field of the targets file does: `30d` and `2w` as well as `15m` or `36h`
([lengths of time](reference/commands.md#lengths-of-time)). What it took before it takes the same way. `lint` has a new rule, `stub-step`: an action that still has the `todo` step `zoidberg new` writes is
a finding, so the `lint` step of a tool's CI, which `zoidberg release-setup` writes, fails until the stub is replaced; silence it with a `LintIgnore` for the step if an action is meant to stay a stub. A shell step that
was written by hand with `From` set is told in the `no-check` finding that its field is `CheckArgv`. `release-setup --private` says "to a job that had none" when only a job added later got the step, and a step moved by hand to
after `setup-go` is not given a second one.

**Changed:** `zoidberg new --from` a script: `XDG_*`, `LC_*` and `SUDO_*` names, and the names ssh and its agent set (`SSH_AUTH_SOCK`, `SSH_CONNECTION`...), are never parameters; a
runbook's own `SSH_HOST` or `SSH_USER` still is. A credential-looking name that gives itself a default (`TOKEN=${TOKEN:-x}`) is named in the short output with the other credentials.
A script that has `set +e` gets the line that a failing command stops the action, which the script may not do. A warning wraps at 90 characters in the short output; `--notes` has it whole.
When `--resume` finds only a run with other values, the command it prints to go on with that run gives the values that changed and the ones you typed as a flag; a value the
environment gives again is left out of the command and named after it (`with the environment as it is now: --pw from $PW_VAR`). The command is shorter; the values of a run are
still printed where they were (`runs show`, the line that starts a run), so keep secrets out of them.

**Changed:** `zoidberg record` with input that is not a terminal no longer shows bash's two lines about job control, and the bash that macOS ships no longer prints its notice about zsh. A system or a resource that has no
description is listed in `--help` as `Commands for <name>`, not with a blank; a description you write still wins.

**Added:** `zoidberg new --from script.sh --secret NAME` (repeat it) makes a variable of the script a parameter that takes a secret reference, never the secret: its default is `env:NAME`, a
value that is not a reference is refused without being shown, the step gets the variable resolved at each run, and the run's header, `runs`, the audit log and the run's state hold only the reference.
`secret.RequireRef` is a `Validate` for a parameter of your own that takes a reference, and `shell.Step` has `Secrets` and `Resolver` fields. Nothing changes for a tool already made: no parameter takes
a reference until you say so. Runs recorded before keep what they hold: to find a secret one took as a parameter, `runs show` the action and read the parameter; delete that run's folder under the state directory.

## v0.17.0

From v0.16.0.

**Changed:** `zoidberg new --from` a script and `zoidberg record` print a few short lines after "created ..." (the parameters, that their values are recorded, a
credential-looking name kept out, a manual step, the warnings, and that the steps have no checks yet) instead of every note. `--notes` prints them all, as before, so
anything that read the notes from the output of `new` or `record` should pass it. An action made from a script that has parameters now carries the note that a
parameter's value is recorded, and what keeps a secret out of the record, in the comment at the top of its file; a tool made before keeps the file it has.

## v0.16.0

From v0.15.0.

**Changed:** an action that `zoidberg new --from` or `zoidberg record` makes from a script now has each step as a literal,
`<action>Step{Name, Does, Run, Check, Above, From}.Step(values)`, with an empty `Check` under the command: fill it in with a shell command that exits 0 when the step's
work is done, and it can use the script's variables ([Writing a check](guides/from-a-script.md#writing-a-check)). The step is named after the comment above it when there is one,
the script's header comment is the action's description even when a line such as `set -euo pipefail` follows it, and `NAME=1` in an echoed message or a here-document no longer
stops `$NAME` from being a parameter. A script variable named like a flag every action takes (`$TARGET`, `$REASON`...) is the parameter `--target-name` (a tool made from
such a script used to panic at start), a here-string (`cmd <<< "$X"`) is no longer refused as a here-document that is never closed, and a recording's
failure names the step's place in the action (`recorded step 2`), not a line of the recording's own script. An apostrophe in a comment of a script
(`# don't wait`) no longer hides the variables after it from the import, and a variable named only in a comment is not a parameter. `lint` tells a step made from a script to fill in its
`Check` (it said `CheckArgv`), and a command ended by a signal reads `ended by a signal (killed)`, not `killed by signal killed`. A file made before keeps working as it is. A failing step says what the command said, then where it is from
(`load balancer not reachable (deploy.sh line 21, exit status 1)`), not the generated shell: `shell.Step` has a new field, `From`, which does that for any step
that sets it, and a step without one reads as before.

**Changed:** a setting a script gives a default from itself (`ENV="${ENV:-staging}"`, `ENV=${ENV:-staging}`, `export ENV=${ENV:-staging}`, `: "${ENV:=staging}"`; the colon forms with a plain default) is now a parameter, `--env`, with that
default: it was not one, and `--env prod` was an unknown flag. A parameter of an action made from a script takes the environment variable of the script's name when its flag is left out, then its default, and the value is
settled before the run starts, so the header, `runs`, the audit log and the run's own state hold the value the steps get. Before, a value from the environment reached a step without being recorded: `LB_READY=1 tool ...` ran
with `lb-ready=""` in the record. `cli.Param` has a new field, `Env`, which does that for a tool you write: the flag, then the variable, then `Default`. **A tool made before keeps its old generated shell, so it still records
what its parameters were given and not what its steps saw when the environment supplied the value.** To bring one up to date, make the action again with `zoidberg new ... --from` into another folder and copy your checks over, or add
`Env: "NAME"` to each `cli.Param` of the action and change its `...Params` line to `if [ -n "$1" ]; then export NAME="$1"; else unset NAME; fi; shift` for each. A `--resume` that finds no run with these values, because a value now comes from
the environment or a flag, says which value changed (and from which variable) and gives two ways on: a new run, in which a step with no check runs again, or the old run as it was.
Since a parameter now takes the environment's value, the names that never become parameters are more: more names that look like credentials (`PW`, `PSWD`, `JWT`, `BEARER`, `SIGNING_KEY`...) and the variables a machine or terminal commonly exports
(`NAME`, `LOGNAME`, `HOSTNAME`, `USERNAME`, `SHLVL`, `XDG_*`, `SSH_*`...): a script that reads `$NAME` as its own setting now gets no `--name`, so give the setting a name the machine doesn't have.

**Changed:** a `--resume` that is missing a value says where to see the run's values (`<tool> runs --action "..."`); `zoidberg new` refuses a reserved system or resource name with
a name to use instead, and [the reserved names are listed](reference/commands.md#names-a-tool-cant-use); `lint` and the notes of an import read right for one finding or one credential.

**New:** a run can wait hours or days without a terminal held open. `engine.WaitFor`, `engine.WaitUntil` and
`engine.Limits{Park: true}` (with `Poll` and `Within`) end the run's process at the wait: the run records when it is due and
exits with the new code 12, `parked`, and a later `--resume`, by anyone, goes on once it is due, or says so and exits 12 again
([Parking a run](guides/timeouts-and-retries.md#parking-a-run-for-hours-or-days)). `--abandon` ends a parked run. `runs`
shows parked runs with when they are due, and `rot` lists one nobody resumed (`parked-overdue`). A new run over a parked one
is refused with exit 4, and a parked `apply` resumes after its plan's expiry. A tool that doesn't use these steps behaves as before.

**New:** `runs due` lists the parked runs, and `runs resume-due` goes on with every one that is due, so one cron or CI line replaces a line for each parked
run ([One cron line for every parked run](guides/timeouts-and-retries.md#one-cron-line-for-every-parked-run)). `engine.Options.ResumeParked` makes a resume fail,
writing nothing, when the run is no longer parked. Nothing in an existing tool changes.

**New:** the `state` of a parked run has a `parked` record, and the audit log's `parked` result, `due` and `note` fields are
added: a program that reads them should ignore what it doesn't know, as it does for other fields.
`engine.Options.Clock` is new, for tests that move time.

## v0.15.0

From v0.14.0.

**New:** `zoidberg new <system> <resource> <action> --from script.sh` makes an action from a shell script, with a step for each command,
the variables it reads as parameters, and no checks yet, so `lint` lists the steps ([Starting from a script](guides/from-a-script.md)).
`--from` chooses by the file: `.sh`, `.bash`, or a `#!` line naming a shell is a script, and everything else is read as a runbook, as before.
`zoidberg record <system> <resource> <action>` does the same from a shell session: it starts your shell (bash or zsh), and when you type `exit` makes the
action from the commands you ran, with secrets on a command line replaced by variables and an interactive session (an editor, a database prompt) as a manual step
([Recording a session](guides/recording-a-session.md)). A saved list of commands works with `--from`, as a script does.
Nothing in an existing tool changes.

**New:** a target's `rules` can hand a manual step or gate to another person with `rules.confirm`: the run says who must confirm and
how, waits up to `--confirm-wait` (15 minutes; `apply` has the flag too), then stops with exit code 3 and `--resume` goes on. The other
person confirms with `<tool> runs confirm RUN STEP` (or `runs decline RUN STEP --reason ...`) from their own terminal, against a store
they share with the run ([A step another person confirms](guides/second-person.md)). The audit log has the new result `awaiting`
and the new fields `who`, `via` and `confirmed_by`, and the JSON `ask` event has `handed_off`, `who` and `command`; a program that reads
either should ignore what it doesn't know. A target's webhook gets an `awaiting` message. A target without `rules.confirm`
behaves as before. `runs` and `runs show` now keep a run whole when another person's line, such as a refused attempt, was written between
its lines; before, such a run showed only its newest lines. The line of `runs confirm` has the new field `groups`: the groups of the rule the confirmer was in on their machine, which the run accepts for a group rule.
A `rules.confirm` rule that names a step that none of the actions it names has refuses the run of such an action (exit 2), and `check` reports it, since such a rule would hand nothing off.
Every action's `--help` lists `--confirm-wait`, so the flag column of the output is a little wider, and a tool's `DOCS.md` has a row for it: regenerate it with `go run . docs > DOCS.md`.

**New:** a `vault-lease:` reference, such as `vault-lease:database/creds/app#password`, asks Vault for a credential made for the run (the
database engine, or any engine that returns a lease), and the run revokes it when it ends, whatever the outcome; a tool that dies first
leaves it to its TTL and the next run of the action with the same values revokes it ([Credentials made for a run](guides/secrets.md#credentials-made-for-a-run)).
Nothing changes for a tool that doesn't use one. For one that does: the audit log has the results `credential-made`, `credential-revoked`,
`credential-not-revoked` and `credential-expired` and the fields `lease`, `path` and `expires` (never a value), and `dry_run` on the `start`
line of a dry run, `check` or `plan` that made a credential, whose `end` line has the result `dry-run`; a program that reads the log should
ignore what it doesn't know, and `rot` already does. `--output json` has a `credential` event with `lease`, `path` and `expires`.
`runs show` and the change record list the credentials, and `state.json` has `credentials`, the live credentials of the action by ID. In Go,
`engine.Options` has `RevokeCredential`, which `cli` sets, and a new package `internal/cred` holds the credentials of a run.
The token that runs the tool needs `update` on `sys/leases/revoke/<path>/*` as well as access to the credentials; the tool says so before
a step uses a credential it can't revoke.

**New:** `<tool> rules explain [system [resource [action]]]` says what a target's rules and settings say about running an action, before anyone
tries: who may run it, whether you (or `--user`) may, the window, a plan or a reason needed, who approves a plan, and the steps `rules.confirm` hands to
someone else, in the words of the refusals ([Asking before you try](guides/teams.md#asking-before-you-try)). It changes nothing; the exit code is 0
unless `--exit-code` is given. `rules` is now a reserved command name, so a tool with a system called `rules` panics at registration: rename the system.
A run's refusals are unchanged except one: when the maintenance window is closed and `rules.override_window` doesn't allow you, the refusal names who may run outside it instead of suggesting `--outside-window` to you. What keeps a run from starting is now decided by one function, which the explanation shares.

## v0.14.0

From v0.13.0.

**New:** `<tool> rehearse` runs, unattended, the actions that set the new `Action.Rehearse` field against a target that isn't
production, and says which broke ([Rehearsing on staging](guides/ci-cron-and-bots.md#rehearsing-on-staging)). Nothing changes unless
you set the field on an action and run the command: it refuses a production target, and needs one target marked `"production": true`.
Its runs are ordinary runs with the reason `rehearsal`. The exit codes are the existing 0, 1, 2 and 6.

**New:** `<tool> rot` says which processes may have rotted: never run, not run successfully in a while, last run failed or
was stopped, run only on staging, or changed since the last successful run ([Run history](guides/run-history.md#which-processes-may-have-rotted)).
Nothing changes unless you run it. A target in the targets file can say `"production": true`, which only `rot` reads. (An earlier version refuses a targets file with that key, so remove it before going back.) `rot --exit-code` exits
with the new code 11. The audit lines `runs` reads gain `scope` and `scope_path` fields, and `engine.Fingerprint` is exported
so a program can compare a process with what a run recorded.

**New:** an action can use another action: `cli.Use` and `Action.Uses` put the used action's steps in the list of the one that
uses it, as one run, so its dry run, gates, resume, revert, plan, rules and lock cover them ([Composing
processes](guides/composing-processes.md)). The events and the audit log gain `scope`, `scope_path` and, on the first line of a
use, `scope_params`; they are on the lines of steps of a used action only. Nothing in a tool that uses no other action changes, and its
runs resume as before: the fingerprint of an action with no use is what it was. Registration panics on a cycle of uses, and `lint`
has a new rule, `uses`.

**New:** `zoidberg skill install` puts the zoidberg skill where your coding assistants look, in one command: your home
folder's skills folders, or with `--project` the current folder's. Run it again after upgrading to bring the skill up to
date; it never touches a `zoidberg` folder it did not make ([Install](install.md#the-skill-for-claude-code-and-codex)). Nothing in a tool changes. `zoidberg init` mentions it
in its next steps.

**Changes:** `<tool> docs` now draws each action as a diagram: a [Mermaid](https://mermaid.js.org/) flowchart of its
steps under the action's heading, and one legend per page ([Documenting an action](guides/documenting-actions.md#the-diagram)).
GitHub shows it with nothing to install. A tool's committed `DOCS.md` no longer matches the code after the upgrade, so
`docs --check` fails: the `TestDocs` that `zoidberg init` writes fails in `go test ./...` until you regenerate the file
once, with `go run . docs > DOCS.md`. The failure message names the first line that differs, which is the new legend or a diagram. Nothing else changes: no command,
flag or exit code, and no state or audit file.

## v0.13.0

From v0.12.0.

**New:** `<tool> lint` reads every action of a tool and says what is wrong with how it is written, before any
run: a step with no check, a check that is the apply, an HTTP check that isn't `GET` or `HEAD`, a duplicate
step name, an action with no steps, a gate that asks before nothing. A finding is a fact about the code, and
one that is intended is silenced in the action's code with a reason (`cli.LintIgnore`). Exit code 1 when it
found something ([Linting a tool](guides/linting.md)). `zoidberg init` puts `go run . lint` in a new tool's CI
workflow; a tool made earlier adds the step by hand, after `go vet ./...` in `.github/workflows/ci.yml`. A step
of your own can say what is wrong with itself with a `Lint` method (`engine.Linter`). A tool that has a system
named `lint` must rename it: the command is reserved, as `check` and `docs` are.

## v0.12.0

From v0.11.0.

**New:** `plan_expires_after` and an inventory's `timeout` in the targets file, and `runs clean --older-than`,
take days and weeks (`30d`, `2w`) as well as hours and minutes, as `runs report --since` does
([lengths of time](reference/commands.md#lengths-of-time)). `zoidberg release-setup --private` now works on a
tool that exists: it adds the step that gives git a token for the private modules to `ci.yml` and `release.yml`
in place, or replaces zoidberg's own step there, and changes nothing else ([If a shared module is
private](organising-work.md#if-a-shared-module-is-private)). The modules you give are all of them, so a shorter
list removes one.

**Changed:** a window's `zone` written as `Europe//Berlin`, `./Europe/Berlin` or `Europe/./Berlin` is refused,
as `Europe/Berlin` is the name.

**Releases** are now made as drafts and published after their files are attested: each
archive, `checksums.txt` and the new `<archive>.sbom.json` (an SPDX list of the modules in the binary)
has build provenance that `gh attestation verify` checks. [Install](install.md) shows how. A release is
immutable once published (the repository's setting is on): from v0.11.1 on, its files and tag can't be
changed afterwards.

## v0.11.0

From v0.10.0.

**Changed:** the workflows `zoidberg init` and `zoidberg release-setup` write no longer have the step
"Access to the private zoidberg module", and nothing uses the secret `ZOIDBERG_READ_TOKEN`: zoidberg is
a public repository. A tool made earlier keeps working with its old workflows while the token is valid
(when it expires, CI fails at `go vet`). To update one, first delete the step "Access to the private
zoidberg module" from `.github/workflows/ci.yml` and `.github/workflows/release.yml`, then the secret
`ZOIDBERG_READ_TOKEN` from the repository's settings.

**New:** `--private` on `init` and `release-setup` for a tool that imports private modules of its own,
such as `zoidberg init ops --private github.com/acme-consulting/steps`. Each workflow gets one step,
"Access to private modules", that gives git a read-only token for them and adds them to `GOPRIVATE`.
The token is the repository secret `PRIVATE_MODULES_TOKEN`. For a tool that exists, add that step by hand to both workflows:
[If a shared module is private](organising-work.md#if-a-shared-module-is-private) shows it. (`release-setup`
writes it only into a `release.yml` it creates, and it creates none where one exists.) A step you wrote
yourself keeps working.

## v0.10.0

From v0.9.0.

**New:** `--targets` and `--concurrency` on every action run it on many targets with one command, such as
`--targets 'web-*' --concurrency 4`: each target's run is the run `--target` makes (its own lock, state, history, rules,
window, plan requirement and confirmation), a failing or refused target doesn't stop the others, and a summary says how each
ended. A new exit code, 10, says the targets that didn't succeed ended in different ways; when they ended the same way the
command exits with that code. The start event and audit start line of such a run have a new `fleet` field (the same on every
target's run; `runs show` and `runs --output json` give it), and with `--output json` every event has `target`, each target
ends with its own `end` event, and a `fleet` event comes before the command's `end` event: a script that reads the last `end`
event is unchanged. A step shared by every target's run must be safe to run at once; an action built with `Build` gets new
steps for each target. See [Running on many targets](guides/fleets-and-inventories.md#running-on-many-targets).

**New:** a fleet run can be made safe and finished. `--canary N|a,b` runs some targets first and the rest only if all of them
succeeded; `--max-failures N|N%` stops starting targets once more than N have failed (a percentage rounds down; a target
refused by its rules doesn't count, a canary that is refused stops the fleet); a state store that doesn't answer stops a
fleet from starting more targets; `--resume --fleet ID` with the same `--targets` finishes a fleet that stopped or partly
failed (failed and interrupted targets resume their runs, targets that never started start, targets that succeeded are left
alone); and `runs --fleet ID` lists a fleet's runs. The summary ends with the fleet's ID, a stopped fleet says why in its
summary and in the `fleet` event (`stopped`, and a `note` on a result), and a refusal line in the history carries the fleet ID, and the start and refusal lines of a fleet's runs carry `fleet_targets`, the names the fleet selected, which a resume checks (`engine.Options` has `FleetTargets`).
Exit codes are the rule they were: a fleet stopped by a rule never exits 0. Package `store` has `ErrNotAnswering`, which a
store of another kind wraps (`%w`) when it didn't answer its first request in time, to stop a fleet that shares it. See
[Running on many targets](guides/fleets-and-inventories.md#running-on-many-targets).

**New:** the targets file can name **inventories**, commands whose JSON output lists targets (`{"targets": {"web-1": {"settings":
{...}}}}`), so a fleet of forty hosts need not be written out: `"inventories": {"hosts": {"command": ["./hosts.sh"], "output_settings":
["host"], "defaults": {...}}}`. `output_settings` (required, `[]` for names only) lists the settings the output may set; any other key is refused. The command runs, in the file's directory, only when a run needs a target the file doesn't have, once per command, with
no cache; its output is checked (size, names, parameters, references only) and can set only `settings`: `rules`, `confirm`,
`require_reason`, `require_plan`, `windows`, `webhook` and `secrets` come from the inventory's `defaults` in the file (a secret
reference there may hold `{target}`). A name in the file and in an inventory is an error. `config show` lists the inventory's targets
and where each came from, and a fleet resume says when the inventory changed and refuses a target whose values changed since its run.
`shell.Exec` has a `Dir` field. See [Targets from an inventory](guides/fleets-and-inventories.md#targets-from-an-inventory).

**Needs:** `targets`, `concurrency`, `canary`, `max-failures` and `fleet` are flags of every action now, so an action with a
parameter of one of those names is refused when the tool starts: rename the parameter.

**New:** the state, locks and run history of a tool can live in an S3 bucket shared by a team (AWS S3, MinIO, Cloudflare
R2). A tool turns it on by importing `github.com/TheLoomLabs/zoidberg/s3store` in its main package (only then does it
download the AWS SDK) and the targets file names the bucket in a new `state` section: `{"state": {"s3": {"bucket": "...",
"prefix": "...", "region": "...", "endpoint": "...", "path_style": true}}}`. Credentials come from the AWS SDK's chain, not
the file. Without `state`, or with `--state-dir`, nothing changes. The lock is a lease that its holder renews and stops
holding after a minute without a renewal; another run takes it over after two and a half minutes by the bucket's clock.
Package `store` has `Register`, `Open` and `Unlocker` for a store of another kind. Saved step outputs are stored in the
bucket, so it must be private and encrypted; see
[Sharing state between machines](guides/teams.md#sharing-state-between-machines).

**New:** `--unlock` on every action breaks the lock held on that action and target (needs `--reason`, covered by the target's
`rules` like a run, recorded in the history as a run with the result `unlocked`), for a store with leases. A local state
directory has no lock to break and says so.

**Needs:** `--unlock` is a flag of every action now, so an action with a parameter called `unlock` is refused when the tool
starts: rename the parameter. A targets file that isn't valid JSON now also stops `runs`, `runs clean`, `runs report` and
`check`, which read the file's `state` section to know where the history is.

**New:** package `store` is where a run's state, lock and audit log are kept: a `store.Store` gives each action and target
a `store.Dir`, and the engine and the cli reach state, lock and history only through it. The directory of files that a tool
used so far is its local implementation, `store.Local(base)`, unchanged in layout and behaviour: `--state-dir`, the lock
file, `state.json` and `audit.jsonl` are as they were, and a tool that doesn't use the new API changes nothing. The engine
takes a `store.Dir` as `Options.Dir`, which replaces `StatePath` and `AuditPath` when set; both still work, as
`store.Files(statePath, auditPath)`. `engine.ErrLocked` is `store.ErrLocked`. A store whose lock can be lost (a lease in a shared store) says so through `store.Lease`, and the run stops with the new `engine.ErrLockLost` (`store.ErrLost`; exit code 4, as for another run in progress) and undoes nothing. Saving state, removing it and rewriting the audit log are methods of the `store.Lease`, which refuses them once it is lost, so a run that was too slow can't write over the one that took the lock. `engine.ChangesOf` takes a `store.Audit` and a
context instead of a path (it is new since the last release).

**Needs:** a program that calls `engine.LockState` and uses the `*os.File` it returned: it now returns an `io.Closer`. Closing
it still releases the lock.

**Needs:** a tool that reads exit codes: a refusal by a target's rules exits with the new code 9 (`not-allowed` in the JSON
end event). Nothing else changes for a targets file without `rules`.

**New:** a target can say who may change things on it with `rules`: `run` (users and OS groups, for all actions or by
action prefix such as `postgres role`), `approve` (who may approve its plans, checked again at `apply`) and
`override_window` (who may use `--outside-window`). They are checked before any step of a run, `--resume`, `apply`,
`--revert` and the undo of `--undo-on-failure`; a dry run, `--plan`, `check`, `runs`, `docs` and `config show` stay open,
and `config show` lists the rules. A refusal is recorded in the audit log (a line with `"run":"refused"`, listed by `runs`
as `refused`) without starting a run. Bad rules are refused when the file is read; a user or group the machine doesn't know is
a warning. This is a guard rail and an audit on machines the team trusts, not access control. See
[Who may change what](guides/teams.md#who-may-change-what). Engine API: none; `cli.ExitNotAllowed` is the new code.

**New:** a fourth kind of secret reference, `vault:mount/path#field` (for example
`vault:secret/pgops/admin#password`), read with the HashiCorp Vault CLI (`vault kv get -format=json`), so Vault's own
login, `VAULT_ADDR` and namespace settings apply. It is accepted everywhere a reference is: the targets file,
parameters and executors. Nothing changes for a tool that doesn't use one; `secret.IsRef` now says yes to
`vault:`. See [Secrets in Vault](guides/secrets.md#secrets-in-vault).

**Changed:** when a `mysqlexec` statement is cancelled (a step's timeout, Ctrl-C), the call now returns once the
server has ended the statement, as `mssqlexec` and `sqlexec` already did, not as soon as `KILL QUERY` was sent. That
takes a few milliseconds more, at most 5 seconds; if the server hasn't ended it by then, the error says the
statement may still be running.

**Needs:** `--revert` is a flag of every action now, so an action with a parameter called `revert` is refused when
the tool starts: rename the parameter.

**New:** a step can say how to undo what it does, and a run can be undone. `engine.Undo(step, undo)` gives a step
its undo (a step like any other, with its own check and apply; `engine.Manual` has an `Undo` field), and
`<tool> ... --revert RUN` runs the undos in reverse order for the steps that run changed (not the ones it found
done), as a run of its own: locked, resumable with `--revert RUN --resume`, in the audit log, `runs`, `runs show`
and the change record, and held to the target's window, reason, `confirm` and plan rules (`--revert RUN --plan FILE`
plans it). A step with no undo is reported as `not-undone`, and the revert exits 1. The audit log's start line and the
start event have a `reverts` field, and `runs show --output json` has `reverts` and `reverted_by`; the webhook's
messages have `reverts`. Engine API:
`Undo`, `UndoOf`, `Revert`, `ChangesOf(ctx, audit, runID)`, `Options.Reverts`, `Env.NotUndone`, `NotUndone`. Nothing changes for a tool
that declares no undos. `--undo-on-failure` undoes a failed run's changes the same way; it is off by default, and a
parameter called `undo-on-failure` is refused too.

**New:** package `processtest` tests a whole action in a Go test: it runs the action through the real `cli` and
`engine` in a temporary state directory, as a run, a dry run or a resume, answers manual steps and gates by name,
scripts steps that fail a number of times (`processtest.NewStep`), and asserts on each step's result, the exit
code and the audit log. Nothing changes for a tool that doesn't use it. See [Testing a whole
action](guides/testing.md#testing-a-whole-action).

## v0.9.0

From v0.8.0.

**Needs:** a system named `check` or `runs` is now refused when the tool starts, as `help`, `completion`
and `docs` already were: `check` and `runs` are commands of the tool itself. Rename the system. `zoidberg
new` refuses both names too. A tool whose exit-code handling lists the codes should know the new ones, 6 and 7.

**New:** `<tool> check` runs the checks of every action, as `--dry-run` does, and says for each whether
it is in place, would change something (and which steps), or couldn't be checked (and why). It exits 0 when
everything is in place, 5 when something would change, and 6 when an action couldn't be checked (a check
failed, or a run of it is in progress), which takes precedence over 5, or when every action was only "not checked". `--target` gives the values of
actions with parameters, `--action "site release"` narrows it, and `--output json` writes one object per
action. It writes no state, audit log or run history, and takes a shared lock on an action for an instant, to see whether a run holds it. A run's attempt to lock now waits up to about 50 ms for a lock that is only taken for an instant, before it fails with exit 4 (and so does `runs clean`). `cli.ExitCouldntCheck` is the new
exit code.

**New:** `<tool> runs show RUN --output markdown` (or `md`) writes a run as a Markdown change record for a ticket or
a postmortem: who started it and why, when, the result, each step's result and time, who confirmed a manual step or
gate, each resume, and the errors. Text from the audit log can't make Markdown of its own. `runs show --output json`
now has a `process` field on each audit line, the fingerprint of the steps that ran, as the audit log already held;
new fields don't change the schema version.

**Needs:** a system named `plan` or `apply` is refused when the tool starts, and a parameter named `plan` is refused as a
flag every action takes: `plan` and `apply` are commands of the tool itself, and `--plan` is a flag. `zoidberg new` refuses
the system names too. Rename them. A tool whose exit-code handling lists the codes should know 8 as well.

**Needs:** a parameter named `outside-window` is refused when the tool starts, as `reason` and the other flags every
action takes already were: `--outside-window` is one of them now. Rename the parameter.

**New:** a target in the targets file can have `windows`, when runs that change things are allowed against it:
`{"days": "mon-fri", "from": "22:00", "to": "05:00", "zone": "Europe/Berlin"}` (the zone is an exact IANA name; `CET`
or `europe/berlin` is refused, with the right name suggested). Outside every window, a run is refused
before any step runs, with the new exit code 7 and a message that says when the next window opens; `--outside-window`, with
`--reason`, runs anyway. Dry runs, `check`, `runs`, `docs` and `config show` are always allowed. The override is recorded:
`"outside_window":true` on the audit log's start line and the JSON start event, `outside_window` in `runs --output json`
and the webhook message, `[outside the window]` in `runs`, and a `Window` row in the change record. See [Maintenance
windows](guides/safe-production-changes.md#maintenance-windows). In the engine, `Options.OutsideWindow` records it, and `Event` and the
audit record have the field. The cli now imports `time/tzdata`, so a window's zone works where the machine has no time zone
database; it adds about 460 KB to a tool's binary.

**New:** approved plans, for changes that need a second person. `--plan FILE` on any action does the dry run and saves it
as a plan; `<tool> plan show FILE` prints it and `<tool> plan approve FILE` approves it, refusing the person who planned
it; `<tool> apply FILE` runs that plan and nothing else, after checking again that the steps and the target's values are
the same, that nothing a step was planned as done would change now, and that no step would make another change than
the plan shows; `apply FILE --resume` continues an apply that failed part-way. A plan expires after a day, or after the target's
`plan_expires_after`; a target with `"require_plan": true` refuses a plain run. A refused plan, or a target that needs
one, exits with the new code 8. The audit log's start line, the JSON start event, `runs show` and the change record say
who planned and approved the plan, and `runs show --output json` has a `plan` object. It is a process control, not a
cryptographic guarantee; see [Approved plans](guides/safe-production-changes.md#approved-plans). In the engine, `Options.Plan` and
`Options.NoChange` carry a plan's reference and the steps it found done, `ErrNotApproved` is what a step in `NoChange`
fails with, and `Env.Observe` receives every event even when the results are printed.

## v0.8.0

From v0.7.0.

**Needs:** nothing. PostgreSQL code that uses `sqlexec.Step`, `Query`, `Executor` and `Fake`
builds as it did: they are aliases of the types in the new package `sqlstep`.

**New:** package `sqlstep` has the SQL steps and the fake with no database driver in them. A tool
that only uses MySQL or MariaDB (`mysqlexec`) or SQL Server (`mssqlexec`) used to compile and
download the PostgreSQL driver, because its steps were `sqlexec.Step` values. To drop it, build
the steps with `sqlstep` instead and stop importing `sqlexec`:

```go
// before
step := &sqlexec.Step{CheckQuery: sqlexec.Query{SQL: "..."}, Exec: db}
// after
step := &sqlstep.Step{CheckQuery: sqlstep.Query{SQL: "..."}, Exec: db}
```

Rename `sqlexec.Executor`, `sqlexec.Fake` and `sqlexec.Call` (which a `Fake`'s `Func` takes) the same way, import
`github.com/TheLoomLabs/zoidberg/sqlstep` where you imported `sqlexec`, and run `go mod tidy`:
`github.com/jackc/pgx/v5` leaves your `go.mod`. A tool that also uses PostgreSQL keeps `sqlexec`
for its `Open`, `Ident`, `Literal`, `Role`, `Grant` and `ScramSHA256`.

**Breaks or changes:**
- **`httpexec` errors show the URL without user information, query values or fragment.** A
  status error, the HTTP client's error for a dropped connection, a refused redirect or a
  timeout, and an `Executor`'s own message used to quote the request's URL, with only a password
  hidden. They now show `https://api.example.com/items?page=...&limit=...`: the query's keys,
  never its values, and what a server echoes of the URL in an error body, as in `Cannot GET /items?access_token=...`, loses the query's values, the password and the fragment too (four characters or longer). Code or alerts that match on error text containing a query value need to
  match on something else. `StatusError.URL` holds the same form; `errors.As` and `errors.Is`
  still reach `StatusError` and the underlying error. A check that cut a query out of an error
  by hand, as the guide's paging example did, no longer needs to.

- **`--version` works in every tool.** A tool built with a plain `go build`, with no tag and
  no release setup, said `unknown flag: --version`. It now prints `(development build)`, or the
  version Go made from the commit when it was built in a git checkout. A tool that already had a version prints it as before.
- **Invisible characters are escaped where text from a file or a server is printed.** The
  zero-width and bidirectional controls (`\u200b`, `\u202e`), the other Unicode format
  characters and the line and paragraph separators show as `\u200b` and so on in a manual
  step's instruction, a gate's plan, `docs`, `runs`, `runs show` and `runs report`, as control
  characters already did. The zero-width joiner and non-joiner stay as they are: emoji and
  several scripts need them.
  `--output json` keeps the text exact. A `DOCS.md` whose instructions held such characters
  needs regenerating: `go run . docs > DOCS.md`.
- **`zoidberg init example.com/ops`** is still refused as a tool name, and now says to type
  `zoidberg init ops --module example.com/ops`.

## v0.7.0

From v0.6.0.

**Needs:** nothing.

**New:** `zoidberg new <system> <resource> <action> --from runbook.md` makes the action from a
Markdown runbook, with one manual step for each step of it. See
[Start from a runbook](guides/from-a-runbook.md). Check the instructions it copies
for secrets before you commit them.

**New:** `<tool> runs report` ranks the manual steps by the time people spent on them. See
[Which manual step to automate next](guides/run-history.md#which-manual-step-to-automate-next).

**Changes:** the audit line of a manual step or gate that asked has a `kind` field, `manual` or
`gate`. Anything that reads `audit.jsonl` and rejects unknown fields needs to allow it. Lines
written before have none, and every release reads them: `runs report` reads such a confirmed
step as manual unless it has `"yes":true`, and says so.

## v0.6.0

From v0.5.0.

**Needs:**
- **Regenerate `DOCS.md`.** Its table of flags has a row for `--reason`; `docs --check` fails
  until it is regenerated.
- **Rename an action parameter called `reason`.** Every action now takes `--reason`, so `New`
  panics on a parameter of that name, as on any flag every action takes.

**Breaks or changes:**
- **`runs` has a `REASON` column,** after `VALUES`, and `runs --output json` a `reason`
  member. A script that reads the text columns by position still finds the old ones where they
  were.
- **An HTTP step's 429, and 503 with `Retry-After`, are errors even with a `Done`.** `Done`
  used to get them like any status. With `Attempts`, the next attempt now waits as long as
  `Retry-After` says, up to an hour.
- **New step results,** for steps that wait: `waiting`, `waited` and `would-wait` in the text
  output and JSON events, and `waited` in the audit log and `runs show` too. A reader of
  `--output json` that lists the results should know them; `v` stays 1.

**New, nothing to change:** `--reason` on every action, and two keys for a target in the
targets file: `require_reason` and `webhook` (see [Reasons and
webhooks](guides/targets.md#reasons-and-webhooks)). `engine.Options.Reason` records a
reason, `engine.Options.Started` is called once a run holds its lock, and `engine.Operator`
names the user the audit log records. `engine.Limits` has `Poll` and `Within` for a step that
waits for a job to finish, and `engine.RetryAfter` sets the wait before the next attempt. An
HTTP step saves parts of a response as outputs (`httpexec.Output`, `Step.Outputs`,
`Step.CheckOutputs`), and a request can be filled in from earlier outputs when the step runs
(`Request.Prepare`). `docs` lists them. `engine.NoRetry` marks an error a step's `Attempts`
don't retry. An HTTP step gets an OAuth2 token with client credentials
(`httpexec.ClientCredentials`, `Step.OAuth2`), and a request can put secrets in its URL, query
or body (`Request.SecretRefs`, `Request.Secret`), redacted wherever the request's secrets are,
the URL included.
`mysqlexec` runs SQL steps on MySQL and MariaDB (see [MySQL and
MariaDB](guides/sql.md#mysql-and-mariadb)). Its driver,
`github.com/go-sql-driver/mysql`, is downloaded only by a process that imports `mysqlexec`.
`mssqlexec` runs them on SQL Server (see [SQL Server](guides/sql.md#sql-server)); its
driver, `github.com/microsoft/go-mssqldb`, is downloaded only by a process that imports it.

## v0.5.0

From v0.4.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text changed: it opens with a table of the flags
  and one of the exit codes, lists what each step does under it, and shows a step's limits in
  parentheses after its name. `docs --check` fails until it is regenerated; nothing else in a
  tool made by `zoidberg init` v0.4.0 needs changing.

**Breaks or changes:**
- **Reserved name.** A parameter can't be named `exit-code`: `cli.New` panics on it. It is the
  new `--exit-code` flag. Rename such a parameter. A parameter named `version` still works:
  `--version` belongs to the tool's root command only.
- **Methods that now mean something.** A step type of your own that already has a
  `Describe(context.Context, *engine.Env) (string, error)` method now has its result shown
  under the step in dry runs and gate plans, and one with a `Doc() string` method in
  `DOCS.md`. If such a method returns something else, such as text that may be secret,
  rename it.
- **`DOCS.md` shows more of each step**: commands, SQL, request URLs (without their user,
  password, query values or fragment) and file paths, and secret references, never their
  values. A `Build` that reads a secret, for example from the environment, and puts it in a
  step would put that machine's value in `DOCS.md`: give the step a reference instead.
  Paths under the temporary and home directories show as `$TMPDIR` and `~`.
- **The state directory is made.** A run whose `Options.StatePath` is in a missing directory
  now makes it, with mode 0700, instead of failing to open the lock. A run's lock is kept
  only on the lock file still at its path, so `runs clean` can remove a run directory safely.
- **Audit logs can be rewritten.** `runs clean` removes old runs' lines by writing a new
  `audit.jsonl` and renaming it over the old one, under the run's lock, keeping its owner,
  group and mode. A run still only appends. Something that follows the file by its open
  handle, such as `tail -f` or a log shipper, must reopen it by name (`tail -F`) to see lines
  written after a clean. While a clean holds a run directory's lock, a run of that action
  exits 4 as if another run held it; a cron job that retries on 4 already copes.
- **`runs` order.** `runs` orders the actions' histories by the time of their last line, not
  the file's modification time, so a copied or touched log no longer jumps ahead.

**New, nothing to change:** `runs clean`; a dry run's description of what each step would
change (`engine.Describer`; `changes` in the JSON step event); `--dry-run --exit-code`, which
exits 5 and ends with the result `would-change` when a step would change something;
`Env.WouldChange`, the count of steps a dry run found would change; `sqlexec.Step.Change`, what
a dry run shows the step would run; `engine.Documented`, `engine.Purpose` and `Action.Examples`
for `docs` and `--help`; `cli.Version`, and `--version` for every tool built with a version (a
release build's ldflags, or `go install` of a tagged version); `zoidberg release-setup`, which
adds the release setup `zoidberg init` now writes to a project made before; `engine.LockState`.
The JSON event schema version stays 1.

## v0.4.0

From v0.3.0.

**Needs:**
- `go mod tidy`. zoidberg now requires `golang.org/x/crypto` v0.59.0, which fixes advisory
  GO-2026-5932, so `x/sys`, `x/term`, `x/text` and `x/sync` move up as well.

**Breaks or changes:**
- **Passwords in target settings.** A setting holding `pass=` or `passwd=` is now refused, as
  `password=` already was, when the key starts the value or follows a character that isn't a
  letter or digit (`user=u;pass=x`, but not `bypass=on`). Move such a value to the target's
  `secrets`, as a reference.
- **Control characters in text output.** `runs`, `runs show`, a gate's prompt and plan, a dry
  run's text and the `Error:` line now show control characters from stored text as escapes,
  such as `\x1b`. A script that scrapes the text output sees the escapes; `--output json`
  keeps the exact text.
- **Cancelled commands.** A shell command or script that is cancelled (a SIGINT or SIGTERM sent
  to the tool alone, or the new timeouts) is now stopped with every process it started that is
  still its descendant, not alone; a Ctrl-C typed in the terminal reached them already. A
  step that started a background process and was then cancelled no longer leaves it running.
  A service started by a step that finished is not affected.
- **Cancelled SQL.** A cancelled `sqlexec` statement is now cancelled on the server too.
  Before, one waiting on a lock went on waiting, and ran, once it got the lock.

**New, nothing to change:** timeouts and retries (`engine.Limit`); ready-made steps
(`files.Dir`, `files.File`, `files.Absent`, `sqlexec.Role`, `sqlexec.Grant`). JSON events
gain `attempt` and `wait`, and a `retrying` result, for steps with retries; the event schema
version stays 1. `docs` lists a step's limits, so `DOCS.md` changes only for actions that
use them.

## v0.3.0

From v0.2.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text changed: the parameter tables gain a Type
  column, and `config show` is described with targets. `docs --check` fails until it is
  regenerated.

**Breaks or changes:**
- **Reserved names.** A system can't be named `runs`, and a parameter can't be named
  `config` or `target`: `cli.New` panics on them. They are the new `runs` command and the
  `--config` and `--target` flags. Rename such a system or parameter.
- **New audit lines.** Each invocation of a run now writes a start line (`"run":"start"`,
  with the user and whether it resumes) and an end line (`"run":"end"`, with the result). They
  have no `step`. A program that reads `audit.jsonl` and expects a step on every line must
  skip them. Step lines are unchanged.
- **`SameRun` changes which values name a run.** A parameter marked `SameRun` is left out of
  the key for state, the lock and `--resume`. Marking one, or unmarking it, moves the action's
  runs to another directory: an unfinished run started before the change can't be resumed
  after it. Finish or abandon such runs first.
- **Gates on resume.** A resumed run whose parameter values differ from the ones a gate was
  passed with asks that gate again. Only `SameRun` parameters can differ on a resume.
- **A gate nobody can answer** (no terminal, or `--non-interactive`, without `--yes`) now fails
  before its checks run to build the plan, and its `ask` event carries only the gate's
  `Summary`, not the plan.
- **`zoidberg init`** refuses a module path the go command reserves, or one that is a standard
  library package.

**New, nothing to change:** typed parameters (`Type`, `Choices`, `Validate`); `SameRun`;
targets and `--target`/`--config`; `runs` and `runs show`; `Env.Target`.

## v0.2.0

From v0.1.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text describes the new flags and the exit codes.
- **Update `main` for the exit codes.** A tool made by `zoidberg init` v0.1.0 exits 1 for every
  failure. To get the codes (2 for a wrong command line, 3 when a step needed a person, 4 when
  another run holds the lock, 129, 130 and 143 for signals), end `main` with:

  ```go
  os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
  ```

**Breaks or changes:**
- **Reserved names.** A parameter can't be named `yes`, `allow-changed`, `non-interactive` or
  `output`: `cli.New` panics on them. They are the new flags.
- **Resuming a v0.1.0 run.** Runs now record the process's fingerprint (`Action.Version` and the
  step names), and `--resume` refuses a run whose steps changed unless given
  `--allow-changed`. A run started by v0.1.0 has no fingerprint: it resumes, with a warning
  that changes can't be detected.
- **Shell output is cut at 1 MiB.** `shell.Exec` keeps only the first 1 MiB of a command's
  stdout and of its stderr, with no marker. A Go step that reads a command's output through
  it sees only that much, and so does the output an apply prints; `shell.Step`'s check uses
  only the exit code. Filter in the command, for example with `grep`, to read less.
- **Step names** must be valid UTF-8: a run refuses to start with one that isn't.
- **`shell.ExitError`** gains `Signal`, naming the signal that killed the command; `Code` is -1
  then, as before.
- **SIGHUP** (a dropped ssh session) now cancels the run like SIGINT and SIGTERM: the step is
  recorded as failed and `--resume` continues it. A signal the tool started with ignored, as
  under `nohup`, stays ignored.

**New, nothing to change:** manual steps and gates, whose questions go to stderr
(`Env.Prompt`) so stdout keeps only results; outputs between steps; `script.Step`;
`--output json` events, `--non-interactive` and `--yes`; `shell.EnvRunner` and `RunEnv`.

## v0.1.0

The first release.
