#!/usr/bin/env sh
# shellcheck disable=SC2319,SC2181,SC1007
# (the checks below deliberately read the exit status of the command or test just before them)
# Tests for scripts/install.sh against a fake release served over file:// URLs.
# HOME and the XDG dirs are redirected into a temp dir and package-manager and PATH
# detection is switched off, so nothing touches the network, a real install or the
# daemon the developer runs on 17171.
set -u

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
script="$here/install.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM
fail=0

check() { # check NAME EXIT-STATUS
	if [ "$2" -eq 0 ]; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}
has() { grep -q -- "$2" "$1"; } # has FILE TEXT

sha() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d ' ' -f 1; else shasum -a 256 "$1" | cut -d ' ' -f 1; fi
}

rel="$work/release"
mk() { # mk REPO TAG: makes the release directory
	mkdir -p "$rel/$1/releases/download/$2"
	printf '%s\n' "$2" >"$rel/$1/latest"
}

# A fake dlm that records what it is asked to do.
stub() { # stub DEST VERSION
	cat >"$1" <<EOF
#!/bin/sh
echo "\$*" >>"\$HOME/calls.log"
case "\$1" in
--version) echo "dlm version $2" ;;
web) echo "http://127.0.0.1:17999/" ;;
esac
exit 0
EOF
	chmod 755 "$1"
}

sums() { # sums DIR FILE-OF-SUMS FILE...
	d=$1 out=$2
	shift 2
	: >"$d/$out"
	for f in "$@"; do printf '%s  %s\n' "$(sha "$d/$f")" "$f" >>"$d/$out"; done
}

build_release() { # build_release SERVER-VER APP-VER EXT-VER
	sv=$1 av=$2 ev=$3
	rm -rf "$rel" "$work/stage"
	mk sabadia/dlm-server "v$sv"
	d="$rel/sabadia/dlm-server/releases/download/v$sv"
	mkdir -p "$work/stage/cli/completions"
	stub "$work/stage/cli/dlm" "$sv"
	for c in dlm.bash _dlm dlm.fish; do echo "# $c" >"$work/stage/cli/completions/$c"; done
	tar -czf "$d/dlm_${sv}_linux_amd64.tar.gz" -C "$work/stage/cli" dlm completions
	sums "$d" "dlm_${sv}_checksums.txt" "dlm_${sv}_linux_amd64.tar.gz"

	mk sabadia/dlm-download-manager "v$av"
	d="$rel/sabadia/dlm-download-manager/releases/download/v$av"
	mkdir -p "$work/stage/app/DLM/data/flutter_assets/assets/icon"
	printf '#!/bin/sh\nexit 0\n' >"$work/stage/app/DLM/dlm_app"
	chmod 755 "$work/stage/app/DLM/dlm_app"
	echo png >"$work/stage/app/DLM/data/flutter_assets/assets/icon/dlm_128.png"
	tar -czf "$d/DLM_${av}_linux_x64.tar.gz" -C "$work/stage/app" DLM
	sums "$d" SHA256SUMS "DLM_${av}_linux_x64.tar.gz"

	mk sabadia/dlm-extension "v$ev"
	d="$rel/sabadia/dlm-extension/releases/download/v$ev"
	echo xpi >"$d/dlm-extension-$ev-firefox.xpi"
	mkdir -p "$work/stage/ext"
	echo '{}' >"$work/stage/ext/manifest.json"
	(cd "$work/stage/ext" && zip -q -r "$d/dlm-extension-$ev-chrome.zip" .)
	sums "$d" SHA256SUMS "dlm-extension-$ev-firefox.xpi" "dlm-extension-$ev-chrome.zip"
}

# fresh_home: a clean fake user environment
fresh_home() {
	rm -rf "${work:?}/home"
	mkdir -p "$work/home"
	HOME="$work/home"
	export HOME
	unset XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME
}

run() { # run ARGS...: the installer, as a Linux amd64 machine, from the fake release
	DLM_INSTALL_BASE_URL="file://$rel" DLM_INSTALL_OS=linux DLM_INSTALL_ARCH=amd64 DLM_INSTALL_DETECT=0 DLM_INSTALL_NO_TTY=1 \
		sh "$script" "$@" >"$work/out" 2>&1
}

build_release 9.9.9 8.8.8 7.7.7
fresh_home

# cli: install, files and receipt
run install cli
check "install cli exits 0" $?
[ -x "$HOME/.local/bin/dlm" ]
check "cli binary is in ~/.local/bin" $?
has "$HOME/.config/dlm/installer.state" "cli.version=9.9.9"
check "receipt records the version" $?
[ -f "$HOME/.local/share/bash-completion/completions/dlm" ] && [ -f "$HOME/.local/share/zsh/site-functions/_dlm" ] && [ -f "$HOME/.config/fish/completions/dlm.fish" ]
check "shell completions are installed" $?

# idempotent
run install cli
check "reinstall exits 0" $?
has "$work/out" "already installed"
check "reinstall says it is already installed" $?

# status
run status
has "$work/out" "cli .*9.9.9"
check "status lists the cli version" $?

# update to a newer release
build_release 9.9.10 8.8.8 7.7.7
run update cli
check "update cli exits 0" $?
has "$HOME/.config/dlm/installer.state" "cli.version=9.9.10"
check "update records the new version" $?
has "$HOME/calls.log" "system stop"
check "update stops the daemon first" $?

# update of something not installed does nothing and does not fail
run update app
check "update of an absent app exits 0" $?
has "$work/out" "not installed"
check "update of an absent app says so" $?

