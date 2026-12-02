# Working in a team

## Who may change what

A target can say who may change things on it, with `rules`:

```json
{"targets": {"prod": {"rules": {
  "run": [
    {"actions": ["postgres role"], "users": ["alice"], "groups": ["dba"]},
    {"groups": ["ops"]}
  ],
  "approve": {"groups": ["leads"]},
  "override_window": {"users": ["alice"]}
}}}}
```

- **`run`** lists who may run actions. A grant has `users` and `groups` (the operating system's
  names; a person in a listed group counts) and, to limit it to some actions, `actions`: each is
  a command path such as `postgres role`, which covers `postgres role create` and every other
  action below it, whole words only (`postgres roles` is not under `postgres role`). A grant
  with no `actions` covers every action. Without `run` anyone may run; with it, only what a
  grant allows is allowed. It covers a run, `--resume`, `apply`, `--revert` and the undo of
  `--undo-on-failure`, all of which change the target, and it is checked before any step.
- **`approve`** is who may `plan approve` a plan of the target, other than the person who made
  it. `apply` checks it again: a plan whose approver isn't in `approve` now is refused (exit code 9).
- **`override_window`** is who may run outside the target's maintenance window with
  `--outside-window`. Without it anyone may. It matters only when the window is closed.

Reading stays open to everyone: a dry run, `--plan`, `plan show`, `check`, `runs`, `docs` and
`config show` change nothing, and `config show` lists the rules. A target without `rules` lets anyone run and override; anyone but the planner may approve.

A refused person gets exit code 9, and the message names the rule and the user:

```text
$ tool --target prod postgres role create
Error: rules.run of target prod doesn't let carol run postgres role create: it allows user alice and group dba; group ops
exit 9
```

The refusal is written to the action's audit log first, with no run, lock or state: who tried
what, which rule stopped them and why, as a line with `"run":"refused"`. `runs` lists it with the
result `refused`. A refused `plan approve` is recorded in the audit log of the plan's action, in the
target's directory. The target's webhook isn't sent, as for any run that doesn't start.

The file is checked when it is read. A rule that can't mean what it says is an error, with exit
code 2: an empty `run` list (nobody could run anything), a grant or `approve` with no user or
group, a name with a `*`, a comma or surrounding spaces, an unknown member, or an action no action
starts with (a typo would otherwise grant nothing, quietly). A user or group the machine doesn't
know is a **warning**, not an error, because a targets file is often shared by machines with
different people: `config show` prints it, and so does a refusal. A typo in a name then shows up
where it locks someone out.

Rules apply to a run against a target, as `require_plan`, `require_reason` and `windows` do. A run
without `--target` (and with no default target) isn't covered by any target's rules, whatever flags
or environment variables it is given instead, such as a connection string in `PGOPS_DSN`. So give
operators targets, not raw connection strings, and keep the production credentials behind the
target's secret references (a [Vault](secrets.md#secrets-in-vault) path whose policy only the right people
can read), so that the rules and the credentials say the same thing.

**What this is, and isn't.** The names come from the operating system and the targets file is a
file on the machine, so this is a guard rail and an audit on machines the team trusts, like
approved plans: it stops mistakes and leaves a record of who tried. It isn't access control.
`runs clean` isn't held to the rules and removes audit logs, the refusals in them included. Anyone who can edit the targets file, or run the tool as another user, or run the steps' commands
themselves, is not stopped.

**Linux builds without cgo.** Names and groups are read with Go's `os/user`. A tool built with
`CGO_ENABLED=0` on Linux reads only `/etc/passwd` and `/etc/group`, so:

- Groups that come from a directory service (LDAP, SSSD) aren't seen: a grant by group refuses
  those people, and `approve` and `override_window` too.
- When the user's uid isn't in `/etc/passwd`, the name falls back to `$USER`, which anyone can set,
  so on such a machine the name is whatever the person says it is.

macOS is not affected: Go reads its accounts and groups without cgo. The release setup that
`zoidberg init` writes (`.goreleaser.yaml`) builds the tool for Linux and macOS with
`CGO_ENABLED=0`, so a Linux release has these limits. A team whose Linux users come from a directory
service should either grant by user name (a name in `users` needs no group lookup), or build the
Linux tool with cgo: remove `CGO_ENABLED=0` from the Linux build, build each architecture on a
machine of its own, and expect the binary to depend on that machine's C library. Either way the
name is the operating system's word, and the check a guard rail. Real access control is the systems' own credentials: the database's
roles, the cloud's policies, and a [Vault](secrets.md#secrets-in-vault) policy per path, which decide what
a person can actually reach.

## Asking before you try

`<tool> rules explain` says what the rules and settings of a target say, without running anything:

```text
$ tool --target prod rules explain postgres role create
postgres role create on target prod, for carol (groups ops)
who may run it: user alice and group dba; group ops
  ok       run              rules.run of target prod lets carol run postgres role create: it allows user alice and group dba; group ops
  needs    window           target prod is outside its maintenance window (mon-fri 22:00-05:00 Europe/Berlin); the next one opens Mon 2026-03-02 22:00 CET; to run now anyway, give --outside-window and --reason
  ok       override_window  anyone may run outside the window, giving --outside-window and --reason
  needs    reason           target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"
verdict: may run it now, giving --outside-window and --reason
```

