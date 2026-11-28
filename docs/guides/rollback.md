# Undoing a run

A change that went wrong, or turned out to be unwanted, can be undone by the same tool: each
step says how to undo what it does, and `--revert RUN` runs those undos, in reverse order, for
the steps that run changed.

A step's undo is an ordinary step. `engine.Undo(step, undo)` gives a step its undo; the undo has
its own `Check` ("is it undone?") and `Apply`, so undoing is safe to repeat, shows in a dry run, and
can be any executor's step. These steps of the demo publish a site, and each says how to take its
part down:

```go
					engine.Undo(files.Dir("create-dir", dir), files.Absent("remove-dir", dir)),
					engine.Undo(files.File("write-page", page, "<h1>notes</h1>\n"), files.Absent("remove-page", page)),
					engine.Undo(&shell.Step{
						StepName:  "publish",
						CheckArgv: []string{"test", "-f", published},
						ApplyArgv: []string{"sh", "-c",
							`[ -n "$DEMO_PUBLISH_OK" ] || { echo "publish target unavailable (set DEMO_PUBLISH_OK=1)" >&2; exit 1; }; touch "$1"`,
							"sh", published},
					}, files.Absent("unpublish", published)),
```

An undo's `Check` must say "undone" when the step never ran ("the role is absent", "the file isn't
there"), which is what `files.Absent` does. A step that is done by a person can be undone by a person: give
a `Manual` step its undo in its `Undo` field, and an undo can be a `Manual` step too, whose instruction
the revert shows and waits for. A step with no undo isn't a problem until a run is reverted. `docs` lists each
step's undo.

```console
$ tool --target prod notes site publish --reason "CHG-1235 publish the notes"
on target prod
skipped     create-dir
applied     write-page
applied     publish
$ tool runs --limit 1
STARTED              ACTION              TARGET  RESULT  USER   RUN       VALUES  REASON
2026-11-24 19:00:00  notes site publish  prod    ok      alice  3f2a9c1d          CHG-1235 publish the notes
$ tool --target prod notes site publish --revert 3f2a9c1d --dry-run
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
would-apply undo publish
would-apply undo write-page
$ tool --target prod notes site publish --revert 3f2a9c1d --reason "CHG-1236 take the notes down again"
undoing run 3f2a9c1d-5b7e-4c21-9a0e-6d84b2f1c0a7
on target prod
applied     undo publish
applied     undo write-page
$ tool runs --limit 2
STARTED              ACTION              TARGET  RESULT                USER   RUN       VALUES  REASON
2026-11-24 19:10:00  notes site publish  prod    ok (undoes 3f2a9c1d)  alice  8b41e6a0          CHG-1236 take the notes down again
2026-11-24 19:00:00  notes site publish  prod    ok                    alice  3f2a9c1d          CHG-1235 publish the notes
```

- **What is undone.** `--revert RUN` takes the ID of a run (or the start of it) from `runs`, with the
  target and the values the run had, since each has its own history. It undoes only the steps that run
  *changed*: the ones it applied, and the manual steps a person did in it. A step the run found already done
  wasn't its change, and is left alone (`create-dir` above). A step whose apply failed isn't undone either: nobody
  can know what it did, so the revert says so (`note: ... failed in that run and may have changed
  something`), and you check it by hand. The undos run in the reverse of the order the run changed the steps in, as its audit log
  records it, even if the process has been reordered since; a step the process no longer has is reported as
  not undone. The steps are named `undo <step>`. `--revert RUN --dry-run` shows what would be undone and changes
  nothing. The revert replaces the state a failed run left, so that run can't be resumed after it is reverted;
  the revert says so.
- **A step with no undo** is reported, as `not-undone`, and the revert goes on with the others. It ends with
  exit code 1 and says which steps it couldn't undo, since a revert that left changes behind is not a
  success.
- **A revert is a run.** It takes the action's lock, keeps its state, writes the audit log, and shows in `runs`
  and `runs show`, which say which run it undoes and which runs undid a run (and the [change
  record](run-history.md#run-history) has an `Undoes` and an `Undone by` row). The target's window, `require_reason`,
  `confirm` and webhook apply as for any change. A revert that stops part-way is continued with
  `--revert RUN --resume`, which asks the manual undos again and skips the undos already done. A plain
  `--resume` refuses to continue a revert, and says how. Reverting twice finds everything undone and
  skips it; a revert can't be reverted (run the action again).
- **Newest first.** A revert undoes what the run changed, so it is refused (before anything changes) when a
  later run changed any of the same steps: what is there now is the later run's, and the message names it
  (`run 8b41e6a0 changed write-page after run 3f2a9c1d ...; revert run 8b41e6a0 instead`). Revert the
  runs newest first. A later run that only found the steps done changed nothing, and doesn't stand in the way.
- **With approved plans.** A target that needs a plan needs one for a revert as well: `--revert RUN
  --plan FILE` saves the revert as a plan, `plan show` says which run it undoes, `plan approve` and `apply FILE`
  work as for any plan, and `apply` undoes that run and nothing else. A plain `--revert` is refused with
  the same hint as a plain run.

**Undo on failure.** `--undo-on-failure` (on an action, and on `apply`) makes a run that fails at a step undo
the steps it changed so far, in reverse order, as a revert of that run, which is a run of its own in the history.
It is off by default, since a half-done change is often better fixed forward: fix the cause and `--resume`, which
continues the run and doesn't redo what it did. Use the flag when a half-done state is worse than none, such as a
rollout that must not be left on half the servers, and the steps have undos. A run that was undone can't be
resumed (the revert replaced its state): run the action again. A refused manual step or gate, a run that
couldn't ask, a stop by a signal, and a failure before any step changed something don't undo anything. If an undo
fails, the error says so, and `--revert RUN --resume` continues it. The undo is a run of its own: the target's
webhook gets the failed run's end, and then the undo's start and end (with `reverts`). An approved plan whose
apply failed and was undone is spent: `apply` says so and to make a new plan. `--undo-on-failure` doesn't apply to a dry
run, a plan or a revert.

Undoing is only as good as the undos: a step that deletes data can't always bring it back, and the undo of a
database change is a new change. Write undos for the steps that can have them, and use the revert for a
change that is wrong now. A change that is half-done is often better fixed forward and continued with
`--resume`: revert when the change itself is unwanted.
