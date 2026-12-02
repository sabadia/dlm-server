#!/bin/sh
# shellcheck shell=sh disable=SC3043,SC2086
# dlm installer for macOS, Linux and WSL. Windows uses install.ps1.
#
#   curl -fsSL https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.sh | sh -s -- install app
#   wget -qO- https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.sh | sh -s -- update all
#
# Run it with --help for the commands and flags. Everything is wrapped in main(),
# which runs only on the last line, so a download cut short does nothing.
set -eu

SERVER_REPO=sabadia/dlm-server
APP_REPO=sabadia/dlm-download-manager
EXT_REPO=sabadia/dlm-extension
BASE_URL=${DLM_INSTALL_BASE_URL:-https://github.com}
APP_ID=io.github.sabadia.dlm
# DLM_INSTALL_DETECT=0 ignores package managers and any dlm on PATH (used by the tests, so they never touch a real install).
DETECT=${DLM_INSTALL_DETECT:-1}

ACTION=""
KINDS=""
VERSION=""
CHANNEL=stable
METHOD=""
SYSTEM=0
PREFIX=""
SERVICE=""
PURGE=0
YES=0
DRY=0
QUIET=0
BROWSERS=""
TMP=""

usage() {
	cat <<'EOF'
dlm installer

Usage: install.sh [command] [kind ...] [flags]

Commands
  install     install one or more kinds
  update      update installed kinds (default kind: all installed)
  uninstall   remove kinds
  status      show what is installed (also: list)
  With no command, and a terminal to talk to, a menu opens.

Kinds
  cli         the dlm command line and daemon (also serves the web UI)
  web         cli, plus the daemon as a login service, and the web UI address
  app         the desktop app
  extension   the browser extension (use --browser)
  all         every kind (uninstall and update: every installed kind)

Flags
  --version V         install this release (one kind only; each repo has its own versions)
  --channel C         stable (default) or beta
  --method M          direct (default), brew, deb or rpm
  --system            machine-wide: /usr/local, and deb/rpm packages for the app (uses sudo)
  --prefix DIR        install the cli under DIR/bin (default ~/.local)
  --browser B         extension: chrome, edge, brave, chromium, firefox or safari (repeatable;
                      default: every browser found)
  --service           cli: also install the daemon as a login service
  --no-service        web: skip the login service
  --purge             uninstall: also delete config, data and cache (downloads are never touched)
  -y, --yes           do not ask
  --dry-run           show what would happen
  -q, --quiet         print less
  -h, --help          this text

Environment: DLM_INSTALL_BASE_URL (mirror), DLM_INSTALL_STATE (receipt file), GITHUB_TOKEN (beta lookups)
EOF
}

say() { [ "$QUIET" = 1 ] || printf '%s\n' "$*"; }
warn() { printf 'dlm-install: warning: %s\n' "$*" >&2; }
die() {
	printf 'dlm-install: error: %s\n' "$*" >&2
	exit 1
}
have() { command -v "$1" >/dev/null 2>&1; }
cleanup() { [ -z "$TMP" ] || rm -rf "$TMP"; }

has_tty() { [ "${DLM_INSTALL_NO_TTY:-0}" != 1 ] && (: </dev/tty) 2>/dev/null; }
ask() { # ask PROMPT DEFAULT(y|n) -> 0 for yes
	[ "$YES" = 1 ] && return 0
	has_tty || return 1
	local reply
	printf '%s [%s] ' "$1" "$2" >/dev/tty
	read -r reply </dev/tty || return 1
	[ -n "$reply" ] || reply=$2
	case $reply in y | Y | yes | YES) return 0 ;; *) return 1 ;; esac
}

# ---- platform ---------------------------------------------------------------

