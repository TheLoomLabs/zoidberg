# Recording a session

The best time to write the process down is while you are doing it. `zoidberg record` starts your shell, lets you do
the work the way you always do, and when you type `exit` makes an action of it: one step for each command you ran,
in order, as [Starting from a script](from-a-script.md) makes them. The next person runs a process instead of reading
your shell history.

```console
$ zoidberg record db replica rebuild
recording db replica rebuild in zsh: do the work, then type exit. A line that starts with a space is not recorded.
(record) % cd /srv/db
(record) % systemctl stop replica
(record) % ls /var/lib/replica
(record) % rm -rf /var/lib/replica/data
(record) % pg_basebackup -h "$PRIMARY" -U repl -D /var/lib/replica/data
(record) % vim /etc/replica/replica.conf
(record) % systemctl start replica
(record) % exit
recorded 7 commands, as they will be written:
   1  cd /srv/db
        step
   2  systemctl stop replica
        step
   3  ls /var/lib/replica
        left out: it only looks, there is nothing to repeat
   ...
   6  vim /etc/replica/replica.conf
        manual step: an interactive session (vim)
   7  systemctl start replica
        step
read the list: a secret in a form no pattern knows is not replaced
Make db replica rebuild from these? [y/N] y
created db_replica_rebuild_action.go with 5 steps from the recording and updated registry.go
...
```

Run it in the tool's folder, as `new` is. It works with bash and zsh (your `$SHELL`, or `--shell bash`; any other is refused
with that hint), on macOS and Linux. Your own startup file runs, so your aliases are there. Nothing about the session is a run:
it writes nothing to the tool's audit log, and your shell history is not changed.

## What becomes a step

Every command you typed is listed, with what became of it, before anything is written. On a terminal you are asked before it is
written (`--save` is the way to change the list first). Without a terminal (input from a pipe or a job) nobody can be asked, so it is written without asking.

- **A command that worked is a step**, in the order you ran it, named and written as a script's are. `cd`, `export`, `set` and
  assignments are state, put in front of the steps below them, as for a script.
- **A command that failed is left out.** A typo, or a try that didn't work, is not part of the process; the one that worked is.
- **A command that only looks is left out**: `ls`, `cat`, `grep`, `ps`, `git status`, `git log`, `kubectl get`, `docker ps` and the like.
  It is left in as a step when it writes (`cat a > b`, `... | tee file`) or is not on that short list: `systemctl status` is a step, and so is anything
  with an environment prefix. `date` and `git branch` only look when they have no arguments.
- **An interactive session is a manual step**: an editor (`vim`, `nano`), `psql` or `mysql` with no command, `ssh` with no command, a shell
  (`sudo -i`), `docker exec -it`. It is often where the change happened, so it is not dropped: the step shows the command and
  stops the run for a person, who does the same by hand and says so ([Manual steps](manual-steps.md)), or replaces it with a step that does the work.
- **A here-document is a step when the shell hands over its text, and a manual step when it doesn't.** zsh and bash 5 keep the whole text (the body is cleaned of secrets
  like any line), so it is a step. bash 3.2, the `/bin/bash` of macOS, keeps `cat > conf <<EOF` without its body, so the tool can't repeat it: the
  step shows the command and asks a person to do the same, or to replace it with a step that writes the file.
  A secret inside a *quoted* here-document (`<<'EOF'`) can't be replaced by a variable, which a quoted one doesn't read: that is a manual step too.
- **A command that is an alias or a function of your shell is a manual step**, since the tool doesn't have your aliases (`k get pods` where `k` is `kubectl`). An alias or function
  you defined during the recording is carried as state, as in a script, and its use is a step. Only the first word of a line is looked at.
- **A command [Starting from a script](from-a-script.md) refuses** (`read`, `trap`, a value made by a command in a line of state) is left out
  with its reason. A problem that spans commands, such as a variable set inside a block that a later step reads, stops the whole recording with
  the line: `--save` and fix it in the file.
- A command you ran twice on purpose is two steps.

There are no checks, as for a script: `lint` lists every step, and a run does each again that an earlier run didn't finish.

## Secrets

A password you type at a prompt (`sudo`, `ssh`, `psql`, `read -s`) is read from the terminal by that program. It is not a command line, so
it never reaches the recording: nothing sees it, and nothing is written.

A secret on a command line is cleaned **before** anything is kept: `mysql -pS3cret`, `--token=...`, `--password ...`,
an `Authorization: Bearer ...` header or one named `*-key`, `*-token` or `*-secret`, a password in a URL, `curl -u user:password`, `sshpass -p`, `htpasswd -b`,
`redis-cli -a`, `mongosh -p`, `vault login <token>`, `echo password | sudo -S`, a `"password": "..."` pair in a JSON body, `DB_PASS=value cmd`, an AWS or GitHub token or a private key. The value is
replaced by a variable that reads it from the environment (`mysql -p"${PASSWORD}"`), in the list, the files and the action, and the variable is one
of the names that stays in the environment of a run and is never a parameter. A line that only sets a credential (`export TOKEN=...`) is
left out. The action stops at a step, naming the variable, when one of these variables is not set in the environment of the run, rather than running it with an empty value. A value found on one line is replaced on every other line where it appears, before or after (`curl -u admin:value` after
`export TOKEN=value`), when it is at least six characters; the same value has the same name, another value another (`PASSWORD_2`).

Nothing typed is written to a file while you work. The shell sends each line down a pipe, in a private folder, to the `record`
process, which keeps it in memory; the folder holds the pipe and the shell's startup file, and is removed when the shell ends, when `record` is
stopped (`SIGTERM`, `SIGHUP`) or when it fails. A `kill -9` can't be followed by any cleanup: the folder then holds only the pipe, and the next
`record` removes it.

These are patterns, not a proof: `mysql --pw hunter2` is a secret in a form no pattern knows. Read the list before you say yes. Start a line
with a space to keep it out of the recording, which is also how to keep out a command you don't want in the process.

## A list you made yourself

If you forgot to record, make the list yourself and give it to [`new --from`](from-a-script.md): a file named `.sh` or `.bash`, one command to a line,
with no line numbers (`history` output has them: strip them). A file with another name is read as a Markdown runbook. A list made by hand is not
cleaned as a recording is: the importer warns, by line and kind, of a secret it finds, and copies the text as it is, so remove the secrets
yourself.

`zoidberg record ... --save list.sh` stops after the list is made and writes the cleaned list to a file (mode 0600, never over one that exists)
instead of making the action: edit it, then `zoidberg new db replica rebuild --from list.sh`. An interactive session is a comment there, `# by hand
(an interactive session): vim ...`, which becomes the description of the step after it; it isn't a step until you write one.
