#!/usr/bin/env sh
# Tests for tools/fetch_web.sh against a local fake release (file:// URLs), so
# nothing touches the network or internal/webui/dist.
set -u

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
script="$here/fetch_web.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM
fail=0

check() { # check NAME CONDITION-EXIT-STATUS
	if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}

sha() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d ' ' -f 1; else shasum -a 256 "$1" | cut -d ' ' -f 1; fi
}

release="$work/release"
mkdir -p "$release" "$work/site/assets"
echo '<html>real ui</html>' > "$work/site/index.html"
echo 'code' > "$work/site/main.dart.js"
echo 'img' > "$work/site/assets/a.png"
tar -czf "$release/dlm-web-v9.9.9.tar.gz" -C "$work/site" .
sha "$release/dlm-web-v9.9.9.tar.gz" > "$release/dlm-web-v9.9.9.tar.gz.sha256"

run() { WEB_VERSION=v9.9.9 WEB_BASE_URL="file://$release" WEB_DEST="$1" sh "$script" >"$work/out" 2>&1; }

# A good release unpacks, keeps .gitkeep and drops what was there before.
dest="$work/dest1"; mkdir -p "$dest"; touch "$dest/.gitkeep"; echo old > "$dest/stale.js"
run "$dest"; check "good release: exit 0" $?
[ -f "$dest/index.html" ] && [ -f "$dest/assets/a.png" ]; check "good release: files unpacked" $?
[ ! -e "$dest/stale.js" ]; check "good release: old files removed" $?
[ -e "$dest/.gitkeep" ]; check "good release: .gitkeep kept" $?
grep -q 'real ui' "$dest/index.html"; check "good release: content is the release's" $?

# A wrong checksum is refused and changes nothing.
echo 0000000000000000000000000000000000000000000000000000000000000000 > "$release/dlm-web-v9.9.9.tar.gz.sha256"
dest="$work/dest2"; mkdir -p "$dest"; echo keep > "$dest/keep.js"
run "$dest"; [ $? -ne 0 ]; check "bad checksum: refused" $?
[ -f "$dest/keep.js" ] && [ ! -e "$dest/index.html" ]; check "bad checksum: destination untouched" $?
grep -q 'checksum mismatch' "$work/out"; check "bad checksum: says why" $?
sha "$release/dlm-web-v9.9.9.tar.gz" > "$release/dlm-web-v9.9.9.tar.gz.sha256"

# An archive with a parent-relative path is refused, even with a right checksum.
mkdir -p "$work/evil/sub"; echo x > "$work/evil/index.html"
( cd "$work/evil/sub" && tar -czf "$release/dlm-web-v9.9.9.tar.gz" -P ../index.html ) 2>/dev/null
sha "$release/dlm-web-v9.9.9.tar.gz" > "$release/dlm-web-v9.9.9.tar.gz.sha256"
dest="$work/dest3"; mkdir -p "$dest"
run "$dest"; [ $? -ne 0 ]; check "unsafe path: refused" $?
[ ! -e "$dest/index.html" ] && [ ! -e "$work/evil/sub/../index.html.out" ]; check "unsafe path: nothing unpacked" $?

# An archive without index.html is refused.
mkdir -p "$work/noindex"; echo x > "$work/noindex/a.js"
tar -czf "$release/dlm-web-v9.9.9.tar.gz" -C "$work/noindex" .
sha "$release/dlm-web-v9.9.9.tar.gz" > "$release/dlm-web-v9.9.9.tar.gz.sha256"
dest="$work/dest4"; mkdir -p "$dest"
run "$dest"; [ $? -ne 0 ]; check "no index.html: refused" $?

# A missing release fails; "none" and an empty pin do nothing.
WEB_VERSION=v0.0.1 WEB_BASE_URL="file://$work/nowhere" WEB_DEST="$work/dest5" sh "$script" >"$work/out" 2>&1; [ $? -ne 0 ]; check "missing release: fails" $?
WEB_VERSION=none WEB_DEST="$work/dest6" sh "$script" >"$work/out" 2>&1; check "pin none: exit 0" $?
[ ! -e "$work/dest6" ]; check "pin none: nothing created" $?

exit $fail
