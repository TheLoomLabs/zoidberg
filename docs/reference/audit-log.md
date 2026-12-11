# The audit log

Every run but a dry run (`--dry-run`, `--plan`, `check`) appends to a JSON Lines file, `audit.jsonl`, in the action's state directory
(`<state-dir>/<system>/<resource>/<action>/`, and under `target-<name>/` for a run against a target). An action that has parameters has
one more folder, named by a hash of the values the run was given (16 hexadecimal digits, for example `.../deploy/fb6534c14b8198bd/audit.jsonl`),
so each set of values has its own state and log; `runs` and `runs show` find them for you.
With [shared state](../guides/teams.md#sharing-state-between-machines) the same lines are kept in the
bucket. A run only ever appends to it; `runs clean` removes old runs from it while holding the run's lock.
`runs` and `runs show` read it, and it is the record that [Run history](../guides/run-history.md)
describes. A run that was killed has no `end` line.

**A half-written line.** A crash, a full disk or a killed process can leave half a line at the end of the file. A half line is the
front of a record cut short: it begins as every record does (`{"time":`) and its JSON ends too soon, and a power loss can leave zero
bytes after it, or in place of it, which are not part of the line. The next run starts its first
line on a new line, so the half line stays alone and the record after it is whole. `runs`, `runs show`, `runs report`, `rot` and `runs export` skip a half line with
a warning on stderr that names the file and the line, wherever in the file it is; the run it belonged to may read as unfinished, or lack a
step. A record that is whole in front of zero bytes is read as the record. With shared state each invocation's lines are written to the bucket whole, so a half line is a local log's. Any other line that isn't a
record (text that is not JSON, a record with a field that is wrong, a character that isn't valid UTF-8, a zero byte with text after it) is damage, not a half line:
see [an export that isn't whole](../guides/run-history.md#exporting-runs-for-an-audit).

Three kinds of line: a `start` line when the run begins, a line for each step, and an `end` line when it
finishes. A resumed run writes its own `start` and `end`. A line has the fields below that apply to it;
a field with no value is left out. The step events a run writes to stdout with `--output json` have much
of the same shape: see [JSON events](json-events.md).

## The fields

| Field | Meaning |
|---|---|
| `time` | When the line was written, in UTC. |
| `run_id` | The run's ID. |
| `step` | The step's name, on a step line. The `start` and `end` lines have none. |
| `result` | A step's [result](json-events.md#step-results); on the `end` line, `ok` or `failed`, or `dry-run` for a dry run that made a credential. |
| `error` | Why the step failed, with secrets redacted. |
| `params` | The action's parameter values, on a `start` line. A target's secrets show as their references. |
| `target` | The target the run was against. |
| `run` | `start` or `end`, on the line each invocation of a run writes first and last. |
| `resume` | `true` on the `start` line of a resumed run. |
| `reason` | Why the run was started (`--reason`), on a `start` line. |
| `change` | The change ticket the invocation was made under (`--change`), on a `start` line, and on the line of a `--unlock` or `--abandon` given one. |
| `recovery_time` | The objective the target set for the action when the invocation started, as written (`"30m"`), on a `start` line. The run is judged by the first start line's. |
| `standard` | `true` on a `start` line of an invocation made as a standard change, without a plan. |
| `outside_window` | `true` on a `start` line of a run that began outside its target's maintenance window, by an override. |
| `plan` | On a `start` line, the approved plan the run carries out: its `id`, `planned_by`, `planned_at`, `approved_by` and `approved_at`. |
| `reverts` | The run this run undoes, on a `start` line. |
| `fleet` | The fleet run this run is one target of, on a `start` line. |
| `fleet_targets` | The targets a fleet run selected, on a `start` line, so `--resume --fleet` can tell a different selection. |
| `user` | The operating system user who answered a manual step or gate, and on a `start` line who started the run. |
| `yes` | `true` when `--yes` passed a gate without asking. |
| `kind` | `manual` or `gate`, on the line of a manual step or gate that asked or would have. Logs from before it was written lack it. |
| `who` | On the `awaiting` line of a step [handed to another person](../guides/second-person.md): who may confirm it. |
| `via` | `confirm` on the line a person writes with `runs confirm` or `runs decline` to answer a handed-off step. |
| `groups` | On the line of `runs confirm` or `runs decline`: the groups of the rule the person was in, as their machine finds them, so a run on a machine that doesn't know them accepts the line. |
| `confirmed_by` | On the `confirmed` line the run writes for a handed-off step another person confirmed: who. `user` on that line is the person running it. |
| `lease` | On the line of a [credential made for the run](../guides/secrets.md#credentials-made-for-a-run), and of its revoking: the credential's ID. It lets whoever may revoke it do that, and nothing more; the credential's values are never written. |
| `path` | With `lease`: where the credential was made, such as `database/creds/app-prod`. |
| `expires` | With `lease`: when the credential ends by itself. |
| `dry_run` | `true` on the `start` line of a dry run that made a credential: the only lines a dry run writes. Its `end` line has the result `dry-run`. |
| `process` | The fingerprint of the process that ran the step. |
| `attempt` | The number of the attempt, from 1, of a step that its retries let be tried more than once. |
| `checks` | How many times a step that waits for a job was checked. |
| `waited` | How long it waited, such as `2m10s`. |
| `note` | On a `start` line: how this invocation was allowed to start when that isn't a reason, such as that it resumed a parked run after the expiry of the plan it carries out (the run started in time). |
| `due` | On the `parked` line of a step that parked the run: when it is due (UTC). A `--resume` before then does nothing. |
| `scope` | On the line of a step of a process that another process [uses](../guides/composing-processes.md): the name the outer process gave the use, such as `standby` (`outer/inner` when uses nest). The step's name starts with it. |
| `scope_path` | With `scope`: the command path of the process the step is of, such as `db replica rebuild`, so a use counts as a run of that process. |
| `scope_params` | With `scope`, on the first line of the scope in each invocation: the values the used process was given. The line's `params` are the outer process's. |
