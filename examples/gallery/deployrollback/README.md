# deployrollback: put the version before a bad deploy back, and check that it worked

`deployrollback service deploy rollback` is the runbook for the moment a deploy went wrong: it reads
which version a service runs and how often its requests fail, and shows you both before it asks anything.
Then it asks you to confirm, changes the version to the last one that worked, waits until the error rate
is under a limit (at most ten minutes by default), and ends with the status post and the follow-up, which a
person does.

```sh
deployrollback --target staging service deploy rollback --bad-version v42 --good-version v41 --dry-run
deployrollback --target prod service deploy rollback --bad-version v42 --good-version v41
```

The diagram and the steps are in [DOCS.md](DOCS.md); the targets are in [targets.json](targets.json)
(`.invalid` names, the token is a reference). `--bad-version` is the release that is failing, and
`--good-version` the one before it, from your deploy log or the alert.

**Why a bad deploy.** It is the most common incident, and the one where a rollback is the right first move:
the cause can wait until the failures stop. The other common first move, turning the feature flag of the
new release off, is the same four steps with a different change: the flag's API in place of the version's, and
the flag's state as what `roll-back` reads back. This example does the rollback, and one change is enough
to copy from.

To start this from an alert, see [From an alert](../../../docs/guides/schedules-and-alerts.md#from-an-alert):
the alert's service and versions become the flags above.

## The platform is a shape, not a vendor

The deploy platform is a REST API of one common shape, written at the top of
`service_deploy_rollback_action.go`:

```
GET {api}/services/{service}          ->  {"version": "v42"}
GET {api}/services/{service}/health   ->  {"error_rate": 0.083}      (between 0 and 1)
PUT {api}/services/{service}/version  <-  {"version": "v41"}
```

with `Authorization: Bearer <token>`, the token a secret reference such as `env:DEPLOY_TOKEN`, never the
token: the check refuses a value that isn't a reference, and the run never prints it. Yours will differ:
change `state`, `health` and `versionStep`, and the tests follow, because their fake platform is a few lines.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `diagnose` | (only reads, before any question) the service runs `--bad-version` or `--good-version`, and the run shows which, and its error rate; a third version, a health with no `error_rate`, a rate outside 0 to 1, or an answer that is not 200 fails the run here, and nothing is changed | why it fails: only that it does; and whether the platform's recent window is long enough to mean anything |
| `confirm-rollback` | a person says yes (asked on every run) | |
| `roll-back` | the service runs `--good-version`; the step reads the version again after the change, and a platform that answers ok and changes nothing fails the step | what the version change did to anything but the version: a migration that ran with `--bad-version` stays |
| `wait-for-recovery` | the service runs `--good-version` and its error rate is under `--max-error-percent` (strictly: exactly at the limit is not under it), looked at every 15 seconds for at most `--within` minutes; while it waits it says what it sees | errors the platform's health doesn't count: a failure the load balancer hides, a queue that is filling instead |
| `post-status-and-open-follow-up` | never: a person is asked on every run | whether you did it |

A rerun of a finished rollback changes nothing: the diagnosis shows the service on `--good-version`, the
change and the wait find their work done, and only the question and the person's step are asked again.

## What the person deciding sees

The reading is printed to the person running the process, before the question: `checkout runs v42 (the bad
version), and 8.3% of its requests fail; the limit is 1%.` The rate is shown to two decimals (0.99% is under a limit of 1%, 1.04% is not). The question itself is written when the steps are
built, before anything is read, so it names the service, the two versions and the limit, and **not the
measured rate**. That is a limit of what zoidberg can do today (a confirmation shows a fixed text, not a
value a step read): the number is on the screen of the person running it, not in the question or the
record of the confirmation. Prod has no second person for that reason too: the one on call decides with the
number in front of them, and an incident can't wait for someone else to find it. A team that needs a
second person adds a confirm rule, as in [offboard](../offboard/README.md#the-second-person), and then the
other person sees only the fixed text.

## Undo

`--revert` puts `--bad-version` on again (`put-bad-version-back`), for a rollback made by mistake and caught
early. It restores the version and nothing else: data the bad release changed stays changed, and the
status post and follow-up are not taken back (`not-undone`, exit code 1), because no API can.

## What you need

- A token for the deploy platform that can read a service's version and health and set its version, as a reference.
- A platform whose health gives an error rate for a recent window, and whose version change takes effect
  without a person. If yours deploys through a pipeline, `roll-back` reads the change back straight after the
  trigger, so make that read the version the trigger asked for (the pipeline's requested or desired
  version), and let `wait-for-recovery` read the version that runs: its wait covers the pipeline's time, so
  set `--within` long enough for a deploy. A read-back of the running version would fail `roll-back` while the
  rollback is under way, and a retry would trigger the pipeline twice.

## Copy it into your tool

1. Copy `service_deploy_rollback_action.go` and `service_deploy_rollback_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new service deploy rollback`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file (`~/.config/<tool>/targets.json` by default, `$XDG_CONFIG_HOME/<tool>/targets.json` if that is set, or the file `--config` names; see [the targets file](../../../docs/reference/targets-file.md)), with your platform's address, service and
   token reference, and keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

The tests run the action's own steps against a simulated platform, so they keep working after you change it,
and they fail if a step's check or apply is made to do nothing, or if a platform that says ok and does
nothing is believed.

## What is not proved

Everything ran against fakes: no real deploy platform, and none whose health window, rounding and
delay behave as yours do. The wait is tested with a platform whose window still shows the old failures for
a few readings, and with a clock of milliseconds in place of minutes. A feature flag in place of the version
is not built. Nothing here pages anyone or reads an alert.
