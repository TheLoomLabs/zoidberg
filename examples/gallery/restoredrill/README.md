# restoredrill: prove a backup restores

`restoredrill backup restore drill` restores the newest PostgreSQL dump into a scratch database on a
scratch server, checks that the data is there and fresh, writes a report and drops the scratch database.
The report is the evidence that backups restore.

```sh
restoredrill --target drill backup restore drill --drill-id drill_20261130 --dry-run
restoredrill --target drill backup restore drill --drill-id drill_20261130
```

The diagram and the steps are in [DOCS.md](DOCS.md); the target is in [targets.json](targets.json)
(`.invalid` names, the password is a reference). Run it from cron or CI on a schedule, with a new
`--drill-id` each time (`drill_$(date +%Y%m%d)`).

## It never touches production

Three guards, all before anything is made, and a fourth that is the shape of the process:

1. `check-target`: the scratch host is not `--prod-host` (compared by name, case ignored);
2. `check-target`: the scratch server says it is the scratch server: its `cluster_name` setting is
   `--scratch-name` (default `restore-drill`). Set it in the scratch server's `postgresql.conf` and nowhere
   else, so a target that points at the wrong server is refused;
3. `--drill-id` must start with `drill_`, so the only database the process ever creates, restores into or
   drops is a `drill_` one;
4. every connection is to the scratch host, and the SQL the process runs names only that database.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-target` | (only checks, before anything) the scratch host is not the production host and its `cluster_name` is the scratch name; otherwise the run fails here | the same server by an IP and by a name (only the names are compared); a scratch server that says it is scratch and isn't |
| `check-backup` | (only checks) the scratch database already holds one of the dumps in `backup-dir` (a drill under way: that dump is kept), or the newest `*.dump` is younger than `max-backup-age-hours` (it is kept). The path is kept for the steps that follow. Done too when the drill is finished | whether the dump is complete: only a restore says |
| `confirm-drill` | a person says yes (asked on every run, in every environment) | |
| `create-scratch-db` | the database `drill-id` exists, or the drill is finished | |
| `restore-backup` | the database was restored from *the dump `check-backup` chose* (its comment is that file), or the drill is finished | |
| `verify-restore` | (only checks) `table` (a name, or `schema.name`, each part quoted) has at least `min-rows` rows and the newest `newest-column` is younger than `max-data-age-hours`; otherwise the run fails here, with the scratch database left to look at | that the data is *right*: counts and freshness of one table, not a comparison with production. Add a query for what matters to you |
| `record-result` | the report `<report-dir>/<drill-id>.txt` exists: the drill, the dump restored, what was checked and when | that the report outlives the scratch server, which is the machine most likely to be rebuilt: point `report-dir` at storage that does, or treat the audit log (`restoredrill runs show`) as the durable copy |
| `drop-scratch-db` | the database doesn't exist. `DROP DATABASE ... WITH (FORCE)` (PostgreSQL 13 and later) ends a session someone left open | |

**The dump restored is the dump chosen.** `check-backup` saves the newest dump's path; `restore-backup`
restores that file, comments the database with it, and `record-result` writes it, so a backup that lands
between the steps is not the one the report names.

**A resume or a rerun goes on with the dump already restored.** `check-backup` looks first for a dump the scratch database was restored from, so a newer dump that landed since is not loaded into a database that already holds the first one.

**A rerun after a finished drill changes nothing.** The report is what says the drill is finished: the
steps that need the scratch database, which is gone by then, are done when the report exists.

**A failed drill is the evidence that matters most.** A restore that fails, or data that is not there, ends
the run with the failing step and leaves no report: the audit log is the record (`restoredrill runs show`),
and `--resume` continues once the cause is fixed. Alert on a run that failed, not on a missing report only.

## How pg_restore signs in

The restore runs on the scratch server itself, as `sudo -n -u postgres pg_restore ...` over the local
socket with peer authentication: there is no password on a command line or in the environment. The SQL
connections (`CREATE DATABASE`, the checks, `DROP DATABASE`) use `db-user` and the password reference, built
into the connection string from `scratch-host` and `port`. `pg_restore` runs with `--single-transaction
--exit-on-error`, so a restore is all or nothing: a failure leaves an empty database, never half a backup.

Two more flags matter on a real server:

- `--role <db-user>` makes `pg_restore` `SET ROLE` to `db-user` after it connects, so every restored table
  belongs to `db-user`, which is the user `verify-restore` signs in as. Without it the tables would belong to
  `postgres` (`--no-owner` hands them to whoever runs the restore) and `verify-restore` would be refused with
  `permission denied for table`. If you would rather restore as `postgres`, drop `--role` and
  `GRANT pg_read_all_data TO <db-user>` instead (PostgreSQL 14 and later).
- `--no-privileges` skips the dump's `GRANT` statements: a production dump grants to roles the scratch server
  doesn't have, and `--exit-on-error` would stop at the first.

A dump that creates an extension PostgreSQL doesn't mark trusted (PostGIS, for example) needs a superuser, so
restored as `db-user` it fails: create the extension in `template1` first (the scratch database is made from it), or
restore as `postgres` and use `pg_read_all_data` instead.

If `pg_restore` succeeds and the `COMMENT ON DATABASE` that follows fails (`psql` missing, say), the database is
full but unmarked: a rerun would restore into it again and fail with "already exists". Drop that database by
hand (`DROP DATABASE drill_...`) and run again.

## What you need

- A scratch server whose `cluster_name` is the scratch name, with the dumps on its disk in `backup-dir`
  (`pg_dump -Fc` files, readable by the `postgres` user) and room to restore the biggest of them.
- A PostgreSQL user (`db-user`) with `CREATEDB`, and the right to drop what it made. `postgres` must be able to
  `SET ROLE` to it, which a superuser can.
- An ssh user (`user`) on it with `sudo -n` for `sh`, `test`, `mkdir`, `mv` and `-u postgres`.

## Copy it into your tool

1. Copy `backup_restore_drill_action.go` and `backup_restore_drill_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new backup restore drill`: it registers the action file that is
   already there in `registry.go`.
3. Merge the target of `targets.json` into your targets file, with your scratch host, table and password
   reference. There is no `"confirm": true` here: the drill never touches production.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because
   your tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action.

The action imports `sqlexec`, which brings the PostgreSQL driver into your tool. Change the check in
`verify-restore` to the query that tells you a restore is good. The tests run the action's own steps
against a simulated server and disk, so they keep working after you change it, and they fail if a step's
check or apply is made to do nothing. The simulator doesn't run the shell text of the commands: tests
assert their text, and a real run on the scratch server is for you to try first (`--dry-run` runs only the
checks).

## What is not proved

Everything ran against fakes: no real PostgreSQL (`cluster_name`, `shobj_description` and the restore's
behaviour on a real dump), no real disk of dumps, no pg_restore.
