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
