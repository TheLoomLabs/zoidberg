# Organising your work

A client needs something done to a database, something to a server, something to an API. Do you
make a git repository for each, or put everything for the client in one repository and make the
tool you need? And what do you share between clients? This page answers for two cases: a consultant
with several clients, and a platform team that looks after its own company's systems.

## The short answer

**One repository and one tool for each client (or each team or product), not for each system.** The
client's database, servers and APIs are the systems and resources of that one tool:

```text
acme db orders backup
acme db orders restore
acme web site deploy
acme dns record create
```

Steps that several clients need go in a module of their own, which the client tools import. The
targets file, which says what `staging` and `prod` mean, belongs to the people who run the tool,
not to the code. The rest of this page says why, and what to watch for.

## One tool for a client

A tool is a Go program with a command shape `<tool> <system> <resource> <action>`. Putting
the client's database and servers in one tool gives you:

- **One thing to install and one place to look.** An operator learns `acme`, and `acme --help` and
  `acme docs` show everything the team can do for that client.
- **One set of targets.** `staging` and `prod` mean the same environments for every action, so a
  rule, a maintenance window or a required reason is written once for a target.
- **One history.** `acme runs` lists what was done to the client's systems, whoever did it, and an
  action that needs another system's output, such as a failover that changes DNS, can be one action.
- **One release.** The team tags a version and the client's operators install that version.

A consultant makes one such repository for each client, with the same shape each time. A client's
repository holds nothing of another client's, which also means a client can own its repository, and
see all of it, without seeing anyone else's work.

A platform team in a company does the same for its own areas: one repository for the team's tool,
with a system for each area it looks after (`db`, `queue`, `dns`), not a repository for each.

## When to split into two tools

Split when the difference is a difference in who or when, not in what is operated:

- **Different people own them.** If one group looks after the database tool and another the network
  tool, and neither wants the other's changes in its releases, they are two tools.
- **A different release rhythm.** A tool for emergency failovers that changes twice a year, and one
  for routine changes that changes weekly, are easier to keep apart.
- **Code one client must not see.** A client who must never see another's code gets its own
  repository. That is the consultant's case above.
- **A different blast radius.** Some teams want the tool that can touch production money systems to
  be a small binary with few people able to release it.

A different system is not a reason. `acme db` and `acme web` in one tool share targets, rules and
history, which is most of what makes the tool useful.

## Steps that several tools share

When two clients need the same step, the answer is a Go module of its own, not a copy. The module
holds steps that know nothing of any client: a step that dumps a database to a file, a step that waits
for a service, a wrapper for a script every client uses. Each client's tool imports it, pins a version
and gives it that client's names and paths.

What belongs in the shared module:

- Step types and functions that build steps from arguments.
- Checks and wrappers the team has already got right once.
- Their tests, which use [`processtest`](guides/testing.md) and need no real system.

What stays in the client's repository:

- Anything that names a client's host, database, bucket or policy.
- The client's actions: which steps, in which order, with which parameters.
- The client's rules and windows, which are in the targets file.

Version the shared module with Go's own tags (`v1.2.0`). A client picks up a new version with `go get`,
so a fix reaches clients when each decides to take it.

## Targets, secrets and who runs what

A tool reads its targets from a file, by default `~/.config/<tool>/targets.json` (or
`$XDG_CONFIG_HOME/<tool>/targets.json`; `--config` names another), which is outside the repository.
That suits a tool where each operator has their own settings. Two other arrangements work:

- **Commit the file** to the repository, when the whole team uses the same targets. It holds no
  credential, only [references](reference/secret-references.md) such as `env:`, `keychain:`, `op://` and
  `vault:`, so it is safe to share, and each operator's machine resolves the references with that
  operator's own access.
- **Keep it per operator** and give them a starting file.

