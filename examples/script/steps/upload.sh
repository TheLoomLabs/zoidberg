#!/bin/sh
# Pretends to upload the file the write-greeting step wrote, with an API
# token that comes from a secret reference. It prints the token to show that
# the run's output redacts it; a real script wouldn't.
set -eu
# In a dry run write-greeting hasn't run, so there is no path yet: not done.
file="${ZOIDBERG_OUTPUT_WRITE_GREETING_PATH:-}"
case "$1" in
check)
	[ -n "$file" ] && [ -f "$file.uploaded" ] || exit 1
	;;
apply)
	echo "uploading $file with token $API_TOKEN"
	touch "$file.uploaded"
	;;
esac
