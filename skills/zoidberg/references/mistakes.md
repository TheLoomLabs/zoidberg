# The mistakes to avoid

Each one is a way a process that looks fine goes wrong the second time it runs, or on a real system.
The first seven are what `go run . lint` reports, with the rule's name; the rest it can't see, so you
have to look. Fix the cause. Silence a finding only when the code is right and say why in the
`Reason` ([linting](../../../docs/guides/linting.md)).

## What lint finds

- **no-check**: a shell, SSH, SQL or HTTP step with no check, so its apply runs every time. Give it
  a check that says whether the change is in place. Only for a step safe to repeat by nature (an
  `rsync`) or one that can't be read back (a message to a chat channel), use a `LintIgnore` whose
  `Reason` says so. [no-check](../../../docs/guides/linting.md#no-check)
- **check-is-apply**: the check runs the same command, statement or request as the apply, so the
  check makes the change. The check is a command that exits 0 when it is done, a query that selects,
  a `GET`. [check-is-apply](../../../docs/guides/linting.md#check-is-apply)
- **check-method**: an HTTP check that is not `GET` or `HEAD`; a run refuses it. Use a read, or set
  `UnsafeCheck` for an API that answers a read only to another method.
  [check-method](../../../docs/guides/linting.md#check-method)
- **no-steps**: an action with an empty `Steps`; a run does nothing and reports success.
  [no-steps](../../../docs/guides/linting.md#no-steps)
- **step-name**: an empty name, a name that is not UTF-8, or two steps with the same name in one
  action. A resume finds steps by name. Names are short, unique and stable.
  [step-name](../../../docs/guides/linting.md#step-name)
- **gate-last**: a `Gate` as the last step asks before nothing. Put it before the steps it guards.
  [gate-last](../../../docs/guides/linting.md#gate-last)
- **stub-step**: the `todo` step `zoidberg new` writes is still in the action; its check never passes and
  applying it fails. Replace it with the process's steps.
  [stub-step](../../../docs/guides/linting.md#stub-step)
- **stale-ignore**: a `LintIgnore` that silences nothing. Remove it.
  [stale-ignore](../../../docs/guides/linting.md#stale-ignore)

An action built from parameters is linted with a placeholder for each parameter. Some rules
(`no-steps`, `gate-last`, `stale-ignore`, a duplicate name, and `check-is-apply` with a number,
yes/no or choice parameter) are only judged for an action with fixed `Steps`, so an action with `Build`
needs your own reading for them.

## What lint can't see

- **Work done in `Build`.** `Build` runs for `--help`, `docs` and `lint` too. It only assembles
  steps: no command run, no file written, no request sent, no secret resolved, no check on a value.
  Put the work in a step's `Check` and `Apply`, and the refusing in the parameter's `Validate`.
  [parameters](../../../docs/guides/parameters-and-data.md)
- **A secret in plain sight.** A password, token or key that is a parameter, a flag, a default, a
  `Config` setting, a command line or a step name is in the shell history, `--help`, `config show`
  and every audit line. A secret is a reference (`env:NAME`, `keychain:...`, `op://...`,
  `vault:...`) that a step resolves when it needs the value; the executors take `Secrets`,
  `SecretHeaders` or `SecretRefs` for it. [secrets](../../../docs/guides/secrets.md)
- **A check that changes something.** A shell check that writes, restarts or sends; a SQL check
  that is not a `SELECT`; a check that reports done when the work only started. A check runs on every
  run, in `--dry-run` and in a gate's plan.
- **One step with two effects.** A step that renews a certificate and reloads the server (or changes a
  password and restarts the app) has a check for one effect: if the run stops between them, the check
  passes next time and the second effect never happens. Two steps, each with its own check.
- **`os/exec`, or a command built by joining values.** The action uses `shell`, `sshexec` and the other
  ready-made steps, never `os/exec` or the `ssh` binary; every parameter that goes into a command,
  statement or request has a `Validate` (a `Choices` parameter needs none), and goes through `sshexec.Quote`, bind parameters or an encoder.
  A version value such as `1.4; rm -rf /` must be refused, and a version check compares the
  whole version, not `strings.Contains`.
- **`Choices` that pin a parameter to the example values.** A host, port or user given as the only
  allowed values works for the example names and refuses a real one. A target supplies it, and a
  `Validate` checks its shape; `Choices` is for a fixed set of options.
- **Rewriting an existing tool.** Adding an action means adding keys to its targets and files, never
  removing what is there; the report lists what you changed that already existed. `Examples` name
  only targets that exist.
- **A script that ignores `check`.** A `script.Step` runs `<script> check` and `<script> apply`; a script
  that does the work for any argument changes things in its check, on every run and in a dry run.
  [script steps](../../../docs/guides/script-steps.md)
- **A fake in the action's code.** A `sshexec.Fake`, `sqlexec.Fake` or `httpexec.Fake` (or a `Func`)
  answers every check "done" or "not done" as it was told and sends nothing: the tool lints clean, its
  tests pass, a dry run passes, and it does nothing on the real host. The action is built with the real
  executor; only a test passes a fake. [shapes](shapes.md#real-executors-and-fakes)
- **A stub left from `zoidberg new`.** Its step is called `todo`; it fails a run, and vet, tests and
  lint don't see it. None may remain: `grep -rn 'todo("' .` finds a call; `todo.go`, which defines it, stays.
- **A check that pretends** for a value that can't be read back (a new password, a token): "the role
  exists" is always done, so nothing rotates. Read what can be seen (a version, a fingerprint, a
  timestamp, a login with the new value), or use a gate or a manual confirmation with no `Done`, and
  say so in the report. [shapes](shapes.md#a-value-you-cant-read-back)
- **A check that says "not done" when it can't tell.** Return the error. Reporting "not done" for a
  server that did not answer runs the apply blind.
- **An apply that can fail halfway** and leaves what the check accepts. Build the result next to
  its place and rename it into place last. [writing actions](../../../docs/guides/writing-actions.md)
- **A manual step with no `Done`** where the work can be read back reliably. It asks every run;
  `Done` is its check. Where it can't be read back, no `Done` is right: a `Done` that says done wrongly
  skips the person's step.
  [manual steps](../../../docs/guides/manual-steps.md)
- **No `Gate` step before what changes production**, or a gate after the change. A target's
  `"confirm": true` alone is not enough: a `Gate` in the action, and `confirm` on the production target. [targets](../../../docs/guides/targets.md)
- **A step that can hang with no `Timeout`**: a shell or SSH command, a script, a statement stuck
  on a lock. An HTTP request has a 30 second timeout already. A retried step needs a check that
  sees its whole effect. [timeouts](../../../docs/guides/timeouts-and-retries.md)
- **A value in a command, statement or request built by joining strings.** Use bind parameters and
  `Ident` for SQL, `Quote` for a remote command, an encoder for a body. [sql](../../../docs/guides/sql.md),
  [ssh](../../../docs/guides/ssh.md)
- **Changed steps under the same `Version`.** A step keeps its name and changes what it does:
  change the action's `Version`, or a resume continues a run the new steps did not make.
- **Per-environment values typed as flags** each run, instead of a target's settings.
- **A test that touches a real system.** Tests use the executors' fakes or a temporary folder.