When the hosts come from somewhere else, such as a cloud account or an inventory system, an
[inventory](guides/fleets-and-inventories.md#targets-from-an-inventory) in the targets file names a
command that prints them, and `--targets 'web-*'` runs one action on all of them.

[The targets file](reference/targets-file.md) lists every field.

## A team

When more than one person runs the tool, four things matter:

- **Shared state.** By default each machine keeps its own state, so two operators can run the same
  action on the same target at once. Keep state, locks and run history in one S3 bucket instead and
  they can't, `runs` shows everyone's runs, and one person can resume another's. See [Sharing state
  between machines](guides/teams.md#sharing-state-between-machines).
- **Rules, plans and windows.** A target can say who may run what, need a plan that someone else
  approved, and allow changes only at agreed times. See [Working in a team](guides/teams.md) and [Safe
  production changes](guides/safe-production-changes.md).
- **Building and releasing.** `zoidberg init` writes a CI workflow that tests every push and a
  release workflow that builds the tool for Linux and macOS when you push a tag such as `v1.0.0`;
  see [Building and releasing](#building-and-releasing).
- **Installing.** Operators install a release: the archive from the repository's releases, or
  `go install github.com/acme-consulting/acme@latest` for a tool whose module has that path.

## Building and releasing

`zoidberg init` writes GitHub Actions workflows and a release setup like zoidberg's own:

- `.github/workflows/ci.yml` runs `go vet` and the tests on every push to `main` and every pull
  request, and checks the release config with GoReleaser, so a broken one fails on a normal push.
- `.github/workflows/release.yml` tests a pushed tag such as `v1.0.0` and publishes a GitHub
  release with GoReleaser. It uses the repository's own `GITHUB_TOKEN`, so a tool whose modules are
  all public needs no secret.
- `.goreleaser.yaml` builds the tool for Linux and macOS, amd64 and arm64, with `checksums.txt`,
  and makes its `--version` print the tag.

They pin their actions and GoReleaser as zoidberg's own workflows do. To release, push a tag:
`git tag v1.0.0 && git push origin v1.0.0`. If you ship the tool another way, delete `release.yml`,
`.goreleaser.yaml` and the GoReleaser step at the end of `ci.yml`.

A project made before `init` wrote the release setup gets `release.yml` and `.goreleaser.yaml` with
`zoidberg release-setup`. It works only when neither file exists, so it never replaces one; it leaves
the project's own CI alone (apart from `--private`, below) and adds `/dist/` to `.gitignore`:

```console
$ zoidberg release-setup
created .goreleaser.yaml and .github/workflows/release.yml
next: commit them, then release with: git tag v1.0.0 && git push origin v1.0.0
```

### If a shared module is private

A tool that imports a private shared-steps module needs one more step in each workflow (CI and
release), or `go mod download` fails. Name the module when you make the tool, and `zoidberg init`
writes the step; repeat the flag for more modules:

```sh
zoidberg init acme --module github.com/acme-consulting/acme --private github.com/acme-consulting/steps
```

For a tool that exists, run `zoidberg release-setup --private github.com/acme-consulting/steps` in it. It
adds the step to `ci.yml` and `release.yml` in place, before the step that runs `actions/setup-go`, and
changes nothing else in them; if the release files don't exist yet, it writes them as well, with the
step. The list you give is the whole list: to add a module, give all of them again, and to remove one,
give the shorter list (the output says what each workflow covered before). To remove them all, delete the
step by hand. If a workflow's step was edited by hand, or the file has no `setup-go` step where `init`
puts it, `release-setup` changes no file and shows the step to paste. Each workflow has this step, after
the checkout and before the first `go` command:

```yaml
      # Go fetches the private modules with git, which sends a read-only token
      # from the repository secret PRIVATE_MODULES_TOKEN to those repositories only.
      - name: Access to private modules
        env:
          PRIVATE_MODULES_TOKEN: ${{ secrets.PRIVATE_MODULES_TOKEN }}
        run: |
          # A token pasted with a newline or spaces would break the header.
          token=$(printf %s "$PRIVATE_MODULES_TOKEN" | tr -d ' \t\r\n')
          if [ -z "$token" ]; then
            echo "::error::Add the repository secret PRIVATE_MODULES_TOKEN: a token with read-only access to the contents of github.com/acme-consulting/steps."
            exit 1
          fi
          auth=$(printf 'x-access-token:%s' "$token" | openssl base64 -A)
          echo "::add-mask::$auth"
          # http.<url> matches whole path segments: the header goes to each
          # repository and not to one whose name only starts the same way.
          git config --global "http.https://github.com/acme-consulting/steps.extraheader" "Authorization: Basic $auth"
          echo "GOPRIVATE=${GOPRIVATE:+$GOPRIVATE,}github.com/acme-consulting/steps" >> "$GITHUB_ENV"
```

- `PRIVATE_MODULES_TOKEN` is a repository secret (Settings, Secrets and variables, Actions) holding a
  fine-grained personal access token, with the modules' owner as its resource owner, access to those
  repositories, and one permission: Contents, read-only. A token can be set to expire; note when to
  renew it. A pull request from a fork gets no secrets, and can't fetch the modules.
- Write each module as it is in your `go.mod`, capital letters included: Go's `GOPRIVATE` and git's
  `http.<url>` setting both match the case exactly.
- A fine-grained token covers the repositories of one owner, so `--private` takes modules of one owner
  and refuses a mix. If your private modules have more than one owner, give the flag one owner's, and
  add a step like this one by hand for each other owner, with a secret of its own.
- `GOPRIVATE` is a comma-separated list, and a line written to `$GITHUB_ENV` replaces the variable for
  the steps after it. The step adds its paths to what an earlier step set (`${GOPRIVATE:+$GOPRIVATE,}`),
  so it must come after them.

Operators need the same on their machines: access to the repository with their own GitHub login (`gh auth
login` followed by `gh auth setup-git` lets git use it over HTTPS; an ssh key works with `git config --global
url."git@github.com:".insteadOf "https://github.com/"`), and the module marked private for Go:

```sh
go env -w GOPRIVATE="$(go env GOPRIVATE),github.com/acme-consulting/steps"
```

## A worked layout

The example is a consultancy, `acme-consulting`, with a client Acme. The code is in this repository:
the shared module is [`examples/shared`](../examples/shared), and Acme's tool is
[`examples/acme`](../examples/acme), which a test runs. To keep the example short, `examples/acme` is
one `main.go` and not the files `zoidberg new` writes.

### The client's repository

`zoidberg init acme --module github.com/acme-consulting/acme` and two `zoidberg new` commands
make everything but the targets file. Each action has a file of its own, and the tool lists them in
`registry.go`:

```text
acme/
├── .github/
├── .gitignore
├── .goreleaser.yaml
├── DOCS.md
├── db_orders_backup_action.go
├── go.mod
├── main.go
├── main_test.go
├── registry.go
├── todo.go
└── web_site_deploy_action.go
```

`.github/workflows` holds the CI and release workflows. `go mod tidy` adds a `go.sum`. `DOCS.md` is the tool's documentation, kept
current by `go run . docs > DOCS.md`. `todo.go` is the step that stands in for steps not yet written.

### The shared steps module

A module of its own, in its own repository, with its own tags:

```go.mod
module github.com/acme-consulting/steps

go 1.27.4

require github.com/TheLoomLabs/zoidberg v0.10.0
```

It holds steps like this one, which writes what a command prints to a file, and is done when the file
exists:

```go
func DumpToFile(name, dest string, command ...string) engine.Step {
	return &shell.Step{
		StepName:  name,
		CheckArgv: []string{"test", "-f", dest},
		// Write to a temporary file and rename it only on success, so a
		// failed command never leaves a file the check accepts (it leaves
		// only the temporary one, which the check ignores).
		ApplyArgv: append([]string{"sh", "-c", `"$@" > "$0.tmp" && mv "$0.tmp" "$0"`, dest}, command...),
	}
}
```

### The client's tool

Acme's `go.mod` requires the shared module at a version, next to zoidberg:

```go.mod
module github.com/acme-consulting/acme

go 1.27.4

require (
	github.com/TheLoomLabs/zoidberg v0.10.0
	github.com/acme-consulting/steps v1.2.0
)
```

(In the example in this repository, the shared module's package is `examples/shared`, imported as
`steps`.) `zoidberg new` writes an action with a `Steps:` stub; here it is replaced by `Params` and
`Build`, which give the shared step Acme's database and paths (`backups` is the directory Acme's backups
are kept in):

```go
Params: []cli.Param{
	{Name: "database", Usage: "the database to dump", Default: "orders"},
},
Build: func(v cli.Values) ([]engine.Step, error) {
	return []engine.Step{
		files.Dir("backup-dir", backups),
		steps.DumpToFile("dump", filepath.Join(backups, v["database"]+".sql"), "pg_dump", "--dbname", v["database"]),
	}, nil
},
```

### The targets file

Each operator has one, or the repository holds a shared one. It says what `staging` and `prod`
mean, and that `prod` asks first and wants a reason:

```json
{
  "default": "staging",
  "targets": {
    "staging": {"settings": {"database": "orders_staging"}},
    "prod": {"confirm": true, "require_reason": true, "settings": {"database": "orders"}}
  }
}
```

With it, `acme --target prod db orders backup --reason "CHG-1234 nightly dump"` dumps the `orders`
database after asking, and `acme db orders backup` dumps `orders_staging`.