detect_platform() {
	OS=${DLM_INSTALL_OS:-}
	ARCH=${DLM_INSTALL_ARCH:-}
	if [ -z "$OS" ]; then
		case $(uname -s) in
		Darwin) OS=darwin ;;
		Linux) OS=linux ;;
		MINGW* | MSYS* | CYGWIN*) die "this is a Windows shell; run install.ps1 from PowerShell instead" ;;
		*) die "unsupported operating system: $(uname -s)" ;;
		esac
	fi
	if [ -z "$ARCH" ]; then
		case $(uname -m) in
		x86_64 | amd64) ARCH=amd64 ;;
		arm64 | aarch64) ARCH=arm64 ;;
		*) die "unsupported CPU: $(uname -m)" ;;
		esac
		# A shell running under Rosetta reports x86_64 on an Apple silicon Mac.
		if [ "$OS" = darwin ] && [ "$ARCH" = amd64 ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = 1 ]; then
			ARCH=arm64
		fi
	fi
	SUDO=""
	if [ "$SYSTEM" = 1 ] && [ "$(id -u)" != 0 ]; then
		have sudo || die "--system needs root or sudo"
		SUDO=sudo
	fi
	if [ -z "$PREFIX" ]; then
		if [ "$SYSTEM" = 1 ]; then PREFIX=/usr/local; else PREFIX=$HOME/.local; fi
	fi
	BIN_DIR=$PREFIX/bin
	case $OS in
	darwin)
		CONFIG_DIR=$HOME/Library/Application\ Support/dlm
		DATA_DIR=$CONFIG_DIR
		CACHE_DIR=$HOME/Library/Caches/dlm
		;;
	*)
		CONFIG_DIR=${XDG_CONFIG_HOME:-$HOME/.config}/dlm
		DATA_DIR=${XDG_DATA_HOME:-$HOME/.local/share}/dlm
		CACHE_DIR=${XDG_CACHE_HOME:-$HOME/.cache}/dlm
		;;
	esac
	STATE=${DLM_INSTALL_STATE:-$CONFIG_DIR/installer.state}
}

# ---- network ----------------------------------------------------------------

download() { # download URL DEST
	case $1 in
	https://*) ;;
	file://*) [ -n "${DLM_INSTALL_BASE_URL:-}" ] || die "refusing a file:// URL" ;;
	*) die "refusing a non-https URL: $1" ;;
	esac
	if have curl; then
		curl -fsSL --retry 3 -o "$2" "$1" || die "download failed: $1"
	elif have wget; then
		wget -q -O "$2" "$1" || die "download failed: $1"
	elif have fetch; then
		fetch -q -o "$2" "$1" || die "download failed: $1"
	else
		die "need curl or wget"
	fi
}

api_get() {
	if have curl; then
		if [ -n "${GITHUB_TOKEN:-}" ]; then
			curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" "$1"
		else
			curl -fsSL "$1"
		fi
	elif have wget; then
		wget -qO- "$1"
	else
		die "need curl or wget"
	fi
}

final_url() { # the URL a redirect chain ends at, without the GitHub API (no rate limit); curl only
	curl -fsSIL -o /dev/null -w '%{url_effective}' "$1"
}

latest_tag() { # latest_tag REPO -> a tag such as v0.9.1
	local tag=""
	if [ -n "$VERSION" ]; then
		case $VERSION in v*) printf '%s' "$VERSION" ;; *) printf 'v%s' "$VERSION" ;; esac
		return 0
	fi
	case $BASE_URL in
	file://*) tag=$(tr -d ' \r\n' <"${BASE_URL#file://}/$1/latest" 2>/dev/null || true) ;;
	*)
		if [ "$CHANNEL" = beta ]; then
			tag=$(api_get "https://api.github.com/repos/$1/releases" | sed -n 's/.*"tag_name"[^"]*"\([^"]*\)".*/\1/p' | head -n 1)
		elif have curl; then
			tag=$(final_url "$BASE_URL/$1/releases/latest" | sed -n 's|.*/tag/||p')
		else
			# wget (notably busybox's) cannot stop at a redirect, so ask the API instead.
			tag=$(api_get "https://api.github.com/repos/$1/releases/latest" | sed -n 's/.*"tag_name"[^"]*"\([^"]*\)".*/\1/p' | head -n 1)
		fi
		;;
	esac
	[ -n "$tag" ] || die "could not find the latest release of $1${CHANNEL:+ ($CHANNEL channel)}; for beta lookups set GITHUB_TOKEN if GitHub rate-limits you"
	printf '%s' "$tag"
}

sha256_of() {
	if have sha256sum; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif have shasum; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	elif have openssl; then
		openssl dgst -sha256 -r "$1" | cut -d ' ' -f 1
	else
		die "need sha256sum, shasum or openssl to verify downloads"
	fi
}

# fetch_verified REPO TAG ASSET SUMS-FILE: leaves the checked file at $TMP/ASSET
fetch_verified() {
	local url="$BASE_URL/$1/releases/download/$2" want got
	say "  downloading $3"
	download "$url/$3" "$TMP/$3"
	download "$url/$4" "$TMP/$4.for.$3"
	want=$(awk -v n="$3" '$2 == n || $2 == "*" n { print $1; exit }' "$TMP/$4.for.$3")
	[ -n "$want" ] || die "$3 is not listed in $4"
	got=$(sha256_of "$TMP/$3")
	[ "$want" = "$got" ] || die "checksum mismatch for $3 (expected $want, got $got)"
}

# ---- receipt ----------------------------------------------------------------
# One "key=value" line per fact, e.g. cli.version=0.9.1. Plain text so install.ps1 can share it.

