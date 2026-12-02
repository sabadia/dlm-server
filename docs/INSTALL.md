# Installing dlm

One script installs, updates and removes every part of dlm on macOS, Linux and Windows:

| kind | what it is |
|---|---|
| `cli` | the `dlm` command line and daemon (the release binary also serves the web UI) |
| `web` | `cli`, plus the daemon as a login service, and the web UI address |
| `app` | the desktop app ([dlm-app](https://github.com/sabadia/dlm-download-manager)) |
| `extension` | the browser extension ([dlm-extension](https://github.com/sabadia/dlm-extension)) |
| `all` | `cli`, `app` and `extension` |

## One-liners

macOS, Linux, WSL:

```sh
curl -fsSL https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.sh | sh -s -- install web
wget -qO- https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.sh | sh -s -- install app
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1 | iex     # opens a menu
$env:DLM_INSTALL_ARGS = 'install web'; irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1 | iex
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1))) install app
```

To read it first: download the file, look at it, run it (`sh install.sh install cli`). Every release also
carries the two scripts as assets. Every download is checked against the release's published SHA-256 sums.

## Commands

```
install.sh [command] [kind ...] [flags]
  install | update | uninstall | status
```

- `update` with no kind updates everything installed; `uninstall` with no kind removes everything.
- `status` shows each kind's version and how it was installed.
- With no command the script asks (macOS/Linux read the terminal even when piped).

| flag | meaning |
|---|---|
| `--version V` | install this release; one kind only (each repo has its own numbers) |
| `--channel beta` | take pre-releases (uses the GitHub API; set `GITHUB_TOKEN` if rate-limited) |
| `--method M` | `direct` (default), `brew`, `deb`, `rpm` (sh); `scoop`, `winget` (ps1, cli only) |
| `--system` | machine-wide: `/usr/local`, and a deb/rpm for the app on Linux (uses sudo) |
| `--prefix DIR` | cli location (default `~/.local`, Windows `%LOCALAPPDATA%\Programs\dlm`) |
| `--browser B` | extension: `chrome`, `edge`, `brave`, `chromium`, `firefox`, `safari` (repeatable; default: those found) |
| `--service` / `--no-service` | cli: install the daemon as a login service / web: skip it |
| `--purge` | uninstall: also delete config, data and cache. Downloaded files are never touched |
| `-y`, `--dry-run`, `-q` | no questions, show the plan only, print less |

## Where things go

| | macOS | Linux | Windows |
|---|---|---|---|
| cli | `~/.local/bin/dlm`, plus bash, zsh and fish completions under `~/.local/share` / `~/.config/fish` (zsh needs the folder on `fpath`) | same | `%LOCALAPPDATA%\Programs\dlm` (added to your user PATH; no completions) |
| app | `/Applications/DLM.app` (`~/Applications` if not writable) | `~/.local/opt/dlm` + `.desktop` entry + `dlm-app` launcher | the Inno Setup installer, per user, silent |
| extension | Firefox: signed `.xpi`, opened for you; Chromium browsers: unpacked in `~/Library/Application Support/dlm/extension/chromium`; Safari: `/Applications/DLM Safari.app` | same, under `~/.local/share/dlm/extension` | same, under `%LOCALAPPDATA%\dlm\extension` |

The installer writes a small receipt (`installer.state` in the dlm config directory). If a part was installed
another way (Homebrew cask, scoop, winget, deb/rpm), `update` and `uninstall` go through that tool instead.

## Limits to know

- The desktop app is built for x86-64 on Windows and Linux, and universal on macOS. On other CPUs install `web`.
- Chrome 137+ ignores command-line extension loading, and the extension is not in a store yet, so Chromium
  browsers need one manual step: open the extensions page, turn on Developer mode, **Load unpacked**, pick the
  folder the installer prints. Updates ask you to press reload. Safari needs its own steps (see dlm-extension `docs/safari.md`).
- The app is not signed or notarised yet: macOS may need right-click, **Open**; Windows SmartScreen may warn.
- A script cannot remove a browser extension; `uninstall extension` removes its files and the native-host
  registration and tells you to remove it on the browser's extensions page.

## For maintainers

`scripts/install_test.sh` and `scripts/install_test.ps1` run the installers against a fake release over
`file://` with a throwaway home directory; CI also lints them and installs from the live release.
`DLM_INSTALL_BASE_URL` points the scripts at a mirror, `DLM_INSTALL_STATE` moves the receipt,
`DLM_INSTALL_DETECT=0` ignores package managers and any `dlm` on PATH.
