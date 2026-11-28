# Testing a process

Test a process the way it runs: with `engine.Runner`, and with fakes in place of the
commands, databases, APIs and hosts. Every executor has one, and each records what it was
asked to do. A runner without `StatePath` and `AuditPath` keeps no state and writes no log:

```go
func TestGrantStep(t *testing.T) {
	db := &sqlexec.Fake{} // every check finds no row; every statement succeeds
	r := &engine.Runner{Steps: []engine.Step{grantStep(db, "readers", `ada"; DROP TABLE x; --`)}}
	if err := r.Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := db.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []any{"readers", `ada"; DROP TABLE x; --`}) {
		t.Fatalf("calls: %+v", calls)
	}
	if want := `GRANT "readers" TO "ada""; DROP TABLE x; --"`; calls[1].SQL != want {
		t.Errorf("apply ran %q, want %q", calls[1].SQL, want)
	}
}
```

A fake's `Func` decides the answers, and `secret.Fake` stands in for the secret store:

```go
api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		return httpexec.Response(200, `{"type":"A","value":"192.0.2.99"}`), nil // the old address
	}
	return httpexec.Response(200, ""), nil
}}
step.Exec = api
step.Secrets = secret.Fake{"env:DNS_TOKEN": "tok-dns"}
```

- When you test with secrets, use values of realistic length: a one-letter secret is redacted
  wherever that letter appears.
- `shell.Fake` answers commands, `sqlstep.Fake` queries (`sqlexec.Fake` is the same type), `httpexec.Fake` requests and
  `sshexec.Fake` remote commands. A script step takes a `shell.Fake` in its `Exec`.
- Test checks both ways: one test where the work is already done (expect no apply), and one
  where it isn't. Test a `Done` function on its own, with each response it can get, as
  `TestDNSStepDone` in [`examples/guide/executors_test.go`](../../examples/guide/executors_test.go) does.
- Steps that work on files can run for real in a temporary directory. `TestDeploy` in [`examples/guide/main_test.go`](../../examples/guide/main_test.go) runs the
  whole deploy, script included, and answers the gate and the manual step from a string:

```go
func deploy(t *testing.T, state, answers string, args ...string) (string, error) {
	t.Helper()
	root := newTool()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(answers))
	root.SetArgs(append([]string{"--state-dir", state, "site", "release", "deploy"}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}
```

## Testing a whole action

Package `processtest` runs an action the way its command does, in a Go test: through the real
`cli` and `engine`, in a temporary state directory, so a failure and the `--resume` after it see
each other's state. The values are checked as on the command line (`Required`, `Type`, `Choices`,
`Validate`), a target's settings give the values of the same name (`Target` sets settings only, not a target's `confirm`
or `windows`), the tool reads no targets file of yours, and the result has the exit code a script would see. Its
messages name the action as `test process <action>`. Steps run for real, so give them fakes or a temporary directory as above, or
use `processtest.NewStep`, a step the test scripts, for what has no fake.

A first test of a new action is a few lines: build the tool from the action, run it, and say what each step
should have done. Here the action comes from a helper that gives it a temporary directory; for yours, pass the
action itself (`processtest.New(t, backupCreate())`):

```go
// siteAction is the notes action called name, working in a new temporary
// directory, which is returned too.
func siteAction(t *testing.T, name string) (cli.Action, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	for _, act := range notesSystem(dir).Resources[0].Actions {
		if act.Name == name {
			return act, dir
		}
	}
	t.Fatalf("no action %q", name)
	return cli.Action{}, ""
}

func TestPublishProcess(t *testing.T) {
	t.Setenv("DEMO_PUBLISH_OK", "1")
	act, dir := siteAction(t, "publish")
	tool := processtest.New(t, act)

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("create-dir applied", "write-page applied", "publish applied")
	if _, err := os.Stat(filepath.Join(dir, "PUBLISHED")); err != nil {
		t.Error("the site wasn't published:", err)
	}

	// A second run finds everything in place.
	tool.Run(nil).AssertSteps("create-dir skipped", "write-page skipped", "publish skipped")
}
```

A failure and the `--resume` after it use the same tool, so they share its state:

```go
func TestPublishFailsThenResumes(t *testing.T) {
	act, _ := siteAction(t, "publish")
	tool := processtest.New(t, act)

	// The publish step fails until DEMO_PUBLISH_OK is set.
	res := tool.Run(nil)
	res.AssertCode(cli.ExitFailed)
	res.AssertFailed("publish", "publish target unavailable")
	res.AssertSteps("create-dir applied", "write-page applied", "publish failed")

	t.Setenv("DEMO_PUBLISH_OK", "1")
	res = tool.Resume(nil)
	res.AssertOK()
	res.AssertSteps("create-dir resumed", "write-page resumed", "publish applied")
}
```

- `processtest.New(t, action)` makes the tool. `Run(values)` runs the action, `DryRun(values)` does a
  dry run, `Resume(values)` continues the last run with those values, and `Args(values, "--reason", "CHG-1")` runs it
  with other flags of its command. `Target("prod", settings)` runs against a target.
- A manual step or gate asks, and the test answers it by step name with `Answer("confirm", true)`: yes passes
  it, and no refuses it, which stops the run, as a person's would. A step that asks and has no answer
  fails the test. `NonInteractive()` makes runs nobody can answer, which stop at the first question with exit
  code 3.
- A result says what happened: `AssertOK()`, `AssertCode(code)`, `AssertFailed(step, text)`,
  `AssertSteps("create-dir skipped", "write-page applied")` (each step's result, in order: applied,
  skipped, resumed, failed, retrying, would-apply, and so on), `AssertAsked(steps...)`. A failed
  assertion shows the steps the run took and its exit code, so the message says what happened instead.
  `Revert(values, runID)` undoes a run, with the `RunID()` of its result, and `ResumeRevert` continues it.
  `Steps()`, `Result(step)`, `StepError(step)`, `Changes(step)` and `Events` give the same to your own checks, and
  `tool.Audit()` is what the audit log holds.
- `processtest.NewStep(name)` is a scripted step: not done until applied, `Done()` makes it done already,
  `FailApply(n, err)` fails its first n applies, `FailCheck(n, err)` its first n checks, `SetDone(bool)` changes
  what the system is like between runs, and `Checks()` and `Applies()` count the calls. With `engine.Limit`,
  it tests retries:

```go
func TestRetriesAFlakyStep(t *testing.T) {
	busy := processtest.NewStep("start-job").FailApply(2, errors.New("429 Too Many Requests"))
	step := engine.Limit(busy, engine.Limits{Attempts: 3, Wait: time.Millisecond})
	tool := processtest.New(t, cli.Action{Name: "run-job", Steps: []engine.Step{step}})

	res := tool.Run(nil)
	res.AssertOK()
	res.AssertSteps("start-job retrying", "start-job retrying", "start-job applied")
	if busy.Applies() != 3 {
		t.Errorf("the step was applied %d times, want 3", busy.Applies())
	}
}
```

[`examples/demo/process_test.go`](../../examples/demo/process_test.go) tests the demo's three kinds of
action this way: a run and a second one that finds everything done, a failure and its resume, a dry run that
changes nothing, a gate and a manual step answered yes and no, and a run in a job that stops at the gate.

**Keep the docs current.** `guide docs` prints the Markdown documentation
([Documenting an action](documenting-actions.md#documenting-an-action)). This is why `Build` rejects nothing (see [Parameters](parameters-and-data.md#parameters)): `docs` builds each action
with placeholder values, and an action whose `Build` fails is documented without its steps.
Commit the output, and add a test that fails when it no longer matches the code:

```go
// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run ./examples/guide docs > examples/guide/DOCS.md
func TestDocs(t *testing.T) {
	root := newTool()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
```

A tool made by `zoidberg init` comes with this test. See
[`examples/guide/DOCS.md`](../../examples/guide/DOCS.md) for what `docs` writes.