state_get() { [ -f "$STATE" ] && sed -n "s/^$1=//p" "$STATE" | tail -n 1 || true; }
state_del() { # state_del PREFIX removes every key that starts with PREFIX.
	[ -f "$STATE" ] || return 0
	grep -v "^$1\." "$STATE" >"$STATE.new" || true
	mv "$STATE.new" "$STATE"
}
state_set() {
	mkdir -p "$(dirname "$STATE")"
	if [ -f "$STATE" ]; then grep -v "^$1=" "$STATE" >"$STATE.new" || true; else : >"$STATE.new"; fi
	printf '%s=%s\n' "$1" "$2" >>"$STATE.new"
	mv "$STATE.new" "$STATE"
}

# ---- detection --------------------------------------------------------------

pkg_name() { case $1 in cli | web) echo dlm ;; app) echo dlm-app ;; esac; }

# method_of KIND: how it is installed now (direct, brew, deb, rpm) or nothing.
method_of() {
	local m p
	m=$(state_get "$1.method")
	if [ -n "$m" ]; then
		printf '%s' "$m"
		return 0
	fi
	[ "$DETECT" = 1 ] || return 0
	p=$(pkg_name "$1")
	if have brew && brew list --cask "$p" >/dev/null 2>&1; then
		echo brew
	elif have dpkg && dpkg -s "$p" >/dev/null 2>&1; then
		echo deb
	elif have rpm && rpm -q "$p" >/dev/null 2>&1; then
		echo rpm
	elif [ "$1" = app ] && [ "$OS" = darwin ] && [ -d /Applications/DLM.app ]; then
		echo direct
	elif [ "$1" = cli ] && have dlm; then
		echo direct
	fi
}

installed_version() { # installed_version KIND
	local v
	v=$(state_get "$1.version")
	if [ -z "$v" ] && [ "$DETECT" = 1 ] && [ "$1" = cli ] && have dlm; then
		v=$(dlm --version 2>/dev/null | awk '{print $NF}' | head -n 1 || true)
	fi
	printf '%s' "$v"
}

pkg_flavour() {
	case $METHOD in deb | rpm) echo "$METHOD" && return ;; esac
	if have apt-get; then echo deb; elif have dnf || have zypper || have yum || have rpm; then echo rpm; else die "no apt or rpm tooling found for --system"; fi
}

pkg_install() { # pkg_install FILE
	case $1 in
	*.deb) $SUDO apt-get install -y "$1" ;;
	*) if have dnf; then
		$SUDO dnf install -y "$1"
	elif have zypper; then
		$SUDO zypper --non-interactive install --allow-unsigned-rpm "$1"
	else
		$SUDO rpm -U "$1"
	fi ;;
	esac
}

pkg_remove() { # pkg_remove NAME FLAVOUR
	if [ "$2" = deb ]; then
		$SUDO apt-get remove -y "$1"
	elif have dnf; then
		$SUDO dnf remove -y "$1"
	elif have zypper; then
		$SUDO zypper --non-interactive remove "$1"
	else
		$SUDO rpm -e "$1"
	fi
}

stop_daemon() {
	local dlm_bin
	dlm_bin=$(state_get cli.path)
	[ -x "${dlm_bin:-/nonexistent}" ] || { [ "$DETECT" = 1 ] && dlm_bin=$(command -v dlm || true) || dlm_bin=""; }
	if [ -n "$dlm_bin" ]; then "$dlm_bin" system stop >/dev/null 2>&1 || true; fi
}

dlm_cmd() { # the dlm to talk to: the one we installed, else the one on PATH
	local p
	p=$(state_get cli.path)
	if [ -x "${p:-/nonexistent}" ]; then printf '%s' "$p"; elif [ "$DETECT" = 1 ]; then command -v dlm || true; fi
}

# install_completions: shell completions from the archive (bash, zsh, fish), recorded so uninstall removes them.
install_completions() {
	local src=$TMP/cli/completions base fishdir
	[ -d "$src" ] || return 0
	if [ "$SYSTEM" = 1 ]; then
		base=/usr/local/share
		fishdir=$base/fish/vendor_completions.d
	else
		base=${XDG_DATA_HOME:-$HOME/.local/share}
		fishdir=${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions
	fi
	if [ -f "$src/dlm.bash" ]; then
		$SUDO mkdir -p "$base/bash-completion/completions" && $SUDO cp "$src/dlm.bash" "$base/bash-completion/completions/dlm"
		state_set cli.comp.bash "$base/bash-completion/completions/dlm"
	fi
	if [ -f "$src/_dlm" ]; then
		$SUDO mkdir -p "$base/zsh/site-functions" && $SUDO cp "$src/_dlm" "$base/zsh/site-functions/_dlm"
		state_set cli.comp.zsh "$base/zsh/site-functions/_dlm"
		say "  zsh completions: add $base/zsh/site-functions to your fpath (before compinit) to use them"
	fi
	if [ -f "$src/dlm.fish" ]; then
		$SUDO mkdir -p "$fishdir" && $SUDO cp "$src/dlm.fish" "$fishdir/dlm.fish"
		state_set cli.comp.fish "$fishdir/dlm.fish"
	fi
}

path_hint() {
	case ":$PATH:" in *":$BIN_DIR:"*) ;; *) say "  note: add $BIN_DIR to your PATH, e.g.  export PATH=\"$BIN_DIR:\$PATH\"" ;; esac
}

