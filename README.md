# zoidberg

Process as Code for Go. Some operational processes are too odd for infrastructure as code and
too rare for anyone to remember the runbook: a failover, a migration, a rotation. zoidberg turns
one into a command-line tool whose commands look like `<tool> {system} {resource} {action}`. The
code is the process and its documentation. Each action is a list of steps that check before they
change anything, so a run is safe to repeat, can continue where a failed run stopped, and leaves
a record.

![A terminal recording: a short bash runbook is shown with cat (its lbctl and deployctl commands are stand-ins for your own load balancer and deploy tool), zoidberg new turns it into an action with --from, a dry run lists the steps, a real run stops at a step that cannot finish yet and the error names the script's line, the cause is fixed and --resume skips the steps already done, and runs lists the record.](https://raw.githubusercontent.com/TheLoomLabs/zoidberg/main/docs/recording/zoidberg.gif)

A tool is a small Go program that you own and build: `zoidberg init` writes the project, `zoidberg new` adds an
action as a Go file, and the steps are Go you write or edit. You don't have to start from nothing: a [shell
script](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/from-a-script.md) or a
[runbook](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/from-a-runbook.md) you already have becomes an action.

The idea comes from Maximos Nikiforakis's post
[Process as Code](https://maximosnikiforakis.gr/posts/process-as-code.html).

## An example

An action that publishes a small site: make a directory, write a page into it, and publish it
with a script the team already has. Each step says how to tell that it is already done; `dir`, `page`
and `published` are paths, the site's directory, its page and the file that marks it published. In
`ops site page publish`, `site` is the system (what you operate), `page` the resource (a kind of thing
in it) and `publish` the action (what you do).

```go
Steps: []engine.Step{
	files.Dir("create-dir", dir),
	files.File("write-page", page, "<h1>notes</h1>\n"),
	&shell.Step{
		StepName:  "publish",
		CheckArgv: []string{"test", "-f", published},
		ApplyArgv: []string{"publish-site", dir},
	},
},
```

The tool is `ops`. A dry run runs only the checks and shows what would change. Then a real run
fails at the last step, and after the cause is fixed `--resume` carries on without repeating
the steps that were done:

```console
$ ops site page publish --dry-run
would-apply create-dir
    create directory /srv/site
would-apply write-page
    create /srv/site/index.html (1 line)
    @@ -0,0 +1,1 @@
    +<h1>notes</h1>
would-apply publish
$ ops site page publish
applied     create-dir
applied     write-page
failed      publish
Error: step "publish": apply: publish-site /srv/site: exit status 1: publish target unavailable
$ ops site page publish --resume
resumed     create-dir
resumed     write-page
applied     publish
```

Run it again and every check says done, so nothing happens. Every run is recorded: who started
it, the reason if one was given with `--reason`, and each step's result. A test runs this code
([`examples/readme/site.go`](https://github.com/TheLoomLabs/zoidberg/blob/main/examples/readme/site.go)) and holds the output above to it; [Try the
demo](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/try-the-demo.md) runs a finished tool you can try yourself.

## What you get

- **Safe to repeat.** A step whose check says it is done is skipped. [Writing
  actions](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/writing-actions.md)
- **Resume, locks and history.** A failed run continues where it stopped, a second run of the
  same action is refused while one is going, and `runs` lists who did what. [Run
  history](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/run-history.md)
- **Manual steps.** Start from a runbook as a list of questions to a person, and automate it one
  step at a time. [Manual
  steps](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/manual-steps.md)
- **Named environments.** One file says what `staging` and `prod` mean, keeps secrets as references, and can ask a
  question, ask for a reason or call a webhook before a run. [Targets](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/targets.md)
- **Approvals and maintenance windows.** A change can wait for a plan someone else approved, for a maintenance
  window, and for a person from the right group. [Safe production
  changes](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/safe-production-changes.md)
- **Working as a team.** A team keeps run state, locks and history in one shared bucket. [Working in a
  team](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/teams.md)
- **Many hosts at once.** One action on forty hosts, a few of them first and a limit on how many may fail. [Fleets and
  inventories](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/fleets-and-inventories.md)
- **Undo.** Each step can say how to undo it. [Undoing a
  run](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/rollback.md)
- **Actions that use actions.** One action can run another as part of itself: one plan, one resume, one history.
  [Composing processes](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/composing-processes.md)
- **Steps for what you run.** Shell commands, scripts you have, SQL, HTTP and SSH. [The
  executors](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/executors.md)
- **Checks for CI and cron.** `check` exits non-zero when a system has moved away from what the process leaves.
  [CI, cron and bots](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/ci-cron-and-bots.md)
- **Tests and a printed runbook.** Run an action in a Go test with no real system, and print the process as a
  runbook. [Testing](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/testing.md)

The [guides](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/README.md#guides) have the rest.

## Why not Terraform, Ansible or a script?

They are good at other work, and zoidberg works with them. Terraform converges infrastructure,
Ansible configures many machines, Rundeck and Temporal run shared jobs and long workflows. zoidberg
is for the procedure that crosses systems, asks a person, runs a few times a year from a terminal, and
must be safe to repeat and leave a record. [How zoidberg
compares](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/comparison.md) says where each is
better.

## Install

zoidberg runs on Linux and macOS, on amd64 and arm64. With Go 1.27.4 or later:

```sh
go install github.com/TheLoomLabs/zoidberg/cmd/zoidberg@latest
```

Without Go, download the archive for your system from the Releases page and check it against
`checksums.txt`; the [install page](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/install.md)
has the commands for macOS and Linux. `go install` puts `zoidberg` in `$(go env GOPATH)/bin`; if the
shell can't find it, add that folder to your `PATH`.

To have Claude Code or Codex write tools for you from a plain description ("rotate the database password on
staging and prod"), run `zoidberg skill install` once; it puts the zoidberg skill where they look, and running
it again after an upgrade brings it up to date.

## Your first tool

Start a tool and add an action to it:

```sh
zoidberg init ops
cd ops && go mod tidy
zoidberg new app backup run
```

Already have the process as a shell script? Start from it: `zoidberg new app backup run --from backup.sh` makes the
action from the script, one step for each command, with the variables it reads as parameters; `zoidberg record` makes one
from a shell session you do. Then you add a check to each step, in the script's own shell, so a run can skip what is done: [Starting from a
shell script](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/guides/from-a-script.md).

[Getting started](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/getting-started.md)
continues from here: it writes the action's steps in the file `zoidberg new` made, then runs them (a
dry run, a failure, a resume) and reads the history.

## Documentation

- [Getting started](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/getting-started.md)
- [Concepts](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/concepts.md): the model in one page
- [The gallery](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/gallery.md): seven finished processes to start from, each with its diagram
- [Guides](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/README.md#guides): one page per topic
- [Reference](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/README.md#reference): commands, exit codes, limitations
- [Organising your work](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/organising-work.md): one repository or many, shared steps, a team
- [Upgrading](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/upgrading.md): what each release breaks or needs
- [skills/](https://github.com/TheLoomLabs/zoidberg/blob/main/skills/README.md): a skill for coding assistants that turns a description of a procedure into a tool
- [All documentation](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/README.md)
- [Contributing](https://github.com/TheLoomLabs/zoidberg/blob/main/CONTRIBUTING.md) and [reporting a vulnerability](https://github.com/TheLoomLabs/zoidberg/blob/main/SECURITY.md)

## Status

zoidberg is before 1.0 and young: few people use it yet. Every change is tested on Linux in CI,
including a check that follows these documents as a newcomer would; on macOS the maintainers run the
tests by hand. A run started by an older release can still be resumed after you upgrade, except where
[Upgrading](https://github.com/TheLoomLabs/zoidberg/blob/main/docs/upgrading.md) says otherwise. The Go
API can change between releases, and Upgrading says what each release changes and what to do.

If a runbook of yours doesn't fit, [open an
issue](https://github.com/TheLoomLabs/zoidberg/issues/new/choose): right now that is the most useful thing
you can tell us.

## License

zoidberg is licensed under the [Apache License 2.0](LICENSE).
