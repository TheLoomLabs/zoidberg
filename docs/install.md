# Install

zoidberg runs on Linux and macOS, on amd64 and arm64; other systems aren't supported. The
`zoidberg` command starts new tools.

## With Go

You need Go 1.27.4 or later, the version in zoidberg's `go.mod`:

<!-- stranger: go-install -->
```sh
go install github.com/TheLoomLabs/zoidberg/cmd/zoidberg@latest
```

## Without Go

This installs the `zoidberg` command without Go. To build the tools it makes (a tool is a small Go program that
you own), you still need Go 1.27.4 or later.

Each release has an archive for each system, `zoidberg_<version>_<os>_<arch>.tar.gz`, and a
`checksums.txt` for them all. The version has no leading `v`: release `v1.2.0` has
`zoidberg_1.2.0_darwin_arm64.tar.gz`. `<os>` is `darwin` (macOS) or `linux`, and `<arch>` is `amd64`
(what `uname -m` calls `x86_64`) or `arm64` (what it calls `aarch64` on Linux, and `arm64` on macOS). An archive holds the `zoidberg` binary, `README.md`
and `LICENSE`.

Download the archive for your system and `checksums.txt` from the [latest
release](https://github.com/TheLoomLabs/zoidberg/releases/latest). On Linux, `curl` needs no account (this
finds the archive for your machine in `checksums.txt`):

<!-- stranger: linux-curl -->
```sh
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
base=https://github.com/TheLoomLabs/zoidberg/releases/latest/download
curl -fsSLO $base/checksums.txt
archive=$(grep -o "zoidberg_[0-9.]*_linux_${arch}\.tar\.gz\$" checksums.txt)
curl -fsSLO $base/$archive
```

Or with the GitHub CLI, which needs `gh auth login` first even for a public repository, here for
macOS on Apple silicon:

```sh
gh release download --repo TheLoomLabs/zoidberg --pattern '*_darwin_arm64.tar.gz' --pattern checksums.txt
```

and for Linux on amd64 (`*_linux_arm64.tar.gz` for arm64):

<!-- stranger: linux-download -->
```sh
gh release download --repo TheLoomLabs/zoidberg --pattern '*_linux_amd64.tar.gz' --pattern checksums.txt
```

Then, in the folder you downloaded to, check the archive against `checksums.txt`, unpack it, and
put `zoidberg` in a folder on your `PATH`. On macOS:

```sh
shasum -a 256 --ignore-missing -c checksums.txt
tar -xzf zoidberg_*_darwin_arm64.tar.gz zoidberg
sudo mv zoidberg /usr/local/bin/
```

On Linux, for either architecture (the one archive you downloaded):

<!-- stranger: linux-install -->
```sh
sha256sum --ignore-missing -c checksums.txt
tar -xzf zoidberg_*_linux_*.tar.gz zoidberg
sudo mv zoidberg /usr/local/bin/
```

The check prints `<archive>: OK`. If it prints `FAILED`, download again.

The checksum only shows that the download is whole. To check that the archive is the one this
repository's release workflow built, verify its build provenance with the GitHub CLI (releases after
v0.11.0 carry it):

```sh
gh attestation verify zoidberg_*_darwin_arm64.tar.gz --repo TheLoomLabs/zoidberg \
  --signer-workflow TheLoomLabs/zoidberg/.github/workflows/release.yml
```

`gh attestation` needs GitHub CLI 2.49.0 or later (`gh --version`). The `gh` that a Linux distribution packages is
often older (Ubuntu 24.04 has 2.45.0, which stops with `unknown command "attestation"`): install a current one from
[GitHub CLI's own packages](https://github.com/cli/cli/blob/trunk/docs/install_linux.md). On Linux:

<!-- stranger: linux-attest -->
```sh
gh attestation verify zoidberg_*_linux_*.tar.gz --repo TheLoomLabs/zoidberg \
  --signer-workflow TheLoomLabs/zoidberg/.github/workflows/release.yml
```

`gh attestation verify` needs the GitHub CLI to be signed in, even for a public repository: run `gh auth login` first,
or it stops asking for credentials. The checksum check above needs no account.

`--signer-workflow` makes it fail for an archive built by any other workflow of the repository.
`checksums.txt` is attested the same way.

Each archive also has `<archive>.sbom.json`: its software bill of materials, in SPDX format, a list of
the Go modules the binary is built from. It is attested too, and listed in `checksums.txt`.

Releases are made as drafts and published only when every file is attached and attested. Releases
from v0.11.1 on are immutable (GitHub's "Immutable releases" setting): once published, their files and
tag can't be changed or deleted. The setting was turned on after the pre-release v0.11.1-rc.1, so neither it
nor the earlier releases are, and someone with write access to the repository could replace a file
of one of them, which is what the attestation check above catches. A release's page says whether it
is immutable.

A binary downloaded with a browser on macOS may be refused when you first run it: neither macOS
binary is notarized by Apple (the Apple-silicon one has an ad-hoc signature, the Intel one none).
Downloads with `gh` or `curl` aren't marked this way. If macOS refuses, remove the mark and run it
again:

```sh
xattr -d com.apple.quarantine zoidberg
```

## The skill for Claude Code and Codex

To describe a procedure in plain words and have Claude Code or Codex write it as a zoidberg tool,
install the zoidberg skill, once, after the command:

```sh
zoidberg skill install
```

It copies the skill to `~/.claude/skills/zoidberg` for Claude Code and `~/.agents/skills/zoidberg` for
Codex, for each of them you use (their folder is in your home folder; `--claude` and `--codex` name
one), and the ones you use find it the next time they start. Run it again after upgrading zoidberg to
bring the skill up to date: it replaces the folder it made. A `zoidberg` folder it did not make, or one
of its own that you edited, is left alone, with the `rm -r` that replaces it. It prints each folder it
wrote and how to undo it, and `--dry-run` shows what it would do without writing.

To keep the skill in a project instead, so a team commits it, run `zoidberg skill install --project`
in the project's folder: it writes `.claude/skills/zoidberg` and `.agents/skills/zoidberg` there. See
[the skill](../skills/README.md) for what it does.

## Check it

`go install` puts `zoidberg` in `$(go env GOPATH)/bin` (or in `$GOBIN`, if it is set). If the shell says
`zoidberg: command not found`, add that folder to your `PATH`:

<!-- stranger: path -->
```sh
export PATH="$PATH:$(go env GOPATH)/bin"
```

`zoidberg --version` prints the installed version, and `zoidberg init` requires that version in the
projects it creates. Before moving a tool to a newer release, read [Upgrading](upgrading.md): what
each release breaks or needs.
