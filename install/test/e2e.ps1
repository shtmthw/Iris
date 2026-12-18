# End-to-end test of install.ps1 on a throwaway Windows VM (the CI runner).
# It installs Iris for the current user, so never run it on a machine you use.
#
#   install\test\e2e.ps1 <dist dir> <keyserver.exe> <cloudflared.exe>
#
# Same checks as e2e.sh: a key server with fake keys behind a Cloudflare
# quick tunnel (real https), and a stub for OpenRouter's model list.
param([string]$Dist, [string]$KeyServer, [string]$Cloudflared)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$Dist = (Resolve-Path $Dist).Path
$Here = Split-Path -Parent $MyInvocation.MyCommand.Path
$Work = Join-Path ([IO.Path]::GetTempPath()) ("iris-e2e-" + [Guid]::NewGuid())
New-Item -ItemType Directory $Work | Out-Null
$App = Join-Path $env:LOCALAPPDATA 'Iris'
$Exe = Join-Path $App 'bin\iris.exe'
$AppLog = Join-Path $App 'data\logs\iris.log'
$Out = Join-Path $env:USERPROFILE 'Iris'
$Procs = New-Object System.Collections.ArrayList

$OrKey = 'e2e-or-key-AAAA1111'; $Px1 = 'e2e-px-key-BBBB2222'; $Px2 = 'e2e-px-key-CCCC3333'; $Yt = 'e2e-yt-key-DDDD4444'
$FakeKeys = @($OrKey, $Px1, $Px2, $Yt)

function Step($m) { Write-Host "`n--- $m" -ForegroundColor White }
function Pass($m) { Write-Host "PASS $m" -ForegroundColor Green }
function Warn($m) { Write-Host "WARN $m" -ForegroundColor Yellow; Write-Host "::warning::$m" }
function Dump {
    Write-Host '::group::logs'
    foreach ($f in (Get-ChildItem $Work -Filter *.log) + @(Get-Item $AppLog -ErrorAction SilentlyContinue)) {
        if ($f) { Write-Host "== $($f.FullName)"; Get-Content $f.FullName -Tail 60 -ErrorAction SilentlyContinue }
    }
    Get-ScheduledTask -TaskName Iris -ErrorAction SilentlyContinue | Get-ScheduledTaskInfo | Format-List | Out-String | Write-Host
    Write-Host '::endgroup::'
}
function Fail($m) { Write-Host "FAIL $m" -ForegroundColor Red; Dump; Cleanup; exit 1 }
function Cleanup { foreach ($p in $Procs) { try { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue } catch { } } }

function Bg($name, $file, [string[]]$argList) {
    $p = Start-Process -FilePath $file -ArgumentList $argList -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $Work "$name.out.log") -RedirectStandardError (Join-Path $Work "$name.log")
    [void]$Procs.Add($p)
    return $p
}

function WaitFor([int]$seconds, [string]$what, [scriptblock]$cond) {
    for ($i = 0; $i -lt $seconds; $i++) {
        try { if (& $cond) { return } } catch { }
        Start-Sleep 1
    }
    Fail "$what (waited ${seconds}s)"
}

function Up($port) {
    try { Invoke-WebRequest -UseBasicParsing -Uri "http://127.0.0.1:$port/" -TimeoutSec 3 | Out-Null; return $true } catch { return $false }
}
function Status($port) { Invoke-RestMethod -Uri "http://127.0.0.1:$port/keys/status" -TimeoutSec 5 }
function Slot($st, $svc, $i) { (($st.services | Where-Object { $_.service -eq $svc }).slots)[$i].state }
function ServeProc { Get-CimInstance Win32_Process -Filter "Name='iris.exe'" | Where-Object { $_.CommandLine -match ' serve ' } | Select-Object -First 1 }

function InstallIris([string[]]$argList) {
    $env:IRIS_DOWNLOAD = 'http://127.0.0.1:28911'
    $env:IRIS_LLM_BASE_URL = 'http://127.0.0.1:28913/api/v1'
    $env:IRIS_NO_BROWSER = '1'
    $log = Join-Path $Work ("install-" + [Guid]::NewGuid() + ".log")
    $prev = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    & powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $Dist 'install.ps1') @argList *>&1 | ForEach-Object { "$_" } | Tee-Object -FilePath $log | Write-Host
    $code = $LASTEXITCODE; $ErrorActionPreference = $prev
    return @{ Code = $code; Log = (Get-Content $log -Raw) }
}

