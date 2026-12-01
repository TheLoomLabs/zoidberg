# Manual steps and gates

Not every step can be automated today. A runbook can still become a process: write the steps
nobody has automated yet as `engine.Manual`, and replace them one at a time. If the runbook is
already written down in Markdown, [`zoidberg new ... --from`](from-a-runbook.md)
makes the action with one manual step per runbook step. Ask before
anything important with `engine.Gate`. From the example tool, [`examples/guide`](../../examples/guide):

```go
&engine.Gate{StepName: "go-live"},
&engine.Manual{
	StepName:    "announce",
	Instruction: "Post in #releases that " + version + " goes live in " + v["notice"] + " minutes.",
	// A release that is already current was announced.
	Done: func(context.Context, *engine.Env) (bool, error) {
		return pointsAt(current, dir)
	},
},
```

- A **manual step** shows its `Instruction` and waits for the operator to type `yes`. `Done`
  is its check: when it reports done, the step is skipped without asking. Give every manual
  step a `Done` you can check, so a run that finds the work done doesn't ask for it again.
- A **gate** shows its `Summary` or, when that is empty as here, the plan of the steps up to
  the next gate, from their checks (set `Plan: true` to show the plan after a `Summary` too). It asks on every run, except a resumed run that already
  passed it with the same parameter values: a gate passed with other values, even of a
  [`SameRun`](parameters-and-data.md#parameters) parameter only, asks again.
- Any answer but `yes` (or `y`) stops the run as a failure, and `--resume` asks again.
  Anything typed before the question appears is thrown away, so a `yes` typed early can't
  answer it.
- Questions, instructions and plans go to stderr, and the results to stdout, so `guide ... >
  run.log` still shows the operator what they are confirming.
- `--yes` passes every gate without asking. It never answers a manual step: that takes a person
  or a `Done` that passes.
- `--dry-run` never asks. It shows `would-ask` and the instruction.
- A target's rules can hand a manual step or gate to another person, who confirms it from their own terminal:
  [A step another person confirms](second-person.md).
- When nobody can answer, because stdin isn't a terminal (a pipe, cron, CI) or the run was
  given `--non-interactive`, a gate without `--yes` and a manual step without a passing `Done`
  fail at once, and the tool exits with code 3, before the checks that would build a gate's plan run:
  they may resolve secrets and connect, for a question nobody can answer. The run never waits for an
  answer that can't come.
- The audit log records who answered (the OS user), whether the step was a `manual` step or a
  `gate`, and, for gates passed by `--yes`, `"yes":true`. It doesn't record what was typed.
  `<tool> runs report` ranks the manual steps by the time people spent on them, so you know
  which to [replace](run-history.md#which-manual-step-to-automate-next) first.
