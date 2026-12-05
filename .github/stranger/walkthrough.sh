#!/usr/bin/env bash
# What a newcomer does on Linux, with the commands taken from the documents (see
# internal/docblock): the job runs this in a clean environment, with nothing of
# the checkout on PATH.
#
#   walkthrough.sh release     install.md: the release binary, its checksum and attestation
#   walkthrough.sh goinstall   install.md: go install ...@latest
#   walkthrough.sh walk        the demo, getting started, starting from a script, recording:
#                              on a binary built from the checkout
#   walkthrough.sh tape        the commands docs/recording/zoidberg.tape types (the README's
#                              recording), on a binary built from the checkout
#
# Needs: REPO (the checkout), DOCBLOCK (the built internal/docblock), GH_TOKEN for release.
set -euo pipefail

mode=${1:?usage: walkthrough.sh release|goinstall|walk|tape}
: "${REPO:?}" "${DOCBLOCK:?}"

# A clean HOME, GOPATH and PATH: only what a newcomer has (Go, and the system's own tools).
if [ -z "${STRANGER_CLEAN:-}" ]; then
  gobin=$(dirname "$(command -v go)")
  exec env -i STRANGER_CLEAN=1 HOME="$(mktemp -d)" PATH="$gobin:/usr/local/bin:/usr/bin:/bin" \
    REPO="$REPO" DOCBLOCK="$DOCBLOCK" GH_TOKEN="${GH_TOKEN:-}" GITHUB_ACTIONS="${GITHUB_ACTIONS:-}" bash "$0" "$@"
fi

OUT=$(mktemp)
# fail MESSAGE: stops. On GitHub Actions the message and the end of the last output are also an
# error annotation, which anyone can read on the run's page without signing in.
fail() {
  echo "STRANGER FAILED: $*" >&2
  if [ -n "${GITHUB_ACTIONS:-}" ]; then
    local detail
    detail=$(tail -n 12 "$OUT" 2>/dev/null | cut -c1-300 | awk 'BEGIN { ORS = "%0A" } { gsub(/%/, "%25"); gsub(/\r/, ""); print }')
    echo "::error title=stranger::$* %0A$detail"
  fi
  exit 1
}

# doc_text FILE NAME: the block of a document, as written.
doc_text() { "$DOCBLOCK" text "$REPO/$1" "$2"; }

# doc_run FILE NAME: runs the commands of a block of a document, each as the document
# writes it, expecting the exit status the document shows (a command whose output the
# document ends with "exit status 1" must fail). Their output is shown, and kept in $OUT
# for the checks that follow.
doc_run() {
  local cmds
  cmds=$("$DOCBLOCK" cmds "$REPO/$1" "$2") || fail "the block $2 of $1"
  : > "$OUT"
  run_cmds "$1: $2" "$cmds"
}

# run_cmds WHERE CMDS: runs "<status><TAB><command>" lines (what docblock prints for a block of a
# document, or for a tape), each in this shell, and fails when one exits with another status.
run_cmds() {
  local where=$1 cmds=$2 want cmd rc
  while IFS=$'\t' read -r want cmd; do
    echo "+ $cmd   ($where)"
    if [ "$cmd" = "go mod tidy" ] && [ -n "${STRANGER_REPLACE:-}" ]; then
      # Not in the document: the tool's library is this checkout, so that what a change
      # makes `new` write is built against the change. It comes before tidy, which would
      # otherwise take the latest release.
      echo "+ go mod edit -replace github.com/TheLoomLabs/zoidberg=$REPO   (not in the document: the tool is built against this checkout)"
      go mod edit -replace "github.com/TheLoomLabs/zoidberg=$REPO"
    fi
    set +e
    eval "$cmd" </dev/null > "$OUT.one" 2>&1
    rc=$?
    set -e
    cat "$OUT.one" | tee -a "$OUT" | tail -n 40
    [ "$rc" = "$want" ] || fail "'$cmd' ($where) exited $rc; it should exit $want"
  done <<< "$cmds"
}

# has TEXT: the output of the last doc_run or run has TEXT.
has() { grep -qF -- "$1" "$OUT" || { cat "$OUT"; fail "the output doesn't say: $1"; }; }
hasnt() { ! grep -qF -- "$1" "$OUT" || { cat "$OUT"; fail "the output says what it should not: $1"; }; }