# ---- kinds ------------------------------------------------------------------

do_cli() { # do_cli ACTION: install or update
	local tag ver cur method asset file
	tag=$(latest_tag "$SERVER_REPO")
	ver=${tag#v}
	cur=$(installed_version cli)
	method=${METHOD:-$(method_of cli)}
	[ -n "$method" ] || method=direct
	if [ "$SYSTEM" = 1 ] && [ "$method" = direct ] && [ "$OS" = linux ] && [ -z "$METHOD" ] && [ -z "$(state_get cli.method)" ]; then method=$(pkg_flavour); fi
	if [ "$cur" = "$ver" ] && [ -z "$METHOD" ]; then
		say "dlm $ver is already installed"
		return 0
	fi
	say "cli: ${cur:+$cur -> }$ver ($method)"
	[ "$DRY" = 1 ] && return 0
	case $method in
	brew)
		have brew || die "brew is not installed"
		if [ -n "$cur" ]; then brew upgrade --cask sabadia/tap/dlm || true; else brew install --cask sabadia/tap/dlm; fi
		;;
	deb | rpm)
		[ "$OS" = linux ] || die "$method packages are for Linux"
		file=dlm_${ver}_linux_${ARCH}.$method
		fetch_verified "$SERVER_REPO" "$tag" "$file" "dlm_${ver}_checksums.txt"
		stop_daemon
		pkg_install "$TMP/$file"
		;;
	direct)
		asset=dlm_${ver}_${OS}_${ARCH}.tar.gz
		fetch_verified "$SERVER_REPO" "$tag" "$asset" "dlm_${ver}_checksums.txt"
		mkdir -p "$TMP/cli"
		tar -xzf "$TMP/$asset" -C "$TMP/cli"
		[ -f "$TMP/cli/dlm" ] || die "$asset has no dlm binary"
		stop_daemon
		$SUDO mkdir -p "$BIN_DIR"
		$SUDO cp "$TMP/cli/dlm" "$BIN_DIR/dlm.new"
		$SUDO chmod 755 "$BIN_DIR/dlm.new"
		$SUDO mv "$BIN_DIR/dlm.new" "$BIN_DIR/dlm"
		state_set cli.path "$BIN_DIR/dlm"
		install_completions
		path_hint
		;;
	*) die "unknown method for cli: $method" ;;
	esac
	state_set cli.method "$method"
	state_set cli.version "$ver"
	# Replacing the binary stopped the daemon; a login service starts it again.
	if [ "$(state_get cli.service)" = 1 ]; then "$(dlm_cmd)" service install >/dev/null 2>&1 || warn "could not restart the dlm service"; fi
	say "  installed dlm $ver"
}

do_web() {
	local d
	do_cli
	[ "$DRY" = 1 ] && return 0
	d=$(dlm_cmd)
	[ -n "$d" ] || die "dlm is not on PATH yet; open a new shell and run: dlm service install"
	if [ "$SERVICE" != 0 ]; then
		if "$d" service install >/dev/null 2>&1; then
			state_set cli.service 1
			say "  daemon installed as a login service"
		else
			warn "could not install the login service; start the daemon with: dlm serve"
		fi
	else
		say "  start the daemon with: dlm serve"
	fi
	say "  web UI: $("$d" web url 2>/dev/null || echo http://127.0.0.1:17171/)  (install it as an app from the browser menu)"
}

app_dest_dir() { if [ -w /Applications ]; then echo /Applications; else mkdir -p "$HOME/Applications" && echo "$HOME/Applications"; fi; }

