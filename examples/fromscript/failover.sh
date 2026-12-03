#!/bin/bash
# Fail the primary over to the standby.
set -euo pipefail

cd /srv/db

log() { echo "$(date) $*"; }

# Stop the writers on the old primary.
ssh "$PRIMARY" systemctl stop orders-api \
  && log "writers stopped"

# Promote.
for h in $STANDBY; do
  ssh "$h" pg_ctl promote
done

curl -fsS -X POST "https://hooks.example.com?token=$DB_TOKEN" -d "done: $1"
