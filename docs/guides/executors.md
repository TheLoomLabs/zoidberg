# The executors

Each executor makes a step from two operations: one that checks and one that applies. All of
them take a fake for tests, in their `Exec` field. This page covers shell commands. [SQL and other
databases](sql.md), [HTTP](http.md) and [SSH](ssh.md) have pages of their own, and [script
steps](script-steps.md) run a script you already have.

## Shell commands

`shell.Step` runs commands as argument lists, passed straight to the operating system:
`CheckArgv` exits 0 when the step is done and non-zero when it isn't, and `ApplyArgv` makes the
change. Nothing goes through a shell unless the step asks for one. When it needs one, for `&&`,
a pipe or a redirect, call `sh -c` explicitly, and pass values as arguments rather than writing
them into the script:

```go
// archiveStep archives dir into file. The shell is explicit, for && and the
// rename, and the paths reach the script as arguments, never inside it.
func archiveStep(dir, file string) *shell.Step {
	return &shell.Step{
		StepName:  "archive",
		CheckArgv: []string{"test", "-f", file},
		ApplyArgv: []string{"sh", "-c", `tar -czf "$2.tmp" -C "$1" . && mv "$2.tmp" "$2"`, "sh", dir, file},
	}
}
```

- A check command that can't start (not found, for example) is an error, not "not done".
- Only the first 1 MiB of each of a command's stdout and stderr is kept.
- A command can start a service and leave it running, but redirect the service's output, for
  example to a log file: its pipes close when the step ends, and a process that writes to a
  closed pipe is killed.