do_app() {
	local tag ver cur method asset file mnt dest stage
	tag=$(latest_tag "$APP_REPO")
	ver=${tag#v}
	cur=$(installed_version app)
	method=${METHOD:-$(method_of app)}
	[ -n "$method" ] || method=direct
	if [ "$SYSTEM" = 1 ] && [ "$OS" = linux ] && [ "$method" = direct ] && [ -z "$METHOD" ] && [ -z "$(state_get app.method)" ]; then method=$(pkg_flavour); fi
	if [ "$cur" = "$ver" ] && [ -z "$METHOD" ]; then
		say "DLM app $ver is already installed"
		return 0
	fi
	if [ "$OS" = linux ] && [ "$ARCH" != amd64 ]; then die "the desktop app is only built for x86-64 on Linux (this is $ARCH); use: install web"; fi
	say "app: ${cur:+$cur -> }$ver ($method)"
	[ "$DRY" = 1 ] && return 0
	case $method in
	brew)
		have brew || die "brew is not installed"
		if [ -n "$cur" ]; then brew upgrade --cask sabadia/tap/dlm-app || true; else brew install --cask sabadia/tap/dlm-app; fi
		;;
	deb | rpm)
		[ "$OS" = linux ] || die "$method packages are for Linux"
		if [ "$method" = deb ]; then file=DLM_${ver}_linux_amd64.deb; else file=DLM_${ver}_linux_x86_64.rpm; fi
		fetch_verified "$APP_REPO" "$tag" "$file" SHA256SUMS
		pkg_install "$TMP/$file"
		;;
	direct)
		if [ "$OS" = darwin ]; then
			asset=DLM_${ver}.dmg
			fetch_verified "$APP_REPO" "$tag" "$asset" SHA256SUMS
			mnt=$TMP/mnt
			mkdir -p "$mnt"
			hdiutil attach -nobrowse -readonly -quiet -mountpoint "$mnt" "$TMP/$asset" || die "could not open the disk image"
			dest=$(app_dest_dir)
			stage=$dest/.DLM.app.new
			rm -rf "$stage"
			if ! ditto "$mnt/DLM.app" "$stage"; then
				hdiutil detach -quiet "$mnt" || true
				die "could not copy DLM.app into $dest"
			fi
			hdiutil detach -quiet "$mnt" || true
			xattr -dr com.apple.quarantine "$stage" 2>/dev/null || true
			rm -rf "$dest/DLM.app"
			mv "$stage" "$dest/DLM.app"
			state_set app.path "$dest/DLM.app"
		else
			asset=DLM_${ver}_linux_x64.tar.gz
			fetch_verified "$APP_REPO" "$tag" "$asset" SHA256SUMS
			mkdir -p "$TMP/app"
			tar -xzf "$TMP/$asset" -C "$TMP/app"
			[ -x "$TMP/app/DLM/dlm_app" ] || die "$asset has no dlm_app"
			local opt=$HOME/.local/opt apps=${XDG_DATA_HOME:-$HOME/.local/share}/applications icons=${XDG_DATA_HOME:-$HOME/.local/share}/icons/hicolor/128x128/apps
			mkdir -p "$opt" "$apps" "$icons" "$HOME/.local/bin"
			rm -rf "$opt/dlm.new" "$opt/dlm"
			mv "$TMP/app/DLM" "$opt/dlm.new" && mv "$opt/dlm.new" "$opt/dlm"
			ln -sf "$opt/dlm/dlm_app" "$HOME/.local/bin/dlm-app"
			cp "$opt/dlm/data/flutter_assets/assets/icon/dlm_128.png" "$icons/$APP_ID.png" 2>/dev/null || true
			cat >"$apps/$APP_ID.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=DLM
Comment=Download manager
Exec=$opt/dlm/dlm_app %U
Icon=$APP_ID
Terminal=false
Categories=Network;FileTransfer;
MimeType=x-scheme-handler/magnet;application/x-bittorrent;
StartupWMClass=$APP_ID
EOF
			have update-desktop-database && update-desktop-database "$apps" >/dev/null 2>&1 || true
			state_set app.path "$opt/dlm"
			state_set app.desktop "$apps/$APP_ID.desktop"
			state_set app.icon "$icons/$APP_ID.png"
			state_set app.link "$HOME/.local/bin/dlm-app"
		fi
		;;
	*) die "unknown method for app: $method" ;;
	esac
	state_set app.method "$method"
	state_set app.version "$ver"
	say "  installed DLM app $ver"
	if [ "$OS" = darwin ]; then say "  it is not notarised yet; if macOS blocks it, right-click DLM.app and choose Open."; fi
}

