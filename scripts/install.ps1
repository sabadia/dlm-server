# dlm installer for Windows (PowerShell 5.1 or 7). macOS, Linux and WSL use install.sh.
#
#   irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1))) install app
#   $env:DLM_INSTALL_ARGS = 'install web'; irm https://raw.githubusercontent.com/sabadia/dlm-server/main/scripts/install.ps1 | iex
#
# `irm | iex` cannot pass arguments, so it reads DLM_INSTALL_ARGS, or opens a menu. Commands and
# flags match install.sh; run with --help. Everything lives in one function that runs on the last
# line, so a download cut short does nothing.

function Invoke-DlmInstall {
    param([string[]]$Argv)

    Set-StrictMode -Version 2.0
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'   # Invoke-WebRequest is very slow in 5.1 with progress
    try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 } catch { }

    $ServerRepo = 'sabadia/dlm-server'
    $AppRepo = 'sabadia/dlm-download-manager'
    $ExtRepo = 'sabadia/dlm-extension'
    $InnoKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{6B5D6C0A-3F1C-4B2E-9E54-0D1C7A2F5A11}_is1'
    $BaseUrl = if ($env:DLM_INSTALL_BASE_URL) { $env:DLM_INSTALL_BASE_URL } else { 'https://github.com' }
    $Detect = $env:DLM_INSTALL_DETECT -ne '0'   # 0 ignores package managers and any dlm on PATH (tests)

    $o = @{ Action = ''; Kinds = @(); Version = ''; Channel = 'stable'; Method = ''; Prefix = ''; Service = ''
            Purge = $false; Yes = $false; Dry = $false; Quiet = $false; Browsers = @() }

    function Say($m) { if (-not $o.Quiet) { Write-Host $m } }
    function Warn($m) { Write-Warning "dlm-install: $m" }
    function Fail($m) { throw "dlm-install: error: $m" }

    function Show-Usage {
        @'
dlm installer (Windows)

Usage: install.ps1 [command] [kind ...] [flags]

Commands   install | update | uninstall | status (list). With none, a menu opens.
Kinds      cli, web (cli + login service + web UI address), app, extension, all
Flags
  --version V      install this release (one kind only; each repo has its own versions)
  --channel C      stable (default) or beta
  --method M       direct (default), scoop or winget (cli only)
  --prefix DIR     install the cli into DIR (default %LOCALAPPDATA%\Programs\dlm)
  --browser B      extension: chrome, edge, brave, chromium or firefox (repeatable; default: every one found)
  --service        cli: also install the daemon as a login item
  --no-service     web: skip the login item
  --purge          uninstall: also delete config, data and cache (downloads are never touched)
  -y, --yes        do not ask
  --dry-run        show what would happen
  -q, --quiet      print less
'@ | Write-Host
    }

    # ---- arguments ----
    if (-not $Argv -or $Argv.Count -eq 0) { if ($env:DLM_INSTALL_ARGS) { $Argv = $env:DLM_INSTALL_ARGS -split '\s+' | Where-Object { $_ } } }
    $i = 0
    function Next-Value($flag) {
        if ($script:i + 1 -ge $Argv.Count) { Fail "$flag needs a value" }
        $script:i++
        return $Argv[$script:i]
    }
    for ($script:i = 0; $script:i -lt @($Argv).Count; $script:i++) {
        $a = $Argv[$script:i]
        $val = $null
        if ($a -like '--*=*') { $val = $a.Substring($a.IndexOf('=') + 1); $a = $a.Substring(0, $a.IndexOf('=')) }
        switch -Regex ($a) {
            '^(install|update|uninstall|remove|status|list)$' {
                if ($o.Action) { Fail "more than one command: $($o.Action) and $a" }
                $o.Action = switch ($a) { 'remove' { 'uninstall' } 'list' { 'status' } default { $a } }
            }
            '^(cli|web|app|extension|extensions|ext|browser|all)$' { $o.Kinds += $a }
            '^--version$' { $o.Version = if ($null -ne $val) { $val } else { Next-Value $a } }
            '^--channel$' { $o.Channel = if ($null -ne $val) { $val } else { Next-Value $a } }
            '^--method$' { $o.Method = if ($null -ne $val) { $val } else { Next-Value $a } }
            '^--prefix$' { $o.Prefix = if ($null -ne $val) { $val } else { Next-Value $a } }
            '^--browser$' { $bv = if ($null -ne $val) { $val } else { Next-Value $a }; $o.Browsers += $bv }
            '^--service$' { $o.Service = '1' }
            '^--no-service$' { $o.Service = '0' }
            '^--purge$' { $o.Purge = $true }
            '^(-y|--yes)$' { $o.Yes = $true }
            '^--dry-run$' { $o.Dry = $true }
            '^(-q|--quiet)$' { $o.Quiet = $true }
            '^(-h|--help)$' { Show-Usage; return }
            default { Fail "unknown argument: $a (see --help)" }
        }
    }
    if ($o.Channel -notin 'stable', 'beta') { Fail '--channel must be stable or beta' }
    if ($o.Method -eq 'direct') { $o.Method = '' }
    if ($o.Method -notin '', 'scoop', 'winget') { Fail '--method must be direct, scoop or winget here (brew, deb and rpm are for install.sh)' }

    # ---- platform ----
    $isWin = ($env:OS -eq 'Windows_NT') -or ($PSVersionTable.PSVersion.Major -ge 6 -and $IsWindows)
    if (-not $isWin -and -not $env:DLM_INSTALL_FORCE) { Fail 'this script is for Windows; use install.sh on macOS and Linux' }
    $archRaw = if ($env:DLM_INSTALL_ARCH) { $env:DLM_INSTALL_ARCH } elseif ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $Arch = switch -Regex ($archRaw) { 'ARM64' { 'arm64' } 'AMD64|x86_64' { 'amd64' } default { Fail "unsupported CPU: $archRaw" } }
    $LocalApp = if ($env:LOCALAPPDATA) { $env:LOCALAPPDATA } else { Join-Path $HOME 'AppData\Local' }
    $RoamApp = if ($env:APPDATA) { $env:APPDATA } else { Join-Path $HOME 'AppData\Roaming' }
    $BinDir = if ($o.Prefix) { $o.Prefix } else { Join-Path $LocalApp 'Programs\dlm' }
    $ConfigDir = Join-Path $RoamApp 'dlm'
    $DataDir = Join-Path $LocalApp 'dlm'
    $State = if ($env:DLM_INSTALL_STATE) { $env:DLM_INSTALL_STATE } else { Join-Path $ConfigDir 'installer.state' }
    $Tmp = Join-Path ([IO.Path]::GetTempPath()) ('dlm-install-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $Tmp | Out-Null

    # ---- receipt (same "key=value" lines as install.sh) ----
    function State-Get($key) {
        if (-not (Test-Path $State)) { return '' }
        $hit = Get-Content -LiteralPath $State | Where-Object { $_ -like "$key=*" } | Select-Object -Last 1
        if ($hit) { return $hit.Substring($key.Length + 1) } else { return '' }
    }
    function State-Set($key, $value) {
        New-Item -ItemType Directory -Force -Path (Split-Path $State) | Out-Null
        $keep = @(); if (Test-Path $State) { $keep = @(Get-Content -LiteralPath $State | Where-Object { $_ -notlike "$key=*" }) }
        Set-Content -LiteralPath $State -Value ($keep + "$key=$value") -Encoding ASCII
    }
    function State-Del($prefix) {
        if (-not (Test-Path $State)) { return }
        Set-Content -LiteralPath $State -Value @(Get-Content -LiteralPath $State | Where-Object { $_ -notlike "$prefix.*" }) -Encoding ASCII
    }

    # ---- network ----
    function Get-FileUrl($url, $dest) {
        if ($url -like 'file://*') {
            if (-not $env:DLM_INSTALL_BASE_URL) { Fail 'refusing a file:// URL' }
            Copy-Item -LiteralPath ([Uri]$url).LocalPath -Destination $dest -ErrorAction Stop
        } elseif ($url -like 'https://*') {
            try { Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $dest } catch { Fail "download failed: $url ($($_.Exception.Message))" }
        } else { Fail "refusing a non-https URL: $url" }
    }
    function Get-LatestTag($repo) {
        if ($o.Version) { if ($o.Version.StartsWith('v')) { return $o.Version } else { return "v$($o.Version)" } }
        $tag = ''
        if ($BaseUrl -like 'file://*') {
            $f = Join-Path ([Uri]$BaseUrl).LocalPath "$repo/latest"
            if (Test-Path $f) { $tag = (Get-Content -LiteralPath $f -Raw).Trim() }
        } elseif ($o.Channel -eq 'beta') {
            $h = @{}; if ($env:GITHUB_TOKEN) { $h['Authorization'] = "Bearer $($env:GITHUB_TOKEN)" }
            $tag = (Invoke-RestMethod -UseBasicParsing -Headers $h -Uri "https://api.github.com/repos/$repo/releases" | Select-Object -First 1).tag_name
        } else {
            # The redirect target of /releases/latest names the tag, with no API rate limit.
            $req = [Net.HttpWebRequest]::Create("$BaseUrl/$repo/releases/latest")
            $req.AllowAutoRedirect = $false
            $resp = $req.GetResponse()
            $loc = $resp.Headers['Location']; $resp.Close()
            if ($loc -match '/tag/(.+)$') { $tag = $Matches[1] }
        }
        if (-not $tag) { Fail "could not find the latest release of $repo" }
        return $tag
    }
    function Get-Verified($repo, $tag, $asset, $sums) {
        $url = "$BaseUrl/$repo/releases/download/$tag"
        Say "  downloading $asset"
        Get-FileUrl "$url/$asset" (Join-Path $Tmp $asset)
        $sumFile = Join-Path $Tmp "$sums.for.$asset"
        Get-FileUrl "$url/$sums" $sumFile
        $want = $null
        foreach ($line in Get-Content -LiteralPath $sumFile) {
            $p = $line -split '\s+', 2
            if ($p.Count -eq 2 -and ($p[1].TrimStart('*') -eq $asset)) { $want = $p[0]; break }
        }
        if (-not $want) { Fail "$asset is not listed in $sums" }
        $got = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $Tmp $asset)).Hash
        if ($want -ne $got) { Fail "checksum mismatch for $asset (expected $want, got $got)" }
        return (Join-Path $Tmp $asset)
    }

    # ---- detection ----
    function Has-Cmd($n) { [bool](Get-Command $n -ErrorAction SilentlyContinue) }
    function Dlm-Cmd {
        $p = State-Get 'cli.path'
        if ($p -and (Test-Path -LiteralPath $p)) { return $p }
        if ($Detect) { $c = Get-Command dlm -ErrorAction SilentlyContinue; if ($c) { return $c.Source } }
        return ''
    }
    function Method-Of($kind) {
        $m = State-Get "$kind.method"
        if ($m) { return $m }
        if (-not $Detect) { return '' }
        if ($kind -eq 'app') {
            if (Test-Path $InnoKey) { return 'direct' }
            return ''
        }
        if (Has-Cmd scoop) { if ((scoop list 2>$null | Out-String) -match '(?m)^\s*dlm\s') { return 'scoop' } }
        if (Has-Cmd winget) { winget list --id sabadia.dlm -e --disable-interactivity 2>$null | Out-Null; if ($LASTEXITCODE -eq 0) { return 'winget' } }
        if (Dlm-Cmd) { return 'direct' }
        return ''
    }
    function Installed-Version($kind) {
        $v = State-Get "$kind.version"
        if (-not $v -and $kind -eq 'app' -and $Detect -and (Test-Path $InnoKey)) { $v = (Get-ItemProperty $InnoKey).DisplayVersion }
        if (-not $v -and $kind -eq 'cli' -and $Detect) { $d = Dlm-Cmd; if ($d) { $v = ((& $d --version 2>$null) -split '\s+' | Select-Object -Last 1) } }
        return $v
    }
    function Stop-Daemon { $d = Dlm-Cmd; if ($d) { try { & $d system stop 2>$null | Out-Null } catch { } } }
    function Add-UserPath($dir) {
        $cur = [Environment]::GetEnvironmentVariable('Path', 'User')
        if (-not $cur) { $cur = '' }
        if (($cur -split ';') -notcontains $dir) {
            [Environment]::SetEnvironmentVariable('Path', ($cur.TrimEnd(';') + ';' + $dir).TrimStart(';'), 'User')
            Say "  added $dir to your PATH (open a new terminal to use it)"
        }
    }
    function Remove-UserPath($dir) {
        $cur = [Environment]::GetEnvironmentVariable('Path', 'User')
        if ($cur) { [Environment]::SetEnvironmentVariable('Path', ((($cur -split ';') | Where-Object { $_ -and $_ -ne $dir }) -join ';'), 'User') }
    }
    function Remove-Path($p) { if ($p -and (Test-Path -LiteralPath $p)) { Say "  removing $p"; Remove-Item -LiteralPath $p -Recurse -Force } }

    # ---- kinds ----
    function Do-Cli {
        $tag = Get-LatestTag $ServerRepo; $ver = $tag.TrimStart('v')
        $cur = Installed-Version 'cli'
        $method = if ($o.Method) { $o.Method } else { Method-Of 'cli' }
        if (-not $method) { $method = 'direct' }
        if ($cur -eq $ver -and -not $o.Method) { Say "dlm $ver is already installed"; return }
        Say "cli: $(if ($cur) { "$cur -> " })$ver ($method)"
        if ($o.Dry) { return }
        switch ($method) {
            'scoop' {
                if (-not (Has-Cmd scoop)) { Fail 'scoop is not installed' }
                if ($cur) { scoop update dlm } else { scoop bucket add sabadia https://github.com/sabadia/scoop-bucket 2>$null; scoop install dlm }
            }
            'winget' {
                if (-not (Has-Cmd winget)) { Fail 'winget is not installed' }
                if ($cur) { winget upgrade --id sabadia.dlm -e --disable-interactivity } else { winget install --id sabadia.dlm -e --disable-interactivity }
            }
            'direct' {
                $asset = "dlm_${ver}_windows_$Arch.zip"
                $zip = Get-Verified $ServerRepo $tag $asset "dlm_${ver}_checksums.txt"
                $ex = Join-Path $Tmp 'cli'
                Expand-Archive -LiteralPath $zip -DestinationPath $ex -Force
                if (-not (Test-Path (Join-Path $ex 'dlm.exe'))) { Fail "$asset has no dlm.exe" }
                Stop-Daemon
                New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
                Copy-Item -LiteralPath (Join-Path $ex 'dlm.exe') -Destination (Join-Path $BinDir 'dlm.exe.new') -Force
                Move-Item -LiteralPath (Join-Path $BinDir 'dlm.exe.new') -Destination (Join-Path $BinDir 'dlm.exe') -Force
                State-Set 'cli.path' (Join-Path $BinDir 'dlm.exe')
                if (-not $env:DLM_INSTALL_STATE) { Add-UserPath $BinDir }
            }
            default { Fail "unknown method for cli: $method" }
        }
        State-Set 'cli.method' $method
        State-Set 'cli.version' $ver
        if ((State-Get 'cli.service') -eq '1') { try { & (Dlm-Cmd) service install 2>$null | Out-Null } catch { Warn 'could not restart the dlm service' } }
        Say "  installed dlm $ver"
    }

    function Do-Web {
        Do-Cli
        if ($o.Dry) { return }
        $d = Dlm-Cmd
        if (-not $d) { Fail 'dlm is not on PATH yet; open a new terminal and run: dlm service install' }
        if ($o.Service -ne '0') {
            $okSvc = $false
            try { & $d service install 2>$null | Out-Null; $okSvc = ($LASTEXITCODE -eq 0) } catch { }
            if ($okSvc) { State-Set 'cli.service' '1'; Say '  daemon installed as a login item' } else { Warn 'could not install the login item; start the daemon with: dlm serve' }
        } else { Say '  start the daemon with: dlm serve' }
        $url = ''; try { $url = (& $d web url 2>$null | Select-Object -First 1) } catch { }
        if (-not $url) { $url = 'http://127.0.0.1:17171/' }
        Say "  web UI: $url  (install it as an app from the browser menu)"
    }

    function Do-App {
        if ($Arch -ne 'amd64') { Fail "the desktop app is only built for x64 on Windows (this is $Arch); use: install web" }
        $tag = Get-LatestTag $AppRepo; $ver = $tag.TrimStart('v')
        $cur = Installed-Version 'app'
        if ($cur -eq $ver -and -not $o.Method) { Say "DLM app $ver is already installed"; return }
        Say "app: $(if ($cur) { "$cur -> " })$ver (direct)"
        if ($o.Dry) { return }
        $exe = Get-Verified $AppRepo $tag "DLM_${ver}_windows_x64_setup.exe" 'SHA256SUMS'
        Get-Process dlm_app -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
        $p = Start-Process -FilePath $exe -ArgumentList '/VERYSILENT', '/CURRENTUSER', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-' -Wait -PassThru
        if ($p.ExitCode -ne 0) { Fail "the installer exited with code $($p.ExitCode)" }
        State-Set 'app.method' 'direct'
        State-Set 'app.version' $ver
        Say "  installed DLM app $ver (Windows SmartScreen may warn: the app is not signed yet)"
    }

    function Find-Browsers {
        $found = @()
        $pf = @($env:ProgramFiles, ${env:ProgramFiles(x86)}, $LocalApp) | Where-Object { $_ }
        $probe = @{ chrome = 'Google\Chrome\Application\chrome.exe'; edge = 'Microsoft\Edge\Application\msedge.exe'
                    brave = 'BraveSoftware\Brave-Browser\Application\brave.exe'; firefox = 'Mozilla Firefox\firefox.exe' }
        foreach ($b in $probe.Keys) { foreach ($root in $pf) { if (Test-Path (Join-Path $root $probe[$b])) { $found += $b; break } } }
        return $found
    }
    function Browser-Exe($b) {
        $pf = @($env:ProgramFiles, ${env:ProgramFiles(x86)}, $LocalApp) | Where-Object { $_ }
        $rel = @{ chrome = 'Google\Chrome\Application\chrome.exe'; edge = 'Microsoft\Edge\Application\msedge.exe'; brave = 'BraveSoftware\Brave-Browser\Application\brave.exe'; firefox = 'Mozilla Firefox\firefox.exe' }[$b]
        if ($rel) { foreach ($root in $pf) { $p = Join-Path $root $rel; if (Test-Path $p) { return $p } } }
        return ''
    }

    function Do-Extension {
        $tag = Get-LatestTag $ExtRepo; $ver = $tag.TrimStart('v')
        $cur = Installed-Version 'extension'
        $list = @($o.Browsers)
        if (-not $list) { $s = State-Get 'extension.browsers'; if ($s) { $list = $s -split ',' } }
        if (-not $list) { $list = @(Find-Browsers) }
        if (-not $list) { Fail 'no supported browser found; name one with --browser chrome|edge|brave|chromium|firefox' }
        if ($cur -eq $ver -and $o.Browsers.Count -eq 0) { Say "dlm-extension $ver is already installed"; return }
        Say "extension: $(if ($cur) { "$cur -> " })$ver for $($list -join ' ')"
        if ($o.Dry) { return }
        $extDir = Join-Path $DataDir 'extension'
        New-Item -ItemType Directory -Force -Path $extDir | Out-Null
        $unpacked = $false; $registered = @()
        foreach ($b in $list) {
            switch ($b) {
                'firefox' {
                    $xpi = Get-Verified $ExtRepo $tag "dlm-extension-$ver-firefox.xpi" 'SHA256SUMS'
                    $keep = Join-Path $extDir 'dlm-extension-firefox.xpi'
                    Copy-Item -LiteralPath $xpi -Destination $keep -Force
                    Say "  firefox: $keep"
                    $ff = Browser-Exe 'firefox'
                    if ($ff -and -not $env:DLM_INSTALL_NO_OPEN) { Start-Process -FilePath $ff -ArgumentList ('"' + $keep + '"') }
                    Say '    Firefox asks once to add the extension (signed by Mozilla); allow it on all sites.'
                }
                { $_ -in 'chrome', 'edge', 'brave', 'chromium' } {
                    if (-not $unpacked) {
                        $zip = Get-Verified $ExtRepo $tag "dlm-extension-$ver-chrome.zip" 'SHA256SUMS'
                        $new = Join-Path $extDir 'chromium.new'
                        Remove-Path $new
                        Expand-Archive -LiteralPath $zip -DestinationPath $new -Force
                        Remove-Path (Join-Path $extDir 'chromium')
                        Move-Item -LiteralPath $new -Destination (Join-Path $extDir 'chromium')
                        $unpacked = $true
                    }
                    $url = switch ($b) { 'edge' { 'edge://extensions' } 'brave' { 'brave://extensions' } default { 'chrome://extensions' } }
                    Say "  ${b}: unpacked in $(Join-Path $extDir 'chromium')"
                    if (-not $cur) { Say "    Chrome removed command-line loading, so one manual step is left: open $url, turn on Developer mode, choose Load unpacked, pick that folder." }
                    else { Say "    open $url and press the reload button on DLM." }
                }
                default { Fail "unknown browser: $b" }
            }
            $registered += $b
        }
        $d = Dlm-Cmd
        if ($d) {
            foreach ($b in $registered) {
                $okHost = $false
                try { & $d native-host install --browser $b 2>$null | Out-Null; $okHost = ($LASTEXITCODE -eq 0) } catch { }
                if ($okHost) { Say "  native host registered for $b" } else { Warn "could not register the native host for $b (run: dlm native-host install)" }
            }
        } else { Say "  the extension reaches the daemon through the native host: install the app, or run 'install cli' and then 'dlm native-host install'." }
        State-Set 'extension.version' $ver
        State-Set 'extension.method' 'direct'
        State-Set 'extension.browsers' ($list -join ',')
    }

    # ---- uninstall ----
    function Undo-Cli {
        $m = Method-Of 'cli'
        if (-not $m) { Say 'cli: not installed'; return }
        Say "cli: removing ($m)"
        if ($o.Dry) { return }
        $d = Dlm-Cmd
        if ($d) { foreach ($a in @('service uninstall', 'native-host uninstall', 'system stop')) { try { & $d @($a -split ' ') 2>$null | Out-Null } catch { } } }
        switch ($m) {
            'scoop' { scoop uninstall dlm }
            'winget' { winget uninstall --id sabadia.dlm -e --disable-interactivity }
            'direct' { $p = State-Get 'cli.path'; Remove-Path $p; if ($p -and -not $env:DLM_INSTALL_STATE) { Remove-UserPath (Split-Path $p) } }
        }
        State-Del 'cli'
    }
    function Undo-App {
        $m = Method-Of 'app'
        if (-not $m) { Say 'app: not installed'; return }
        Say "app: removing ($m)"
        if ($o.Dry) { return }
        Get-Process dlm_app -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
        if (Test-Path $InnoKey) {
            $u = (Get-ItemProperty $InnoKey).UninstallString -replace '"', ''
            if ($u -and (Test-Path $u)) { Start-Process -FilePath $u -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART' -Wait }
        }
        State-Del 'app'
    }
    function Undo-Extension {
        if (-not (State-Get 'extension.version')) { Say 'extension: not installed'; return }
        Say 'extension: removing'
        if ($o.Dry) { return }
        $d = Dlm-Cmd
        if ($d) { try { & $d native-host uninstall 2>$null | Out-Null } catch { } }
        Remove-Path (Join-Path $DataDir 'extension')
        State-Del 'extension'
        Say "  also remove the extension itself on your browser's extensions page; a script cannot do that."
    }
    function Purge-Data {
        Say 'purging config, data and cache'
        if ($o.Dry) { return }
        Remove-Path $DataDir
        Remove-Path $ConfigDir
    }

    # ---- commands ----
    function Run-Status {
        foreach ($k in 'cli', 'app', 'extension') {
            $m = Method-Of $k; $v = Installed-Version $k
            if ($m) { '{0,-10} {1,-10} {2}' -f $k, $(if ($v) { $v } else { 'unknown' }), $m } else { '{0,-10} {1}' -f $k, 'not installed' }
        }
    }
    function Can-Prompt { return (-not $env:DLM_INSTALL_NO_TTY) -and [Environment]::UserInteractive -and ($Host.Name -ne 'Default Host') }
    function Menu {
        if (-not (Can-Prompt)) { Fail 'no command given; try --help' }
        $a = Read-Host "dlm installer`n  1) install`n  2) update`n  3) uninstall`n  4) status`nchoose"
        $o.Action = switch ($a) { '1' { 'install' } '2' { 'update' } '3' { 'uninstall' } '4' { 'status' } default { Fail 'no such choice' } }
        if ($o.Action -ne 'status') { $k = Read-Host 'kinds (cli web app extension all) [all]'; $o.Kinds = @(if ($k) { $k -split '\s+' } else { 'all' }) }
    }

    try {
        if (-not $o.Action) { Menu }
        if ($o.Action -eq 'status') { Run-Status; return }
        if (-not $o.Kinds) {
            if ($o.Action -in 'update', 'uninstall') { $o.Kinds = @('all') } else { Fail 'which kind? one or more of: cli web app extension all' }
        }
        $kinds = @()
        foreach ($k in $o.Kinds) {
            switch ($k) {
                { $_ -in 'cli', 'web', 'app', 'extension' } { $kinds += $k }
                { $_ -in 'extensions', 'ext', 'browser' } { $kinds += 'extension' }
                'all' { $kinds += @('cli', 'app', 'extension') }
                default { Fail "unknown kind: $k" }
            }
        }
        $kinds = @($kinds | Select-Object -Unique)
        if ($o.Version -and $kinds.Count -ne 1) { Fail '--version needs exactly one kind: each repo has its own version numbers' }

        switch ($o.Action) {
            'install' { foreach ($k in $kinds) { switch ($k) { 'cli' { Do-Cli } 'web' { Do-Web } 'app' { Do-App } 'extension' { Do-Extension } } } }
            'update' {
                foreach ($k in $kinds) {
                    if (-not (Method-Of $k) -and -not (State-Get "$k.version")) { Say "${k}: not installed (use: install $k)"; continue }
                    switch ($k) { { $_ -in 'cli', 'web' } { Do-Cli } 'app' { Do-App } 'extension' { Do-Extension } }
                }
            }
            'uninstall' {
                if ($o.Purge -and -not $o.Yes) {
                    if (-not (Can-Prompt)) { Fail 'not purging; pass --yes to confirm, or run again without --purge to keep your data' }
                    if ((Read-Host 'Delete all dlm config, data and cache (tokens, database, logs)? Downloads stay. [y/N]') -notmatch '^(y|yes)$') { Fail 'not purging' }
                }
                foreach ($k in $kinds) { switch ($k) { { $_ -in 'cli', 'web' } { Undo-Cli } 'app' { Undo-App } 'extension' { Undo-Extension } } }
                if ($o.Purge) { Purge-Data }
            }
        }
    } finally {
        Remove-Item -LiteralPath $Tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

Invoke-DlmInstall -Argv @($args)
