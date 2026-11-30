# pgfailover: move PostgreSQL's primary to a standby, with the old one fenced first

`pgfailover postgres cluster failover` promotes a standby, points the application at it and restarts
the application. The old primary is stopped first, by you, and the process waits for proof before it
promotes anything: promoting while the old primary can still take writes is the split brain this
process exists to prevent.

```sh
pgfailover --target staging postgres cluster failover --dry-run
pgfailover --target prod postgres cluster failover
```

The diagram and the steps are in [DOCS.md](DOCS.md); the targets are in [targets.json](targets.json)
(`.invalid` hosts, the password is a reference). A failover is a decision, so nothing here runs on a
schedule: a person starts it, answers the gate and does the fence.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-candidate` | (only checks, before any question) the candidate already is the primary, or it is a standby that has replayed everything it received and replayed a transaction within `max-lag` seconds; otherwise the run fails here | WAL the old primary wrote and never sent (the old primary may be down: nothing can say how much was lost); on an idle primary there are no transactions to replay, so an idle cluster looks lagging and is refused, which is the safe side |
| `confirm-failover` | a person says yes (asked on every run, in every environment) | |
| `fence-old-primary` | the old primary's unit is `loaded` and `inactive` or `failed` (a unit that doesn't exist is not stopped), and nothing listens on its PostgreSQL port, both read over ssh; or the candidate already is the primary. Otherwise a person is asked, including when the host can't be reached | a network partition: the old primary may be running and unreachable from here. If you cut it off another way, answer yes |
| `promote-candidate` | the candidate is not in recovery. The apply refuses a server that is not a standby, runs `pg_promote(true, 60)` and reads from the server that it is no longer in recovery, because `pg_promote` returns false on a timeout | that the server at `candidate` is the one you meant, beyond its address: the connection is built from the `candidate` parameter and the password reference, so a secret can't point somewhere else |
| `repoint-app` | the environment file has the line `DATABASE_HOST=<candidate>` (read with `sudo -n`). The apply writes a copy of the file with the line changed, checks the line in the copy and moves it over the file, keeping owner and mode; a file without the variable is left alone and the step fails | an application that doesn't read that file, or reads the database address from somewhere else too |
| `restart-app` | the candidate has a client session whose `application_name` is `app-name` | an application that already held a session under that name on the candidate (a replica reader) looks connected: use a name only the writer has. The user needs `pg_monitor` (or be a superuser) to see other users' sessions, else this never passes and every run restarts the application |
| `rebuild-old-primary` | never: a person is asked on every run | whether you did it |

A rerun after a finished failover changes nothing: the checks hold, the fence is not asked for again
(the candidate is the primary, so the old primary may well be a standby by now), and only the two
questions at the gate and the rebuild are asked. The same holds for `--resume` after a failure past the
promotion: it never promotes twice.

## What you need

- A candidate that streams from the primary, and a PostgreSQL user for the process (`pg-user`) that
  can run `pg_promote` (a superuser, or a role granted execute on it) and see `pg_stat_activity`
  (`pg_monitor`). The password is a secret reference (`env:`, `keychain:`, `op://`, `vault:`).
- An ssh user (`user`) on the old primary with passwordless sudo for nothing at all (the fence only
  reads), and on the application server for `sudo -n` of `systemctl`, `grep`, `sh`, `cp`, `sed`, `mv`
  and `mktemp`.
- `ss` on the old primary (Linux iproute2).

## Copy it into your tool

1. Copy `postgres_cluster_failover_action.go` and `postgres_cluster_failover_action_test.go` into your
   tool's folder.
2. In your tool's folder run `zoidberg new postgres cluster failover`: it registers the action file that
   is already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your hosts, units and password
   reference, and keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

The action imports `sqlexec`, which brings the PostgreSQL driver into your tool. Change the names, the
queries if your cluster manager (Patroni, repmgr, a cloud service) promotes another way, and the
`repoint-app` step if your application takes its database address from a service registry rather
than a file. The tests run the action's own steps against a simulated cluster, so they keep working
after you change it, and they fail if a step's check or apply is made to do nothing. They don't parse
the SQL: a mistake in a query text is for a real PostgreSQL to find, so run `--dry-run` against
staging first, which runs only the checks.