detect_browsers() {
	local found=""
	if [ "$OS" = darwin ]; then
		[ -d "/Applications/Google Chrome.app" ] && found="$found chrome"
		[ -d "/Applications/Microsoft Edge.app" ] && found="$found edge"
		[ -d "/Applications/Brave Browser.app" ] && found="$found brave"
		[ -d "/Applications/Chromium.app" ] && found="$found chromium"
		[ -d "/Applications/Firefox.app" ] && found="$found firefox"
		[ -d "/Applications/Safari.app" ] && found="$found safari"
	else
		{ have google-chrome || have google-chrome-stable; } && found="$found chrome"
		have microsoft-edge && found="$found edge"
		{ have brave-browser || have brave; } && found="$found brave"
		{ have chromium || have chromium-browser; } && found="$found chromium"
		have firefox && found="$found firefox"
	fi
	printf '%s' "$found"
}

browser_label() { case $1 in chrome) echo "Google Chrome" ;; edge) echo "Microsoft Edge" ;; brave) echo "Brave Browser" ;; chromium) echo Chromium ;; firefox) echo Firefox ;; safari) echo Safari ;; esac; }
browser_url() { case $1 in edge) echo edge://extensions ;; brave) echo brave://extensions ;; *) echo chrome://extensions ;; esac; }

do_extension() {
	local tag ver cur list b extdir done_chromium=0 nh registered=""
	tag=$(latest_tag "$EXT_REPO")
	ver=${tag#v}
	cur=$(installed_version extension)
	list=$BROWSERS
	[ -n "$list" ] || list=$(state_get extension.browsers | tr ',' ' ')
	[ -n "$list" ] || list=$(detect_browsers)
	[ -n "$list" ] || die "no supported browser found; name one with --browser chrome|edge|brave|chromium|firefox|safari"
	if [ "$cur" = "$ver" ] && [ -z "$BROWSERS" ]; then
		say "dlm-extension $ver is already installed"
		return 0
	fi
	say "extension: ${cur:+$cur -> }$ver for$list"
	[ "$DRY" = 1 ] && return 0
	extdir=$DATA_DIR/extension
	mkdir -p "$extdir"
	for b in $list; do
		case $b in
		firefox)
			fetch_verified "$EXT_REPO" "$tag" "dlm-extension-$ver-firefox.xpi" SHA256SUMS
			cp "$TMP/dlm-extension-$ver-firefox.xpi" "$extdir/dlm-extension-firefox.xpi"
			say "  firefox: $extdir/dlm-extension-firefox.xpi"
			if [ "$OS" = darwin ]; then open -a Firefox "$extdir/dlm-extension-firefox.xpi" 2>/dev/null || true; else (firefox "$extdir/dlm-extension-firefox.xpi" >/dev/null 2>&1 &) || true; fi
			say "    Firefox asks once to add the extension (it is signed by Mozilla); allow it on all sites."
			;;
		chrome | edge | brave | chromium)
			if [ "$done_chromium" = 0 ]; then
				fetch_verified "$EXT_REPO" "$tag" "dlm-extension-$ver-chrome.zip" SHA256SUMS
				rm -rf "$extdir/chromium.new"
				mkdir -p "$extdir/chromium.new"
				if have unzip; then unzip -q "$TMP/dlm-extension-$ver-chrome.zip" -d "$extdir/chromium.new"; elif have bsdtar; then bsdtar -xf "$TMP/dlm-extension-$ver-chrome.zip" -C "$extdir/chromium.new"; else die "need unzip to unpack the Chromium extension"; fi
				rm -rf "$extdir/chromium"
				mv "$extdir/chromium.new" "$extdir/chromium"
				done_chromium=1
			fi
			say "  $b: unpacked in $extdir/chromium"
			if [ -z "$cur" ]; then
				say "    Chrome removed command-line loading, so one manual step is left:"
				say "    open $(browser_url "$b"), turn on Developer mode, choose Load unpacked, pick that folder."
			else
				say "    open $(browser_url "$b") and press the reload button on DLM."
			fi
			;;
		safari)
			[ "$OS" = darwin ] || die "Safari is macOS only"
			fetch_verified "$EXT_REPO" "$tag" "dlm-extension-$ver-safari.zip" SHA256SUMS
			mkdir -p "$TMP/safari"
			ditto -x -k "$TMP/dlm-extension-$ver-safari.zip" "$TMP/safari"
			rm -rf "/Applications/DLM Safari.app"
			ditto "$TMP/safari/DLM Safari.app" "/Applications/DLM Safari.app"
			xattr -dr com.apple.quarantine "/Applications/DLM Safari.app" 2>/dev/null || true
			state_set extension.safari "/Applications/DLM Safari.app"
			say "  safari: /Applications/DLM Safari.app. Safari still needs Develop > Allow Unsigned Extensions and a pasted token;"
			say "    see docs/safari.md in sabadia/dlm-extension."
			;;
		*) die "unknown browser: $b" ;;
		esac
		case $b in safari) ;; *) registered="$registered $b" ;; esac
	done
	# Let the browsers talk to the daemon.
	nh=$(dlm_cmd)
	if [ -n "$nh" ] && [ -n "$registered" ]; then
		for b in $registered; do
			if "$nh" native-host install --browser "$b" >/dev/null 2>&1; then
				say "  native host registered for $b"
			else
				warn "could not register the native host for $b (run: dlm native-host install)"
			fi
		done
	elif [ -n "$registered" ]; then
		say "  the extension reaches the daemon through the native host: install the app or run '$0 install cli' and then 'dlm native-host install'."
	fi
	state_set extension.version "$ver"
	state_set extension.method direct
	state_set extension.browsers "$(printf '%s' "$list" | sed 's/^ *//; s/ /,/g')"
}

