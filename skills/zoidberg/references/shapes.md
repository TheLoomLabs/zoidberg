# Which step for which job

Each block is code from this repository's examples and docs, so it compiles and its fields are real.
Change names and values, not the shape. In your tool the packages are under
`github.com/TheLoomLabs/zoidberg/`.

## A file or folder: `files`

`files.Dir`, `files.File` and `files.Absent` are checks and applies in one line, and show a diff in a
dry run. Use `.WithMode(0o600)` for anything that holds credentials.
[ready-made steps](../../../docs/guides/ready-made-steps.md)

```go
steps := []engine.Step{
	files.Dir("site-dir", site),
	files.File("maintenance-page", filepath.Join(site, "maintenance.html"), "<h1>Back soon</h1>\n"),
	files.Absent("old-cache", filepath.Join(root, "cache")),
}
```

## A local command: `shell.Step`

The check is a command that exits 0 when the work is done. A command that writes builds a temporary
file and renames it only on success.

```go
&shell.Step{
	StepName:  "archive",
	CheckArgv: []string{"test", "-f", archive},
	// Write to a temporary file and rename it only on success, so a
	// failed tar never leaves a file the check accepts.
	ApplyArgv: []string{"sh", "-c", `tar -czf "$1.tmp" data && mv "$1.tmp" "$1"`, "sh", archive},
},
```

## A remote command: `sshexec.Step`

`sshexec.Quote` quotes each word, so a value can't become another command. The host is an executor
you pass in, which tests replace with `sshexec.Fake`. [ssh](../../../docs/guides/ssh.md)

```go
func enableStep(host sshexec.Executor, unit string) *sshexec.Step {
	return &sshexec.Step{
		StepName:     "enable-" + unit,
		CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
		ApplyCommand: sshexec.Quote("sudo", "systemctl", "enable", "--now", unit),
		Exec:         host,
	}
}
```

## SQL: `sqlexec.Step` (PostgreSQL) and `sqlstep.Step` (others)

The check is a `SELECT` with bind parameters; names go through `sqlexec.Ident`, never into the
string. [sql](../../../docs/guides/sql.md)

```go
func grantStep(db sqlexec.Executor, role, user string) *sqlexec.Step {
	return &sqlexec.Step{
		StepName: "grant-" + role,
		CheckQuery: sqlexec.Query{
			SQL: `SELECT 1 FROM pg_auth_members m
				JOIN pg_roles r ON r.oid = m.roleid
				JOIN pg_roles u ON u.oid = m.member
				WHERE r.rolname = $1 AND u.rolname = $2`,
			Args: []any{role, user},
		},
		ApplyQuery: sqlexec.Query{SQL: "GRANT " + sqlexec.Ident(role) + " TO " + sqlexec.Ident(user)},
		Exec:       db,
	}
}
```

## An HTTP API: `httpexec.Step`

The check is a `GET` and `Done` decides from the status and body whether the change is in place. The
token is a reference in `SecretHeaders`, never a value. [http](../../../docs/guides/http.md)

```go
// dnsStep points name at ip through a DNS provider's API. The token is a
// secret reference, resolved each time a request is sent.
func dnsStep(name, ip string) (*httpexec.Step, error) {
	body, err := json.Marshal(dnsRecord{Type: "A", Value: ip})
	if err != nil {
		return nil, err
	}
	url := "https://dns.example.com/v1/records/" + name
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:DNS_TOKEN"}}
	return &httpexec.Step{
		StepName:     "dns-" + name,
		CheckRequest: httpexec.Request{URL: url, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           url,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          body,
		},
		// Done only when the record points at ip: one that exists with
		// another address still needs the PUT.
		Done: func(status int, body []byte) (bool, error) {
			if status == http.StatusNotFound {
				return false, nil
			}
			if status != http.StatusOK {
				return false, &httpexec.StatusError{Method: http.MethodGet, URL: url, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
			}
			var rec dnsRecord
			if err := json.Unmarshal(body, &rec); err != nil {
				return false, err
			}
			return rec.Type == "A" && rec.Value == ip, nil
		},
	}, nil
}
```

## A script file: `script.Step`

The script is a file in the project; secrets reach it as environment variables from references. It is
run as `<script> check` (exit 0: done, 1: not done, anything else: an error) and `<script> apply`
(exit 0: success). The word is its last argument (`$1` below, since the step has no `Args`), and on `check` it must only read. It must act on it: a script that does its work whatever the word is
makes its check change things on every run, dry runs included. A team's existing script usually needs a
small wrapper that answers `check` and `apply`. [script steps](../../../docs/guides/script-steps.md)

```sh
#!/bin/sh
# Uploads the release the build step made. A real script would send it with
# curl and the token; this one copies it to $TMPDIR/zoidberg-guide/uploaded.
set -eu
dest="${TMPDIR:-/tmp}/zoidberg-guide/uploaded/$ZOIDBERG_PARAM_VERSION"
case "$1" in
check)
	[ -f "$dest/index.html" ] || exit 1
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
apply)
	: "${UPLOAD_TOKEN:?set GUIDE_UPLOAD_TOKEN}"
	mkdir -p "$dest.tmp"
	cp "$ZOIDBERG_OUTPUT_BUILD_DIR/index.html" "$dest.tmp/"
	rm -rf "$dest" && mv "$dest.tmp" "$dest"
	echo "uploaded $ZOIDBERG_PARAM_VERSION"
	echo "url=file://$dest" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
esac
```

