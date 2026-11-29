---
name: zoidberg
description: Automate an operations procedure as a zoidberg tool in Go, from a plain description ("rotate the database password on staging and prod", "drain a node and upgrade it"), a runbook, notes or a shell script. The steps check before they act, can be repeated and resumed, ask where a person must decide, and keep an audit log. Use it when asked to automate, codify or script an ops task or runbook, to use zoidberg, and when adding an action to an existing zoidberg tool.
---

# Writing a zoidberg tool

zoidberg is a Go library. A process is an action made of steps; every step has a check
("is this already done?") and an apply, so a run can be repeated, stopped and resumed. You write the
Go; the library runs it, asks, records and reports. The person tells you in plain words what they
need; you build it and report. Do the work in the order below and tick each line off before you say
it is done. Never run the tool against a real system yourself.

## Where the guides are

The guides ship inside the zoidberg module the tool uses, so they match its version and need no
network. From the tool's folder (after `go mod tidy`):

```sh
go list -m -f '{{.Dir}}' github.com/TheLoomLabs/zoidberg
```

The links below are relative to this skill inside that folder (`skills/zoidberg/`), so they land in
the same module. If there is no tool yet, open the same paths at
`https://github.com/TheLoomLabs/zoidberg/blob/main/`. `examples/` in the module has complete tools:
read one before writing your own.

## Workflow

1. **Work out what you were given, and what the procedure is.** A plain description, a runbook
   (Markdown), notes, or a shell script: all are inputs, and a description is the usual one. Split it
   into actions, one per procedure someone runs on its own, named `<system> <resource> <action>`
   (what is operated, a kind of thing in it, what is done): `db orders restore`. List for each step
   what changes, how to see that it is already done, what it needs from the person (values, secrets,
   a decision) and what must not happen twice.
2. **Ask first, unless the request already answers all four of these:** which environments or
   targets exist, where secrets live (which reference scheme: `env:`, `keychain:`, `op://`,
   `vault:`), what proves each step done, and where a person must decide. For any of the four that
   neither the request nor the repo answers, ask once, in plain text, at most four short questions,
   each with a suggested default so the person can reply "defaults", and stop: build only after the
   answer. Build straight away only when all four are answered. Never ask what the repo, the runbook
   or the existing tool already answers, and never ask about names, the module path or how to lay
   out the code. Anything else you decide yourself and list under "assumed" in the report. Only if
   the tool you run in says it can't ask, build on your defaults and say so in the report. Never make
   a step manual only because you weren't told how to automate it.
