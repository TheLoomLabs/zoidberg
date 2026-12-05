# The zoidberg command

The `zoidberg` command starts tools and adds actions to them. It is not a tool built with
zoidberg: [Commands and flags of a tool](commands.md) covers those. [Getting started](../getting-started.md)
and [Install](../install.md) show it in use.

## Commands

| Command | What it does |
|---|---|
| `init` | Create a new tool project in `./<tool>`. It writes `main.go`, `registry.go`, `todo.go` (the step that stands in for steps not yet written), `main_test.go`, `go.mod`, `DOCS.md`, a `.gitignore`, `.goreleaser.yaml`, and a CI and a release workflow in `.github/workflows`. The tool's name is one word, lower-case letters, digits and single hyphens, starting with a letter. |
| `new` | Add an action to the tool in the current directory: `zoidberg new <system> <resource> <action>`. It writes `<system>_<resource>_<action>_action.go`, a stub whose one step fails until you replace it, and updates `registry.go`. With `--from` the action is made from a Markdown runbook (one manual step for each step of it) or a shell script (one step for each command of it). |
| `record` | Do the work in a shell and have it become an action: `zoidberg record <system> <resource> <action>`. It starts your shell (bash or zsh), and when you type `exit` makes the action from the commands you ran, as `new --from` a script does, after listing them with what became of each. A failed command, and one that only looks, is left out; an interactive session is a manual step; a secret on a command line is replaced by a variable. See [Recording a session](../guides/recording-a-session.md). |
| `skill install` | Put the zoidberg skill where Claude Code and Codex find it the next time they start, so you can describe a procedure in plain words and the assistant writes it as a tool: `~/.claude/skills/zoidberg` for Claude Code and `~/.agents/skills/zoidberg` for Codex, for each of them you use. It copies the skill that came with this command, with a `.zoidberg-skill` file that says it is ours and what its files were; run it again after upgrading zoidberg. A folder named `zoidberg` that it did not make, or one of its own that was edited since, is never touched: it says so, shows the `rm -r` that replaces it, and exits 1 (as every command does for any error). It prints what it did and how to undo it. |
| `release-setup` | Add a GoReleaser config and a release workflow to the tool in the current directory, for a project made before `init` wrote them. It leaves the project's own CI alone and replaces no file. |

## Flags

| Command and flag | Meaning |
|---|---|
| `--version` | Print the installed version. For a release or a `go install` build, `init` requires that version in the `go.mod` of the projects it creates; a build from a checkout has no version to require, and `go mod tidy` picks the latest published one. |
| `init --module` | The Go module path of the new tool. The tool's name when left out. A name can't be a module path if it means something else to the go command (`all`, `cmd`, `main`, `std`, `tool` and `work`) or is a standard library package (such as `log` or `time`): `init` refuses it, and `--module example.com/tool` is the way out. A module path typed where the tool's name goes is refused too, with the command to use. |
| `init --private` | A private module the tool imports, written as in `go.mod`, such as `github.com/acme-consulting/steps`; repeat the flag for more. Every one must be on GitHub and have the same owner. Both workflows get a step that gives git a token for each of them, from the repository secret `PRIVATE_MODULES_TOKEN`. See [If a shared module is private](../organising-work.md#if-a-shared-module-is-private). |
| `init --replace` | Build the new project against the zoidberg checkout in this directory, not a published version. It writes the checkout's absolute path into `go.mod`, so that `go.mod` is for local testing, not for sharing. |
| `release-setup --private` | The same as `init --private`, for a tool that exists: it adds the step to `ci.yml` and `release.yml` in place, or replaces zoidberg's own step there, and changes nothing else. The modules given are all of them: a shorter list removes one. A step edited by hand, or a file with no `setup-go` step where `init` puts it, is not changed, nor is any other file: the error shows the step to paste. |
| `skill install --project` | Install in the current folder instead of your home folder: `.claude/skills/zoidberg` and `.agents/skills/zoidberg`, both, so a team can commit it. Inside a tool whose `go.mod` requires another zoidberg version, it says so: for a version after v0.13.0 it prints the command for that version's skill (`go run github.com/TheLoomLabs/zoidberg/cmd/zoidberg@<version> skill install --project`), and for v0.13.0 or older, which have no such command, it says the skill still works with the tool or that the tool can be upgraded. |
| `skill install --claude` | Install for Claude Code, even when `~/.claude` doesn't exist. With `--codex`, for both. Without either flag it installs for each assistant whose folder (`~/.claude`, or `~/.codex` or `~/.agents`) is in your home folder, and for none it installs nothing and says so. |
| `skill install --codex` | Install for Codex, even when `~/.codex` and `~/.agents` don't exist. |
| `skill install --dry-run` | Say what it would do, and write nothing. |
| `record --shell` | The shell to record: `bash` or `zsh`. Your `$SHELL` when left out; any other shell is refused. |
| `record --notes` | Print every note about the action made, not only the few lines that need a look before a run. |
| `record --save` | Write the cleaned list of commands to this script file (mode 0600, never over a file that exists) instead of making the action, to edit and give to `new --from`. |
| `new --notes` | With `--from` a shell script: print every note about the action made (what each step does, the parameters and what is recorded of them), not only the few lines that need a look before a run. |
| `new --secret` | With `--from` a shell script, repeatable: make this variable of the script a parameter that takes a secret reference (`env:NAME` by default, or `keychain:...`, `op://...`), never the secret. A value that is not a reference is refused, and only the reference is recorded. See [From a script](../guides/from-a-script.md). |
| `new --from` | Make the action from this file: a [shell script](../guides/from-a-script.md) (`.sh`, `.bash`, or a `#!` line naming a shell) gets a step for each command, and any other file is read as a [Markdown runbook](../guides/from-a-runbook.md), with a manual step for each of its steps. |
