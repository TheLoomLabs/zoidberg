# Upgrading

What each release breaks or needs when a tool built with zoidberg moves to it. Releases are
listed newest first; to skip versions, go through each section between yours and the new one.

To upgrade a tool, from its module:

```sh
go get github.com/TheLoomLabs/zoidberg@latest   # or the version you're moving to
go mod tidy
go run . docs > DOCS.md   # if the tool keeps generated docs
go test ./...
```

Runs that a tool started before an upgrade can be continued with `--resume` after it: every
release so far reads the state and audit files the earlier ones wrote. The exceptions are
listed below.

## v0.4.0

From v0.3.0.

**Needs:**
- `go mod tidy`. zoidberg now requires `golang.org/x/crypto` v0.59.0, which fixes advisory
  GO-2026-5932, so `x/sys`, `x/term`, `x/text` and `x/sync` move up as well.

**Breaks or changes:**
- **Passwords in target settings.** A setting holding `pass=` or `passwd=` is now refused, as
  `password=` already was, when the key starts the value or follows a character that isn't a
  letter or digit (`user=u;pass=x`, but not `bypass=on`). Move such a value to the target's
  `secrets`, as a reference.
- **Control characters in text output.** `runs`, `runs show`, a gate's prompt and plan, a dry
  run's text and the `Error:` line now show control characters from stored text as escapes,
  such as `\x1b`. A script that scrapes the text output sees the escapes; `--output json`
  keeps the exact text.
- **Cancelled commands.** A shell command or script that is cancelled (a SIGINT or SIGTERM sent
  to the tool alone, or the new timeouts) is now stopped with every process it started that is
  still its descendant, not alone; a Ctrl-C typed in the terminal reached them already. A
  step that started a background process and was then cancelled no longer leaves it running.
  A service started by a step that finished is not affected.
- **Cancelled SQL.** A cancelled `sqlexec` statement is now cancelled on the server too.
  Before, one waiting on a lock went on waiting, and ran, once it got the lock.

**New, nothing to change:** timeouts and retries (`engine.Limit`); ready-made steps
(`files.Dir`, `files.File`, `files.Absent`, `sqlexec.Role`, `sqlexec.Grant`). JSON events
gain `attempt` and `wait`, and a `retrying` result, for steps with retries; the event schema
version stays 1. `docs` lists a step's limits, so `DOCS.md` changes only for actions that
use them.

## v0.3.0

From v0.2.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text changed: the parameter tables gain a Type
  column, and `config show` is described with targets. `docs --check` fails until it is
  regenerated.

**Breaks or changes:**
- **Reserved names.** A system can't be named `runs`, and a parameter can't be named
  `config` or `target`: `cli.New` panics on them. They are the new `runs` command and the
  `--config` and `--target` flags. Rename such a system or parameter.
- **New audit lines.** Each invocation of a run now writes a start line (`"run":"start"`,
  with the user and whether it resumes) and an end line (`"run":"end"`, with the result). They
  have no `step`. A program that reads `audit.jsonl` and expects a step on every line must
  skip them. Step lines are unchanged.
- **`SameRun` changes which values name a run.** A parameter marked `SameRun` is left out of
  the key for state, the lock and `--resume`. Marking one, or unmarking it, moves the action's
  runs to another directory: an unfinished run started before the change can't be resumed
  after it. Finish or abandon such runs first.
- **Gates on resume.** A resumed run whose parameter values differ from the ones a gate was
  passed with asks that gate again. Only `SameRun` parameters can differ on a resume.
- **A gate nobody can answer** (no terminal, or `--non-interactive`, without `--yes`) now fails
  before its checks run to build the plan, and its `ask` event carries only the gate's
  `Summary`, not the plan.
- **`zoidberg init`** refuses a module path the go command reserves, or one that is a standard
  library package.

**New, nothing to change:** typed parameters (`Type`, `Choices`, `Validate`); `SameRun`;
targets and `--target`/`--config`; `runs` and `runs show`; `Env.Target`.

## v0.2.0

From v0.1.0.

**Needs:**
- **Regenerate `DOCS.md`.** The generated text describes the new flags and the exit codes.
- **Update `main` for the exit codes.** A tool made by `zoidberg init` v0.1.0 exits 1 for every
  failure. To get the codes (2 for a wrong command line, 3 when a step needed a person, 4 when
  another run holds the lock, 129, 130 and 143 for signals), end `main` with:

  ```go
  os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
  ```

**Breaks or changes:**
- **Reserved names.** A parameter can't be named `yes`, `allow-changed`, `non-interactive` or
  `output`: `cli.New` panics on them. They are the new flags.
- **Resuming a v0.1.0 run.** Runs now record the process's fingerprint (`Action.Version` and the
  step names), and `--resume` refuses a run whose steps changed unless given
  `--allow-changed`. A run started by v0.1.0 has no fingerprint: it resumes, with a warning
  that changes can't be detected.
- **Shell output is cut at 1 MiB.** `shell.Exec` keeps only the first 1 MiB of a command's
  stdout and of its stderr, with no marker. A Go step that reads a command's output through
  it sees only that much, and so does the output an apply prints; `shell.Step`'s check uses
  only the exit code. Filter in the command, for example with `grep`, to read less.
- **Step names** must be valid UTF-8: a run refuses to start with one that isn't.
- **`shell.ExitError`** gains `Signal`, naming the signal that killed the command; `Code` is -1
  then, as before.
- **SIGHUP** (a dropped ssh session) now cancels the run like SIGINT and SIGTERM: the step is
  recorded as failed and `--resume` continues it. A signal the tool started with ignored, as
  under `nohup`, stays ignored.

**New, nothing to change:** manual steps and gates, whose questions go to stderr
(`Env.Prompt`) so stdout keeps only results; outputs between steps; `script.Step`;
`--output json` events, `--non-interactive` and `--yes`; `shell.EnvRunner` and `RunEnv`.

## v0.1.0

The first release.
