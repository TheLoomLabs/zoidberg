# Parameters and passing data

## Parameters

`Params` declares the action's parameters; each one becomes a flag, here `--version`. Before
`Build` runs, the cli checks every value, so a bad one never reaches a step:

- `Required` parameters must be given and non-empty; the others take their `Default`.
- `Type` is `cli.String` (any text, and the default), `cli.Int` (a whole number, which
  `Build` gets in its plain form: `05` and `+5` arrive as `5`) or `cli.Bool`
  (a switch: `--force` turns it on, `--force=false` off).
- `Choices`, if set, are the only values allowed, such as `[]string{"dev", "staging", "prod"}`.
  An optional parameter left out takes its `Default`, but an empty value given on the command
  line, as `--env=` or `--env "$ENV"` with `ENV` unset, is refused unless `""` is a choice.
  An empty `cli.Int` or `cli.Bool` given that way is refused too: only an untyped parameter
  can be set to `""`.
- `Validate`, if set, gets the value and returns an error saying what is wrong with it. It
  isn't called for an optional parameter left empty.
- `SameRun` marks a parameter that doesn't change which run this is; see below.

The example's version becomes part of a path, so its `Validate` accepts only digits and dots:

```go
// checkVersion accepts digits and dots, such as 1.4.0: the version becomes
// part of a path.
func checkVersion(version string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("%q: use digits and dots, such as 1.4.0", version)
	}
	return nil
}
```

A value that fails stops the run, dry runs included, before anything is checked or changed,
with a message naming the flag and exit code 2:

```console
$ go run ./examples/guide site release deploy --version ../1.4
Error: --version: "../1.4": use digits and dots, such as 1.4.0
exit status 2
```

`--help` shows each parameter's type, choices and default, and `docs` puts them in a table:

```console
$ go run ./examples/guide site release deploy --help
Build a release, upload it and make it current

Usage:
  guide site release deploy [flags]

Flags:
      --allow-changed     with --resume: continue even though the action's steps changed since the run started
      --dry-run           run each step's Check only and print the plan; change nothing
      --explain           same as --dry-run
  -h, --help              help for deploy
      --non-interactive   never ask: a manual step or gate that needs an answer fails (exit code 3); the default when stdin is not a terminal
      --notice int        minutes of notice the announcement gives (default 5)
      --output string     text, or json for one JSON event per line on stdout (default "text")
      --resume            continue the last run of this action, skipping steps it completed
      --version string    the release, such as 1.4.0 (required)
      --yes               pass confirmation gates without asking; manual steps still need a person

Global Flags:
      --state-dir string   directory for run state and audit logs (default $XDG_STATE_HOME/guide)
```

`Build` still gets every value as a string; `v.Int(name)` and `v.Bool(name)` convert the
values of `Int` and `Bool` parameters.

- **A check that needs the outside world goes in a step.** `Validate` looks at the value
  alone. "This release exists in the artifact store" or "this database exists" need the
  network, so they belong in a step's `Check`, first in the list: it runs in dry runs too,
  stops the run before anything changes, and its error says what it found.
- **`Build` rejects nothing.** `docs` calls it with placeholder values, such as `<version>`,
  and doesn't validate them. A `Build` that rejected them would leave the action's
  documentation without its steps.
- **`Build` has no side effects:** no connections, files or commands. `docs` calls it with
  placeholder values to list the steps, and `--help` must work without a server. Open
  connections in the steps; the PostgreSQL example connects on a step's first use (see
  `connectOnUse` in [`examples/postgres/main.go`](../../examples/postgres/main.go)).
