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
