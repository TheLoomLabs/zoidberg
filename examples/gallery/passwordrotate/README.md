# passwordrotate: change the password an application uses for PostgreSQL, with no failed connections

`passwordrotate postgres role rotate` moves an application to a new database password: it sets the
password on a spare login role, checks it by logging in, stores it where the application reads it,
restarts the application, waits until the application has left the old role, and then disables the
old role.

```sh
passwordrotate --target staging postgres role rotate --role-new app_b --role-old app_a --new-password env:APP_DB_PASSWORD --dry-run
passwordrotate --target prod postgres role rotate --role-new app_b --role-old app_a --new-password env:APP_DB_PASSWORD
```

The next rotation is the same command with the two roles swapped. The diagram and the steps are in
[DOCS.md](DOCS.md); the targets are in [targets.json](targets.json) (`.invalid` names, the secrets are
references).

## Why two roles

PostgreSQL keeps one password per role, and a changed password applies to the next connection: a
connection that is already open stays open, a new one needs the new password. Changing the password of
the role the application uses would make every connection the application opens fail, until it has been
given the new password and restarted. So the application alternates between two login roles that are
members of one group role, which holds the privileges. The new password is set on the one it is *not*
using; the application is moved to it; only then is the old one disabled. **There is no window: the old
role keeps working until the last step.**

You create the two roles once, the same way (`CREATE ROLE app_a LOGIN IN ROLE app`, `CREATE ROLE app_b
LOGIN IN ROLE app`), and the process rotates between them.

The new password is a secret reference (`--new-password env:APP_DB_PASSWORD`, or `keychain:`, `op://`,
`vault:`): you make it in your store first, and this process neither makes nor shows one. A reference to
the same password on a rerun changes nothing, which is how a rerun of a finished rotation does nothing.
The checks read it too (whether it already works is how a step knows it is done), so even a dry run
resolves it.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-roles` | (only checks, before any question) both roles exist and are members of the group; the secret in the store names `role-old` (a rotation not yet started) or `role-new` with the new password (one that is finished or resumed); and when it names `role-old`, `role-new` holds no session of the application | an application that doesn't set `application_name`: the session guard here and the checks of `restart-app` and `wait-old-sessions-gone` all go by it, so another client using `role-new` or `role-old` under another name isn't seen; other clients using either role |
| `confirm-rotation` | a person says yes (asked on every run, in every environment) | |
| `set-new-password` | a login as `role-new` with the new password works. A refused password (28P01) is "not yet"; a login refused as not permitted (28000) is "not yet" only when the catalog says the role can't log in, and otherwise an error that names `pg_hba.conf`; any other error (the server is down) fails the step. The apply ends by logging in as `role-new` again and fails the step if it can't, before the secret or the application is touched | a login that works from here but not from the application's host: `pg_hba.conf` may admit one address and not the other |
| `update-secret` | the secret in the store holds `role-new` and the new password | a store with another shape: change `storeURL`, `creds` and the request in `put` |
| `restart-app` | `role-new` has a client session whose `application_name` is the application's | an application that opens its connections lazily, so no session exists yet: the step restarts it on every run until it has one |
| `wait-old-sessions-gone` | (only checks, polled) `role-old` has no session of the application | |
| `retire-old-role` | `role-old` can't log in (`pg_roles.rolcanlogin`, read from the catalog) | |

**The swapped-roles guard.** If `--role-new` were the role the application is using now, setting its
password would fail every new connection until the restart. `check-roles` reads the secret and refuses
before the question when it names anything but `role-old` (or `role-new` with the new password), or when
`role-new` already holds the application's sessions.

## What you need

- A PostgreSQL user for the process (`admin-user`) with `CREATEROLE`, the right to `ALTER ROLE` the two
  roles, and `pg_monitor` to see other users' sessions. Its password is a reference.
- A secret store with the shape in the action file, and a token for it. The application reads the user and
  the password from there when it starts.
- An ssh user (`user`) on the application server that can run `sudo -n systemctl restart` for its unit.
- The statements send a SCRAM verifier, never the password, so it can't reach the server's log.

## Copy it into your tool

1. Copy `postgres_role_rotate_action.go` and `postgres_role_rotate_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new postgres role rotate`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your hosts, secret store and
   references, and keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

The action imports `sqlexec` and `pgconn`, which bring the PostgreSQL driver into your tool. Change the
store's shape, and the restart if your application reloads its secret without one. The tests run the
action's own steps against a simulated server (with a real SCRAM check of the password), store and
application host, so they keep working after you change it, and they fail if a step's check or apply is
made to do nothing.

## What is not proved

Everything ran against fakes: no real PostgreSQL (the error codes a refused login returns, 28P01 and
28000, are what the checks read), no real secret store, no real application. Run `--dry-run` against
staging first: it runs only the checks.
