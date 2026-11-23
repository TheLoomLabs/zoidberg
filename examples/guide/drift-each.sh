#!/bin/sh
# Checks each release named on the command line for drift: one run of the
# tool per release. The runs' JSON events go to drift.json, each run's
# start event naming its release, and what the tool says to a person to
# drift.log. Exits 1 if any release would change or its check failed.
set -u
: >drift.json
: >drift.log
status=0
for release in "$@"; do
	./guide site release deploy --version "$release" --dry-run --exit-code --output json \
		>>drift.json 2>>drift.log </dev/null
	code=$?
	case $code in
	0) echo "$release: as deployed" ;;
	5) echo "$release: would change"; status=1 ;;
	*) echo "$release: failed with exit code $code, see drift.log"; status=1 ;;
	esac
done
exit $status
