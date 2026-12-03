# Timeouts and retries

A step can hang a run: an SSH command that never returns, a statement stuck on a lock. And a
one-second network blip can fail one. `engine.Limit` gives any step a timeout, retries, or
both:

```go
upload := engine.Limit(&shell.Step{
	StepName:  "upload",
	ApplyArgv: []string{"rsync", "-a", "site/", "web1:/srv/site/"},
}, engine.Limits{
	Timeout:  5 * time.Minute,  // for each check and each apply
	Attempts: 3,                // in all
	Wait:     10 * time.Second, // before the second attempt; 20s before the third
})
```

This step has no check, because `rsync` copies only what differs and is safe to repeat. `lint` reports a
step with no check (`no-check`); a `LintIgnore` with that reason says it is intended (see [Linting a
tool](linting.md#no-check)).

- **`Timeout`** bounds each check and each apply. When it runs out, the step's context ends,
  and the step fails with `timed out after 5m`: the run stops with exit code 1, as for any
  failed step, and `--resume` continues from that step. Ending the context stops a shell
  command or script with what it started (except processes the tool can't signal, such as
  what `sudo` runs, and ones that left its process tree), cancels a SQL statement on the
  server, closes an SSH session, which stops the command on OpenSSH servers, and stops an
  HTTP request. A Go step stops only if it watches its context. The checks a gate runs to
  show its plan get the timeout too.
- **`Attempts`** is how many times the step is tried in all. Before each attempt after the
  first, the run waits, `Wait` and then twice as long each time (up to an hour), and **runs
  the check again**. If it now says done, the failed apply made its change after all: the
  step counts as applied, and its apply isn't repeated. That is what makes retrying safe, so
  give a retried step a check that sees its whole effect. A check that fails is tried again
  too. Every error is retried, including one that won't go away, such as a missing secret, so
  keep `Attempts` small.
- The output shows each attempt that failed, and the attempt that ended it:

  ```text
  retrying    upload (attempt 1 failed: connection reset by peer; next in 10s)
  applied     upload (attempt 2)
  ```

  With `--output json`, step events carry `attempt`, and a `retrying` event carries `error`
  and `wait`. The audit log has a line for every attempt, and `runs show` lists them.
- Ctrl-C or SIGTERM during a wait stops the run at once, with the usual exit code (130 or
  143), and `--resume` tries the step again.
- `--dry-run` tries each check once, and never waits.
- `<tool> docs` lists each step's limits.
- A step of your own can return `engine.NoRetry(err)` for an error another attempt can't
  fix, or one that would repeat a change: the step isn't tried again.
- A manual step or a gate can't have limits, since a person answers them: `Limit` panics when
  the program builds one.
- An error can say how long to wait before the next attempt: an HTTP step's 429 Too Many
  Requests, or 503 with `Retry-After`, waits as long as the server says, in seconds or until
  a date, instead of `Wait`, at most an hour. A step of your own can return
  `engine.RetryAfter(err, d)`.

## Waiting for a job to finish

Many APIs answer "202 Accepted" and do the work in the background: a deployment, an export,
a new database. Give the step that waits `Poll` and `Within`: when its check says not done,
the run checks again every `Poll` until it says done, and fails if `Within` has passed. Such
a step never applies anything, so start the job in a step of its own:

```go
// exportSteps start a data export and wait for it to finish. The API
// answers the POST at once with the export's ID and does the work in the
// background, so a second step checks the export until it is done. Two
// steps, so that a rerun, or --resume after the wait ran out, finds the
// export started and only waits. exec sends the requests: nil for the real
// API, a fake in tests.
func exportSteps(name string, exec httpexec.Executor) ([]engine.Step, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	api := "https://data.example.com/v1/exports"
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DATA_TOKEN"}}
	exportURL := func(env *engine.Env, r *httpexec.Request) error {
		id, err := env.Output("start-export", "id")
		if err != nil {
			return err
		}
		r.URL = api + "/" + url.PathEscape(id)
		return nil
	}
	return []engine.Step{
		&httpexec.Step{
			StepName:     "start-export",
			CheckRequest: httpexec.Request{URL: api + "?name=" + url.QueryEscape(name), SecretHeaders: auth},
			Done: func(_ int, body []byte) (bool, error) {
				var found struct {
					Items []any `json:"items"`
				}
				err := json.Unmarshal(body, &found)
				return len(found.Items) > 0, err
			},
			CheckOutputs: []httpexec.Output{{Key: "id", JSON: "/items/0/id"}},
			ApplyRequest: httpexec.Request{Method: http.MethodPost, URL: api, SecretHeaders: auth, Body: body},
			Outputs:      []httpexec.Output{{Key: "id", JSON: "/id"}},
			Exec:         exec,
		},
		engine.Limit(&httpexec.Step{
			StepName:     "wait-export",
			CheckRequest: httpexec.Request{SecretHeaders: auth, Prepare: exportURL},
			Done: func(_ int, body []byte) (bool, error) {
				var export struct {
					State string `json:"state"`
				}
				if err := json.Unmarshal(body, &export); err != nil {
					return false, err
				}
				if export.State == "failed" {
					return false, engine.NoRetry(errors.New("the export failed"))
				}
				return export.State == "done", nil
			},
			Exec: exec,
		}, engine.Limits{
			Poll:     10 * time.Second, // check every 10s
			Within:   30 * time.Minute, // fail if it isn't done by then
			Attempts: 5,                // a check that fails is tried again
			Wait:     10 * time.Second,
		}),
	}, nil
}
```

- The run shows that it is waiting, and how it ended; with the limits above, a job done
  after two minutes reads:

  ```text
  applied     start-export
  waiting     wait-export (not done; checking every 10s for up to 30m)
  waited      wait-export (done after 2m10s, 14 checks)
  ```

  The audit log and `runs show` record the checks and how long the step waited; with
  `--output json`, the `waiting` event has `wait` and `within`, and `waited` has `checks` and
  `waited`.
- When `Within` passes, the step fails with `not done after 30m (181 checks)`. `--resume`
  doesn't start the export again, and waits again; so does a new run, whose check finds it.
- Waiting isn't an attempt. A check that fails, such as on a network blip or a 429, is an
  attempt: give the step `Attempts` too, as above, or the first failure ends the wait.
  `Attempts` counts failures in a row: after a check that answers, they start again from one,
  and so does `Wait`. A `Retry-After` or `Wait` pause never goes past `Within`.
- A check that sees the job failed should say so with an error, as `Done` above does;
  `engine.NoRetry` ends the wait at once instead of trying again.
- Ctrl-C or SIGTERM while waiting stops the run at once. `--dry-run` checks once and shows
  `would-wait`, without waiting; it doesn't count as a change.

## Parking a run for hours or days

`Poll` and `Within` keep the process alive while the run waits, and nobody leaves a terminal
open for 24 hours. A step that **parks** the run ends the process instead: the run records
what it waits for and when it is due, and exits with code 12. Anyone (another operator, a cron
line, CI) runs the same command with `--resume` later. Nothing runs by itself: the tool has no
scheduler, and only says what is due.

Three steps park a run:

- `engine.WaitFor("soak", 24*time.Hour)` is done a day after the run first reached it. A
  resume doesn't start the day again.
- `engine.WaitUntil("freeze-ends", t)` is done at the time `t`, such as one a parameter gave.
- `engine.Limit(step, engine.Limits{Poll: time.Hour, Within: 6 * time.Hour, Park: true})` is a
  step that waits for a job (see above) and parks instead of staying: when its check says not
  done, the run is parked until the next check is due, `Poll` later. A resume that comes before
  then does nothing; one that comes after checks again, and parks again, until the check says
  done or `Within` (counted from the first time the step waited) has passed. A resume that
  comes after `Within` checks once more first: a job that finished in the meantime goes on, and
  one that didn't fails with `not done after ...`, as a wait in the process does.

Parking is only for a step that asks for it: a `Poll` without `Park` waits in the process as
before.

```text
$ mytool db replica cutover --target prod-eu
applied     lower-ttl
parked      soak (until Tue 2026-03-03 09:00 UTC)
Error: db replica cutover is parked at step "soak" until Tue 2026-03-03 09:00 UTC: run the same command with --resume once it is due
$ echo $?
12
```

- **A resume that comes too early writes nothing** to the history: it says so and exits 12, so a cron line that looks
  every five minutes leaves no trail. The history has who parked the run and the resume that found it due.
- **Exit 12 is not a failure.** The same code, with the same words, comes from a `--resume`
  before the run is due ("nothing to do yet"), so a cron line can treat 12 as fine and anything
  else as a problem. The JSON events have a `parked` step result with `due`, and the `end` event's
  result is `parked`.
- **A resume is a start**, held to what any start is held to, so a cron line sees those codes
  and not only 12: the target's maintenance window (7: a resume outside it stays parked, and
  `--outside-window` with `--reason` is for whoever may use it), `require_reason` (2: the cron line
  needs `--reason`), the target's `rules` (9), and the check that the tool's steps didn't change
  since the run began (2: a release between the park and the resume needs `--allow-changed`, or
  a new run).
- **A run that carries out an approved plan** (`apply`) that parked may resume after the plan's
  expiry (`plan_expires_after`, 24 hours by default): the plan was approved and the run
  started in time, and the plan's dry run showed the park (`would-park`). The audit log and
  `runs show` say the resume came past the plan's expiry. Any other unfinished apply keeps the expiry.
- **A new run over a parked one is refused** (exit 4) and says when the parked one is due.
  It replaces nothing. Three ways out: `--resume` continues it, `--abandon` ends it (the
  history names who did, with `--reason` as usual, and nothing else changes), and `--revert RUN`
  ends the park (the parked run's lines say it was by the revert) and undoes what it changed. The park ends
  when the revert goes on, after the target's confirmation gate if it has one: a revert that is declined leaves the
  run parked and resumable.
- **Credentials end with the process.** A parked run holds none: [credentials made for the
  run](secrets.md#credentials-made-for-a-run) are revoked when it parks, and a resume makes new ones.
- **Clocks.** The due time is recorded in UTC, and a resume compares it with its own clock,
  also when the state is in a shared store. A machine whose clock is ahead resumes a little
  early, one that is behind finds it "still parked" a little late. Neither loses the run.
- **`runs` and `runs show`** say a run is `parked at STEP until TIME`, who parked it and who resumed it, and `runs
  --result parked` lists them. `rot` doesn't count a parked run as rotted until it is overdue: one nobody resumed after it was
  due is listed as `parked-overdue` ("parked on prod at step soak, due Tue 09:00 UTC, not resumed"), which is the cron line that
  never ran. `rehearse` stops at the park, leaves the run parked, and reports the action as skipped, neither passed nor
  broken. A target's webhook hears `parked at STEP until TIME` as the end of the run.
- **A cron line that fires after the run finished** does no harm: a `--resume` of a finished run
  reports each step as `resumed`, runs nothing again, and exits 0. After `--abandon` it exits 2 ("the
  run was abandoned"), and with no run at all, 2 ("no previous run to resume"). Remove the cron line when the
  action is done.
- `--dry-run` shows `would-park (until ...)` and changes nothing; Ctrl-C or SIGTERM while the
  run is being parked stops it as it stops any run, and a resume checks the step again.

### One cron line for every parked run

`runs due` lists the parked runs and when each is due, overdue first. `runs resume-due` goes on with the ones that are due,
across actions and targets, so a team writes one line, once, and nothing per run:

```sh
# every 5 minutes: go on with every parked run that is due
*/5 * * * *  mytool runs resume-due --reason "CHG-1234 scheduled cut-over"
```

Each run is resumed as its action's `--resume` would, with the values it recorded, held to the target's rules, window and reason and to the
check that the process didn't change, and the history names who resumed it: the user the cron line runs as. Runs not yet due are left
alone and write nothing. Only parked runs are resumed: a run that stopped for another reason waits for a person to decide. The runs go one
at a time, oldest due first, without a terminal, so a step that needs a person stops that run. A line says how each ended:

```text
resumed            db replica cutover on prod-eu (run 1a2b3c4d)
parked again       db replica backfill on prod-eu (run 5e6f7a8b): parked again until 2026-03-03 11:00:00 UTC
waiting for window db replica cutover on prod-us (run 9c0d1e2f): target prod-us is outside its maintenance window (...); the next one opens ...
3 due: 1 resumed, 1 parked again, 1 waiting for the window
```

- **The exit code is 0 when nothing needs a person:** nothing due, runs resumed or parked again, a run **waiting for the window** (a closed
  window leaves it parked; `rot` lists one that stays overdue, and `--outside-window` is for a person, never given by the cron line), a run
  **being resumed elsewhere** (another process, or a cron line on another machine sharing the state, holds its lock: the lock decides), and
  one **no longer parked** (finished, abandoned or ended since it was listed). Otherwise it is the code of the problem: 9, 8 or 2 for a **refused** run
  (the rules, a plan, a missing reason, a changed process: the line has the words), 3 for one that **needs a person**, 1 for one that
  **failed**, and 10 when the problems are of different kinds.
- **A signal stops the whole command.** SIGINT, SIGTERM or SIGHUP (a CI cancel, `systemctl stop`) stops the run in hand as it stops any run, starts no other,
  says how many due runs were left for the next call, and exits with the signal's code (130, 143 or 129).
- **A parked run whose state can't be read** (damaged or gone) is listed by `runs due` with `could not read: why`, and `resume-due` reports it as
  not resumed (exit 2), so one cron line doesn't say all is well while a run is overdue.
- **`--reason` is given to every resume** that it makes, for the targets that require one; there is no default, and a run on such a target
  without it is refused with the usual words.
- **Not resumed, and left parked, with the words:** a run whose target is no longer in the targets file or whose action is gone; one whose
  target values changed since it parked (the line says which: `host: was db1, now db2`); the **apply of a plan** (the plan file isn't recorded:
  `mytool apply FILE --resume`); and a **rehearsal**, which `rehearse` owns.
- `--output json` writes a line for each run (`run_id`, `action`, `target`, `outcome`, `exit_code`, `due`, `until`, `error`) and a summary line.
