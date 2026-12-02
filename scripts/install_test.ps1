# Tests for scripts/install.ps1 against a fake release served over file:// URLs.
# LOCALAPPDATA/APPDATA/HOME and the receipt are redirected into a temp dir, package-manager and PATH
# detection is off, and the user PATH is never touched (DLM_INSTALL_STATE is set), so nothing touches
# the network, a real install or the developer's own daemon.
# On macOS/Linux it runs with DLM_INSTALL_FORCE=1 and a shell-script stand-in for dlm.exe; on Windows
# the stand-in cannot run, so the checks that need to execute dlm are skipped there.
$ErrorActionPreference = 'Stop'
$script = Join-Path $PSScriptRoot 'install.ps1'
$work = Join-Path ([IO.Path]::GetTempPath()) ('dlm-ps-test-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $work | Out-Null
$onWindows = ($env:OS -eq 'Windows_NT')
$fail = 0
function Check($name, [bool]$ok) {
    if ($ok) { Write-Host "ok   $name" } else {
        Write-Host "FAIL $name"; $script:fail = 1
        if ($script:out) { Write-Host "---- last installer output (exit $script:code) ----"; Write-Host $script:out; Write-Host '----' }
    }
}
function Sha($f) { (Get-FileHash -Algorithm SHA256 -LiteralPath $f).Hash }
$rel = Join-Path $work 'release'

function New-Release($sv, $av, $ev) {
    if (Test-Path $rel) { Remove-Item -Recurse -Force $rel }
    $stage = Join-Path $work 'stage'; if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }
    function Mk($repo, $tag) { $d = Join-Path $rel "$repo/releases/download/$tag"; New-Item -ItemType Directory -Force -Path $d | Out-Null; Set-Content -NoNewline -Path (Join-Path $rel "$repo/latest") -Value $tag; $d }
    function Sums($dir, $file, $names) { Set-Content -Path (Join-Path $dir $file) -Value ($names | ForEach-Object { '{0}  {1}' -f (Sha (Join-Path $dir $_)), $_ }) }

    $d = Mk 'sabadia/dlm-server' "v$sv"
    New-Item -ItemType Directory -Force -Path "$stage/cli" | Out-Null
    Set-Content -Path "$stage/cli/dlm.exe" -Value "#!/bin/sh`necho `"`$*`" >> `"`$HOME/calls.log`"`ncase `"`$1`" in --version) echo `"dlm version $sv`";; esac`nexit 0"
    if (-not $onWindows) { chmod 755 "$stage/cli/dlm.exe" }
    Compress-Archive -Path "$stage/cli/dlm.exe" -DestinationPath (Join-Path $d "dlm_${sv}_windows_amd64.zip")
    Sums $d "dlm_${sv}_checksums.txt" @("dlm_${sv}_windows_amd64.zip")

    $d = Mk 'sabadia/dlm-download-manager' "v$av"
    Set-Content -Path (Join-Path $d "DLM_${av}_windows_x64_setup.exe") -Value 'not a real installer'
    Sums $d 'SHA256SUMS' @("DLM_${av}_windows_x64_setup.exe")

    $d = Mk 'sabadia/dlm-extension' "v$ev"
    Set-Content -Path (Join-Path $d "dlm-extension-$ev-firefox.xpi") -Value 'xpi'
    New-Item -ItemType Directory -Force -Path "$stage/ext" | Out-Null
    Set-Content -Path "$stage/ext/manifest.json" -Value '{}'
    Compress-Archive -Path "$stage/ext/manifest.json" -DestinationPath (Join-Path $d "dlm-extension-$ev-chrome.zip")
    Sums $d 'SHA256SUMS' @("dlm-extension-$ev-firefox.xpi", "dlm-extension-$ev-chrome.zip")
}

function New-Home {
    $h = Join-Path $work 'home'
    if (Test-Path $h) { Remove-Item -Recurse -Force $h }
    New-Item -ItemType Directory -Force -Path $h | Out-Null
    $env:HOME = $h; $env:USERPROFILE = $h
    $env:LOCALAPPDATA = Join-Path $h 'AppData\Local'; $env:APPDATA = Join-Path $h 'AppData\Roaming'
    $env:DLM_INSTALL_STATE = Join-Path $h 'installer.state'
    return $h
}

