# Linting a tool

`lint` reads every action of a tool and says what is wrong with how it is written, before anything
runs, the way `go vet` does for Go. It runs no step and reads nothing from the systems the steps
change: it needs no targets file and takes no lock, so it is safe in CI and on a laptop.

```sh
./ops lint
```

```text
site web upload: sync: no-check: CheckArgv is empty, so the apply runs on every run and a dry run can't tell whether it would change anything (https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/linting.md#no-check)
3 actions: 1 finding, 0 not checked
```

A line names the action, the step, the rule, what is wrong, and the section of this guide that
explains it. The exit code is 0 when nothing was found (also for a tool with no actions yet, which says so), 1 when something was, and 6 when no action's
steps could be built (see [Exit codes](../reference/exit-codes.md)). `--output json` writes one object
per finding, one per action that wasn't checked, and a summary, for scripts; `--action "web content"`
lints one action, or all the actions under a system or resource.

`zoidberg init` puts `go run . lint` in the CI workflow of a new tool, before its tests. An action that `zoidberg new`
just made still has its `todo` step, so until its steps are written `lint` exits 1 with `stub-step` for it
([below](#stub-step)), and so does that CI step: that is the tool saying the action is not done, not a mistake of the setup. A tool made
before that adds the step by hand: in `.github/workflows/ci.yml`, after `go vet ./...`,

```yaml
      - run: go run . lint
```

## What a finding is

A finding is a fact about the code, never a guess. A rule that can't be sure says nothing: it is
better to miss a mistake than to report a step that is right, because a tool that cries wolf gets
turned off. That is why some rules only look at an action whose steps are fixed, and why a request
whose URL is only known when it is sent is left alone. An action with parameters is built with a
placeholder for each, so that a name built from a parameter is not empty; one that can't be built that way, such as a `Build` that parses a value, is reported as
"not checked", which isn't a finding.

Lint sees a step that is one of the ready-made steps itself, or that says what is wrong with itself
by having a `Lint` method (see `engine.Linter`). A step of your own that embeds a ready-made step is not
taken for it, so its `Check` and `Apply` aren't judged by the fields of the step it embeds. The undo of a
step (`engine.Undo`) is checked as the step is, and is named `step (undo)`. `engine.Limit` and
`engine.Purpose` don't hide a step from lint.

## Silencing a finding

When what lint reports is right and what the code does is intended, say so in the code, with the reason,
for that step of that action. There is no way to silence a rule for every action, so a finding can't
disappear by accident:

```go
		LintIgnore: []cli.LintIgnore{{
			Rule:   "no-check",
			Name:   "sync",
			Reason: "rsync copies only what differs, so repeating it is safe",
		}},
```

`Name` is the step, or for what a step's undo says, the step's name and ` (undo)` as lint shows it; leave
it empty for a finding about the action as a whole, such as `no-steps`. A `Reason` is required, and so is a rule that exists: `cli.New` panics on a `LintIgnore` with
neither, as it does for other registrations that can't work. In an action with fixed steps, a `LintIgnore`
that silences nothing is a finding too (`stale-ignore`), so the ones in a tool's code can't go out of date
unseen.

## no-check

The step has no check: `CheckArgv` is empty for a shell step, `CheckCommand` for an SSH step, `CheckQuery`
for a SQL step, or an HTTP step's `CheckRequest` has no URL. The step's apply then runs on every run,
and a dry run, `check` and a gate's plan can't say whether it would change anything. Checking before
changing is what lets a run be repeated, resumed and verified.

A step made from a script has a `Check` next to its command instead, and the finding says so (`no check yet: fill in the step's
Check, next to its command in the action's file (a step you wrote with shell.Step has CheckArgv instead)`): [Writing a check](from-a-script.md#writing-a-check).

Give the step a check that says whether its change is in place: a command that exits 0 when it is, a
query that returns a row, a request whose answer shows it. Where the step is safe to repeat by nature,
such as an `rsync` that copies only what differs, or one that can't be read back, such as a message
posted to a chat channel, silence the finding with a reason, as above.

A step whose HTTP check is built by `Prepare`, because its URL is only known when the step runs, isn't
reported: lint can't see what it will send.

## check-is-apply

The check and the apply are the same command, statement or request, so the check makes the change. A
command that only reads can't also be the command that writes. Make the check read: a different command,
or a query that selects, or a `GET`. An action built from parameters is checked for this only when
every parameter is a plain string: a check and an apply that differ by two number or yes/no parameters, or
two choices, look the same under lint's placeholders and differ for the values a run gets.

## check-method

An HTTP step's check uses a method other than `GET` or `HEAD`, which the run refuses ("checks must not
change anything"), so the step fails when it is first checked. Use `GET` or `HEAD`, or, for an API that
answers a read only to another method, set `UnsafeCheck`, and the check must still change nothing.

## no-steps

An action with fixed `Steps` has none, so a run does nothing. An action that builds its steps from
parameters isn't checked for this: for some values it may have none.

## step-name

A step has an empty name, a name that isn't valid UTF-8, or the same name as another step of the action.
A run refuses these, and a resume identifies steps by name, so a duplicate can't be told apart. Lint finds
them before the run. An action built from parameters is checked for an empty or invalid name only, not for
a duplicate: two names made from two number or yes/no parameters, or two choices, get the same placeholder
under lint and are different for the values a run gets, so lint can't say they are the same.

## gate-last

A confirmation gate is the last step of a fixed action, so it asks before nothing. Move it before the
steps it is to guard, or remove it. An action that builds its steps from parameters isn't checked for
this: the steps after a gate may depend on a value.

## stub-step

The action still has the stub step `zoidberg new` writes (the `todo` step of the project's `todo.go`): its
check never passes and applying it fails, so a run of the action can't succeed. Replace it with the process's
steps. The stub is found by its type's name, `todoStep`, and its step name, `todo`; a step of your own that
you named `todo` is not one.

## uses

A used action's own steps are linted under the used action, which is an action of the tool too; the rules about a
whole list, such as `gate-last` and this one, see the whole list of the action that uses it.

An action's `Uses` and the steps its `Build` makes disagree: it declares an action it uses and never calls
`Steps` for it, or it calls `Steps` for one it doesn't declare. A target's rules, the locks and the docs go
by what an action declares, so a use that isn't declared is not governed, and one that is declared but not
used makes people who may not run it unable to run this. An action whose `Build` uses an action only for
some values is checked with placeholders, which may leave it out: give it a `LintIgnore` with the reason.

## stale-ignore

A `LintIgnore` in a fixed action silences nothing: the step it names is right, or the action has no such
step. Remove it. An action built from parameters isn't checked for this: whether a step has the mistake, or
exists at all, may depend on a value, so an ignore that finds nothing under the placeholders may still be
needed with the values a run gets.

## What lint leaves out

These were considered and left out, because a rule that can't be decided reliably would report steps
that are right:

- **Work done in `Build`.** `Build` must only assemble steps, but a `Build` that runs a command or writes a
  file leaves nothing lint can see, and finding it in the source would need a static check of direct calls
  in the function, which is a tool of its own.
- **A manual step with no `Done`.** It asks every time, which is what a step done by a person is.
- **A SQL check that changes data.** The database enforces it: a check runs in a read-only transaction.
  Deciding it from the statement's text would be wrong both ways.
- **A secret passed as a parameter.** A parameter named `password` is right when its value comes from the
  targets file as a secret reference (see [Secrets](secrets.md)), which a parameter can't say, so a rule
  on the name would report the documented way.
- **A custom step whose check never says done**, parameters no step uses, and steps after a gate that
  can't be reached: undecidable, or impossible.

See [Timeouts and retries](timeouts-and-retries.md) for why a retried step needs a check that sees its
whole effect, and [Manual steps and gates](manual-steps.md) for gates.
