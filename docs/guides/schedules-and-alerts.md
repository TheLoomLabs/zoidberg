# Running from a schedule or an alert

"Can it run every night?" and "Can it run when an alert fires?" have the same answer: yes, when
something starts it. A tool built with zoidberg has no scheduler and no listener, and no server
to keep running. A cron line, a CI job or a small receiver of your own starts it, and then the run
is the run a person would make: the same target, windows, rules, lock, history and exit code. This page
is what to pass, what to expect, and how to hand an alert's fields to a command safely.
[Running from CI, cron and bots](ci-cron-and-bots.md) has the exit codes and the checks to schedule.

## What a run nobody watches needs

Take a target that is made for it: it says why the run is made and under which ticket. The file is the tool's targets file, kept in the
repository and saved where the tool looks (`~/.config/<tool>/targets.json`); a job on a machine that doesn't have it names it with `--config`.
The `production` field is what lets `rehearse` tell staging from production: see [rehearsing](ci-cron-and-bots.md#rehearsing-on-staging).

```json
{
  "default": "staging",
  "targets": {
    "staging": {},
    "prod": {"production": true, "require_reason": true, "require_change": true, "change_pattern": "CHG-[0-9]{4}"}
  }
}
```

Without them the run is refused, with exit code 2, before anything changes:

```console
$ ./demo --target prod notes site publish </dev/null; echo "exit $?"
Error: target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
exit 2
```

With them, it runs with no terminal and says how it went. This is the text of the run; with
`--output json` the same run writes its events to stdout, as the [CI guide](ci-cron-and-bots.md) shows:

```console
$ DEMO_PUBLISH_OK=1 ./demo --target prod notes site publish --reason "nightly publish" --change CHG-1234 </dev/null; echo "exit $?"
on target prod
applied     create-dir
applied     write-page
applied     publish
exit 0
```

What to pass, and what it does when nobody is there:

- **`--target`**, as for a person: the target decides the values, the secrets, the window and the rules.
  Don't leave it to the target a job's environment happens to default to.
- **`--reason`, and `--change` when the target requires one** (`require_change`): a schedule has no ticket of its
  own, so give it the standing ticket for the work, or make the action a [standard change](safe-production-changes.md#standard-changes)
  of a target that needs a plan. The audit log records them with the user the job runs as.
- **No terminal.** Stdin that isn't a terminal already means nobody can answer, and `--non-interactive` (a flag of the action, after its name) says so
  for a job that has one. A manual step, or a gate that wasn't passed with `--yes`, stops the run with exit
  code 3. A gate is a question for a person, so pass `--yes` only from a job that is meant to go past it. A manual step
  can't be answered by `--yes`: give it a `Done` that checks the work, or leave the action to a person.
- **The maintenance window is the blackout calendar.** A job may fire every night; the target's
  `windows` decide whether it may change anything then. Outside the window the run is refused with exit code 7
  (`Error: target prod is outside its maintenance window (sat,sun 02:00-04:00 UTC); the next one opens …`),
  and nothing ran. Don't add `--outside-window` to a schedule: it would remove the calendar, and it needs
  `--reason` and is recorded each time.
  Treat 7 as "not now" in the job, 4 and 12 as the next two points say, and any other non-zero code (1, 2, 3, 9) as a failure to look at:
  [Exit codes](../reference/exit-codes.md) lists them all.
  A dry run and `check` are allowed at any time.
- **The user the job runs as** is who the history names, and the target's `rules` apply to them (exit code 9 when they
  may not run it). Give the job a user of its own, and let `rules.run` name it.
- **A run that is still going** holds the lock of its action and values, so a firing with the same values exits 4 instead of
  starting a second run (one with other values runs beside it). Treat 4 as "try later"; don't pile up retries.
- **A run that parked**, waiting for a time, exits 12, which is fine, and `runs resume-due` continues it: see
  [one cron line for every parked run](timeouts-and-retries.md#one-cron-line-for-every-parked-run).

### Where the lock and the history live

By default each machine keeps its own state, lock and history. That is wrong for a job that runs on
a CI runner, a container or a Kubernetes pod, where the next run starts with nothing: it can't `--resume`
what an earlier firing left, `runs` shows only this firing, and two firings on two runners don't see each other's lock.
Give the job the team's shared store, or a state directory that survives:
see [sharing state between machines](teams.md#sharing-state-between-machines).

## From a schedule

A cron line runs the tool the way the person would, with a reason and a ticket. Cron's environment is nearly
empty: give the line the variables the target's `env:` secret references read (`VAR=value` before the command), or use a reference that doesn't need one,
and name the targets file with `--config`.

```sh
# m h dom mon dow
0 3 * * *  /usr/local/bin/ops --config /etc/ops/targets.json --target prod notes site publish --reason "nightly publish" --change CHG-1234
```

A systemd timer is the same command in a service, started by a timer. Save the two units below as `/etc/systemd/system/ops-nightly.service`
and `/etc/systemd/system/ops-nightly.timer`, and start the timer with `systemctl enable --now ops-nightly.timer`. `Type=oneshot` makes the
service wait for the run, so the exit code is the unit's result. A window that is closed (7), a run still going (4) or a parked one (12)
would then show as a failure, unless the unit says they are fine, as `SuccessExitStatus` does. `/etc/ops/env` holds `KEY=value` lines, one a line,
with no `export`.

```ini
# /etc/systemd/system/ops-nightly.service
[Service]
Type=oneshot
User=ops
EnvironmentFile=/etc/ops/env
SuccessExitStatus=4 7 12
ExecStart=/usr/local/bin/ops --config /etc/ops/targets.json --target prod notes site publish --reason "nightly publish" --change CHG-1234
```

```ini
# /etc/systemd/system/ops-nightly.timer
[Timer]
OnCalendar=*-*-* 03:00:00
Persistent=true
[Install]
WantedBy=timers.target
```

- **Kubernetes:** a `CronJob` whose container's `command` is the same argv, one string per argument, and
  `concurrencyPolicy: Forbid` so a second pod doesn't start while one runs (with the shared store the lock would refuse it with 4 anyway). A pod has no
  local state that outlives it: use the shared store.
- **GitHub Actions:** `on: schedule: - cron: "0 3 * * *"` runs the workflow's steps on the default branch, in UTC, with a runner
  that starts empty: the shared store again. GitHub can start a scheduled run late when it is busy, and turns `schedule:` off after 60 days without
  activity in a public repository. Pass the secrets as `env:` of the step.

What to schedule, besides a change: `check --target prod` for [drift](ci-cron-and-bots.md#checking-for-drift), `rehearse` on staging,
and `runs resume-due` for parked runs. Each exits with the code that says what to do.

## From an alert

zoidberg has no listener, so an alert can't call it directly. Something has to start the command: a pipeline
that the alert triggers, or a small receiver the team runs. Alertmanager and PagerDuty each send their own JSON, so
between them and a CI service (GitHub's `repository_dispatch` API, a GitLab or Jenkins trigger) there is a step that turns one into the
other, with the CI service's token. That step and its authentication are the team's: zoidberg ships none, and
anyone who can reach the receiver can start what it starts.

What matters is the last step, the command, and how the alert's fields get into it. **An alert's fields are not yours.** A label
or an annotation can be set by whoever can write a metric or a rule, so treat each as input from a stranger:

1. **One argument, one field.** Pass each as the value of a flag, in argv: `--name "$SERVICE"`. Never build the
   command line as a string, and never `sh -c "… $SERVICE"`: the field would be parsed as shell.
2. **Let the parameter refuse.** The action's parameter decides what it accepts, with `Choices` (the only values allowed) or
   `Validate`; see [parameters](parameters-and-data.md). A refusal is exit code 2 and starts no run:

   ```console
   $ ./guide site release deploy --version '1.5.0; rm -rf /' --yes </dev/null; echo "exit $?"
   Error: --version: "1.5.0; rm -rf /": use digits and dots, such as 1.4.0
   exit 2
   ```
3. **The alert never picks the action, the target or a flag.** Write them in the job; take only values from the alert,
   and only for parameters that can't hurt.
4. **The reason names the alert.** `--reason "alert $ALERT_ID"` puts it in the audit log, the webhook and
   `runs`, so the change record says who and what started the run. A target that requires a plan, or a second person to
   confirm, still does, so an alert can start the work a person must approve.

A GitHub Actions workflow started by `repository_dispatch` does this. (`service restart` is an invented action of your tool, with a `name` parameter that has `Choices`. `go build -o ops .` builds a tool made with `zoidberg init`, and `targets.json` is its targets file, kept in the repository. The transcripts on this page are of the example tools: `go build -o demo ./examples/demo` and `go build -o guide ./examples/guide` build them.) The `concurrency` line makes GitHub run one dispatch at a time, which the lock can't do without the shared store, as two runners don't see each other's. GitHub keeps one run going and one waiting per group, and drops an older waiting run when a newer one comes: a burst of alerts can lose a dispatch. If no alert may be lost, leave `concurrency` out and use the shared store: the lock then refuses a second run with the same values (exit 4) and its job fails where a person can see it, instead of being dropped. The payload comes in through `env:` and not into the `run:` text,
since `${{ … }}` is pasted into the script before the shell reads it, and a field with a quote in it would be code:

```yaml
name: respond-to-alert
on:
  repository_dispatch:
    types: [alert]
jobs:
  respond:
    runs-on: ubuntu-latest
    concurrency: {group: ops-prod}
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - run: go build -o ops .
      - name: Run the action
        env:
          SERVICE: ${{ github.event.client_payload.service }}
          ALERT_ID: ${{ github.event.client_payload.alert_id }}
        run: ./ops --config targets.json --target prod service restart --name "$SERVICE" --reason "alert $ALERT_ID" --change CHG-1234 --output json
```

A receiver of your own does the same with its language's argv call (`exec.Command("ops", "--target", "prod", …)` in Go, a list and
never `shell=True` in Python), starts the tool in the background, and answers the alert tool at once, since a run takes as long as it takes.

For the workflow above, the relay sends GitHub's [repository dispatch](https://docs.github.com/en/rest/repos/repos#create-a-repository-dispatch-event) request, whose `event_type` is the
workflow's `types` and whose `client_payload` is what the workflow reads as `github.event.client_payload` (the token is the relay's own, kept in its secrets, with
the permission to write to the repository):

```sh
curl -sS -X POST -H "Authorization: Bearer $GITHUB_TOKEN" -H "Accept: application/vnd.github+json" \
  https://api.github.com/repos/OWNER/REPO/dispatches \
  -d '{"event_type": "alert", "client_payload": {"service": "web", "alert_id": "4711"}}'
```

### What a person sees

A target with `"webhook": "env:OPS_WEBHOOK"` (a reference, since the URL is a secret) has a webhook that hears of every run it starts and ends (a webhook that can't be reached, or whose `env:` variable the job doesn't have (pass it as `env:` of the step, as the workflow passes the payload), only warns
on stderr and the run goes on, so the job's log is where a missing message shows), with the reason and the ticket, so the channel that people watch says what
the alert started and how it ended:

```json
{"v":1,"event":"start","text":"demo: notes site publish on prod: started by you (change CHG-1234): alert 4711","tool":"demo","action":"notes site publish","target":"prod","reason":"alert 4711","change":"CHG-1234","user":"you","time":"2026-12-11T17:28:32Z"}
{"v":1,"event":"end","text":"demo: notes site publish on prod: ok (change CHG-1234): alert 4711","tool":"demo","action":"notes site publish","target":"prod","reason":"alert 4711","change":"CHG-1234","user":"you","result":"ok","time":"2026-12-11T17:28:32Z"}
```

A job that wants the events itself uses `--output json`: one event a line on stdout, the last one an `end` with the exit code (see
[JSON events](../reference/json-events.md)). A run that failed is continued with `--resume` by the same job or a person, with the same
values, and `runs show` has its steps.

### What isn't covered

- A listener: there is none. A receiver and its authentication, TLS and rate limit are the team's.
- Deciding whether an alert is real, or mapping one to the right action: that is the receiver's job.
- **Repeats.** An alert tool sends a firing alert again: Alertmanager every `repeat_interval` (4 hours unless set), PagerDuty on each
  update of an incident. The lock refuses a repeat while the first run is going, but one that comes after it has finished is a new
  run: a step with a `Done` is skipped once it is done, and a step without one runs again, so a `service restart` restarts the service
  again. Have the receiver or the pipeline drop repeats by the alert's ID or fingerprint, or give the steps a check of what they would change.
- Alertmanager's or PagerDuty's own configuration.

## A chat bot

A bot is the same pattern with a person's command as the alert: it receives `/ops deploy 1.5.0`, checks who sent it
against its own list, and runs the tool with the version as one argument and the sender in the reason. It
reads the result from `--output json`, the `end` event's `result` and `exit_code`, and answers in the channel. A bot's user is the one the history names, so
give it a user of its own and `rules` that name only what it may do, and let a target's `confirm` rules hand the dangerous steps to a person.