$pwsh = (Get-Process -Id $PID).Path
function Run([string[]]$argv, [string]$arch = 'amd64') {
    $env:DLM_INSTALL_BASE_URL = if ($rel.StartsWith('/')) { "file://$rel" } else { 'file:///' + ($rel -replace '\\', '/') }
    $env:DLM_INSTALL_DETECT = '0'; $env:DLM_INSTALL_NO_TTY = '1'; $env:DLM_INSTALL_NO_OPEN = '1'
    $env:DLM_INSTALL_ARCH = $arch
    if (-not $onWindows) { $env:DLM_INSTALL_FORCE = '1' }
    $out = & $pwsh -NoProfile -File $script @argv 2>&1 | Out-String
    $script:out = $out
    $script:code = $LASTEXITCODE
}
function HasText($f, $t) { (Test-Path $f) -and ((Get-Content -Raw $f) -match [regex]::Escape($t)) }

try {
    New-Release '9.9.9' '8.8.8' '7.7.7'
    $h = New-Home
    $bin = Join-Path $env:LOCALAPPDATA 'Programs\dlm\dlm.exe'

    Run @('install', 'cli'); Check 'install cli exits 0' ($code -eq 0)
    Check 'cli binary is in Programs\dlm' (Test-Path $bin)
    Check 'receipt records the version' (HasText $env:DLM_INSTALL_STATE 'cli.version=9.9.9')
    Run @('install', 'cli'); Check 'reinstall says it is already installed' ($out -match 'already installed')
    Run @('status'); Check 'status lists the cli version' ($out -match 'cli\s+9\.9\.9')

    New-Release '9.9.10' '8.8.8' '7.7.7'
    Run @('update', 'cli'); Check 'update cli exits 0' ($code -eq 0)
    Check 'update records the new version' (HasText $env:DLM_INSTALL_STATE 'cli.version=9.9.10')
    Run @('update', 'app'); Check 'update of an absent app says so' ($out -match 'not installed')

    Run @('install', 'extension', '--browser', 'firefox', '--browser', 'chrome'); Check 'install extension exits 0' ($code -eq 0)
    $ext = Join-Path $env:LOCALAPPDATA 'dlm\extension'
    Check 'xpi is kept' (Test-Path (Join-Path $ext 'dlm-extension-firefox.xpi'))
    Check 'chromium build is unpacked' (Test-Path (Join-Path $ext 'chromium\manifest.json'))
    # Calls into dlm (service, native host) are covered by install_test.sh: the stand-in cannot run here.
    Run @('install', 'web'); Check 'install web exits 0 even if the service cannot start' ($code -eq 0)

    Run @('uninstall', 'all'); Check 'uninstall all exits 0' ($code -eq 0)
    Check 'uninstall removes the binary and the extension' (-not (Test-Path $bin) -and -not (Test-Path $ext))
    Run @('status'); Check 'status shows nothing installed' ($out -match 'cli\s+not installed')

    # purge needs --yes without a terminal, and never touches downloads
    New-Item -ItemType Directory -Force -Path (Join-Path $h 'Downloads') | Out-Null
    Set-Content -Path (Join-Path $h 'Downloads\file.bin') -Value keep
    Run @('install', 'cli')
    Run @('uninstall', 'cli', '--purge'); Check 'purge without --yes and no terminal fails' ($code -ne 0)
    Run @('uninstall', 'all', '--purge', '--yes'); Check 'purge exits 0' ($code -eq 0)
    Check 'purge removes data' (-not (Test-Path (Join-Path $env:LOCALAPPDATA 'dlm')))
    Check 'purge never touches downloads' (Test-Path (Join-Path $h 'Downloads\file.bin'))

    # checksum mismatch aborts
    $h = New-Home
    Add-Content -Path (Join-Path $rel 'sabadia/dlm-server/releases/download/v9.9.10/dlm_9.9.10_windows_amd64.zip') -Value 'corrupt'
    Run @('install', 'cli'); Check 'a corrupted download fails' ($code -ne 0 -and $out -match 'checksum mismatch')
    Check 'nothing is installed after a mismatch' (-not (Test-Path (Join-Path $env:LOCALAPPDATA 'Programs\dlm\dlm.exe')))

    # app on arm64 is refused; bad input is refused
    $h = New-Home
    Run @('install', 'app') 'arm64'; Check 'app on arm64 is refused' ($code -ne 0 -and $out -match 'only built for x64')
    Run @('install', 'all', '--version', '1.0.0'); Check '--version with all is refused' ($code -ne 0)
    Run @('install', 'cli', '--bogus'); Check 'an unknown flag is refused' ($code -ne 0)
    Run @('install', 'cli', '--dry-run'); Check 'dry run prints the plan and installs nothing' ($code -eq 0 -and $out -match 'cli: 9\.9\.10' -and -not (Test-Path (Join-Path $env:LOCALAPPDATA 'Programs\dlm\dlm.exe')))
} finally {
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
if ($fail) { Write-Host 'installer tests FAILED'; exit 1 }
exit 0