- **`Build` reads no secrets.** `docs` shows what `Build` put in each step (see
  [Documenting an action](documenting-actions.md#documenting-an-action)), on whatever machine writes `DOCS.md`, so a
  secret `Build` read there would end up in the file. Give the step a reference, as
  `script.Step`'s `Secrets` and `httpexec`'s `SecretHeaders` take, and let it resolve it.
- **Values aren't secret.** They come from the command line, so they show up in shell
  history, the `with notice=5 version=1.4.0` line and every audit line. Pass a secret as a
  [reference](secrets.md#secrets) instead.
- **Each set of values has its own run.** State, the lock and `--resume` are kept per set of
  values, so deploying 1.4.0 and 1.5.0 never resume each other's runs, and can run at once. Values
  are used exactly as given: `--root /srv/x` and `--root /srv/x/` are different sets, with separate
  state and locks. A parameter that isn't `SameRun` counts, so a resume must repeat the values of the
  run that failed. `Build` gets a copy of the values, so changing them there doesn't change which set
  a run belongs to. Each
  set has its own subdirectory of the action's state directory, named by a hash of the values, and
  its `state.json` records them.
- **Mark the parameters that only adjust a run with `SameRun`.** The notice is one: a deploy
  of 1.4.0 with 10 minutes of notice is still the deploy of 1.4.0. Runs that differ only in
  `SameRun` parameters are one run, so they share state and the lock, and
  `--resume --notice 10` continues a run started with `--notice 5`, using 10 from then on.
  `Build`, the audit log, `--help` and `docs` still get the value. A [gate](manual-steps.md#manual-steps-and-gates)
  the run passed with other values asks again, since the plan the person confirmed may have
  shown the old ones; manual steps already done stay done.

  Adding `SameRun` to a parameter, or removing it, changes which values name a run, so
  `--resume` doesn't find a run started before the change, just as it refuses one a
  different [fingerprint](#passing-data-between-steps) started. Finish or restart such runs.

  **Never mark a parameter that changes what the run touches**, such as a version, path, host
  or name. Two deploys of different versions are different runs; with `SameRun` on
  `--version` they would share one state, so a resume could skip steps that were done for
  the other version, and the cli can't tell. Mark only values that adjust how the run goes.

## Passing data between steps

A step saves an output with `env.SetOutput(key, value)`, and a later step reads it with
`env.Output(step, key)`. The build step outputs the directory it built (see its code
[above](writing-actions.md#steps-check-then-apply)), and the last step points the `current` link at it:

```go
func (s *currentStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	dir, err := env.Output(s.from, "dir")
	if err != nil {
		return false, err
	}
	return pointsAt(s.link, dir)
}

// pointsAt reports whether link is a symbolic link to dir. A link that
// doesn't exist is false; any other error, such as link being a directory,
// is an error.
func pointsAt(link, dir string) (bool, error) {
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return target == dir, nil
}
```

- **A check that says done sets the outputs too.** A run that skips the build step still
  needs its `dir`, so the build step's check sets it from the directory that is already
  there.
- **A check sets outputs only from what already exists.** A gate's plan, and `--dry-run`, run
  checks before their step's turn.
- **In a dry run, only outputs that checks set exist.** A step whose check needs an output
  that only an apply would set shows as `unknown`. Here, with the token set, for a version
  that hasn't been built:

  ```console
  $ go run ./examples/guide site release deploy --version 1.5.0 --dry-run
  with notice=5 version=1.5.0
  would-skip  releases-dir
  would-apply build
  would-apply upload
  would-ask   go-live
  would-ask   announce
      Post in #releases that 1.5.0 goes live in 5 minutes.
  unknown     make-current (step "build" has not set output "dir" yet)
  ```

  Reading an output that isn't set fails the step with an error naming the step and the key.
- **Outputs are IDs, names, paths and references, never secret values.** They are saved in the
  state file, which is plain text, so that `--resume` has the outputs of the steps it skips.
  To pass a secret on, output its reference and let the step that needs it resolve it.
- **Keep them small.** The state is rewritten after every step, and every output reaches
  every later [script step](script-steps.md#script-steps) as an environment variable. Any string
  round-trips, including file names that aren't valid UTF-8. A run that finishes
  drops them from the state.

The state and every audit line also record the process's **fingerprint**: a hash of the step
names, in order, and the action's `Version`. `--resume` refuses to continue a run that a
different fingerprint started, because the steps it would skip as completed may not be the
ones that ran. Change `Version` when steps keep their names but change what they do. When you
know the change is safe for a run that is already halfway, `--resume --allow-changed`
continues it anyway.