Step 'Test servers'
Bg dist python @('-m', 'http.server', '28911', '--bind', '127.0.0.1', '--directory', $Dist) | Out-Null
Bg stub python @((Join-Path $Here 'stub_openrouter.py'), '28913') | Out-Null
$keysDoc = "{""version"": 1, ""keys"": {""openrouter"": [""$OrKey"", """", """"], ""pixabay"": [""$Px1"", ""$Px2"", """"], ""youtube"": [""$Yt""]}}"
$keysFile = Join-Path $Work 'keys.json'
[IO.File]::WriteAllText($keysFile, $keysDoc)
# The key server requires a bearer token (HOSTING.md 2.8), so keys load only
# if the installer saved it and Iris sends it.
$Token = 'e2e-token-Zx3v-kq9_TT0b1mXy2LpQ8rS7uVwA4cD'
$env:KEYSERVER_TOKEN = $Token; $env:KEYSERVER_TOKEN_MODE = 'required'
$ks = Bg keyserver $KeyServer @('--file', $keysFile, '--listen', '127.0.0.1:6969', '--path', '/k-e2e-test')
# trycloudflare.com rate-limits quick tunnels (HTTP 429), and the CI VMs share
# addresses: retry with back-off.
$tunnel = $null
for ($attempt = 1; $attempt -le 8 -and -not $tunnel; $attempt++) {
    $cf = Bg "cloudflared$attempt" $Cloudflared @('tunnel', '--no-autoupdate', '--url', 'http://127.0.0.1:6969')
    for ($i = 0; $i -lt 60 -and -not $tunnel; $i++) {
        Start-Sleep 1
        $m = Select-String -Path (Join-Path $Work "cloudflared$attempt.log") -Pattern 'https://[a-z0-9-]+\.trycloudflare\.com' -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($m) { $tunnel = $m.Matches[0].Value }
        elseif ($cf.HasExited) { break }   # cloudflared gave up (e.g. 429)
    }
    if (-not $tunnel) {
        Stop-Process -Id $cf.Id -Force -ErrorAction SilentlyContinue
        $wait = [Math]::Min($attempt * 30, 180)
        Write-Host "quick tunnel attempt $attempt failed; retrying in ${wait}s"
        Start-Sleep $wait
    }
}
if (-not $tunnel) { Fail 'no quick tunnel URL after 8 attempts' }
$tunnelHost = $tunnel -replace '^https://', ''
WaitFor 180 'quick tunnel name in public DNS' { [bool](Resolve-DnsName -Name $tunnelHost -Server 1.1.1.1 -Type A -DnsOnly -ErrorAction Stop) }
Clear-DnsClientCache -ErrorAction SilentlyContinue
WaitFor 180 'quick tunnel answering /healthz' { (Invoke-WebRequest -UseBasicParsing "$tunnel/healthz" -TimeoutSec 5).Content -eq 'ok' }
$Server = "$tunnel/k-e2e-test"
if (-not ((Invoke-WebRequest -UseBasicParsing $Server -Headers @{ Authorization = "Bearer $Token" }).Content -match $OrKey)) { Fail 'key document not served through the tunnel' }
$noTok = try { (Invoke-WebRequest -UseBasicParsing $Server).StatusCode } catch { [int]$_.Exception.Response.StatusCode }
if ($noTok -ne 404) { Fail "the key server answered $noTok without the token" }
Pass "key server with fake keys at $tunnel (https)"

Step 'Port fallback: 47812 is taken before installing'
$blockerPy = Join-Path $Work 'blocker.py'
[IO.File]::WriteAllText($blockerPy, "import socket, time`ns = socket.socket()`ns.bind(('127.0.0.1', 47812))`ns.listen()`ntime.sleep(10**6)`n")
Bg blocker python @($blockerPy) | Out-Null
WaitFor 10 'port blocker listening' { $c = New-Object Net.Sockets.TcpClient; $c.Connect('127.0.0.1', 47812); $c.Close(); $true }
Pass '47812 is in use'

Step 'Install'
$r = InstallIris @($Server, $Token)
if ($r.Code -ne 0) { Fail 'installer exited non-zero' }
if ($r.Log -notmatch 'dashboard on port 47813') { Fail 'installer did not move to port 47813' }
$Port = 47813
if (-not (Up $Port)) { Fail "dashboard not answering on $Port" }
Pass "installed; dashboard on 127.0.0.1:$Port (47812 was busy)"

Step 'Install result'
foreach ($f in 'bin\iris.exe', 'bin\ffmpeg.exe', 'bin\ffprobe.exe', 'iris.json') {
    if (-not (Test-Path (Join-Path $App $f))) { Fail "missing $f" }
}
$ffv = (& (Join-Path $App 'bin\ffmpeg.exe') -hide_banner -version | Select-Object -First 1)
Write-Host "  $ffv"
if ($ffv -notmatch 'version (N-|([6-9]|[1-9][0-9])\.)') { Fail 'bundled ffmpeg is older than 6' }
$cfgBytes = [IO.File]::ReadAllBytes((Join-Path $App 'iris.json'))
if ($cfgBytes[0] -eq 0xEF) { Fail 'config has a UTF-8 byte-order mark' }
Pass 'program, ffmpeg (6 or newer) and ffprobe in place; config is plain UTF-8'
$cfg = Get-Content (Join-Path $App 'iris.json') -Raw | ConvertFrom-Json
if (-not ($cfg.keep_unknown_licence_videos -and $cfg.keep_unknown_licence_images)) { Fail 'unlicensed media not kept' }
if (-not $cfg.client_mode -or @($cfg.disabled_sources).Count -ne 0) { Fail 'sources/client mode differ' }
if ($cfg.form.clip_max -ne 15 -or $cfg.form.image_max_results -ne 5) { Fail 'form defaults differ' }
if ($cfg.leads -and $cfg.leads.enabled) { Fail 'leads must stay off in team installs (LEADS.md 2)' }
if ($cfg.public_host) { Fail 'team installs must not set public_host (HOSTING.md 6)' }
if ($cfg.keys.server_token) { Fail 'the key server token must not be in iris.json' }
Pass "config keeps unlicensed videos and images, with Matt's form defaults; leads off; no public_host"
$kdoc = Get-Content (Join-Path $App 'keys.json') -Raw | ConvertFrom-Json
if ($kdoc.server_token -ne $Token) { Fail 'the key server token is not in the keys file' }
if ((Get-Content (Join-Path $App 'iris.json') -Raw).Contains($Token)) { Fail 'the key server token is in iris.json' }
$st = Status $Port
if ($st.origin -notlike 'Keys from the key server*') { Fail "keys did not come from the server: $($st.origin)" }
if ((Slot $st 'openrouter' 0) -ne 'in_use') { Fail 'openrouter slot 1 not in use' }
if ((Slot $st 'pixabay' 1) -ne 'ready') { Fail 'pixabay slot 2 not ready' }
Pass "keys loaded from the key server ($($st.origin))"
if ($st.key_server_token -ne 'set') { Fail 'key status does not say the token is set' }
if ((Invoke-WebRequest -UseBasicParsing -Uri "http://127.0.0.1:$Port/keys/status").Content.Contains($Token)) { Fail 'key status shows the token' }
$logText = Get-Content (Join-Path $App 'data\logs\iris.log') -Raw -ErrorAction SilentlyContinue
if ($logText -and $logText.Contains($Token)) { Fail 'the key server token is in the log' }
$ksLog = Get-Content (Join-Path $Work 'keyserver.log') -Raw -ErrorAction SilentlyContinue
if ($ksLog -and $ksLog.Contains($Token)) { Fail 'the key server logged the token' }
Pass 'key server token saved in the keys file, kept out of iris.json, the log and the dashboard'
# The dashboard is an app: / is its page, and /api/ui/home is what the
# form shows (whether requests are accepted, and the tabs).
$page = (Invoke-WebRequest -UseBasicParsing "http://127.0.0.1:$Port/").Content
if ($page -notmatch '<div id="root">') { Fail 'dashboard page missing' }
$formData = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/api/ui/home"
if (-not $formData.Available) {
    if ($formData.Why -match 'No OpenRouter API key') { Fail 'dashboard says there is no LLM key' }
    Fail "form page says new requests are unavailable: $($formData.Why)"
}
if ($formData.LeadsOn) { Fail 'the Leads tab is on in a team install' }
if (-not (Select-String -Path (Join-Path $Work 'stub.log') -Pattern '"GET /api/v1/models' -Quiet)) { Fail 'the startup model check did not reach the stub' }
Pass 'dashboard accepts requests; startup model check passed'

Step 'Starts at logon'
$task = Get-ScheduledTask -TaskName Iris -ErrorAction SilentlyContinue
$mode = (Get-Content (Join-Path $App 'data\autostart.txt') -ErrorAction SilentlyContinue | Select-Object -First 1)
if ($task) {
    if (-not ($task.Triggers | Where-Object { $_.CimClass.CimClassName -eq 'MSFT_TaskLogonTrigger' })) { Fail 'task has no logon trigger' }
    if ($task.Actions[0].Arguments -notmatch '^supervise ') { Fail 'task does not start the supervisor' }
    Pass "scheduled task Iris: logon trigger, runs 'iris supervise' (mode: $mode)"
} elseif (Test-Path (Join-Path ([Environment]::GetFolderPath('Startup')) 'Iris.lnk')) {
    Warn "no scheduled task; using the Startup folder (mode: $mode)"
} else { Fail 'no autostart entry at all' }

Step 'Restarts after a crash'
$old = ServeProc
if (-not $old) { Fail 'no serve process found' }
Stop-Process -Id $old.ProcessId -Force
WaitFor 60 'a new serve process' { $n = ServeProc; $n -and $n.ProcessId -ne $old.ProcessId }
WaitFor 60 'dashboard back after the crash' { Up $Port }
Pass "killed pid $($old.ProcessId); the supervisor started pid $((ServeProc).ProcessId)"

Step 'Comes back at the next logon'
Get-Process iris -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe } | Stop-Process -Force
WaitFor 30 'Iris stopped' { -not (Up $Port) }
if ($task) {
    Start-ScheduledTask -TaskName Iris   # exactly what the logon trigger runs
    $back = $false
    for ($i = 0; $i -lt 90 -and -not $back; $i++) { Start-Sleep 1; $back = Up $Port }
    if ($back) { Pass "the logon task started Iris again on port $Port" }
    elseif ($mode -eq 'task-registered-started-directly') {
        Warn 'this CI session cannot run logon tasks (the installer saw the same and started Iris directly); a real logon runs the task'
        Start-Process -FilePath $Exe -ArgumentList "supervise -config `"$(Join-Path $App 'iris.json')`"" -WindowStyle Hidden
        WaitFor 60 'dashboard after starting the supervisor' { Up $Port }
    } else { Fail 'the logon task did not start Iris' }
} else {
    Start-Process -FilePath $Exe -ArgumentList "supervise -config `"$(Join-Path $App 'iris.json')`"" -WindowStyle Hidden
    WaitFor 60 'dashboard back' { Up $Port }
    Pass 'started from the Startup folder entry'
}

Step "Starts with the key server down (Matt's PC off)"
Stop-Process -Id $ks.Id -Force
Start-Sleep 1
$p = ServeProc; if ($p) { Stop-Process -Id $p.ProcessId -Force }   # the supervisor restarts it
WaitFor 60 'serve restarted' { $n = ServeProc; $n -and (-not $p -or $n.ProcessId -ne $p.ProcessId) }
WaitFor 90 'dashboard up without the key server' { Up $Port }
$st = Status $Port
if ($st.origin -notlike "Keys from the keys file*key server didn't answer*") { Fail "unexpected origin: $($st.origin)" }
if ((Slot $st 'openrouter' 0) -ne 'in_use') { Fail 'cached openrouter key not used' }
Pass $st.origin
Bg keyserver2 $KeyServer @('--file', $keysFile, '--listen', '127.0.0.1:6969', '--path', '/k-e2e-test') | Out-Null

Step 'Update by running the command again'
New-Item -ItemType Directory -Force $Out | Out-Null
Set-Content (Join-Path $Out 'e2e-marker') 'keep'
$r = InstallIris @($Server)
if ($r.Code -ne 0) { Fail 'second install failed' }
if ($r.Log -notmatch "dashboard on port $Port") { Fail 'the update changed the port' }
if (-not (Up $Port)) { Fail 'dashboard not up after the update' }
if (-not (Test-Path (Join-Path $Out 'e2e-marker'))) { Fail 'the update removed files in Iris' }
if ((Status $Port).origin -notlike 'Keys from the key server*') { Fail 'keys not from the server after the update' }
Pass "updated in place on port $Port; $Out kept"

Step 'No key outside the cached keys file'
$cache = Join-Path $App 'keys.json'
$leaks = @(Get-ChildItem $App, $Out -Recurse -File | Where-Object { $_.FullName -ne $cache } |
    Select-String -SimpleMatch -Pattern $FakeKeys -List -ErrorAction SilentlyContinue)
if ($leaks.Count -gt 0) { $leaks | ForEach-Object { Write-Host "  key in $($_.Path)" }; Fail "$($leaks.Count) files hold a key" }
Pass "keys only in $cache"

Step 'Uninstall'
$r = InstallIris @('-Uninstall')
if ($r.Code -ne 0) { Fail 'uninstall failed' }
WaitFor 20 'dashboard stopped' { -not (Up $Port) }
if (Test-Path $App) { Fail "$App still exists" }
if (Get-ScheduledTask -TaskName Iris -ErrorAction SilentlyContinue) { Fail 'scheduled task left behind' }
if (Test-Path (Join-Path ([Environment]::GetFolderPath('Startup')) 'Iris.lnk')) { Fail 'Startup shortcut left behind' }
if (-not (Test-Path (Join-Path $Out 'e2e-marker'))) { Fail 'uninstall removed the Iris folder' }
Pass 'removed program and autostart; Iris folder kept'

Cleanup
Write-Host "`nAll installer checks passed on Windows $([Environment]::OSVersion.Version)" -ForegroundColor Green
