# Contributing

Thank you for wanting to improve zoidberg. For a large change, open an issue first, so that you don't
spend time on something that doesn't fit.

## Build and test

You need Go 1.27.4 or later, the version in `go.mod`.

```sh
go build ./...
go test ./...
```

The tests that need a database or another server (PostgreSQL, MySQL, SQL Server, Vault, an S3
server) are behind a build tag. Most download what they need and skip when they can't; the SQL Server
ones need a server, whose address is in `ZOIDBERG_TEST_MSSQL_DSN`:

```sh
go test -tags integration ./...
```

What they download is kept, so it is fetched and unpacked once: the versitygw server in
`zoidberg/versitygw` and the PostgreSQL binaries in `zoidberg/postgres`, both under your user cache
folder (`~/Library/Caches` on macOS, `$XDG_CACHE_HOME` or `~/.cache` on Linux), and the PostgreSQL
archive in `~/.embedded-postgres-go`. Delete any of them to start from nothing; the next run puts them
back.

## The checks CI runs

CI runs these on every pull request, so run them first:

```sh
gofmt -l .                       # prints nothing when all is formatted
go mod tidy -diff                # prints nothing when go.mod and go.sum are tidy
go vet ./...
go vet -tags integration ./...
go test -race ./...
go test -tags integration ./... # the integration tests, without -race
```

Windows is not supported, and CI does not vet for it (that costs about 35 s a run), but the tests that
need Unix say so with a build tag, so `GOOS=windows go vet ./...` (and with `-tags integration`) is clean:
keep it so.

CI also checks the release setup with GoReleaser (`goreleaser check`), and one integration test builds a
new project's release with it: install `goreleaser` to run it. Without it the test is skipped (CI sets
`ZOIDBERG_TEST_GORELEASER`, so that it fails instead).

To try the release build without publishing, install `goreleaser` and `syft` and run
`goreleaser release --snapshot --clean`: CI does this on every pull request and checks that each
archive gets an SBOM. It can't attest or publish; only a real tag does.

To try a change to zoidberg itself in a new tool, install the command from your clone
(`go install ./cmd/zoidberg`) and make the tool with `zoidberg init ops --replace /path/to/your/clone`; that
puts the clone's path in the tool's `go.mod`, so don't share it.

The documentation is tested too: every link and anchor in it, every Go block (it must be code that
is in this repository), and the tables in the reference pages, which must match the code. The skill
in `skills/` is held to the code the same way: `cmd/zoidberg/skill_test.go` checks its format, the
commands, flags and names it uses, and the lint rules it lists. If you
change a flag, a field or a message, the test that fails says which page to update. Add a new page
to git before running the tests, since they read tracked files.

## The recording in the README

The recording at the top of the README (`docs/recording/zoidberg.gif`) is made from a script, not filmed:
`docs/recording/zoidberg.tape` is a [VHS](https://github.com/charmbracelet/vhs) tape that types real
commands into the real tool, built from your checkout. To render it again, when what the tool prints changes,
install Docker and run `docs/recording/render.sh` from anywhere in the clone. It writes the GIF to
`docs/recording/zoidberg.gif` (commit it) and an MP4 to `docs/recording/out/` (not committed). Look at the
result: it should be 20 to 30 seconds, under 2 MB, with nothing on screen that is not the tool's.
The runbook it shows calls `lbctl` and `deployctl`: stand-ins in `docs/recording/bin/` (they change nothing but a few
files under `./.lb`) that the hidden part of the tape puts on PATH. Everything else on screen is the tool's own output,
and nothing is edited out of sight.

The tape must keep running. The Stranger workflow's `recording` job runs the commands the tape types
(`.github/stranger/walkthrough.sh tape`) and checks the tape's syntax with the pinned VHS image
(`docs/recording/Dockerfile` names it, once). A command whose status is not 0 has `# exit N` on the line
above it. Only `Type` and `Enter` run anything, so the check refuses what edits a typed line (Backspace,
Ctrl+C, Tab, a counted Enter...). CI never renders or commits the GIF.

## A pull request

- One concern per pull request: one fix, one feature, or one documentation change, small enough to
  review in one sitting. Something else you notice goes in an issue.
- Say what changed and why, and how you checked it. A behaviour change comes with a test that fails
  without it.
- Keep the commit messages in the style of the history: `feat(cli): ...`, `fix(engine): ...`,
  `docs: ...`, `test: ...`, `refactor: ...`.
- Don't bump versions: the maintainers make the releases. A change that breaks something, or needs
  something of a tool built with zoidberg, gets a note in [Upgrading](docs/upgrading.md).
- Don't commit secrets, tokens or personal paths. Report a vulnerability as [SECURITY.md](SECURITY.md)
  says, not in a pull request.

## How a release is made and verified

A maintainer pushes a `v*` tag. `.github/workflows/release.yml` then runs three jobs: the unit tests
(read-only token); GoReleaser, which uploads the archives, `checksums.txt` and one SBOM per archive to
a **draft** release; and a last job, the only one that can sign, which downloads the draft's files,
checks them with `sha256sum -c checksums.txt`, attests them (`actions/attest-build-provenance`) and
publishes the release. Users verify with `gh attestation verify`, as [Install](docs/install.md) shows.
A tag with a suffix such as `v1.2.0-rc.1` becomes a pre-release.

Dependabot proposes one grouped pull request a week for Go modules and one for the GitHub Actions
(`.github/dependabot.yml`). Actions are pinned by commit SHA with the version in a comment; keep that
form. The workflows `zoidberg init` writes take the same pins, which Dependabot doesn't see: on its
Actions pull request, `TestReleasePinsMatchOurs` fails and says so; run
`go test ./cmd/zoidberg -run TestReleasePinsMatchOurs -update-pins` on the branch and commit what it
changes in `cmd/zoidberg/release.go`. A Go module update that changes what a tool prints (the `--help`
test on the parameters page fails) isn't taken until someone has decided it is acceptable: pflag v1.1.0
is ignored for that reason. Dependabot can't update two pins: GoReleaser's `version:` (in `release.yml` and `ci.yml`) and the
syft version in the "Install syft" steps of those two files. Change them by hand, together, and run the
snapshot.
