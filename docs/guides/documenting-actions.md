# Documenting an action

`<tool> docs` writes the tool's documentation as Markdown, from the code alone: for every
action its command line, its parameters, its examples, and its steps. Each step is listed
with why it is there, its timeout and retries, and what it does, so a colleague can follow
`DOCS.md` like the runbook it replaces. These are the deploy action's steps in
[`examples/guide/DOCS.md`](../../examples/guide/DOCS.md), up to the gate:

````markdown
1. `releases-dir`

   ```
   directory: $TMPDIR/zoidberg-guide/releases
   ```

2. `build`

   ```
   writes: $TMPDIR/zoidberg-guide/releases/<version>/index.html
   output: dir, the release's directory
   ```

3. `upload`: the CDN serves the release from its upload

   ```
   check: examples/guide/steps/upload.sh check
   apply: examples/guide/steps/upload.sh apply
   secret: UPLOAD_TOKEN from env:GUIDE_UPLOAD_TOKEN
   ```
````

Where each part comes from:

- **What a step does** comes from the step, when it is an `engine.Documented`: a `Doc()
  string` method. The ready-made steps and the executors' steps are: `shell` and `sshexec`
  show their check and apply commands, and `sshexec` the host; `sqlexec` its query and
  statement, with bind parameters as `$1`; `httpexec` the method and URL of each request,
  without the URL's user, password, query values or fragment; `script` its command lines;
  `files` the path, and the mode `WithMode` sets, never the content. A step of your own can
  say what it does too, as `buildStep` does (below). A step without a `Doc` is listed by its
  name.
- **Why it is there** is a line you give any step, your own or a ready-made one, with
  `engine.Purpose(step, "...")`, as the deploy action does for `upload`. It keeps the
  step's [limits](timeouts-and-retries.md#timeouts-and-retries), and `Limit` keeps its purpose. A manual step or a
  gate says what it is for in its `Instruction` or `Summary` instead: `Purpose` panics on
  one.
- **Secrets** show only as references: script `Secrets`, `httpexec` secret headers and an
  SSH key's `PassphraseRef`. A `Doc` must never hold a secret's value, and `Build` must not
  read one (see [Parameters](parameters-and-data.md#parameters)).
- **Examples** are the action's `Examples`: each `Args` follows the action's command, and its
  `Text` says what it does. `--help` shows them too. Each flag an example names must be one
  the action takes, or the tool panics when it starts, so renaming a parameter can't leave
  an example that no longer works.
- **Paths** under the temporary directory show as `$TMPDIR`, and under your home directory
  as `~`, so `DOCS.md` is the same on every machine and doesn't name whose home it was made
  in. `/tmp` always shows as `$TMPDIR`.

`buildStep` says what it does with a `Doc` method. `docs` calls it on the steps `Build` made
from placeholder values, so it must only read the step's own fields:

```go
// Doc says what the step does, for docs.
func (s *buildStep) Doc() string {
	return "writes: " + filepath.Join(s.dir, "index.html") + "\noutput: dir, the release's directory"
}
```

`DOCS.md` opens with a table of the flags every action takes and one of the exit codes. A
tool with six actions or more also gets a table of contents.

## The diagram

Each action starts with a diagram of its steps, in the order they run, so a newcomer sees the
shape before reading the list. It is [Mermaid](https://mermaid.js.org/), which GitHub draws in
a Markdown file with nothing to install; in a terminal the source still reads as a list of
steps. This is the deploy action of [`examples/guide/DOCS.md`](../../examples/guide/DOCS.md):

```mermaid
flowchart TD
    p(["parameters: --version, --notice"])
    s1["1. releases-dir"]
    p --> s1
    s2["2. build"]
    s1 --> s2
    s3["3. upload"]
    s2 --> s3
    s4{"4. go-live<br/>asks a person"}
    s3 --> s4
    s5[/"5. announce<br/>by hand"/]
    s4 --> s5
    s6["6. make-current"]
    s5 --> s6
```

- A rectangle is a step the run does itself, a slanted box is a manual step, and a diamond is
  a gate: the run asks a person before it goes on.
- A step with [limits](timeouts-and-retries.md) shows them on a second line, and a step with an
  [undo](rollback.md) shows `undo:` and what `--revert` runs.
- The first node lists the parameters the action takes, and a step whose check says it is
  already done is skipped on a run: the diagram shows the order, not what one run does.
- An action built from parameters is drawn from the steps `docs` lists, which are the steps
  `Build` makes from placeholder values, and says so above the diagram. An action with no
  steps, whose `Build` fails, or with more than 50 steps has no diagram.
- A step's name is text, never part of the picture's syntax: quotes, brackets, `<`, backticks
  and the like are written as Mermaid entities, and a name longer than 80 characters is cut.
  The diagram has no styling, colours or switch: it is made from the code alone, like the rest
  of the page.
