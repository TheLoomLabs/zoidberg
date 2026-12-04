#!/usr/bin/env bash
# Renders the recording from docs/recording/zoidberg.tape in Docker: the GIF the README shows
# (docs/recording/zoidberg.gif, committed) and an MP4 (docs/recording/out/, not committed).
# The tape runs the real tool, built from this checkout. Needs Docker and the network.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
mkdir -p docs/recording/out
# The container writes there as another user than yours (on Linux, uid 1000).
chmod a+rwx docs/recording/out
docker build -f docs/recording/Dockerfile -t zoidberg-recording .
# A neutral host name and home folder, so that nothing of this machine is on the screen.
docker run --rm --hostname demo -e HOME=/home/sre -v "$PWD/docs/recording/out:/out" -w /out \
  zoidberg-recording /src/docs/recording/zoidberg.tape
cp docs/recording/out/zoidberg.gif docs/recording/zoidberg.gif
ls -l docs/recording/zoidberg.gif docs/recording/out/zoidberg.mp4