# run CMD...: a command the document doesn't write, with its output kept in $OUT; the
# status it must exit with is in WANT (default 0).
run() {
  local rc
  echo "+ $*"
  set +e
  "$@" </dev/null > "$OUT" 2>&1
  rc=$?
  set -e
  cat "$OUT"
  [ "$rc" = "${WANT:-0}" ] || fail "'$*' exited $rc, wanted ${WANT:-0}"
}

onpath() { # onpath WHERE: zoidberg resolves to WHERE
  [ "$(command -v zoidberg)" = "$1" ] || fail "zoidberg is $(command -v zoidberg || echo 'not found'), not $1"
  zoidberg --version
}

case $mode in
release)
  # The download that needs no account, then the checksum, the unpacking and the attestation.
  curled=$(mktemp -d); cd "$curled"
  doc_run docs/install.md linux-curl
  doc_run docs/install.md linux-install
  doc_run docs/install.md linux-attest
  # The same archive by the GitHub CLI, which the job's token lets sign in.
  ghdir=$(mktemp -d); cd "$ghdir"
  doc_run docs/install.md linux-download
  cmp "$curled"/zoidberg_*_linux_amd64.tar.gz "$ghdir"/zoidberg_*_linux_amd64.tar.gz || fail "curl and gh downloaded different archives"
  onpath /usr/local/bin/zoidberg
  latest=$(gh release view --repo TheLoomLabs/zoidberg --json tagName --jq .tagName)
  zoidberg --version | grep -qF "${latest#v}" || fail "zoidberg --version doesn't say the latest release, $latest"
  ;;

goinstall)
  doc_run docs/install.md go-install
  doc_run docs/install.md path
  onpath "$(go env GOPATH)/bin/zoidberg"
  zoidberg --version | grep -q . || fail "zoidberg --version says nothing"
  ;;

walk)
  # The binary of this checkout, which is what a change is tested with.
  (cd "$REPO" && go install ./cmd/zoidberg)
  doc_run docs/install.md path
  onpath "$(go env GOPATH)/bin/zoidberg"
  want=$(git -C "$REPO" rev-parse HEAD)
  go version -m "$(command -v zoidberg)" | grep -qF "vcs.revision=$want" || fail "zoidberg is not built from the checkout at $want"

  # The script of from-a-script.md writes under here: a walk starts from nothing, and leaves nothing for
  # the next one (a second local run would find the directory made and say the steps are done).
  rm -rf "${TMPDIR:-/tmp}/stranger-fakesrv"
  trap 'rm -rf "${TMPDIR:-/tmp}/stranger-fakesrv"' EXIT

  # try-the-demo.md
  cd "$REPO"
  rm -rf "${TMPDIR:-/tmp}/zoidberg-demo"
  doc_run docs/try-the-demo.md demo-config;   has "dir="
  doc_run docs/try-the-demo.md demo-dry-run;  has "would-apply publish"
  doc_run docs/try-the-demo.md demo-run;      has "failed      publish"; has "DEMO_PUBLISH_OK=1"
  doc_run docs/try-the-demo.md demo-resume;   has "resumed     create-dir"; has "applied     publish"
  doc_run docs/try-the-demo.md demo-again;    has "skipped     publish"
  test -s "${XDG_STATE_HOME:-$HOME/.local/state}/demo/notes/site/publish/audit.jsonl" || fail "no audit log of the demo where the document says"
  rm -rf "${TMPDIR:-/tmp}/zoidberg-demo"

  # getting-started.md, on a tool made here
  STRANGER_REPLACE=1
  cd "$(mktemp -d)"
  doc_run docs/getting-started.md gs-init
  doc_run docs/getting-started.md gs-new;     has "failed      todo"
  doc_text docs/getting-started.md gs-action > app_backup_run_action.go
  doc_run docs/getting-started.md gs-docs
  doc_run docs/getting-started.md gs-dry;     has "would-apply archive"
  doc_run docs/getting-started.md gs-run;     has "failed      archive"
  doc_run docs/getting-started.md gs-resume;  has "resumed     backups-dir"; has "applied     archive"
  doc_run docs/getting-started.md gs-again;   has "skipped     archive"
  doc_run docs/getting-started.md gs-runs
  [ "$(grep -c 'app backup run' "$OUT")" = 3 ] || { cat "$OUT"; fail "runs doesn't list the three runs the document says"; }
  run go test ./...

  # from-a-script.md: the document's own script
  doc_text docs/guides/from-a-script.md failover-script > failover.sh
  doc_run docs/guides/from-a-script.md failover-new
  has "with 3 steps from failover.sh"
  run go build -o ops .
  run ./ops db cluster failover --help; has "--primary"; has "--standby"; has "--arg1"; has "Fail the primary over to the standby."

  # from-a-script.md: a script of the kind the stranger had, with a step that fails
  cp "$REPO/.github/stranger/deploy-config.sh" .
  run zoidberg new app deploy run --from deploy-config.sh
  run go build -o ops .
  run ./ops app deploy run --help; has "Roll out the cache config to an environment"; has "--lb-ready"; has "--env"
  run ./ops app deploy run --env stg --dry-run; has "would-apply make-sure-config-directory"
  # "Writing a check": the document's generated step is what the importer wrote, and its filled-in one works.
  doc_text docs/guides/from-a-script.md generated-step > "$OUT.gen"
  doc_text docs/guides/from-a-script.md filled-step > "$OUT.filled"
  python3 -I - "$OUT.gen" "$OUT.filled" app_deploy_run_action.go <<'PY' || fail "the step the document says is generated is not in app_deploy_run_action.go"
