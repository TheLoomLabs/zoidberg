# Ready-made steps

Some steps are the same in every process. Package `files` makes the most common file-system
ones in a line each, and package `sqlexec` the most common PostgreSQL ones:

```go
steps := []engine.Step{
	files.Dir("site-dir", site),
	files.File("maintenance-page", filepath.Join(site, "maintenance.html"), "<h1>Back soon</h1>\n"),
	files.Absent("old-cache", filepath.Join(root, "cache")),
}
```

- `files.Dir` makes sure a directory exists, with its parents. It fails if something else is
  there.
- `files.File` makes sure a file holds exactly the given content. It writes a temporary file
  and renames it into place, so the file never holds part of it. A new file gets mode 0644
  less the umask; a replaced file keeps its mode, owner and group, and when the owner can't
  be kept (the tool isn't root, and the file is another user's), the step fails and the file
  stays as it was. `.WithMode(0o600)` sets the mode exactly instead, on a new file and an
  existing one; use 0600 for anything that holds
  credentials. The content is never in a file readable by more users than the final one. Through a symbolic link, it
  replaces the file the link points to and keeps the link. Put a `files.Dir` step before it.
- `files.Absent` makes sure nothing is at a path, removing a file or a whole directory.
- In a dry run, and in a gate's plan, each says what it would change: the directory to
  create, what would be removed, or for a file a diff of its content and a change of mode.
  A file's content is shown only when the file lets everyone read it before and after, so a
  file with mode 0600, or one about to be made 0644 from 0600, shows only that it changes.
- `sqlexec.Role("readers-role", db, "readers")` makes sure a group role (one that can't log in)
  exists, and `sqlexec.Grant("grant-readers", db, "readers", user)` that a role is a member of
  another. They are ordinary `sqlexec.Step`s, built as the [SQL](sql.md#sql) section shows, and a
  dry run shows the statement each would run. A `sqlexec.Step` of your own shows its `Change`,
  if you set one; it is shown as it is, so never put a secret in it.

The files steps use Go's `os` package rather than commands, so they need no shell and no quoting.
Their checks only read, and all of these are ordinary steps: they take parameters' values like any other,
and [timeouts and retries](timeouts-and-retries.md#timeouts-and-retries). A step that needs more, such as a file built
from an earlier step's output, implements `engine.Step` itself, as `buildStep` in [`examples/guide`](../../examples/guide) does. Such a
step can also implement `engine.Describer`: `Describe(ctx, env) (string, error)` returns what
its `Apply` would change, one line each, and the dry run shows it under the step. Like
`Check`, it must only read, and it must not show content that may be secret: say that it
changes instead. The postgres example's `createUser` describes the user it would create and
says the password isn't shown.
