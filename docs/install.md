# Install

zoidberg runs on Linux and macOS, on amd64 and arm64; other systems aren't supported. The
`zoidberg` command starts new tools. While the repository is private, every way of
installing it needs your GitHub access, and Go needs to know the module is private. This adds
it to your `GOPRIVATE` and keeps what is already there:

```sh
go env -w GOPRIVATE="$(go env GOPRIVATE),github.com/TheLoomLabs/*"
```

Install it with Go:

```sh
go install github.com/TheLoomLabs/zoidberg/cmd/zoidberg@latest
```

Or, once a release exists, download the archive for your OS and architecture (Linux or
macOS, amd64 or arm64) from the repository's Releases page, check it against
`checksums.txt`, and put the `zoidberg` binary on your `PATH`. With the GitHub CLI:

```sh
gh release download --repo TheLoomLabs/zoidberg --pattern '*_darwin_arm64.tar.gz' --pattern checksums.txt
shasum -a 256 --ignore-missing -c checksums.txt
tar -xzf zoidberg_*_darwin_arm64.tar.gz zoidberg
```

`zoidberg --version` prints the installed version, and `zoidberg init` requires that version
in the projects it creates. Before moving a tool to a newer release, read
[Upgrading](upgrading.md): what each release breaks or needs.