# ---- uninstall --------------------------------------------------------------

rm_path() { [ -n "$1" ] && { [ -e "$1" ] || [ -L "$1" ]; } && { say "  removing $1"; $SUDO rm -rf "$1"; } || true; }

undo_cli() {
	local method d
	method=$(method_of cli)
	[ -n "$method" ] || {
		say "cli: not installed"
		return 0
	}
	say "cli: removing ($method)"
	[ "$DRY" = 1 ] && return 0
	d=$(dlm_cmd)
	if [ -n "$d" ]; then
		"$d" service uninstall >/dev/null 2>&1 || true
		"$d" native-host uninstall >/dev/null 2>&1 || true
		"$d" system stop >/dev/null 2>&1 || true
	fi
	case $method in
	brew) brew uninstall --cask dlm ;;
	deb | rpm) pkg_remove dlm "$method" ;;
	direct)
		rm_path "$(state_get cli.path)"
		rm_path "$(state_get cli.comp.bash)"
		rm_path "$(state_get cli.comp.zsh)"
		rm_path "$(state_get cli.comp.fish)"
		;;
	esac
	state_del cli
}

undo_app() {
	local method
	method=$(method_of app)
	[ -n "$method" ] || {
		say "app: not installed"
		return 0
	}
	say "app: removing ($method)"
	[ "$DRY" = 1 ] && return 0
	if [ "$OS" = darwin ]; then osascript -e 'tell application "DLM" to quit' >/dev/null 2>&1 || true; fi
	case $method in
	brew) brew uninstall --cask dlm-app ;;
	deb | rpm) pkg_remove dlm-app "$method" ;;
	direct)
		if [ "$OS" = darwin ]; then
			rm_path "$(state_get app.path)"
			[ -n "$(state_get app.path)" ] || rm_path /Applications/DLM.app
		else
			rm_path "$(state_get app.path)"
			rm_path "$(state_get app.link)"
			rm_path "$(state_get app.desktop)"
			rm_path "$(state_get app.icon)"
		fi
		;;
	esac
	state_del app
}

undo_extension() {
	local d
	[ -n "$(state_get extension.version)" ] || {
		say "extension: not installed"
		return 0
	}
	say "extension: removing"
	[ "$DRY" = 1 ] && return 0
	d=$(dlm_cmd)
	[ -z "$d" ] || "$d" native-host uninstall >/dev/null 2>&1 || true
	rm_path "$DATA_DIR/extension"
	rm_path "$(state_get extension.safari)"
	state_del extension
	say "  also remove the extension itself in your browser's extensions page; a script cannot do that."
}

purge_data() {
	say "purging config, data and cache"
	[ "$DRY" = 1 ] && return 0
	rm_path "$DATA_DIR"
	rm_path "$CONFIG_DIR"
	rm_path "$CACHE_DIR"
	if [ "$OS" = darwin ]; then
		rm_path "$HOME/Library/Caches/$APP_ID"
		rm_path "$HOME/Library/Preferences/$APP_ID.plist"
		rm_path "$HOME/Library/Saved Application State/$APP_ID.savedState"
	fi
}

# ---- commands ---------------------------------------------------------------

each_kind() { # each_kind FN: runs FN for every selected kind
	local k
	for k in $KINDS; do "$1" "$k"; done
}

run_install() {
	case $1 in
	cli) do_cli ;;
	web) do_web ;;
	app) do_app ;;
	extension) do_extension ;;
	esac
}

run_update() {
	local k=$1
	if [ -z "$(method_of "$k")" ] && [ -z "$(state_get "$k.version")" ]; then
		say "$k: not installed (use: install $k)"
		return 0
	fi
	case $k in web) k=cli ;; esac
	run_install "$k"
}

run_uninstall() {
	case $1 in
	cli | web) undo_cli ;;
	app) undo_app ;;
	extension) undo_extension ;;
	esac
}

