# Composing processes

A team writes `db replica rebuild` once and uses it inside `postgres cluster failover`, `dc evacuate` and
the others, instead of copying its steps. An action can use another action: the steps of the used
action are put in the list of the one that uses it. The result is one run, so everything an action
promises still holds for it: its checks come first, it resumes where it stopped, it can be planned,
approved and undone, and its history says what each step did.

## Using an action

The tool declares the action it wants to use once, by its command path and the function that makes it, and
the action that uses it names it in `Uses` and asks it for its steps in `Build`. The hotfix of the
[guide's example tool](../../examples/guide/main.go) is `site release deploy` with a step before it and one after:

```go
Uses: []cli.Use{deployUse(root)},
Build: func(v cli.Values) ([]engine.Step, error) {
	release, err := deployUse(root).Steps(v, "release", cli.Values{"version": v["version"], "notice": v["notice"]})
	if err != nil {
		return nil, err
	}
	steps := []engine.Step{files.Dir("hotfixes-dir", filepath.Join(root, "hotfixes"))}
	steps = append(steps, release...)
	return append(steps, files.Dir("note-hotfix", filepath.Join(root, "hotfixes", v["version"]))), nil
},
```

`Steps` returns the used action's steps, each named `release/` and its own name (`release/build`,
`release/go-live`): the name you give a use is the argument after the values your `Build` was given, and it is one word. Two
uses of one action have two names, such as `standby` and `spare`. The values are the used action's
parameters by name, given from the using action's values or constants. They are checked as a run
checks them (required, type, choices, `Validate`) and the parameters left out get their `Default`; a value
that is wrong stops the run before any step is checked, and says which use it was for.

Pass `Steps` the values your `Build` was given, as it is shown above, and not a copy of them: `docs` and
`lint` build the action with placeholders, such as `<version>`, which `Steps` must know are not real values to
check, and it knows by that map. With a copy it checks the placeholders as values, the used action's `Validate`
refuses them, and `docs` writes "Steps depend on the parameter values" for the action with no reason, while `lint` says why.

`Uses` is declared next to `Build`, and the two are held to each other: `lint` finds a use that is
declared and never built, and a run refuses a use that is built and not declared (rule
[`uses`](linting.md#uses)). The declaration is what lets the rules of a target, the locks, the docs and the
check for a cycle know every action a run is made of before `Build` runs.

## What a run of it is

One run, with one state, one history, one dry run and one lock. `--dry-run` shows the whole list, `--resume`
continues the step that failed wherever it is, `--plan` plans the used action's steps too, and `apply`
refuses the plan when the used action changed since: its steps, or its `Version`, which is part of the
using action's fingerprint (the same way a change of a step is) from the moment it uses one. An action that
uses nothing has the fingerprint it always had.

`--revert` of a run undoes the used action's changed steps with the undos they declare, last first, among
the using action's own. `docs` writes each step of the used action under its name with a line saying
which action it is from, and draws the use as one node of the diagram, with the numbers of the steps it
stands for. The list below it has every step. A use inside a used action has a node of its own, between the nodes of the
steps around it.

The history and the JSON events carry what a reader needs to tell a use from the rest: on the line of each
step of a used action, `scope` is the name of the use and `scope_path` the command path of the action
it is of. The first line of a use also has `scope_params`, the values it was given (the line's own
`params` are the using action's). A report of which actions run, and when, can count a use as a run of the
action it is of. See the [audit log](../reference/audit-log.md) and [JSON events](../reference/json-events.md).

## What the used action keeps

- **Its lint.** A used action's steps are linted under the used action, which the tool registers and `lint` checks on its
  own; the using action's own rules, such as the order of its gates and `uses`, see the whole list.

- **Its gates and manual steps** are asked inside the run, where they stand in the list. The gate of the
  using action keeps protecting what follows it; a gate of the used action protects the used action's own
  changes. `--yes` passes the gates of both. A gate without a summary shows the plan up to the next
  gate, which in an action that uses another is the next gate of the used action: the plan of one gate
  doesn't show the whole composite.
- **Its rules.** A target's `rules.run` lets someone run an action by its command path. Running an action
  that uses another needs the right to run each of them: the stricter of the rules is the one that applies,
  and the refusal says which action it was. The window, `require_reason`, `require_plan` and `confirm` of
  the target are the target's, so they apply once to the whole run; the target's `standard` list must name the using action and each action it uses before the run needs no plan.
- **Its lock.** A run of the using action holds the lock of the action, and a lock on each action it uses, for the
  same target and values a run of that action alone would lock. Starting `db replica rebuild` for the same
  host and target while the failover runs it exits 4, as does starting the failover while the rebuild
  runs. The locks are taken without waiting, in a fixed order, so two runs can't wait for each other.
  With the shared store of a team, the same leases are used.
- **Its values and its undos,** as above.

## What it doesn't do

- **One target.** The used action runs on the target of the action that uses it. Another target for one
  use, a failover that also touches the app's target, isn't there: the targets file gives one set of values
  to a run.
- **Values a target gives.** An action that is run alone gets the values of its target for the parameters
  it declares. Used by another, it gets only what it is passed: the using action declares the parameter, which
  the target fills for it, and passes it in. Secret references are the usual case, such as the host's password.
- **A revert across histories.** `--revert` refuses when a later run of the same action changed the same
  steps, but only within that action's history. A run of the used action by itself, after the composite,
  changed the same things and isn't seen. The locks stop the two overlapping, not following each other.
- **Cycles and depth.** An action that uses itself, directly or through others, is refused when the tool is
  made, and so are uses nested more than four deep.

## Fleets

`--targets` runs the action on each target, and a composite is one action with one list for each, so it
works. The refusals that go with gates and manual steps are the ones of its list: a used action with a
gate stops a fleet that runs more than one target at a time, as an action with a gate would.