The words are the refusals' own. A run and its explanation are made by the same code, which lists what keeps a run from
starting in the order a run meets it: the explanation lists every stop, where a run tells you the first. Each line says
`ok`, `needs` (something you can add: `--reason`, or `--outside-window` and `--reason` where you may), `stops` (you may
not, or it needs another person: a plan) or `note` (something to know that doesn't decide, such as who may approve a plan and the
steps that `rules.confirm` hands to someone else, and to whom). The verdict is the rules': a run may still stop for a missing
value, a lock another run holds, the state of a plan or a store that doesn't answer; a resume and a revert are held to the same
rules, and an `apply` to the `approve` line instead of `require_plan`.

- **The action** is a command path, or a system or resource for all the actions under it; with none, every action, a line each,
  so a change to a targets file can be read as a table in a pull request.
- **The target** is `--target`, or the file's default. `--targets 'prod-*,staging'` takes the names and patterns a fleet run
  does (`'*'` is all of them), including the targets an inventory lists; targets whose answers are the same are one line, so an
  inventory of hundreds isn't hundreds of lines (`--output json` names them all).
- **Another person:** `--user bob` asks as bob, with the groups this machine finds for them. A user the machine doesn't know is
  said plainly: a rule that names the user is decided, one that names only groups is **can't tell**, never a guess, and
  `--groups dba,ops` says what groups they are in (only with `--user`).
- **A script** can ask: the exit code is 0 whenever it answers. With `--exit-code`, for one action on one target it is the code a
  run would give at its first stop: 9 not allowed, 8 a plan is needed, 7 the window is closed, 2 a reason is needed; for more
  than one, 9 when any is stopped by who is asking, then 6 when any can't be told, else 0.
- `--output json` is one JSON object per answer, with the checks, the verdict and the exit code.

`rules` is a command of its own, so a system can't be called `rules`.

## Sharing state between machines

By default each machine keeps its own state, locks and history (`--state-dir`). A team that runs
the same tool from several machines can keep them in one S3 bucket instead (AWS S3, or a
server that speaks its API, such as MinIO or Cloudflare R2). Then, across machines:

- the lock is shared: two people can't run the same action against the same target at once;
- `runs`, `runs show`, `runs report` and the change records show everyone's runs, and a run
  that someone started can be continued with `--resume` by someone else, recorded as theirs;
- an approved plan is applied once whichever machine applies it, and `--revert` sees a later run
  from any machine that changed what it would undo.

### Turn it on

The store is opt-in, so that tools that don't use it don't carry the AWS SDK: add
`import _ "github.com/TheLoomLabs/zoidberg/s3store"` to the tool's main package, for its effect only.

The team's targets file says where the bucket is. It is shared with the team already, so keep
it in the repository; it holds no credential.

```json
{
  "state": {
    "s3": {
      "bucket": "acme-ops-state",
      "prefix": "pgops",
      "region": "eu-west-1"
    }
  },
  "targets": {"prod": {"require_reason": true}}
}
```