```go
engine.Purpose(&script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
}, "the CDN serves the release from its upload"),
```

## A person decides, or does it by hand: `Gate` and `Manual`

```go
&engine.Gate{StepName: "go-live"},
&engine.Manual{
	StepName:    "announce",
	Instruction: "Post in #releases that " + version + " goes live in " + v["notice"] + " minutes.",
	// A release that is already current was announced.
	Done: func(context.Context, *engine.Env) (bool, error) {
		return pointsAt(current, dir)
	},
},
```

## A timeout and attempts: `engine.Limit`

```go
upload := engine.Limit(&shell.Step{
	StepName:  "upload",
	ApplyArgv: []string{"rsync", "-a", "site/", "web1:/srv/site/"},
}, engine.Limits{
	Timeout:  5 * time.Minute,  // for each check and each apply
	Attempts: 3,                // in all
	Wait:     10 * time.Second, // before the second attempt; 20s before the third
})
```

This step has no check because `rsync` copies only what differs: lint reports it, and a `LintIgnore`
with that reason says it is intended ([linting](../../../docs/guides/linting.md#no-check)).

## Real executors and fakes

The ssh, SQL and HTTP steps send through an executor. The action is built with the real one for the
host, the database or the API; only a test gives a step a fake (`sshexec.Fake`, `sqlexec.Fake`,
`httpexec.Fake`). A fake in the action's code makes every check pass, and the tool then lints clean and
does nothing on the real host. An HTTP step with no `Exec` uses the real client. An SSH host is a
`*sshexec.Client`, whose address and user usually come from a target
([ssh](../../../docs/guides/ssh.md)):

```go
func webHost() *sshexec.Client {
	return &sshexec.Client{Addr: "web-1.example.com", User: "deploy", KnownHosts: "/etc/ops/known_hosts"}
}
```

An action's executor comes from a package-level variable in the action's file, the real client by
default, such as `var sshHost = func(host string) sshexec.Executor { return &sshexec.Client{Addr: host,
...} }` (`Addr` is a host or `host:port` and the client adds port 22 when there is none, so pass the
target's value as it is); `Build` calls it, which assembles and does no work. `zoidberg new` calls an
action with no arguments and `registry.go` is not edited, so it can't be an argument. A test sets the
variable to a fake and restores the old value with `t.Cleanup`, and then runs the action's own steps and
checks. A test that swaps the steps for `processtest.NewStep` stubs would pass with every command
replaced by `true`.

A SQL executor is opened from a step, not in `Build`, because its connection string is a secret. In a
tool made by `init` the opener is a package-level variable in the action's file too, real by default,
such as `var openDB = func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }`; a step
calls it when it runs, and a test sets it to return a `sqlexec.Fake` and restores it with `t.Cleanup`.
A hand-written tool can pass the opener in instead: this is `main` of `examples/postgres`, to learn the
shape from; a tool made by `init` keeps its own `main.go` and does not change it
([sql](../../../docs/guides/sql.md)):

```go
func main() {
	connect := func(dsn string) (sqlexec.Executor, error) { return sqlexec.Open(dsn) }
	os.Exit(cli.ExitCode(newTool(os.Getenv, &secret.Local{}, connect).Execute()))
}
```

## A value you can't read back

A new password, a rotated token or a secret has no check that reads the end state. Don't write a check
that pretends: "the role exists" is always done, so nothing rotates, and no check at all runs the
apply on every run. In order of preference: a check that reads what can be seen (a version, a
fingerprint, a timestamp the apply wrote last, a login that works with the new value and fails with the
old one); else a gate or a manual step with no `Done`, where the person confirms; and the report says
which steps are confirmed by a person because nothing can see their effect. Resolve the new secret only
in `Apply`, so a dry run needs none.

## A step of your own that a test can fake

When no ready-made step fits, a step of your own takes its executor as a field, so a test passes a fake
and the action passes the real one. `createUser` in `examples/postgres` is the model; its check
only reads:

```go
type createUser struct {
	exec     sqlexec.Executor
	user     string
	password func(context.Context) (string, error)
}

func (c *createUser) Name() string { return "create-user" }

func (c *createUser) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	return c.exec.Exists(ctx, "SELECT 1 FROM pg_roles WHERE rolname = $1", c.user)
}
```

## Two effects are two steps

A step that renews a certificate and reloads the server has one check, and it can see only one of
them. If certbot succeeds and the reload fails, or the run stops between them, the check ("the
certificate is valid for 30 days") passes next time, the step is skipped and nginx never reloads. Write
two `sshexec.Step`s per host: `renew-cert`, whose check is the certificate's expiry on disk, and
`reload-nginx`, whose check is that the certificate nginx serves (`openssl s_client -servername <the
site's name>` to 127.0.0.1:443, so a server with several names answers with the right certificate) has
the same expiry as the one on disk. A rerun then does only what is left. The same holds for
"change the password, then restart the app" and any other pair.

## Something else: a step of your own

Implement `engine.Step` (`Name`, `Check`, `Apply`), give it a `Doc`, and take its executor as a field. `buildStep` in
[`examples/guide`](../../../examples/guide) is the model: its check treats only a missing file as not
done, and its apply builds elsewhere and renames last.
