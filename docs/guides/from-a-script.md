# Starting from a shell script

Most teams have the process already, as a shell script: `failover.sh`, forty lines nobody dares to run
twice. `zoidberg new` with `--from` makes an action from it, with one step for each command, each running that
command. The tool then gives the script what it never had: a dry run, a resume after a failure, an audit
record, gates, and the rules of a target. [Starting from a runbook](from-a-runbook.md) does the same for a
Markdown runbook; `--from` reads a file as a script when it is named `.sh` or `.bash`, or starts with a `#!` line
that names a shell (sh, bash, dash, zsh, ksh, ksh93, mksh or pdksh), and as a runbook otherwise. A `#!` line that names another language is
refused: wrap that script with the [script package](script-steps.md) instead.

No script yet? [Record a session](recording-a-session.md) instead: do the work in a shell and the commands become the action. A list of commands you saved (a history excerpt, one command to a line, with no line numbers, in a file named `.sh`) is a script to `--from`; one you made by hand is not cleaned of secrets as a recording is.

A script, `failover.sh`:

<!-- stranger: failover-script -->
```sh
#!/bin/bash
# Fail the primary over to the standby.
set -euo pipefail

cd /srv/db

log() { echo "$(date) $*"; }

# Stop the writers on the old primary.
ssh "$PRIMARY" systemctl stop orders-api \
  && log "writers stopped"

# Promote.
for h in $STANDBY; do
  ssh "$h" pg_ctl promote
done

curl -fsS -X POST "https://hooks.example.com?token=$DB_TOKEN" -d "done: $1"
```

<!-- stranger: failover-new -->
```console
$ zoidberg new db cluster failover --from failover.sh
created db_cluster_failover_action.go with 3 steps from failover.sh and updated registry.go
parameters: --primary, --standby, --arg1
values are recorded in runs and the audit log: keep secrets out of them (new --notes)
DB_TOKEN: looks like a credential, so not a parameter: it stays in the environment
no checks yet: without a Check, a new run does every step again (zoidberg lint lists them)
next: check the draft for anything not to commit, then: go run . docs > DOCS.md
```

That is the short form: what needs a look before a run. `zoidberg new --notes` (and `zoidberg record --notes`) prints
every note: that a step that fails stops the run as with `set -e`, which lines of the script set state and are not steps
(each step gets the ones above it), and that a flag left out takes the environment variable of the script's name, then its
default. The note that a parameter's value is recorded is also at the top of the generated file, next to the code.