The settings are listed in [The targets file](../reference/targets-file.md#the-s3-state): `bucket` (required),
`prefix`, `region`, `endpoint` and `path_style`.

Credentials come from the AWS SDK's own chain on each machine: `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` in the environment, a profile (`AWS_PROFILE`), SSO, or an instance or
task role. They can't be in the targets file, and a setting that isn't one of those is refused.
`--state-dir`, when given, means a directory again, whatever the file says, and the tool warns
on stderr that it is not using the team's history; without a `state` section nothing changes. A tool built without the store that finds `state.s3` in its file says so
and doesn't run, rather than keep a separate history without telling anyone. A targets file that
can't be read at all stops `runs`, `runs clean`, `runs report`, `check` and the actions for the
same reason.

### The bucket

Make it private, with Block Public Access on and default encryption (SSE-S3, or SSE-KMS with a
key your team's role may use). Give the team's role a policy for the prefix and nothing else:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
      "Resource": "arn:aws:s3:::acme-ops-state/pgops/*"
    },
    {
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::acme-ops-state",
      "Condition": {"StringLike": {"s3:prefix": ["pgops/*", "pgops"]}}
    }
  ]
}
```

The tool checks, when it first needs the store, that it can list the prefix, which needs `s3:ListBucket`. The
locks use conditional writes (`If-None-Match` and `If-Match` on a `PutObject`, and `If-Match` on
a `DeleteObject`), which need no permission beyond these.

**What is stored there**, under `<prefix>/<system>/<resource>/<action>/[target-<name>/…]/`:

- `lock`: who holds the lock (their login name and host name, from the machine they run on),
  since when, and a counter the holder bumps as it renews.
- `state.json`: a line naming the lease that wrote it, then the run's state, which is what
  `--resume` continues. **It holds the saved outputs of the steps that have run**, unredacted,
  exactly as the local `state.json` does, until the run finishes (a finished run's outputs are
  removed). A step that passes a value to a later step with an output puts that value in the
  bucket. Keep secrets out of [outputs](parameters-and-data.md#passing-data-between-steps), and keep the bucket
  private and encrypted: whoever can read the prefix can read them.
- `audit/yyyy/mm/dd/…jsonl`: the audit lines, one object for each time a run was started,
  resumed, or refused. The lines are the redacted text the local audit log holds, nothing more:
  secret references, never the values, and an error with a secret's text in it is cut as it is
  locally.

Nothing is copied from a machine's local history, and nothing writes to it while the store is
on. The runs already in a state directory stay where they are; `--state-dir` shows them. Finish
what is running before you switch, so nothing is half done in a place the team can't see.

### How the lock works, and what it doesn't promise

The lock is a lease on the `lock` object, made with a conditional write that only one of any
number of runs can win. Its holder renews it every 30 seconds. With the defaults:

- A holder that has not **renewed for a minute stops**: its run ends with exit code 4 and
  "the lock was lost", the step in progress is cancelled, no state it writes after that lands (its
  audit lines still do, so the history says what it was doing), and `--undo-on-failure` does not run. `--resume` continues the run.
- Another run may **take the lock over** only when it is more than **two and a half minutes**
  old, by the bucket server's own clock (not the clocks of the machines, which may be wrong
  by any amount). So a holder has stopped at least a minute and a half before anyone else
  starts.
- A holder that was only slow, or whose laptop slept, and wakes up after another run took the
  lock, finds that its writes are refused: the state is written only on the version the holder
  last saw, and whoever takes a lock writes the state again under its own name first. A laptop
  that sleeps for more than the minute ends its run, as a holder that lost its network does.

**When the store stops answering**, a run ends a few seconds after it has to: the lock is lost
after a minute without a renewal, as above; the history lines still to be written, and the release of the lock, then
share three seconds, not a minute each, and the tool says on stderr which lines couldn't be
written (`runs` then lists the run as `unfinished`, or `failed` without its end); Ctrl-C ends
the tool within about three seconds whatever the store does, writing what it can in that time.
That holds for a tool that gets the signal: one started with SIGINT ignored, as a shell does
for a background job (`tool &`) and `nohup` does for hangups, ignores Ctrl-C and ends as it
would without it. A store that
accepts the connection and never answers is said at the first request: "the store didn't answer
within 30s".

**What is not promised.** A step that doesn't watch its context (a Go step written without
one) goes on running after its run has been told to stop, until it returns; the shell, HTTP
and SQL steps stop. A process a step started that outlives it keeps running. The one-minute
margin is measured by the holder's own clocks, so a holder that is frozen without its clocks
(some virtual machine pauses) learns it has lost the lock when it is running again, not
before, and the state write that follows is refused. Servers other than AWS differ in how they
treat conditional writes: this tool was tested against versitygw, which answers them as AWS
documents; AWS itself, Cloudflare R2 and MinIO have not been tried. If one of them ignored
`If-Match` on a delete, a lock that was let go would wait out the lease instead of freeing
at once; if one ignored it on a write, the lock would not hold. Try your own server with two
machines before you rely on it.

### Breaking a lock

A run that crashed leaves its lock until the lease runs out (two and a half minutes), and
that is usually all there is to do. When you know the holder is gone and can't wait,
`--unlock` on the action breaks the lock now: give the action's command with the same target
and values, and `--unlock --reason "CHG-1240 the deploy host was rebuilt"`. It says
`unlocked <action> on <target>: it was held by <who>, since <time>`.

It needs `--reason`, starts no run, is checked by the target's `rules` as a run of that action
is (see [Who may change what](#who-may-change-what)), and is written to the history as a run
of its own with the result `unlocked`, so `runs` shows who broke whose lock and why. The
holder, if it wasn't dead, is cut off at once: its next write is refused and its run ends as
above. A directory that nobody has locked says so and writes nothing. A local state directory
has no lock to break and says that.

### History, cleaning and cost

`runs` reads the newest day's objects first and stops when it has enough, so it stays quick on a
long history, which `--limit 0` of course reads in full. `runs clean` works as it does locally,
through the store, one action at a time under its lock. A bucket **lifecycle rule** can expire
old `audit/` objects too, but keep it well past the longest plan you allow (`plan_expires_after`
is at most 90 days): a plan's "applied once" is remembered by the history, and a plan applied
whose record had expired could be applied again.

A run costs a handful of requests. For a run of N steps that takes T seconds, about 2N+6
writes (the lock, the state before and after each step, the audit lines) and one more every 30
seconds, with two or three reads. A ten-step run of five minutes is about 36 writes: at S3
Standard's list price in us-east-1 at the time of writing, $0.005 per thousand, that is less than
a fiftieth of a cent, and storage is a few kilobytes a run. `runs` is a few list requests and
the objects it shows. Prices differ by provider and region: check yours.
