# SQL and other databases

## SQL

A `sqlstep.Step` runs a check query, done when it returns a row, and an apply statement, on
PostgreSQL with `sqlexec`, on MySQL and MariaDB with [`mysqlexec`](#mysql-and-mariadb), or on SQL
Server with [`mssqlexec`](#sql-server). Package `sqlstep` has the steps and the fake with no
database driver in it, and each executor package has its own database's driver, so a process
that uses one database never downloads the others' drivers. A MySQL or SQL Server tool that builds its steps with `sqlstep`
neither compiles nor downloads pgx. `sqlexec.Step`, `Query`, `Executor`
and `Fake` are aliases of the types in `sqlstep`, so PostgreSQL code written with them still works. Never write
a value into SQL text as it is:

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

- In queries and DML (`SELECT`, `INSERT`, `UPDATE`, `DELETE`), pass values as bind parameters:
  `$1`, `$2` and `Args`.
- Names (roles, databases, tables) can never be bound. Quote them with `sqlexec.Ident`.
- PostgreSQL doesn't take bind parameters in DDL, such as `CREATE ROLE ... PASSWORD`. Quote
  those values with `sqlexec.Literal`. For a password, store a verifier instead, with
  `sqlexec.ScramSHA256`, so the password never reaches the server's log; the PostgreSQL
  example's `createUser` does both.
- `sqlexec.Grant` builds the step above, and `sqlexec.Role` a group role's; see
  [Ready-made steps](ready-made-steps.md#ready-made-steps).
- Checks run in a read-only transaction, so a check can't write data or schema. Functions with
  other side effects still run, so keep checks to plain queries.
- `sqlexec.Open(dsn)` connects on first use; open it from a step, not in `Build`: its DSN comes from a secret, and `Build` must not read one. PostgreSQL
  keeps only the first 63 bytes of a name, in statements and in checks alike, so two longer
  names that start the same are one role; reject such names in the parameter's `Validate`, as the
  PostgreSQL example's `checkName` does.

[`examples/postgres`](../../examples/postgres) is a complete tool for roles, users and extensions,
with tests against a real server.

### MySQL and MariaDB

`mysqlexec.Open(dsn)` opens a MySQL or MariaDB server, with a DSN in the driver's form
(`user:password@tcp(host:3306)/dbname`). Its `DB` is a `sqlstep.Executor`, so the steps are
`sqlstep.Step` values, as for PostgreSQL. The driver is in `mysqlexec` alone, and a process that
imports only `mysqlexec` and `sqlstep` doesn't download the PostgreSQL driver, nor does one that
imports only `sqlexec` download this one.

```go
func databaseStep(db sqlstep.Executor, name string) *sqlstep.Step {
	return &sqlstep.Step{
		StepName:   "database-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM information_schema.schemata WHERE schema_name = ?", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE DATABASE " + mysqlexec.Ident(name)},
		Exec:       db,
	}
}
```

- Pass values as `?` and `Args`, in every statement: `CREATE USER ?@? IDENTIFIED BY ?` works.
  The driver puts each value into the statement, quoted for the connection's `sql_mode`
  (`NO_BACKSLASH_ESCAPES` and `ANSI_QUOTES` included), so there is no `Literal` to call.
  Because the values are in the statement, MySQL can quote them in an error, such as a syntax
  error near a password; so when a statement has values, a server error's message is cut at
  its first quote, keeping its number. The server's own statement logs, such as the general
  log, still hold the values.
- Quote names with `mysqlexec.Ident`, which uses backticks.
- Checks run in a read-only transaction on a read-only session. A read-only transaction alone
  isn't enough in MySQL: it commits before `CREATE TABLE` or `CREATE USER` and runs them outside.
  `SET GLOBAL`, `FLUSH` and stored procedures still run, so keep checks to plain queries. Each
  check has a connection of its own, closed afterwards, so nothing it sets on its session, such
  as `autocommit`, reaches a later statement. An apply statement that sets something on its
  session (`SET SESSION ...`) leaves it on a connection later statements may get.
- When a step's timeout or Ctrl-C ends a statement, it is stopped on the server with
  `KILL QUERY`, so a statement waiting for a lock doesn't run once it gets it. The call returns
  once the server has ended the statement, which can take a moment after the kill is sent; if
  the server hasn't ended it within 5 seconds, the error says the statement may still be
  running.
- `Open` turns the driver's `interpolateParams` on and `multiStatements` off, whatever the DSN
  says. Character sets in which quoting values isn't safe (`big5`, `cp932`, `gb18030`, `gbk`,
  `sjis`) are refused, however the session gets one: the DSN's `charset`, a parameter such as
  `character_set_client`, or `SET NAMES` in an earlier statement. Use `utf8mb4`.
- The tests run against MySQL 8.4, from the official tarball, which they download once. They are behind
  the `integration` build tag: `go test -tags integration ./mysqlexec/...`.
  MariaDB has the same statements but isn't tested.
- The driver needs MySQL 8.0 or later, or MariaDB 10.11 or later.

### SQL Server

`mssqlexec.Open(dsn)` opens a Microsoft SQL Server, with a DSN that is a URL
(`sqlserver://user:password@host:1433?database=app`) or an ADO connection string. Its `DB` is a
`sqlstep.Executor` too, and the driver is in `mssqlexec` alone.

```go
func loginStep(db sqlstep.Executor, name, password string) (*sqlstep.Step, error) {
	pw, err := mssqlexec.Literal(password)
	if err != nil {
		return nil, err
	}
	return &sqlstep.Step{
		StepName:   "login-" + name,
		CheckQuery: sqlstep.Query{SQL: "SELECT 1 FROM sys.server_principals WHERE name = @p1", Args: []any{name}},
		ApplyQuery: sqlstep.Query{SQL: "CREATE LOGIN " + mssqlexec.Ident(name) + " WITH PASSWORD = " + pw},
		Exec:       db,
	}, nil
}
```

- Pass values as bind parameters, `@p1`, `@p2` and `Args`; the server gets them apart from the
  statement. Where SQL Server takes no parameters, as in `CREATE LOGIN ... WITH PASSWORD`, quote
  the value with `mssqlexec.Literal`. Quote names with `mssqlexec.Ident`, which uses brackets.
- A password with characters outside the Basic Multilingual Plane, such as emoji, can be set
  with `CREATE LOGIN`, but can't be used to log in through this driver: it sends the user name,
  password and database name with their length counted in characters, where SQL Server counts
  UTF-16 units. So `Open` refuses a connection string with such a character in one of those,
  naming the field. Other Unicode, such as `ž` or `日本`, works.
- SQL Server has no read-only transaction. A check runs in a transaction that is always rolled
  back, on a connection that is closed afterwards. That undoes what a check changes in data,
  schema, users and logins, and SQL Server refuses statements that can't run in a transaction,
  such as `CREATE DATABASE`, `BACKUP` and `RECONFIGURE`. It doesn't undo what isn't
  transactional: sequence and identity values a check uses up, or procedures with effects
  outside the database, such as `xp_cmdshell` and `sp_send_dbmail`.
- So on SQL Server a check that commits can write: SQL Server runs a batch of statements, so a
  check can `COMMIT` the transaction itself, and what it changed is then kept. zoidberg can't
  prevent that; it detects it, and the step fails with an error saying the check's changes may
  be kept, even when the check failed for another reason too.
- For a guarantee, run checks with a login that can only read, such as a member of
  `db_datareader`: open a second `DB` with it, and give the steps an executor that sends checks
  to that one, as `splitExecutor` does:

```go
type splitExecutor struct {
	checks, apply sqlstep.Executor
}

func (s splitExecutor) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	return s.checks.Exists(ctx, query, args...)
}

func (s splitExecutor) Exec(ctx context.Context, stmt string, args ...any) error {
	return s.apply.Exec(ctx, stmt, args...)
}
```

- SQL Server quotes values in some errors, bound or not (`The duplicate key value is (...)`).
  When a statement has parameters or a quote (`'`, or `"` for a string with
  `QUOTED_IDENTIFIER OFF`), a server error's message is cut at its first quote or parenthesis,
  keeping its number.
- When a step's timeout or Ctrl-C ends a statement, the driver asks the server to stop it and
  waits for the server to confirm, so a statement waiting for a lock doesn't run once it gets it.
- SQL Server doesn't run on macOS, so its tests run in CI, against SQL Server 2022 in a
  container; elsewhere they skip unless `ZOIDBERG_TEST_MSSQL_DSN` names a server. They are behind the `integration`
  build tag too: `go test -tags integration ./mssqlexec/...`.

## Other databases

A database that answers HTTP, such as Elasticsearch, OpenSearch or CouchDB, takes an
`httpexec.Step`, as any API does. Creating an index needs no `Done`: GET on an index answers
200 when it exists and 404 when it doesn't, which is what a check without one expects.

```go
func indexStep(index string, settings []byte) *httpexec.Step {
	u := "https://search.example.com:9200/" + url.PathEscape(index)
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "ApiKey ", Ref: "env:SEARCH_API_KEY"}}
	return &httpexec.Step{
		StepName:     "index-" + index,
		CheckRequest: httpexec.Request{URL: u, SecretHeaders: auth},
		ApplyRequest: httpexec.Request{
			Method:        http.MethodPut,
			URL:           u,
			Header:        map[string]string{"Content-Type": "application/json"},
			SecretHeaders: auth,
			Body:          settings,
		},
	}
}
```

A CouchDB database is the same step: `PUT /<db>` and `GET /<db>`, with `Authorization: Basic`
from a secret.

Other databases have a command-line client, and a [shell step](executors.md#shell-commands) runs it.
DynamoDB's API wants every request signed with AWS's scheme; the `aws` CLI signs them with the
credentials it finds itself, from the environment, a profile or the machine's role:

```go
func tableStep(table string) *shell.Step {
	return &shell.Step{
		StepName:  "table-" + table,
		CheckArgv: []string{"aws", "dynamodb", "describe-table", "--table-name", table},
		ApplyArgv: []string{"sh", "-c", `aws dynamodb create-table --table-name "$1" \
	--attribute-definitions AttributeName=id,AttributeType=S \
	--key-schema AttributeName=id,KeyType=HASH \
	--billing-mode PAY_PER_REQUEST >/dev/null &&
aws dynamodb wait table-exists --table-name "$1"`, "sh", table},
	}
}
```

- The table name goes in as an argument, never inside the command line's text. The apply waits
  until the table is ready, so the step is done when it returns.
- A shell step's check is "not done" on any non-zero exit, so a `describe-table` that fails
  for another reason, such as no credentials, reads as not done too; the `create-table` then
  fails with the real error and the run stops. A dry run calls only the check, so it shows such
  a step as `would-apply`, and `--dry-run --exit-code` exits 5, as for a change, not 1.
- MongoDB and Redis work the same way with `mongosh` and `redis-cli`. When the client needs a
  password, use a [script step](script-steps.md#script-steps), which gets secrets as environment variables:
  `redis-cli` reads its password from `REDISCLI_AUTH`, and the script can pass `mongosh` a
  connection string from one. Pass values the same way, as arguments or environment variables,
  and read them in `--eval` code with `process.env`, rather than writing them into the code.
- Or use the database's Go driver in a step of your own, as the build step in
  [Steps: check, then apply](writing-actions.md#steps-check-then-apply) is written, opening the client in the
  step rather than in `Build`.
