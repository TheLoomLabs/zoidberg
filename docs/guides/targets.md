# Targets

Most processes run against more than one environment. A **target** names one, and the tool's
targets file, `~/.config/<tool>/targets.json` (or `$XDG_CONFIG_HOME/<tool>/targets.json`, or
`--config FILE`), says what each one means:

```json
{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"notice": "0"}},
    "prod": {"confirm": true, "settings": {"notice": "30"}}
  }
}
```

- **A target gives parameters their values.** Each key in `settings` or `secrets` gives the
  action's parameter of the same name its value, so `Build` and the steps read it like any
  value, and `docs` already lists what an action needs: its parameters. Hosts, URLs and
  names go in `settings`. Secrets go in `secrets`, as [references](secrets.md#secrets) only, which the
  steps resolve when they need them; a value there that isn't a reference is refused.
- **Every key must name a parameter** of one of the tool's actions, so a misspelled key is
  an error, not a parameter quietly left at its default.
- **A target's values are the target's.** A flag for a parameter the target sets is refused,
  so `--target staging` can't run with prod's host and skip prod's confirmation. Flags give
  the other parameters their values.
- **`"confirm": true`** makes every run against the target ask first, as a gate does, showing
  the target's values and the plan. To show the plan, it runs the steps' read-only checks
  before asking, which resolves the target's secrets and connects. A run that can't ask
  stops at once with exit code 3, before any check; `--yes` answers for it.
- **Each target has its own runs.** State, the lock and `--resume` are kept per target, under
  `target-<name>/`, and the audit log and the JSON start event record the target. Target
  names are lowercase letters, digits and `-`.
- **No target, no change.** Without `--target` and without a default target, or without the
  file, an action runs with its parameters' own values.

`--target` picks a target, and the default one is used without it:

```console
$ go run ./examples/guide site release deploy --version 1.4.0 --dry-run
with notice=0 version=1.4.0
on target staging
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 0 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --dry-run
with notice=30 version=1.4.0
on target prod
would-ask   target prod
    Run against target prod: notice=30
would-apply releases-dir
    create directory /tmp/zoidberg-guide/releases
would-apply build
would-apply upload
would-ask   go-live
would-ask   announce
    Post in #releases that 1.4.0 goes live in 30 minutes.
unknown     make-current (step "build" has not set output "dir" yet)
```

Without a person to ask, prod's run stops before checking anything, and a flag can't change
what a target sets:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --non-interactive
with notice=30 version=1.4.0
on target prod
failed      target prod
Error: step "target prod": ask: a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates
exit status 3
$ go run ./examples/guide --target staging site release deploy --version 1.4.0 --notice 30
Error: --notice: target staging sets notice; leave the flag out, or use another target
exit status 2
```

A file with a misspelled key is refused, for every action and for `config show`:

```console
$ go run ./examples/guide --config ~/typo.json --target prod site release deploy --version 1.4.0
Error: ~/typo.json: target prod: notise is not a parameter of any action (did you mean notice?)
exit status 2
```

The checks on settings also refuse one that looks like it holds a credential, such as a URL
with `user:password@`, a connection string with `password=`, `passphrase=`, `pass=`, `token=`,
`secret=`, `api_key=` (also `api-key` and `apikey`) or `authorization=`, or a header written
`Authorization: Bearer ...` or `X-Api-Key: ...`. That check is a guard, not a proof: the rule is that a secret goes in
`secrets`, as a reference.

## Reasons and webhooks

Every action takes `--reason`: why you run it, such as a change ticket, in one line of at most
500 bytes, without control or format characters (a reason with a newline, or with U+202E,
which shows the rest of a line reversed, is refused with exit code 2). The audit log records
it on the start line of each run and each resume, and so do the JSON start event, `runs`,
`runs show` and the target's webhook. Two keys in a target build on it:

```json
{
  "targets": {
    "prod": {"require_reason": true, "webhook": "env:GUIDE_RUN_WEBHOOK", "settings": {"notice": "30"}}
  }
}
```

- **`"require_reason": true`** refuses a run against the target without `--reason`, with exit
  code 2, before anything is checked. A dry run doesn't need one, since it changes nothing; a
  `--resume` does, and records its own.
- **`"require_change": true`** does the same for `--change`, the ID of the change ticket, which is
  recorded apart from the reason so that an auditor can go from a ticket to its runs. A dry run
  that makes a plan needs one, so a plan is never approved without it; `--unlock` and `--abandon`
  record one when given and are never refused for lacking it, since they recover a stuck run.
  `"change_pattern"` is a regular expression the whole ID must match, such as `CHG[0-9]{7}`
  (the tool anchors it, so `CHG[0-9]+` doesn't accept `n/a CHG1`); it checks every ID given.
  An `apply` uses the plan's ticket and refuses a different `--change`; a resume gives its own.
  Whether the ticket is approved is not checked: the webhook only tells, and can't stop a run.
- **`"webhook"`** is a [reference](secrets.md#secrets) to a URL that gets a JSON message when a run
  against the target starts and when it ends. The URL is a secret, since whoever has a chat
  service's webhook URL can post to it, so it must be a reference.

With that target:

```console
$ go run ./examples/guide --target prod site release deploy --version 1.4.0
Error: target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
exit status 2
$ go run ./examples/guide --target prod site release deploy --version 1.4.0 --yes --reason "CHG-1234 release 1.4.0"
with notice=30 version=1.4.0
on target prod
applied     releases-dir
applied     build
uploaded 1.4.0
applied     upload
confirmed   go-live
failed      announce
Error: step "announce": ask: a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)
exit status 3
```

The webhook got these two messages (your login appears where these show `you`):

```json
{"v":1,"event":"start","text":"guide: site release deploy on prod (notice=30 version=1.4.0): started by you: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","time":"2026-11-22T18:39:51Z"}
{"v":1,"event":"end","text":"guide: site release deploy on prod (notice=30 version=1.4.0): needs-person at announce: CHG-1234 release 1.4.0","tool":"guide","action":"site release deploy","target":"prod","values":{"notice":"30","version":"1.4.0"},"reason":"CHG-1234 release 1.4.0","user":"you","result":"needs-person","failed_step":"announce","time":"2026-11-22T18:39:51Z"}
```

- **The fields:** `v` (1), `event` (`start` or `end`), `text` (all of it in one line, for a
  person), `tool`, `action`, `target`, `values`, `reason`, `change` when a ticket was given, `standard` for a [standard change](safe-production-changes.md#standard-changes), `user`, `resume` on a resume's
  messages, and on `end` the `result`, as the [JSON output's](ci-cron-and-bots.md#running-from-ci-cron-and-bots)
  end event says it (`ok`, `failed`, `needs-person`, `interrupted`, ...), with
  `failed_step` when a step stopped the run. `time` is UTC.
- **Invisible characters are escapes.** A chat service decodes the JSON and shows the text, so a step
  name or a value with a zero-width space or a right-to-left override in it would read differently there
  than it is. In `text`, `reason`, `user`, `failed_step`, `step`, `who` and `command` such a character, and a
  control character, is written as an escape, `\u202e` and so on, as the text output of a run shows it. The
  fields a program matches on, `values` among them, are exact.
- **No secrets:** `values` are the action's parameters, with a target's secrets as their
  references. The run's error is left out, since it can quote what a step printed;
  `failed_step` says where to look, and `runs show` has the rest.
- **It never fails the run.** The reference is resolved first, which can wait for a password
  manager to be unlocked; then each message is a POST of at most 5 seconds, and redirects are
  followed only to the same host. One that fails, takes longer or can't be sent leaves a
  warning on stderr that says why, never with the URL, and the run goes on. Ctrl-C or SIGTERM
  while the start message is being sent stops it, and the run, at once, and no end message
  is sent. A run that doesn't start sends none: a dry run, one that finds another run in progress (exit code 4),
  or a `--resume` that is refused.
- It is one generic message, not an integration with a chat service: Slack's and Teams'
  webhooks each want a format of their own, so point the webhook at something that reshapes
  it, such as a small relay or a workflow that reads JSON.