run_status() {
	local k m v
	for k in cli app extension; do
		m=$(method_of "$k")
		v=$(installed_version "$k")
		if [ -n "$m" ]; then printf '%-10s %-10s %s\n' "$k" "${v:-unknown}" "$m"; else printf '%-10s %s\n' "$k" "not installed"; fi
	done
}

menu() {
	has_tty || die "no command given; try --help"
	printf 'dlm installer\n  1) install\n  2) update\n  3) uninstall\n  4) status\n' >/dev/tty
	local a k
	printf 'choose: ' >/dev/tty
	read -r a </dev/tty
	case $a in 1) ACTION=install ;; 2) ACTION=update ;; 3) ACTION=uninstall ;; 4) ACTION=status ;; *) die "no such choice" ;; esac
	[ "$ACTION" = status ] && return 0
	printf 'kinds (cli web app extension all) [all]: ' >/dev/tty
	read -r k </dev/tty
	KINDS=${k:-all}
}

normalise_kinds() {
	local k out=""
	for k in $KINDS; do
		case $k in
		cli | web | app | extension) out="$out $k" ;;
		extensions | ext | browser) out="$out extension" ;;
		all) out="$out ALL" ;;
		*) die "unknown kind: $k (cli, web, app, extension, all)" ;;
		esac
	done
	case $out in
	*ALL*)
		if [ "$ACTION" = install ]; then
			out=" cli app extension"
		else
			out=" cli app extension"
		fi
		;;
	esac
	KINDS=$out
	if [ -n "$VERSION" ] && [ "$(echo $KINDS | wc -w | tr -d ' ')" != 1 ]; then die "--version needs exactly one kind: each repo has its own version numbers"; fi
}

parse_args() {
	while [ $# -gt 0 ]; do
		case $1 in
		install | update | uninstall | remove | status | list)
			[ -z "$ACTION" ] || die "more than one command: $ACTION and $1"
			ACTION=$1
			case $ACTION in remove) ACTION=uninstall ;; list) ACTION=status ;; esac
			;;
		cli | web | app | extension | extensions | ext | browser | all) KINDS="$KINDS $1" ;;
		--version) VERSION=${2:?--version needs a value}; shift ;;
		--version=*) VERSION=${1#*=} ;;
		--channel) CHANNEL=${2:?--channel needs a value}; shift ;;
		--channel=*) CHANNEL=${1#*=} ;;
		--method) METHOD=${2:?--method needs a value}; shift ;;
		--method=*) METHOD=${1#*=} ;;
		--prefix) PREFIX=${2:?--prefix needs a value}; shift ;;
		--prefix=*) PREFIX=${1#*=} ;;
		--browser) BROWSERS="$BROWSERS ${2:?--browser needs a value}"; shift ;;
		--browser=*) BROWSERS="$BROWSERS ${1#*=}" ;;
		--system) SYSTEM=1 ;;
		--service) SERVICE=1 ;;
		--no-service) SERVICE=0 ;;
		--purge) PURGE=1 ;;
		-y | --yes) YES=1 ;;
		--dry-run) DRY=1 ;;
		-q | --quiet) QUIET=1 ;;
		-h | --help) usage; exit 0 ;;
		*) die "unknown argument: $1 (see --help)" ;;
		esac
		shift
	done
	case $CHANNEL in stable | beta) ;; *) die "--channel must be stable or beta" ;; esac
	case $METHOD in "" | direct | brew | deb | rpm) ;; scoop | winget) die "--method $METHOD is for install.ps1" ;; *) die "--method must be direct, brew, deb or rpm" ;; esac
	[ "$METHOD" != direct ] || METHOD=""
}

main() {
	parse_args "$@"
	[ -n "$ACTION" ] || menu
	detect_platform
	TMP=$(mktemp -d "${TMPDIR:-/tmp}/dlm-install.XXXXXX")
	trap cleanup EXIT INT TERM
	if [ "$ACTION" = status ]; then
		run_status
		return 0
	fi
	if [ -z "$KINDS" ]; then
		case $ACTION in update | uninstall) KINDS=all ;; *) die "which kind? one or more of: cli web app extension all" ;; esac
	fi
	normalise_kinds
	# Update and uninstall of "all" only touch what is installed.
	case $ACTION in
	install) each_kind run_install ;;
	update) each_kind run_update ;;
	uninstall)
		if [ "$PURGE" = 1 ] && ! ask "Delete all dlm config, data and cache (tokens, database, logs)? Downloads stay." n; then
			[ "$YES" = 1 ] || die "not purging; run again without --purge to keep your data"
		fi
		each_kind run_uninstall
		[ "$PURGE" = 0 ] || purge_data
		;;
	esac
	return 0
}

main "$@"
