# Starting from a shell script

Most teams have the process already, as a shell script: `failover.sh`, forty lines nobody dares to run
twice. `zoidberg new` with `--from` makes an action from it, with one step for each command, each running that
command. The tool then gives the script what it never had: a dry run, a resume after a failure, an audit
record, gates, and the rules of a target. [Starting from a runbook](from-a-runbook.md) does the same for a
Markdown runbook; `--from` reads a file as a script when it is named `.sh` or `.bash`, or starts with a `#!` line
that names a shell (sh, bash, dash, zsh or ksh), and as a runbook otherwise. A `#!` line that names another language is
refused: wrap that script with the [script package](script-steps.md) instead.

A script, `failover.sh`:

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

```console
$ zoidberg new db cluster failover --from failover.sh
created db_cluster_failover_action.go with 3 steps from failover.sh and updated registry.go
each step runs its command in bash, with no check yet: lint lists the 3 steps without one, ...
3 lines that set state (set, cd, export, assignments, functions) are not steps: each step gets the ones above it in the script
the variables the script reads and never sets are parameters: --primary, --standby, --arg1
DB_TOKEN looks like a credential and is not a parameter: it stays in the environment of the run, ...
next: check the draft for anything that must not be committed, then update the docs: go run . docs > DOCS.md
```

The action has the script's header comment as its description, a step for each command (the comment above
a command is its description), the parameters `--primary`, `--standby` and `--arg1`, and no checks. The file is
plain, gofmt'd Go, and each step says which line of the script it came from, so you can edit it in place.

## What a step is

There is no shell parser in zoidberg. The importer reads the script a line at a time and knows comments,
continuation lines, quotes, `$( )`, here-documents and the words that open and close a block. A step is one command:

- A command that goes on over several lines (`\`, a trailing `&&`, `||` or `|`), a pipeline, an `&&` chain, `a; b`
  on one line, and a command with a here-document are each one step.
- A whole `if`, `for`, `while`, `until`, `case` or `{ }` block is one step, kept whole and named after its first
  line. It isn't split, since what is inside depends on the rest of the block.

Step names are the command's first words without flags (`ssh-primary-systemctl-stop`), unique, as for a runbook.

## Lines that set state

Each step runs in a shell of its own, so that a failed run can resume and each step is in the audit log. What a command
sets for the next one would be lost, so the lines that set state aren't steps. They are put in front of the steps
**below** them in the script: `set`, `shopt`, `umask`, `export`, plain assignments (`X=1`), `cd`, `source`, `unset`,
`alias` and function definitions. So `set -euo pipefail` and `cd /srv/db` apply to the steps after them, and a `cd /b` on
line 30 doesn't change a step on line 10. `cd dir || exit 1` is state; `cd dir && make deploy` is a command, and a step.

- **A value made by a command can't be shared**, since the command would run again in every step. `ID=$(create-thing)`
  is refused, at its line, with the way out: put the assignment and the commands that use it in one `{ ... }` block, which is one
  step, or make a step that writes the value to a file. Commands that only read (`date`, `hostname`, `basename`, `dirname`, `pwd`,
  `uname`, `whoami`, `id`, `realpath`, `echo`, `cat`, `grep`, `sed` and a few more) are carried and run in each step.
- `trap` (it would fire at the end of every step), `exec`, `read` (nobody is there to answer), and an `exit` in the middle
  are refused with their line. A last `exit` or `exit 0` is dropped.
- A `source`d file is carried as a line, not copied: each step sources it.

## Variables become parameters

A variable the script reads and never sets (`$HOST`, `${HOST:-x}`) is a parameter, `--host`, a string. Names are lower-cased with `-`
(`HOST_NAME` is `--host-name`). It is required when the script says `${HOST:?}`, or has `set -u` and gives no default; otherwise
it is optional, and when left empty the environment's own value stays. The script's arguments `$1`, `$2` are `--arg1`, `--arg2`.
Variables the shell has (`HOME`, `PATH`, `USER`, `PWD`, `TMPDIR`...) and variables the script sets are not parameters. The
values reach the shell as arguments, never pasted into the command's text.

A variable whose name looks like a credential (`PASSWORD`, `TOKEN`, `SECRET`, `KEY`, `API_KEY`...) is **not** a parameter:
a parameter's value goes into the audit log, `runs`, a plan and the shell's argument list. It stays in the environment the run
inherits, and the output says which. To keep it out of the environment of the tool, give the step `Secrets` from a target's
secret reference: [Secrets](secrets.md).

## What isn't carried, and what to check

- **No checks.** A step has no check, so a run does it, and a dry run can't say what would change. That is on purpose: you want to try
  the action on staging today. `lint` flags every step with `CheckArgv is empty` until you write one, and each step carries
  a `TODO` above it. After a failure `--resume` skips the steps that finished.
- **A failing command stops the run**, as with `set -e`, whether or not the script had it. A command whose failure the script ignored
  (`rm old.pid` on a missing file) now stops the action at that step: add `|| true` to it, or write the check that says it is done.
- **A background job** (`&`) ends its step when it is started, not when it finishes. The output and the step's comment say so.
- **Secrets in the text.** A literal that looks like a credential (`--password=...`, a `token=` or `api_key=` value, a password in a URL,
  an AWS or GitHub token, a private key) is copied as the script has it and warned about by line and kind, never by value. The step gets
  a comment, and the output says to check before committing. Move the value to a secret.
- The importer refuses an unterminated quote, here-document or block (it can't tell where the command ends), a script with no
  commands, one that isn't UTF-8 text, one over 1 MiB or with more than 500 commands, and a file that isn't a regular file. Nothing is
  written then.

A step is a `shell.Step`: its `ApplyArgv` runs the interpreter the script names, `bash -c <the lines above, then the command> <name> <values>`,
and `CheckArgv`, when you set it, is a command that exits 0 when the work is done: `CheckArgv: []string{"test", "-f", "/srv/db/ready"}`. See
[Script steps](script-steps.md) for scripts that answer `check` and `apply` themselves.
