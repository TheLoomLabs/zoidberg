#!/bin/bash
# Roll the release out to an environment.
set -euo pipefail
ENV="${ENV:-staging}"

# Stop sending traffic to the old release.
lbctl drain "web-$ENV"

# Wait for the drain.
lbctl wait-drained "web-$ENV"

# Switch to the new release.
deployctl switch "web-$ENV"

# Send traffic to the new release.
lbctl enable "web-$ENV"