# web = cli + service
fresh_home
run install web
check "install web exits 0" $?
has "$HOME/calls.log" "service install"
check "web installs the login service" $?
has "$work/out" "http://127.0.0.1:17999/"
check "web prints the web UI address" $?

# --no-service
fresh_home
run install web --no-service
check "web --no-service exits 0" $?
! has "$HOME/calls.log" "service install"
check "web --no-service skips the service" $?

# app (Linux, user-local)
fresh_home
run install app
check "install app exits 0" $?
[ -x "$HOME/.local/opt/dlm/dlm_app" ]
check "app is unpacked under ~/.local/opt/dlm" $?
[ -L "$HOME/.local/bin/dlm-app" ]
check "app launcher link exists" $?
has "$HOME/.local/share/applications/io.github.sabadia.dlm.desktop" "Exec=$HOME/.local/opt/dlm/dlm_app"
check ".desktop entry points at the app" $?
[ -f "$HOME/.local/share/icons/hicolor/128x128/apps/io.github.sabadia.dlm.png" ]
check "icon is installed" $?

# extension (firefox + chromium) and native host registration
run install cli
run install extension --browser firefox --browser chrome
check "install extension exits 0" $?
[ -f "$HOME/.local/share/dlm/extension/dlm-extension-firefox.xpi" ]
check "xpi is kept" $?
[ -f "$HOME/.local/share/dlm/extension/chromium/manifest.json" ]
check "chromium build is unpacked" $?
has "$HOME/calls.log" "native-host install --browser chrome"
check "native host is registered for chrome" $?
has "$HOME/calls.log" "native-host install --browser firefox"
check "native host is registered for firefox" $?

# uninstall everything: service and native host are undone, files gone, data kept
run uninstall all
check "uninstall all exits 0" $?
has "$HOME/calls.log" "service uninstall"
check "uninstall removes the login service" $?
has "$HOME/calls.log" "native-host uninstall"
check "uninstall removes the native host" $?
[ ! -e "$HOME/.local/share/bash-completion/completions/dlm" ] && [ ! -e "$HOME/.local/share/zsh/site-functions/_dlm" ] && [ ! -e "$HOME/.config/fish/completions/dlm.fish" ]
check "uninstall removes the completions" $?
[ ! -e "$HOME/.local/bin/dlm" ] && [ ! -e "$HOME/.local/opt/dlm" ] && [ ! -e "$HOME/.local/share/dlm/extension" ] &&
	[ ! -e "$HOME/.local/share/applications/io.github.sabadia.dlm.desktop" ] && [ ! -L "$HOME/.local/bin/dlm-app" ]
check "uninstall leaves no files behind" $?
run status
has "$work/out" "cli  *not installed"
check "status shows nothing installed" $?

# --purge needs --yes here (no terminal) and removes config/data/cache
mkdir -p "$HOME/.config/dlm" "$HOME/.local/share/dlm" "$HOME/.cache/dlm" "$HOME/Downloads"
echo keep >"$HOME/Downloads/file.bin"
run install cli
run uninstall all --purge --yes
check "purge exits 0" $?
[ ! -e "$HOME/.config/dlm" ] && [ ! -e "$HOME/.local/share/dlm" ] && [ ! -e "$HOME/.cache/dlm" ]
check "purge removes config, data and cache" $?
[ -f "$HOME/Downloads/file.bin" ]
check "purge never touches downloads" $?

# purge refuses without a go-ahead
run install cli
run uninstall cli --purge
[ $? -ne 0 ]
check "purge without --yes and no terminal fails" $?

# checksum mismatch aborts and installs nothing
fresh_home
echo corrupt >>"$rel/sabadia/dlm-server/releases/download/v9.9.10/dlm_9.9.10_linux_amd64.tar.gz"
run install cli
[ $? -ne 0 ]
check "a corrupted download fails" $?
has "$work/out" "checksum mismatch"
check "the failure names the checksum" $?
[ ! -e "$HOME/.local/bin/dlm" ]
check "nothing is installed after a mismatch" $?

# unsupported platform for the app
fresh_home
DLM_INSTALL_BASE_URL="file://$rel" DLM_INSTALL_OS=linux DLM_INSTALL_ARCH=arm64 DLM_INSTALL_DETECT=0 DLM_INSTALL_NO_TTY=1 sh "$script" install app >"$work/out" 2>&1
[ $? -ne 0 ]
check "app on linux/arm64 is refused" $?
has "$work/out" "only built for x86-64"
check "the refusal explains why" $?

# --version with several kinds, bad flags, https only
run install all --version 1.0.0
[ $? -ne 0 ]
check "--version with all is refused" $?
run install cli --bogus
[ $? -ne 0 ]
check "an unknown flag is refused" $?
(DLM_INSTALL_BASE_URL="" DLM_INSTALL_OS=linux DLM_INSTALL_ARCH=amd64 DLM_INSTALL_DETECT=0 sh "$script" install cli --version 1.0.0 --dry-run >"$work/out" 2>&1)
check "--dry-run installs nothing and exits 0" $?
[ ! -e "$HOME/.local/bin/dlm" ]
check "--dry-run leaves no binary" $?

# dry run prints a plan
fresh_home
run install cli --dry-run
has "$work/out" "cli: 9.9.10 (direct)"
check "dry run prints the plan" $?
[ ! -e "$HOME/.local/bin/dlm" ]
check "dry run installs nothing" $?

[ "$fail" -eq 0 ] || echo "installer tests FAILED"
exit "$fail"
