# Iris (Iris) installer for Windows. No admin rights needed.
#
#   powershell -ExecutionPolicy Bypass -c "& ([scriptblock]::Create((irm https://github.com/shtmthw/Iris/releases/latest/download/install.ps1))) 'KEY-SERVER-URL' ['CLIENT-ID' 'CLIENT-SECRET']"
#
# Downloads Iris and ffmpeg/ffprobe (6 or newer), writes the config, and starts
# the dashboard on localhost now and at every logon. Running it again updates
# everything in place and keeps your clips. Pass -Uninstall instead of the URL
# to remove it (your clips in %USERPROFILE%\Iris are kept). The optional
# client id and secret are the key server's Cloudflare Access service token
# (HOSTING.md 2.8); they go into the keys file (keys.json, only you can read
# it), never into iris.json.
param(
    [Parameter(Position = 0)][string]$ServerUrl = $env:IRIS_KEY_SERVER,
    [Parameter(Position = 1)][string]$ClientId = $env:IRIS_KEYSERVER_CLIENT_ID,
    [Parameter(Position = 2)][string]$ClientSecret = $env:IRIS_KEYSERVER_CLIENT_SECRET,
    [switch]$Uninstall
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'   # Invoke-WebRequest is very slow with the progress bar
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = 'shtmthw/Iris'
# The download bases and the LLM address can be overridden for testing only.
$Download = if ($env:IRIS_DOWNLOAD) { $env:IRIS_DOWNLOAD } else { "https://github.com/$Repo/releases/latest/download" }
$FfmpegRelease = if ($env:IRIS_FFMPEG_DOWNLOAD) { $env:IRIS_FFMPEG_DOWNLOAD } else { 'https://github.com/eugeneware/ffmpeg-static/releases/download/b6.1.1' }
$Ports = 47812..47820
$ScoreModel = 'meta/muse-ember-1.1:free'
$SteerModel = 'meta/muse-ember-1.1:free'

$App = Join-Path $env:LOCALAPPDATA 'Iris'
$Bin = Join-Path $App 'bin'
$Out = Join-Path $env:USERPROFILE 'Iris'
$Cfg = Join-Path $App 'iris.json'
$Exe = Join-Path $Bin 'iris.exe'
$Task = 'Iris'
$Shortcut = Join-Path ([Environment]::GetFolderPath('Startup')) 'Iris.lnk'

function Say($m) { Write-Host "==> $m" -ForegroundColor Cyan }
function Die($m) { Write-Host "Iris install failed: $m" -ForegroundColor Red; exit 1 }

function Stop-Iris {
    Stop-ScheduledTask -TaskName $Task -ErrorAction SilentlyContinue
    Get-Process iris -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe } | Stop-Process -Force
    Start-Sleep -Milliseconds 500
}

if ($Uninstall) {
    Say "Removing Iris (your clips in $Out are kept)"
    Stop-Iris
    Unregister-ScheduledTask -TaskName $Task -Confirm:$false -ErrorAction SilentlyContinue
    Remove-Item $Shortcut -Force -ErrorAction SilentlyContinue
    Remove-Item $App -Recurse -Force -ErrorAction SilentlyContinue
    Say 'Done.'
    exit 0
}

if (-not $ServerUrl) { Die "missing the key server URL. Ask Matt for the install command." }
if (-not $ServerUrl.StartsWith('https://')) { Die 'the key server URL must start with https://' }

function Fetch($url, $dest) {
    $part = "$dest.part"
    for ($i = 1; $i -le 3; $i++) {
        try { Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $part; Move-Item $part $dest -Force; return }
        catch { if ($i -eq 3) { Die "download failed: $url ($($_.Exception.Message))" }; Start-Sleep 2 }
    }
}

function Gunzip($gz, $dest) {
    $in = [IO.File]::OpenRead($gz)
    try {
        $out = [IO.File]::Create($dest)
        try {
            $z = New-Object IO.Compression.GZipStream($in, [IO.Compression.CompressionMode]::Decompress)
            $z.CopyTo($out); $z.Dispose()
        } finally { $out.Dispose() }
    } finally { $in.Dispose() }
    Remove-Item $gz -Force
}

Say "Installing Iris into $App"
New-Item -ItemType Directory -Force -Path $Bin, (Join-Path $App 'in'), (Join-Path $App 'data'), $Out | Out-Null
Stop-Iris

Say 'Downloading iris (windows/amd64)'
Fetch "$Download/iris-windows-amd64.exe" $Exe

foreach ($tool in 'ffmpeg', 'ffprobe') {
    $path = Join-Path $Bin "$tool.exe"
    # A marker records which download is installed, so an update skips it.
    $src = "$FfmpegRelease/$tool-win32-x64.gz"
    $marker = "$path.source"
    if (-not ((Test-Path $path) -and (Test-Path $marker) -and ((Get-Content $marker -Raw).Trim() -eq $src))) {
        Say "Downloading $tool"
        Fetch $src "$path.gz"
        Gunzip "$path.gz" $path
        Set-Content -Path $marker -Value $src
    }
}

function Test-PortFree($p) {
    $l = New-Object Net.Sockets.TcpListener([Net.IPAddress]::Loopback, $p)
    try { $l.Start(); return $true } catch { return $false } finally { try { $l.Stop() } catch { } }
}
$Port = $Ports | Where-Object { Test-PortFree $_ } | Select-Object -First 1
if (-not $Port) { Die "ports $($Ports[0])-$($Ports[-1]) are all in use" }

