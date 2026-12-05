# Example: PostgreSQL

[`examples/postgres`](../../examples/postgres/main.go) is a small tool, `pgops`, that manages
PostgreSQL group roles, login users and extensions. Its `main.go` is the process: each
action's steps, checks and SQL are written out there.

Each server it manages is a **target** in `~/.config/pgops/targets.json`. A target's `dsn` is
a secret reference to the server's connection string, so the file holds no secret:

```sh
go build -o pgops ./examples/postgres
mkdir -p ~/.config/pgops
cat > ~/.config/pgops/targets.json <<'JSON'
{
  "default": "local",
  "targets": {
    "local": {"secrets": {"dsn": "env:LOCAL_DSN"}},
    "prod": {"confirm": true, "secrets": {"dsn": "keychain:pgops/prod"}}
  }
}
JSON
export LOCAL_DSN='postgres://admin@localhost:5432/app'
```

`local` is the default target, and `--target prod` picks the other one. `LOCAL_DSN` leaves the
password out: the driver reads it from `PGPASSWORD` or `~/.pgpass`. `prod`'s connection string
stays in the macOS Keychain, and `"confirm": true` makes every run against it ask first.
`config show` prints the targets, with references, never secrets. Its `connection` line is
the fallback for a run without a target, `PGOPS_DSN`:

```console
$ ./pgops postgres config show
connection=not set (PGOPS_DSN or PGOPS_DSN_REF)
targets from ~/.config/pgops/targets.json:
  local (default): dsn=env:LOCAL_DSN
  prod (asks before each run): dsn=keychain:pgops/prod
```

Create a group role, after previewing it. The target's `dsn` becomes the action's `--dsn`
parameter, which takes only a secret reference:

```console
$ ./pgops postgres role create --name app --dry-run
with dsn=env:LOCAL_DSN name=app
on target local
would-apply create-role
    run: CREATE ROLE "app" NOLOGIN
$ ./pgops postgres role create --name app
with dsn=env:LOCAL_DSN name=app
on target local
applied     create-role
```

Create a login user in that role. The password comes from `PGOPS_PASSWORD`, never from a
flag, so it stays out of shell history, the output and the audit log; `read -rs` asks for
it without echoing. pgops sends the server only a SCRAM-SHA-256 verifier computed from the
password, so the password can't end up in the server's log either:

```console
$ read -rs PGOPS_PASSWORD && export PGOPS_PASSWORD
$ ./pgops postgres user create --name alice --role app
with dsn=env:LOCAL_DSN name=alice role=app
on target local
skipped     require-role
applied     create-user
applied     grant-role
```

Without a target, pgops connects with `PGOPS_DSN`. `PGOPS_DSN` and `PGOPS_PASSWORD` are always
used as they are. To keep either secret somewhere else, set `PGOPS_DSN_REF` or
`PGOPS_PASSWORD_REF` instead, to a secret reference (`env:NAME`, `keychain:service/account`,
`op://vault/item/field` or `vault:mount/path#field`); setting both a variable and its `_REF` is an error. To keep a new
user's password in the macOS Keychain, store it once, with Keychain Access or with
`security add-generic-password -s pgops -a alice -w` (`-w` given last makes `security` ask for
the password), then refer to it:

```sh
unset PGOPS_PASSWORD
export PGOPS_PASSWORD_REF=keychain:pgops/alice
./pgops postgres user create --name alice --role app
```

Only the step that creates the user reads the password, and only a step that connects reads
the connection string.

Enable an extension in the connected database, and see that running an action again
changes nothing:

```console
$ ./pgops postgres extension enable --name pgcrypto
with dsn=env:LOCAL_DSN name=pgcrypto
on target local
applied     create-extension
$ ./pgops postgres user create --name alice --role app
with dsn=env:LOCAL_DSN name=alice role=app
on target local
skipped     require-role
skipped     create-user
skipped     grant-role
```

`require-role` only checks: it makes the run fail, before anything changes, when the group
role is missing or is a login role. Creating the user and granting the role are separate
steps, so if the grant fails, `--resume` continues from it. A dry run, or a resume past
`create-user`, doesn't need the password.

```console
$ ./pgops postgres user create --name bob --role readers
with dsn=env:LOCAL_DSN name=bob role=readers
on target local
failed      require-role
Error: step "require-role": check: group role "readers" doesn't exist; create it first with: pgops postgres role create --name readers
$ ./pgops postgres user create --name bob --role alice
with dsn=env:LOCAL_DSN name=bob role=alice
on target local
failed      require-role
Error: step "require-role": check: role "alice" is a login role, not a group role; grant users a role that can't log in
```

A run against `prod` asks first. At a terminal, it shows the target's values and the plan,
then waits for `yes`. To show the plan it runs the steps' read-only checks first, so it reads
`prod`'s connection string from the Keychain and connects before you answer. Without a
terminal to ask on, it stops at once with exit code 3, before reading any secret or
connecting. `--yes` answers for it. A flag can't change a value the target sets, so
`--target local --dsn keychain:pgops/prod` is refused rather than reaching prod without
the question.

Runs against different targets keep separate state and locks, and every audit line records
the target.

`user create` doesn't change the password of a user that already exists, and accepts ASCII
passwords only: PostgreSQL clients normalize other passwords before hashing them, not all
in the same way.

The example's integration tests start real PostgreSQL servers with
[embedded-postgres](https://github.com/fergusstrange/embedded-postgres), which downloads
the PostgreSQL binaries on first use and caches them in `~/.embedded-postgres-go`; the tests unpack them
once, into `zoidberg/postgres` in your user cache directory, and not once for every server. They are
behind a build tag, so `go test ./...` doesn't run them:

```sh
go test -tags integration ./examples/postgres/...
```