3. **Find where the work goes.** Look for a `go.mod` that requires `github.com/TheLoomLabs/zoidberg`.
   None: `zoidberg init <name>` (the module path is the name unless it is obvious from the repo or
   the person gives one with `--module`), then `go mod tidy`. A tool exists: add an action to it and
   reuse its targets, settings and secret setup; don't start a second tool, and never remove or
   rewrite what is already there: add keys to its targets file, keep every action's settings under the
   same targets, and list in the report what you changed that already existed. Then
   `zoidberg new <system> <resource> <action>` makes a stub whose one step fails until you replace it;
   with a Markdown runbook `zoidberg new <system> <resource> <action> --from runbook.md` makes one
   manual step per runbook step ([from a runbook](../../docs/guides/from-a-runbook.md)), to replace
   one at a time (read its instructions for secrets before committing them). Keep the
   `// zoidberg:action` comment line. [Getting started](../../docs/getting-started.md) shows the path.
   No stub may remain: `new` writes a step called `todo` (a `todo("<system> <resource> <action>")` call in the action's file; `todo.go` itself stays), which fails a
   run, and `go vet`, `go test` and `lint` don't notice it.
   If `go run . lint` says `unknown command "lint"`, the tool is on an older zoidberg: run
   `go get github.com/TheLoomLabs/zoidberg@latest && go mod tidy`, read `docs/upgrading.md` in the new
   module folder, and go on. If you can't update it, say in the report that lint was not run.
4. **Write each step with a check and an apply**, and pick the ready-made step that fits
   ([shapes](references/shapes.md)): `files` for files and folders, `shell` for a local command,
   `sshexec` for a remote one, `sqlexec`/`sqlstep` for SQL, `httpexec` for an HTTP API, `script` for a
   script file, a step of your own when none fits ([writing actions](../../docs/guides/writing-actions.md)).
   One step has one effect: a step that renews a certificate and reloads the server has a check for
   one of them, and a rerun after a failure between them skips the other. Make two steps, each with
   its own check, so a rerun finishes what is left: the reload's check is that the certificate nginx
   serves (read with `openssl s_client -servername <name>`) has the expiry of the one on disk. The check only reads and says "done" only when
   the whole effect is in place. The apply that can
   fail halfway builds its result elsewhere and moves it into place last. The action is built with
   the real executor for the host, database or API, from the ready-made packages and never `os/exec`
   or a shell you call yourself; only tests pass a fake ([shapes](references/shapes.md#real-executors-and-fakes)).
   A value you can't read back (a new password) has a check that reads what can be seen, or no check
   that pretends ([shapes](references/shapes.md#a-value-you-cant-read-back)). Read the example nearest
   your job before writing a step of your own: `examples/postgres` for SQL, `examples/guide` for HTTP,
   script and files.
5. **Parameters, secrets and targets.** A value that changes between runs is a parameter with
   `Type`, `Choices` or `Validate` ([parameters](../../docs/guides/parameters-and-data.md)); every value
   that ends up in a command, statement or request has a `Validate` that refuses what doesn't belong
   (a `Choices` parameter needs none). `Choices` is for a fixed set of options such as `reload` or
   `restart`; a host, port or user comes from the target and gets a `Validate` that checks its shape,
   never a `Choices` list of the example values you were given. A secret is
   only ever a reference such as `env:NAME`, resolved inside a step ([secrets](../../docs/guides/secrets.md)).
   What differs by environment (hosts, secret references) comes from a target, not from flags typed
   each time ([targets](../../docs/guides/targets.md)). Each key of a target's `settings` or `secrets`
   must be the name of a parameter of one of the tool's actions, so a targets file you describe in the
   report uses those names.
6. **`Build` only assembles.** If an action has parameters it sets `Build`, which turns the
   values into steps: no commands, no files, no network, no secrets resolved, no refusing a value
   (that is `Validate`).
7. **Put a person where a person decides.** A `Gate` step in the action, right before the first
   step that changes production. Set `"confirm": true` on the production target too; it is an addition and never replaces the gate:
   the gate is in the code, shows in `docs` and asks on every run, in every environment, except a
   resumed run that already passed it with the same values (`--yes` passes it in automation). `Build` can't see which target a run is on, only the parameter values a
   target sets, so don't make the gate depend on the target's name. A
   manual step for work nobody has automated yet, with a `Done` only where the work can be read back
   reliably (without one it asks every run, which is right for a step a person does)
   ([manual steps](../../docs/guides/manual-steps.md)). Replace manual steps with real ones one at a
   time; never leave a runbook step out.
8. **Limits where a step can hang or blip.** `engine.Limit` gives a step a `Timeout` and
   `Attempts` ([timeouts](../../docs/guides/timeouts-and-retries.md)); use it for shell and SSH
   commands that can hang, and for a call a blip can fail, with a check that sees the whole effect.
   An HTTP request already has a 30 second timeout by default.
9. **Say what each step is for.** A `Doc` on a step of your own, a `Purpose` where the reason is not
   obvious, and `Examples` on an action, using only targets and values that exist ([documenting actions](../../docs/guides/documenting-actions.md)).
10. **Test, always, even when every step is manual.** For each action a test with `processtest`: run
   it (`Answer` its gates and manual steps), run it again (every step skipped, or asked again when it
   has no `Done`), make a step fail and `Resume`; a failure that happens between two steps of a
   change is a case to test. A step's retry `Wait` runs for real in a test: take it from a field that
   the test sets to zero. Each check both ways, with the executors' fakes or a temporary
   folder ([testing](../../docs/guides/testing.md)). Never run against anything real in a test. The action makes its executor through a package-level variable in its
    own file (`var sshHost = func(host string) sshexec.Executor { return &sshexec.Client{...} }`,
    the real client by default; `zoidberg new` calls actions with no arguments, so don't change
    their signature). `Build` calls it, and a test sets it to a fake and restores it with
    `t.Cleanup`, so the test runs the action's own steps and checks (a SQL opener is the same, a `var openDB`, see shapes): never replace `Build` or the steps
    with `processtest.NewStep` stubs in a test of the action, which tests `processtest` and not your
    code. A test of the action must fail when one of its steps' check or apply is made a no-op: try
    it on your own tests before you say they pass. A step of your own takes its executor as a field, so a test passes a fake ([shapes](references/shapes.md#a-step-of-your-own-that-a-test-can-fake)).
11. **Check, in this order, and read the output.** These are safe anywhere: they run no real step.
    - `gofmt -l .` prints nothing, `go vet ./...`, `go test ./...`
    - `go run . lint`: every finding is fixed, or silenced with a `LintIgnore` that has a real reason
      ([linting](../../docs/guides/linting.md)); never silence one to get a green run
    - `go run . docs > DOCS.md`, then `go test ./...` again
    - no `todo("` call is left (`grep -rn 'todo("' .`; the definition in `todo.go` is not a call), and no `Fake` outside `_test.go` files

    A `--dry-run` is not harmless: it runs every check, and checks connect to hosts, databases and
    APIs and resolve secrets (Keychain, 1Password, Vault). Without `--target` it uses the targets
    file's `default` target, if the file has one. Run
    `go run . <system> <resource> <action> --dry-run` yourself only when both hold: there is no
    targets file at all (`go run . <system> config show` prints the targets), so there is no default
    target, or you pass `--target` with a target the person named as a test one; and every check of the
    action reads only local files. In any other case don't run it: put the exact command in the report for
    the person to run.
12. **Report**, plainly and briefly:
    - what you built: the actions, and for each step what its check looks at; when you added to an
      existing tool, the whole targets file with the old and the new entries, not only the new keys
      (if its old file is not in the repo, name the old targets and tell the person to add the new
      ones beside them, never to create the file);
    - what is automated and what is still manual (and why), and each manual step that has no `Done`
      because no check can see its effect: the person confirms it;
    - what you assumed (defaults you chose, values you could not infer);
    - what you ran, with its result, and what you did not run (a real target, a dry run against one,
      `lint` if the tool's zoidberg is too old for it);
    - each value you can't read back, and what its step does instead (a gate or a confirmation);
    - the exact commands to run it for real: the `--dry-run` first, then the run, with the
      `--target` and the parameter flags the person must fill in, and where each secret reference
      must point.

## The mistakes to avoid

Read [mistakes](references/mistakes.md) before step 11 at the latest. The short list: a step
with no check, a check that is the apply, a check that changes things, work done in `Build`, a secret
in a parameter or a flag, a gate that comes after the change, a manual step whose `Done` can say done wrongly,
steps that share a name, and a `LintIgnore` with no reason.

## Do not

- Run the tool, or a dry run, against a real system, or print or store a secret, to see if it works.
- Guess a value the runbook does not give (a host, a path, a role): make it a parameter or a target
  setting, and say so in the report.
- Edit `registry.go` by hand; `zoidberg new` makes it. Never delete `todo.go`: every stub `zoidberg new` writes calls it.
- Change a step's meaning and keep its name: change `Version` on the action.