The action has the script's header comment as its description (the comment at the top, whether a blank line or a line
such as `set -euo pipefail` follows it), a step for each command (the comment above a command is its description), the
parameters `--primary`, `--standby` and `--arg1`, and no checks yet: [Writing a check](#writing-a-check) is the next thing to
do. The file is plain, gofmt'd Go, and each step says which line of the script it came from, so you can edit it in place.

## What a step is

There is no shell parser in zoidberg. The importer reads the script a line at a time and knows comments,
continuation lines, quotes, `$( )`, here-documents and the words that open and close a block. A step is one command:

- A command that goes on over several lines (`\`, a trailing `&&`, `||` or `|`), a pipeline, an `&&` chain, `a; b`
  on one line, and a command with a here-document are each one step.
- A whole `if`, `for`, `while`, `until`, `case` or `{ }` block is one step, kept whole and named after its first
  line. It isn't split, since what is inside depends on the rest of the block.

A step is named after the comment above it when it has one (`stop-writers-on-old-primary`), and otherwise after the command's
first words without flags (`ssh-primary-systemctl-stop`): unique, as for a runbook.

## Writing a check

Each step in the generated file is a literal with the command in `Run` and an empty `Check` under it. For this part of `deploy-config.sh`:

```sh
set -euo pipefail
BASE=/srv/cache
CONF_DIR="$BASE/$ENV/cache"

# Make sure the config directory exists.
mkdir -p "$CONF_DIR"
```

the generated step is:

<!-- stranger: generated-step -->
```go
appDeployRunStep{
	Name:  "make-sure-config-directory",
	Does:  "Make sure the config directory exists.",
	Run:   `mkdir -p "$CONF_DIR"`,
	Check: ``, // TODO: shell that exits 0 when this step's work is already done
	Above: 3, From: "deploy-config.sh line 8",
}.Step(values),
```

Fill in the `Check`, next to the command it checks, as a command for the script's own shell (bash for `#!/bin/bash`, sh for `#!/bin/sh`):

<!-- stranger: filled-step -->
```go
appDeployRunStep{
	Name:  "make-sure-config-directory",
	Does:  "Make sure the config directory exists.",
	Run:   `mkdir -p "$CONF_DIR"`,
	Check: `test -d "$CONF_DIR"`,
	Above: 3, From: "deploy-config.sh line 8",
}.Step(values),
```

The check runs the way the step does: in the script's shell, after the script's own lines that set state above the step, with the
parameters set. So it can use the script's variables, `$CONF_DIR` here, which the script set above, and `$ENV`, a parameter.
It is done when the check exits 0: a run skips the step, and a dry run says `would-skip` instead of `would-apply`. An empty
`Check` is no check, as before. It is a Go raw string, so it can't hold a backtick: write `$( )` for a command substitution. `Above` and `From` are for the tool: leave them. (`Above` is how many of the script's state lines
the step gets, and `From` is what an error names.)

Three things to know about a check:

- **It runs in a dry run too**, which is how a dry run can say what would change. So it must change nothing, and it runs after the
  state lines above the step: a `source`d file, for one, is run for the check as well, even in a dry run.
- **With `set -u`, a variable that isn't set makes the check fail**, which reads as "not done", so the step runs.
- **`lint`** lists each step that has no check, until it has one.

## Lines that set state

Each step runs in a shell of its own, so that a failed run can resume and each step is in the audit log. What a command
sets for the next one would be lost, so the lines that set state aren't steps. They are put in front of the steps
**below** them in the script: `set`, `shopt`, `umask`, `export`, plain assignments (`X=1`), `cd`, `source`, `unset`,
`alias` and function definitions. So `set -euo pipefail` and `cd /srv/db` apply to the steps after them, and a `cd /b` on
line 30 doesn't change a step on line 10. `cd dir || exit 1` is state; `cd dir && make deploy` is a command, and a step.

- **A value made by a command can't be shared**, since the command would run again in every step, with its own result:
  a `date` differs between steps, and across a `--resume` the next day. So any `$( )` or backtick in a line that sets state
  (`ID=$(create-thing)`, `TS=$(date +%s)`, `cd "$(dirname "$0")"`, `export X=$(...)`) is refused, at its line, with the way out: put the
  assignment and the commands that use it in one `{ ... }` block, which is one step, or make a step that writes the value to a file.
  There is no list of commands that are safe to repeat. `$RANDOM`, `$$`, `$SECONDS` and a process substitution (`<( )`) are refused
  for the same reason. `$(( ))` arithmetic is not a command.
- `trap` (it would fire at the end of every step), `exec`, `read` (nobody is there to answer), and an `exit` in the middle
  are refused with their line. A last `exit` or `exit 0` is dropped.
- A `source`d file is carried as a line, not copied: each step sources it.

## Variables become parameters

A variable the script reads and never sets (`$HOST`, `${HOST:-x}`) is a parameter, `--host`, a string. So is a setting the script gives a default from itself, the usual way a runbook
declares one: `ENV="${ENV:-staging}"`, `ENV=${ENV:-staging}`, `export ENV=${ENV:-staging}` or `: "${ENV:=staging}"` is the parameter `--env` with the default `staging`, and the line stays
in the script's own lines, harmless. (`X=${X:-}`, the usual setting of a `set -u` script, is a parameter with no default.) Only the forms with a colon and a plain default, with no `$`, backtick,
backslash or quote in it, since for the shell and for a parameter an empty value means no value there. `ENV=${ENV-staging}` (no colon), `LOG=${LOG:-$HOME/log}` (a default made of another variable or a command),
a variable the script sets some other way too, a line that does more than give the default (`X=${X:-d}; Y=1`, or two settings on one line), and one the shell has (`TMPDIR=${TMPDIR:-/tmp}`) stay as the script has them, and the import says which and why. Only an assignment the shell would run sets a variable: `NAME=1` inside an
echoed message (`echo "hint: set HOST=web1"`) or the text of a here-document is not one, so `$HOST` is still a parameter. Names are lower-cased with `-`
(`HOST_NAME` is `--host-name`). The script's arguments `$1`, `$2`, `${3:-x}` are `--arg1`, `--arg2`, `--arg3`. A parameter is
**required** when the script would stop without it (`${HOST:?}`, or `set -u` and no default) and when it is used in a command that changes or
removes something (`rm`, `mv`, `cp`, `chmod`, `systemctl`, `docker`, `git`...) with no default, so that `rm -rf "$1/data"` can't run as
`rm -rf /data`. Otherwise it is optional. Variables the shell has (`HOME`, `PATH`, `USER`,
`PWD`, `TMPDIR`, and what a machine or a terminal commonly exports: `LOGNAME`, `HOSTNAME`, `NAME`, `USERNAME`, `LANGUAGE`, `SHLVL`, `XDG_*`, `LC_*`, `SUDO_*`, and the names ssh and its agent set: `SSH_AUTH_SOCK`, `SSH_CONNECTION`...; a runbook's own `SSH_HOST` is a parameter) and variables the script sets are not parameters. So are the variables its own shell sets: the ones with a shell's prefix in any script (`BASH_VERSION`, `BASHPID`, `KSH_VERSION`, `ZSH_VERSION`...), and the plain ones
only in a script of the shell that sets them, as that shell's manual lists them: for bash `GROUPS`, `DIRSTACK`, `EPOCHSECONDS`, `SRANDOM`...; for ksh `ERRNO`, `FPATH`; for zsh `ERRNO`,
`HOST`, `GID`, `TTY`, `VENDOR`, `ARGC` and the lower-case `path`, `status`, `argv`, `pipestatus`...; for all three `CDPATH`, `HISTCMD`, `TMOUT`, `PS2`... In a script
of another shell, or with no `#!` line or an `sh` one, they are the script's own settings and become parameters (`VENDOR=${VENDOR:-acme}` in a bash script is the parameter `--vendor`). An array is not a parameter either, whatever the shell: a name the script
reads by subscript (`${m[a]}`, `${#list[@]}`, and in zsh `$m[a]`) or sets by subscript (`m[a]=1`) or declares as an array (`typeset -A m`,
`declare -a list`) is the script's, and an element assignment is state, as a variable assignment is. The shells handled are sh, bash, dash, ksh, ksh93, mksh, pdksh and zsh (the three ksh ones with ksh's own variable names):
a step runs in the one the script names, and `function name { ...; }` is a function as `name() { ...; }` is. A function is defined on a line of its own: each step gets the definitions above it, so one defined inside another command (`true && f() { ...; }`, in an `if` or a loop) is refused, since the steps after it could not call it. In a function or group written on one line,
the `}` follows a `;`, as sh, bash and ksh need it (zsh also allows `{ echo hi }`, which the import asks you to write with the `;`).
A parameter falls back to the machine's environment variable of the same name when its flag is left out, so a setting of your own should have a name the machine doesn't (not `NAME`). A variable that has the name of a flag every action takes (`$TARGET`,
`$REASON`, `$OUTPUT`, `$PLAN`, `$YES`... [the list](../reference/commands.md#names-a-tool-cant-use)) gets the parameter `--target-name`, `--reason-name`, and so on:
the import says so, and the script still sees `$TARGET`. The values reach the shell as arguments, never pasted into the command's text.

**Where a value comes from.** The flag, when it is on the command line; otherwise the environment variable of the script's name (`ENV=prod tool ...`, `LB_READY=1 tool ...`), when it is set and
not empty; otherwise the default. `--help` and `<tool> docs` say so. The value is settled before the run starts, so the run's header (`with lb-ready=1 (lb-ready from $LB_READY)`), `runs`, the audit
log, a plan and the run's own state all hold what the step sees, and the step sees nothing else for that variable: a value the run didn't record can't reach it. A flag given empty (`--env=`) is refused
when the setting has a default, and says to leave the flag out. A run is kept by its values, so a value changed by the environment is another run, as a changed flag is.
That also means a value from the environment is recorded as a flag's is: a secret that is a parameter ends up in the audit log and `runs`, whichever way it was given. The list of names that look like credentials
below is what keeps a variable out of the parameters, and it can't be complete (`DB_URL` with a password in it isn't on it): such a variable must not be a parameter, so name it like a credential in the script, or remove its
`cli.Param` and its line of the action's `...Params` text, and give the step `Secrets` from a target's secret reference ([Secrets](secrets.md)).

`$@`, `$*`, `$#`, `shift` and `getopts` are refused, with their line: each step is a shell of its own, started with the arguments as
given, so they would not mean what they mean in the script. Use `$1`, `$2`. In a function's own text they are the function's, and stay.

**A secret that is a parameter: `--secret NAME`.** The list of names below can't know every secret, so say which variables
are: `zoidberg new app release deploy --from deploy.sh --secret CONN --secret DBPW` (repeat it; the variable must be one the script
reads and the caller gives, or the import says so). Each becomes a parameter whose value is a [secret reference](../reference/secret-references.md),
`--conn env:CONN` or `--dbpw keychain:pgops/admin`, with the default `env:CONN`, so `CONN=... ./deploy.sh` is run as it always was:
`CONN=... tool app release deploy`. The step resolves the reference at each run and gives the script the value as its variable `$CONN`;
the value is not an argument, is taken out of the step's output and errors, and is in no record: the run's header, `runs`, the audit log, a plan and the run's state hold `env:CONN`.
A value that is not a reference is refused without being shown. What is not covered: a secret the script's own commands print in some form the step has no way to know (a hash of it, say).
`--secret` also works for a name on the list below, which makes that variable a parameter that takes a reference instead of leaving it in the environment.

A variable whose name looks like a credential (`PASSWORD`, `PASSWD`, `PW`, `PSWD`, `TOKEN`, `JWT`, `BEARER`, `PAT`, `SECRET`, `KEY`, `API_KEY`, `PRIVATE_KEY`, `SIGNING_KEY`, `WEBHOOK`, `DSN`, `COOKIE`,
`SESSION`...; the list can't be complete) is **not** a parameter:
a parameter's value goes into the audit log, `runs`, a plan and the shell's argument list. It stays in the environment the run
inherits, and the output says which. To keep it out of the environment of the tool, give the step `Secrets` from a target's
secret reference: [Secrets](secrets.md).

## What isn't carried, and what to check

- **No checks.** A step has no check, so a run does it, and a dry run can't say what would change. That is on purpose: you want to try
  the action on staging today. `lint` flags every step with "no check yet" until you write one, and each step has an empty
  `Check` to fill in: [Writing a check](#writing-a-check). After a failure `--resume` skips the steps that finished.
- **Fixing the cause by a value starts a new run.** A run that failed because `LB_READY` was not set, then `LB_READY=1 tool ... --resume`: a run is kept by its values, so there is no run with
  these values to resume, and the error says so, names the variable (`lb-ready was "", now "1" (from $LB_READY)`) and gives two ways on. The same command without `--resume` is a new run: a step with a
  check that says its work is done is skipped, and a step with no check runs again, so [write the checks](#writing-a-check) of the steps that must not repeat. Or the old run as it was, with the values it
  had (the command is in the error): what the old value caused happens again, so that is for a failure that was not the value's.
- **A failing command stops the run**, as with `set -e`, whether or not the script had it. A command whose failure the script ignored
  (`rm old.pid` on a missing file) now stops the action at that step: add `|| true` to it, or write the check that says it is done.
- **A failure says what the script said**, then where it is from: `load balancer not reachable (set LB_READY=1) (deploy.sh line 21, exit status 1)`.
  The generated shell (the state lines, the parameters' `export`) is not in the error, `runs show` or a change record; it is in the
  action's file and in `<tool> docs`, which print each step's commands.
- **The script's own folder.** `cd "$(dirname "$0")"`, the first line of many scripts, is refused with a hint of its own, since the
  tool doesn't have the script's folder: its steps run in the folder you start it from, and `$0` is only the script's file name. Take the
  folder as a parameter (`cd "$WORKDIR"`, or an absolute path), or start the tool from that folder and remove the line. A step
  that builds a path from `$(dirname "$0")` or `BASH_SOURCE` is warned about, at its line.
- **State set in a block or a chain is lost.** A variable set inside an `if`, a `{ }` or an `&&` chain (`if x; then MODE=fast; fi`) is
  refused when a later step reads it, naming both lines; set it on a line of its own above. A `cd` inside a block or a chain
  (`mkdir -p d && cd d`) doesn't apply to the steps after it: it is warned about, at its line, in the output and above the step. A
  subshell `( cd x && cmd )` keeps its state to itself, as in the script.
- **A background job** (`&`) ends its step when it is started, not when it finishes. The output and the step's comment say so.
- **Secrets in the text.** A literal that looks like a credential (`--password=...`, a `token=` or `api_key=` value, an `Authorization: Bearer` header, `mysql -p"..."`, a password in a URL,
  an AWS or GitHub token, a private key; a port mapping such as `docker run -p8080:80` is not one) is copied as the script has it and warned about by line and kind, never by value. The step gets
  a comment, and the output says to check before committing. Move the value to a secret.
- The importer refuses an unterminated quote, here-document or block (it can't tell where the command ends), a script with no
  commands, one that isn't UTF-8 text, one over 1 MiB or with more than 500 commands, and a file that isn't a regular file. Nothing is
  written then.

A step is a `shell.Step`: its `ApplyArgv` runs the interpreter the script names, `bash -c <the lines above, then the command> <name> <values>`,
and `CheckArgv`, which a non-empty `Check` sets, is the same with the check in place of the command. `From` is where an error says the step
is from. You can also write a step by hand with a check that isn't bash: `CheckArgv: []string{"test", "-f", "/srv/db/ready"}`. See
[Script steps](script-steps.md) for scripts that answer `check` and `apply` themselves.
