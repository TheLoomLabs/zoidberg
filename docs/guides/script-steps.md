# Script steps

`script.Step` turns a script you already have into a step, in any language, as long as it
answers `check` and `apply`. In the example tool, [`examples/guide`](../../examples/guide):

```go
engine.Purpose(&script.Step{
	StepName: "upload",
	Path:     filepath.Join(stepsDir, "upload.sh"),
	Secrets:  map[string]string{"UPLOAD_TOKEN": "env:GUIDE_UPLOAD_TOKEN"},
}, "the CDN serves the release from its upload"),
```

(`engine.Purpose` gives the step a line on why it is there, for the
[docs](documenting-actions.md#documenting-an-action).)

The step runs `Path`, then `Args`, then the word `check` or `apply`. For a script that needs an
interpreter, set `Path: "python3", Args: []string{"rotate.py"}`. The script is
[`examples/guide/steps/upload.sh`](../../examples/guide/steps/upload.sh):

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

**Exit codes.** `check` exits 0 when the step is done and 1 when it isn't; anything else is an
error that fails the step. `apply` exits 0 on success; anything else is an error. The script
above reads the build step's output only in `apply`: in a dry run, `check` runs before the
build has made one.

**Environment.** The script gets the tool's environment, without any `ZOIDBERG_` variables
it inherited, plus:

| Variable | Value |
|---|---|
| `ZOIDBERG_PARAM_<NAME>` | each of the action's parameters |
| `ZOIDBERG_OUTPUT_<STEP>_<KEY>` | each output earlier steps set |
| `ZOIDBERG_OUTPUT_FILE` | a file to write this step's outputs to |
| each name in `Secrets` | the secret its reference resolves to |

Names are upper-cased, with every character other than ASCII letters, digits and `_` replaced by
`_`: the build step's output `dir` is `ZOIDBERG_OUTPUT_BUILD_DIR`, and the parameter `version` is
`ZOIDBERG_PARAM_VERSION`. Two names that end up the same are an error.

**Outputs.** Write `KEY=VALUE` lines to `$ZOIDBERG_OUTPUT_FILE`, in `apply` or in a `check` that
exits 0 or 1; the script above writes `url` in both, as a check that says done should. A value
runs to the end of its line. An output is refused when it contains one of the step's secrets,
a NUL byte, or more than 64 KiB: later scripts get each output as an environment variable,
and Linux limits one to 128 KiB. Every earlier output goes to every later script step, so keep them
few and small.

**Secrets** reach the script only in its environment, never its command line, which other users
of the machine can see. They are resolved on every run of the script, `check` included, which
is why the dry run above failed without the token.

**Output.** The script's stdout goes to the tool's stdout (stderr with `--output json`) and its
stderr to the tool's stderr, both after it exits, with its secrets replaced by `[redacted]`;
so do errors. Only the first 1 MiB of each is kept, followed by `[output cut at 1 MiB]` when it
reached that.

**Stopping.** A Ctrl-C typed on the terminal reaches the script and everything it runs, since
scripts stay in the tool's process group (so that `sudo` and `ssh` in them can still ask for a
password). A SIGINT, SIGTERM or SIGHUP sent only to the tool, or the step's timeout, stops the
script and everything it started that is still running under it, background processes
(`cmd &`) included, except processes it can't signal, such as what `sudo` runs, and ones that
left its process tree, such as a daemon.

[`examples/script`](../../examples/script) has a second example, with two scripts that pass an
output from one to the other.
