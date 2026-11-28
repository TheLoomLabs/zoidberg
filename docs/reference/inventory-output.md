# Inventory output

An [inventory](targets-file.md#an-inventory) is a command in the targets file whose output lists targets.
This page says what the command prints, and how the output is checked. [Fleets and
inventories](../guides/fleets-and-inventories.md#targets-from-an-inventory) explains what inventories are for
and when the command runs.

## The shape

The command prints JSON, a name and the settings of each target, nothing else:

```json
{"targets": {
  "web-1": {"settings": {"host": "10.0.0.1"}},
  "web-2": {"settings": {"host": "10.0.0.2"}}
}}
```

| Member | Meaning |
|---|---|
| `targets` | The targets, by name. A name is lowercase letters, digits and `-`, like a hand-written target's. An empty `targets`, or no output at all, is no targets. |
| `settings` | A target's settings, as strings. Each key must be one the inventory's `output_settings` lists, and name a parameter of some action. |

Any other member, in the output or in a target, is refused by name: an inventory can say where a run goes,
not whether it may. The rest of a target, `confirm`, `require_reason`, `windows`, `rules` and the like, comes
from the inventory's `defaults` in the targets file.

## The limits

| Limit | Value |
|---|---|
| Targets in the output | 10000 |
| Settings in one target | 50 |
| Length of a value, in bytes | 4096 |
| Length of a name, in bytes | 100 |
| Problems named together in one error | 5 |
| End of the command's standard error shown when it fails, in bytes | 2048 |
| Default timeout, in seconds | 30 |
| Longest timeout, in seconds | 600 |

The output itself must be less than 1 MiB.

## The checks

**The output is checked as untrusted input,** before anything starts, and an error names the inventory and the target and
never shows a value: JSON of that shape only, less than 1 MiB, at most 10 000 targets, 50 settings each, values of at most 4 KiB
with no control characters, names such as a hand-written target's (`web-1`, lowercase, at most 100 bytes), each setting a
parameter of some action (with a `did you mean`), no setting that holds a password, and no name twice in one output. Several
problems are named together, up to five.
