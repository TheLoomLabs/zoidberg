# The targets file

A tool's targets file says what each environment means: its settings, references to its secrets,
and what a run against it must do first. This page lists every field. The
[Targets](../guides/targets.md), [Safe production changes](../guides/safe-production-changes.md),
[Working in a team](../guides/teams.md) and [Fleets and inventories](../guides/fleets-and-inventories.md)
guides explain what they are for.

The file is JSON. Its default place is `~/.config/<tool>/targets.json`, or
`$XDG_CONFIG_HOME/<tool>/targets.json` when `XDG_CONFIG_HOME` is set; `--config FILE` names another.
It holds no credential, so a team can keep it in the repository. A member that isn't listed on this
page is an error, not something ignored, so a misspelled key can't quietly do nothing.

```json
{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"notice": "0"}},
    "prod": {"confirm": true, "require_reason": true, "settings": {"notice": "30"}}
  }
}
```

## The file

| Field | Meaning |
|---|---|
| `default` | The target a run uses when `--target` isn't given. It may name a target an inventory lists. |
| `targets` | The targets, by name. A name is lowercase letters, digits and `-`, starting with a letter or digit. |
| `state` | Where the tool keeps its state, locks and run history when that isn't the state directory: one store, by kind. The kind `s3` is [below](#the-s3-state); the tool must be built with that store. |
| `inventories` | Commands whose output lists more targets, by name. See [An inventory](#an-inventory). |

## A target

| Field | Meaning |
|---|---|
| `settings` | Values for the action's parameters, as strings. Every key must name a parameter of one of the tool's actions. A flag for a parameter the target sets is refused. A value that looks like it holds a password is refused: use `secrets`. |
| `secrets` | The same, as references only (`env:`, `keychain:`, `op://`, `vault:`: see [Secret references](secret-references.md)). A value that isn't a reference is refused. |
| `confirm` | `true` makes every run against the target ask first, showing the target's values and the plan. |
| `require_reason` | `true` refuses a run without `--reason`; a dry run needs none. |
| `require_change` | `true` refuses a run without `--change`, the ID of the change ticket; a dry run needs none, but a dry run that makes a plan (`--plan`) does. `--unlock` and `--abandon` are never refused for lacking one. |
| `change_pattern` | A [regular expression](https://pkg.go.dev/regexp/syntax) the whole of a `--change` ID must match, such as `CHG[0-9]{7}`. The tool anchors it, so `CHG[0-9]+` doesn't accept `n/a CHG1`. It checks every ID given, whether or not the target requires one. |
| `webhook` | A reference to a URL that gets a JSON message when a run against the target starts and when it ends. The URL is a secret, so it must be a reference. |
| `windows` | When runs that change things are allowed: a list of [windows](#a-window). None means always. A dry run, `check` and the commands that only read are allowed at any time. |
| `production` | `true` says the target is where it matters. `rot` uses it to report a process that has never succeeded on one; nothing else reads it, and a target without it isn't guessed to be staging from its name. |
| `require_plan` | `true` refuses a run that changes things unless it carries out an approved plan. |
| `recovery_time` | How long a run of an action should take, by the action's whole command path: `{"db restore run": "30m"}`, each a [length of time](commands.md#lengths-of-time) between a second and 90 days. A run of a listed action is recorded with it, measured from its first start to its final end, and judged `within` or `over` when it ends ok; see [measuring a recovery](../guides/run-history.md#measuring-a-recovery). A path that names no action is refused when the file is read. Only this file sets it: an inventory's command can't, though its `defaults` can. |
| `standard` | The actions that need no plan on a target with `require_plan`: a list of whole command paths, such as `["db backup run"]`. A path covers that action only, never the actions under it; one that names no action is refused when the file is read. An action that uses others is standard only when it and each of them is listed. Everything else a run is held to still applies. See [standard changes](../guides/safe-production-changes.md#standard-changes). |
| `plan_expires_after` | How long a plan of the target can be approved and applied, as a [length of time](commands.md#lengths-of-time) of a minute to 90 days, such as `8h`, `36h` or `30d`. A day when left out. |
| `rules` | Who may run, approve and override a window: [rules](#rules). Without them anyone may. |

## A window

| Field | Meaning |
|---|---|
| `days` | The days a window starts on: a list (`sat,sun`), a range (`mon-fri`, and `sat-mon` runs over the weekend into Monday), or both (`mon-wed,fri`), by their three-letter English names. Every day when left out. |
| `from` | When the window opens, a 24-hour time in `zone`, such as `22:00`. |
| `to` | When it ends, so the last minute is the one before it. `24:00` is the end of the day. A `to` before `from` runs past midnight. The two can't be the same: for the whole day, write `00:00` to `24:00`. |
| `zone` | An IANA time zone name, written exactly as the database does, such as `Europe/Berlin`, or `UTC`. Required. |

## Rules

| Field | Meaning |
|---|---|
| `run` | Who may run actions on the target: a run, a resume, an apply, a revert and the undo of `--undo-on-failure`. A list of [grants](#a-grant). Without it anyone may; with it only what a grant allows is allowed. |
| `approve` | Who may approve a plan of the target, other than the person who made it: [people](#people). Without it anyone but the planner may. |
| `override_window` | Who may run outside the target's window with `--outside-window`: [people](#people). Without it anyone may. |
| `confirm` | Manual steps and gates that another person confirms from their own terminal: a list of [confirm rules](#a-confirm-rule). Without it the person running the process answers them. |

### A confirm rule

| Field | Meaning |
|---|---|
| `actions` | The actions it covers, as command paths such as `db replica promote` (which includes `db replica promote standby`). Every action when left out. A step of an action that another [uses](../guides/composing-processes.md) counts for the action it is of, and for the one that uses it. |
| `steps` | The names of the manual steps and gates it covers. Every one of the actions when left out. A step of a used action is named without the name of its use. |
| `users`, `groups` | Who may confirm: [people](#people). Anyone, when both are left out. |
| `other` | `true` when the person running the process may not confirm. Needs `users` or `groups` when `false` or left out. |

The first rule that covers a step decides. See [A step another person confirms](../guides/second-person.md).

### A grant

| Field | Meaning |
|---|---|
| `actions` | The actions it covers, each a command path such as `postgres role`, which covers `postgres role create` and every action below it, whole words only. With none, every action. |
| `users` | Operating system user names. |
| `groups` | Operating system group names. A person in a listed group counts. |

### People

| Field | Meaning |
|---|---|
| `users` | Operating system user names. |
| `groups` | Operating system group names. A person in a listed group counts. |

## An inventory

An inventory is a command whose output lists targets. [Inventory output](inventory-output.md) says
what the command prints.

| Field | Meaning |
|---|---|
| `command` | The command, as a list of arguments, run with no shell, in the directory of the targets file. Give `command` or `shell`, not both. |
| `shell` | The command as a string run by `sh -c`, for a pipeline. |
| `output_settings` | The settings the output may set, such as `["host", "region"]`. Required; `[]` for an inventory that gives only names. Any other key in the output is refused. |
| `timeout` | How long the command may take, as a [length of time](commands.md#lengths-of-time) such as `30s`. 30 seconds when left out, at most 10 minutes. |
| `defaults` | The fields every target of the inventory starts from, as in [a target](#a-target): `confirm`, `require_reason`, `require_change`, `change_pattern`, `require_plan`, `standard`, `recovery_time`, `plan_expires_after`, `windows`, `rules`, `webhook`, `settings` and `secrets`. In `secrets`, `{target}` stands for the target's name, and `{TARGET}` for the name in capitals with `-` as `_`. |

## The s3 state

The `state` field's `s3` member keeps state, locks and history in one bucket; see [Sharing state
between machines](../guides/teams.md#sharing-state-between-machines). Credentials are never in
the file: they come from the AWS SDK's own chain on each machine.

| Setting | Meaning |
|---|---|
| `bucket` | The bucket (required). |
| `prefix` | A folder in it, so several tools or teams can share a bucket (no `..` in it). |
| `region` | The bucket's region, when the AWS settings on the machine don't say. |
| `endpoint` | The URL of a server that isn't AWS, such as `https://<account>.r2.cloudflarestorage.com` or `http://minio.internal:9000`. |
| `path_style` | `true` for servers that want the bucket in the path (MinIO and most others). |
