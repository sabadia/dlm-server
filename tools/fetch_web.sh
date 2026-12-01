#!/usr/bin/env sh
# Download the web UI pinned in packaging/web-version from the dlm-app release
# and unpack it into internal/webui/dist, where the daemon embeds it.
#
#   tools/fetch_web.sh            use the pinned version
#   WEB_VERSION=v0.9.0 tools/fetch_web.sh
#
# WEB_REPO, WEB_BASE_URL and WEB_DEST override where it downloads from and where
# it unpacks (tools/fetch_web_test.sh uses them).
#
# With the pin set to "none" (or empty) nothing is fetched and the daemon is
# built with the placeholder page. The archive's checksum is verified, and an
# archive with an absolute or parent-relative path is refused.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
dest=${WEB_DEST:-$root/internal/webui/dist}
version=${WEB_VERSION:-$(tr -d '[:space:]' < "$root/packaging/web-version")}

if [ -z "$version" ] || [ "$version" = none ]; then
	echo "fetch_web: no web UI version is pinned; the build keeps the placeholder page"
	exit 0
fi

repo=${WEB_REPO:-sabadia/dlm-app}
base=${WEB_BASE_URL:-https://github.com/$repo/releases/download/$version}
archive="dlm-web-$version.tar.gz"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "fetch_web: $repo $version"
# Not --retry: some curl versions then report success after an HTTP error, so
# every download is checked for a non-empty file as well as for the exit status.
download() {
	curl -fsSL -o "$2" "$1" || {
		echo "fetch_web: cannot download $1" >&2
		exit 1
	}
	if [ ! -s "$2" ]; then
		echo "fetch_web: $1 gave no data" >&2
		exit 1
	fi
}
download "$base/$archive" "$tmp/$archive"
download "$base/$archive.sha256" "$tmp/$archive.sha256"

want=$(cut -d ' ' -f 1 "$tmp/$archive.sha256")
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$archive" | cut -d ' ' -f 1)
else
	got=$(shasum -a 256 "$tmp/$archive" | cut -d ' ' -f 1)
fi
if [ "$want" != "$got" ]; then
	echo "fetch_web: checksum mismatch for $archive (want $want, got $got)" >&2
	exit 1
fi

if tar -tzf "$tmp/$archive" | grep -Eq '^/|(^|/)\.\.(/|$)'; then
	echo "fetch_web: $archive holds an unsafe path" >&2
	exit 1
fi

find "$dest" -mindepth 1 ! -name .gitkeep -delete
tar -xzf "$tmp/$archive" -C "$dest" --no-same-owner
if [ ! -f "$dest/index.html" ]; then
	echo "fetch_web: $archive has no index.html at its top level" >&2
	exit 1
fi
echo "fetch_web: unpacked into $dest"