Say "Writing the configuration (dashboard on port $Port)"
$config = [ordered]@{
    input_root                  = (Join-Path $App 'in')
    output_root                 = $Out
    data_root                   = (Join-Path $App 'data')
    listen                      = "127.0.0.1:$Port"
    contact_url                 = "https://github.com/$Repo"
    contact_email               = ''
    client_mode                 = $true
    keep_unknown_licence_videos = $true
    keep_unknown_licence_images = $true
    disabled_sources            = @()
    form                        = [ordered]@{
        orientation = 'any'; video_min_short_side = 720; image_min_short_side = 1280
        clip_min = 3; clip_max = 15; video_max_results = 2; image_max_results = 5; clips_per_asset = 1
    }
    llm                         = [ordered]@{
        backend      = 'openrouter'
        score_model  = $ScoreModel
        steer_model  = $SteerModel
        score_effort = 'low'
        steer_effort = 'medium'
        max_tokens   = 16000
        openrouter   = [ordered]@{ app_title = 'Iris'; referer = ''; data_collection = 'deny' }
    }
}
if ($env:IRIS_LLM_BASE_URL) { $config.llm['base_url'] = $env:IRIS_LLM_BASE_URL }
$config += [ordered]@{
    clipcut = [ordered]@{
        ffmpeg_path  = (Join-Path $Bin 'ffmpeg.exe')
        ffprobe_path = (Join-Path $Bin 'ffprobe.exe')
    }
    keys    = [ordered]@{ server_url = $ServerUrl; file = (Join-Path $App 'keys.json'); cache_fetched = $true }
}
# UTF-8 without a byte-order mark: Windows PowerShell's Set-Content would add one.
[IO.File]::WriteAllText($Cfg, ($config | ConvertTo-Json -Depth 5), (New-Object Text.UTF8Encoding($false)))

Say 'Checking the configuration'
# Native stderr becomes an error record in Windows PowerShell; collect it
# instead of letting it stop the script, and show it if the check fails.
$prev = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
$checkOut = (& $Exe check -config $Cfg 2>&1 | ForEach-Object { "$_" }) -join "`n"
$code = $LASTEXITCODE; $ErrorActionPreference = $prev
if ($code -ne 0) { Die "Iris rejected the configuration:`n$checkOut" }
Write-Host $checkOut

if ($ClientId -and $ClientSecret) {
    Say 'Saving the key server token in the keys file'
    # Passed through the environment, so the values never show in a process list.
    $env:IRIS_KEYSERVER_CLIENT_ID = $ClientId; $env:IRIS_KEYSERVER_CLIENT_SECRET = $ClientSecret
    $prev = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $tokOut = (& $Exe keyserver-token -config $Cfg 2>&1 | ForEach-Object { "$_" }) -join "`n"
    $code = $LASTEXITCODE; $ErrorActionPreference = $prev
    Remove-Item Env:IRIS_KEYSERVER_CLIENT_ID, Env:IRIS_KEYSERVER_CLIENT_SECRET -ErrorAction SilentlyContinue
    if ($code -ne 0) { Die "could not save the key server token:`n$tokOut" }
} elseif ($ClientId -or $ClientSecret) {
    Die 'give both the key server client id and secret, or neither'
}

Say 'Starting Iris now and at every logon'
# supervise restarts serve whenever it exits: Task Scheduler only retries a
# failed launch, not a program that crashed.
$runArgs = "supervise -config `"$Cfg`""
$Mode = Join-Path $App 'data\autostart.txt'
$registered = $false
try {
    $action = New-ScheduledTaskAction -Execute $Exe -Argument $runArgs -WorkingDirectory $App
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User "$env:USERDOMAIN\$env:USERNAME"
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -StartWhenAvailable
    $principal = New-ScheduledTaskPrincipal -UserId "$env:USERDOMAIN\$env:USERNAME" -LogonType Interactive -RunLevel Limited
    Register-ScheduledTask -TaskName $Task -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force | Out-Null
    Remove-Item $Shortcut -Force -ErrorAction SilentlyContinue
    Start-ScheduledTask -TaskName $Task
    $registered = $true
    Set-Content -Path $Mode -Value 'task'
    # A logon task can't always start outside a desktop session (remote or
    # service sessions); start Iris directly then, and the task still runs
    # at the next logon.
    $running = $false
    for ($i = 0; $i -lt 10 -and -not $running; $i++) {
        Start-Sleep 1
        $running = [bool](Get-Process iris -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe })
    }
    if (-not $running) {
        Start-Process -FilePath $Exe -ArgumentList $runArgs -WorkingDirectory $App -WindowStyle Hidden
        Set-Content -Path $Mode -Value 'task-registered-started-directly'
    }
} catch {
    Say "Scheduled task not allowed here; using the Startup folder instead"
}
if (-not $registered) {
    $sh = New-Object -ComObject WScript.Shell
    $lnk = $sh.CreateShortcut($Shortcut)
    $lnk.TargetPath = $Exe
    $lnk.Arguments = $runArgs
    $lnk.WorkingDirectory = $App
    $lnk.WindowStyle = 7
    $lnk.Save()
    Start-Process -FilePath $Exe -ArgumentList $runArgs -WorkingDirectory $App -WindowStyle Hidden
    Set-Content -Path $Mode -Value 'startup-folder'
}

$Url = "http://127.0.0.1:$Port"
Say 'Waiting for the dashboard'
$up = $false
for ($i = 0; $i -lt 60; $i++) {
    try { Invoke-WebRequest -UseBasicParsing -Uri "$Url/" -TimeoutSec 2 | Out-Null; $up = $true; break } catch { Start-Sleep 1 }
}
if (-not $up) { Die "the dashboard did not start; its log is in $App\data\logs\iris.log" }

Say "Iris is running: $Url   (clips are saved in $Out)"
if (-not $env:IRIS_NO_BROWSER) { Start-Process $Url }