import sys
gen, filled, path = (open(sys.argv[1]).read().splitlines(), open(sys.argv[2]).read().splitlines(), sys.argv[3])
src = open(path).read().split("\n")
for i in range(len(src) - len(gen) + 1):
    if [l.strip() for l in src[i:i + len(gen)]] == [l.strip() for l in gen]:
        indent = src[i][:len(src[i]) - len(src[i].lstrip())]
        src[i:i + len(gen)] = [indent + l.replace("\t", "\t") for l in filled]
        open(path, "w").write("\n".join(src))
        break
else:
    sys.exit("the step the document says is generated is not in " + path)
PY
  run go build -o ops .
  run ./ops app deploy run --env stg --dry-run; has "would-apply make-sure-config-directory"
  WANT=1 run ./ops app deploy run --env stg
  has "load balancer not reachable (set LB_READY=1)"; has "deploy-config.sh line"; hasnt "pipefail"; hasnt "bash -c"
  # --resume continues the run that failed, with its own values: what finished is not run again, and it fails again at the same step.
  WANT=1 run ./ops app deploy run --env stg --resume
  has "resumed     make-sure-config-directory"; has "load balancer not reachable"
  # The cause is fixed by a value from the environment. A run is kept by its values, so there is no run with
  # these ones to resume: the error says so, names the variable and gives the two ways on.
  LB_READY=1 WANT=2 run ./ops app deploy run --env stg --resume
  has 'lb-ready was "", now "1" (from $LB_READY)'; has "to start a new run with these values"; has "to go on with that run as it was"
  # The first way, a new run: it works, and the record holds the value the step saw.
  LB_READY=1 run ./ops app deploy run --env stg
  has '(lb-ready from $LB_READY)'; has "cache on stg is up"
  run ./ops runs; has "app deploy run"; has "lb-ready=1"
  id=$(grep -oE '[0-9a-f]{8}' "$OUT" | head -1)
  run ./ops runs show "$id"; has "make-sure-config-directory"
  run ./ops app deploy run --env stg --dry-run; has "would-skip  make-sure-config-directory"

  # recording-a-session.md: a session fed to record from a pipe (there is no terminal here)
  printf 'echo recorded one\nmkdir -p recorded-dir\nexit\n' > session.txt
  echo "+ zoidberg record app cleanup run --shell bash < session.txt"
  set +e; zoidberg record app cleanup run --shell bash < session.txt > "$OUT" 2>&1; rc=$?; set -e
  cat "$OUT"
  [ "$rc" = 0 ] || fail "zoidberg record from a pipe exited $rc"
  has "recorded 2 commands"; has "created app_cleanup_run_action.go"
  run go build -o ops .
  run ./ops app cleanup run --dry-run; has "would-apply"
  ;;

tape)
  # The README's recording: what its tape types, in the order it types it (internal/docblock reads
  # the tape), with the library of the tool it makes taken from this checkout (ZB_SRC, as in the
  # image the recording is made in).
  (cd "$REPO" && go install ./cmd/zoidberg)
  export PATH="$(go env GOPATH)/bin:$PATH" ZB_SRC="$REPO"
  cmds=$("$DOCBLOCK" tape "$REPO/docs/recording/zoidberg.tape") || fail "reading docs/recording/zoidberg.tape"
  : > "$OUT"
  run_cmds docs/recording/zoidberg.tape "$cmds"
  # What the recording says happens, still happens.
  has "(runbook.sh line"; has "resumed     stop-sending-traffic-old-release"; has "web-staging: in service"
  ;;

*) fail "unknown mode $mode" ;;
esac
echo "STRANGER OK: $mode"
