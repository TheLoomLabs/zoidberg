#!/bin/sh
# Checks each release named on the command line for drift: one run of the
# tool per release. The runs' JSON events go to drift.json, each run's
# start event naming its release, and what the tool says to a person to
# drift.log. Exits 1 if any release would change or its check failed,
# and 2 when no release is named.
set -u
if [ $# -eq 0 ]; then
	echo "usage: $0 release..." >&2
	exit 2
fi
: >drift.json
: >drift.log
status=0
for release in "$@"; do
	./guide site release deploy --version "$release" --dry-run --exit-code --output json \
		>>drift.json 2>>drift.log </dev/null
	code=$?
	case $code in
	0) printf '%s: as deployed\n' "$release" ;;
	5) printf '%s: would change\n' "$release"; status=1 ;;
	*) printf '%s: failed with exit code %s, see drift.log\n' "$release" "$code"; status=1 ;;
	esac
done
exit $status
