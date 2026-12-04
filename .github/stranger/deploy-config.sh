#!/bin/bash
# Roll out the cache config to an environment and restart the cache.
set -euo pipefail
BASE=${TMPDIR:-/tmp}/stranger-fakesrv
CONF_DIR="$BASE/$ENV/cache"

# Make sure the config directory exists.
mkdir -p "$CONF_DIR"

# Write the config file.
cat > "$CONF_DIR/cache.conf" <<CONF
env=$ENV
max_memory=512mb
CONF

# Check the config parses (needs a key=value per line).
grep -q '^max_memory=' "$CONF_DIR/cache.conf"

# Drain traffic: fails unless the load balancer is reachable.
if [ -z "${LB_READY:-}" ]; then echo "load balancer not reachable (set LB_READY=1)" >&2; exit 1; fi

# Restart the service (simulated with a marker file).
touch "$CONF_DIR/restarted"

# Check the service is up.
test -f "$CONF_DIR/restarted" && echo "cache on $ENV is up"
