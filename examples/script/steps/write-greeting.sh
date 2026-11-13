#!/bin/sh
# Writes "hello <name>" to a file and outputs the file's path as "path".
set -eu
file="${TMPDIR:-/tmp}/zoidberg-script-demo/$ZOIDBERG_PARAM_NAME.txt"
case "$1" in
check)
	[ -f "$file" ] || exit 1
	echo "path=$file" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
apply)
	mkdir -p "$(dirname "$file")"
	echo "hello $ZOIDBERG_PARAM_NAME" >"$file"
	echo "wrote $file"
	echo "path=$file" >>"$ZOIDBERG_OUTPUT_FILE"
	;;
esac
