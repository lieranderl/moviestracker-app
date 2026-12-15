# Installs the Windows installer on this machine as a user would, then checks
# the whole life cycle: install (without TorrServer), the tray app starting
# the server and seedpipe, first-run setup, upgrade in place (removing what
# earlier releases installed for TorrServer), quitting, seedpipe with the
# GStreamer Moviestracker downloads for it, uninstall (keeping settings),
# reinstall, and uninstall /PURGE.
#
#   pwsh scripts/ci/windows-install-e2e.ps1 dist\Moviestracker-Setup-<version>-x64.exe
#
# It installs for the current user and leaves nothing behind when it passes.
# Run it on a throwaway machine (CI, a VM), not where you use Moviestracker.
param([Parameter(Mandatory)] [string] $Setup)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$Setup = (Resolve-Path $Setup).Path
$base = 'http://127.0.0.1:8095'
$app = Join-Path $env:LOCALAPPDATA 'Programs\Moviestracker'
$data = Join-Path $env:LOCALAPPDATA 'Moviestracker'
$runKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
# seedpipe is the only torrent engine: TorrServer is not installed and must
# never run.
$programs = 'Moviestracker', 'moviestracker-server', 'seedpipe'
$everyProgram = $programs + 'torrserver'

function Step($text) { Write-Host "`n==> $text" }
function Fail($text) {
  Write-Host "FAIL: $text"
  foreach ($name in 'moviestracker.log', 'engine\engine.out', 'engine\torrserver.log', 'seedpipe\seedpipe.out', 'seedpipe\seedpipe.log') {
    $log = Join-Path $data $name
    if (Test-Path $log) {
      Write-Host "--- $name"
      Get-Content $log -Tail 80 | Write-Host
    }
  }
  exit 1
}

# Location is where a GET of $path redirects ('' when it does not).
function Location($path) { & curl.exe -s -o NUL -w '%{redirect_url}' "$base$path" }

function Wait-Until($what, [scriptblock] $ok, $seconds = 90) {
  $deadline = (Get-Date).AddSeconds($seconds)
  while (-not (& $ok)) {
    if ((Get-Date) -gt $deadline) { Fail "timed out waiting until $what" }
    Start-Sleep -Milliseconds 500
  }
}

function Healthy {
  $body = & curl.exe -fs "$base/healthz" 2>$null
  $LASTEXITCODE -eq 0 -and "$body".StartsWith('ok')
}
function Running($name) { [bool](Get-Process -Name $name -ErrorAction SilentlyContinue) }

function Install {
  # Not Start-Process -Wait: it also waits for the tray app Setup starts.
  $p = Start-Process -FilePath $Setup -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/TASKS=startup' -PassThru
  if (-not $p.WaitForExit(300000)) { Fail 'the installer did not finish' }
  if ($p.ExitCode -ne 0) { Fail "the installer exited with $($p.ExitCode)" }
  # Setup starts the tray app, which starts the server.
  Wait-Until 'Moviestracker answers' { Healthy }
}

# Uninstall runs the uninstaller, which hands over to a copy of itself and
# returns at once: wait until the programs are gone.
function Uninstall([string[]] $extra) {
  $arguments = @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART') + $extra
  Start-Process -FilePath (Join-Path $app 'unins000.exe') -ArgumentList $arguments | Out-Null
  Wait-Until 'the uninstaller has finished' { -not (Test-Path $app) }
}

Step 'Install'
Install
foreach ($file in 'Moviestracker.exe', 'moviestracker-server.exe', 'seedpipe.exe', 'seedpipe-hls-worker.exe', 'unins000.exe', 'LICENSE.txt', 'NOTICE.txt', 'licenses\seedpipe-LICENSE') {
  if (-not (Test-Path (Join-Path $app $file))) { Fail "$file is not installed" }
}
# What earlier releases installed for TorrServer.
$torrServerFiles = 'torrserver.exe', 'licenses\TorrServer-LICENSE.txt', 'licenses\TorrServer-SOURCE.txt'
foreach ($file in $torrServerFiles) {
  if (Test-Path (Join-Path $app $file)) { Fail "$file is installed, but TorrServer no longer ships" }
}
if (-not (Test-Path (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Moviestracker.lnk'))) { Fail 'no Start menu shortcut' }
$run = (Get-ItemProperty $runKey -Name Moviestracker -ErrorAction SilentlyContinue).Moviestracker
if ($run -ne "`"$app\Moviestracker.exe`"") { Fail "start at sign-in is '$run'" }
Wait-Until 'seedpipe runs' { Running 'seedpipe' }
foreach ($name in $programs) { if (-not (Running $name)) { Fail "$name is not running" } }
if (Running 'torrserver') { Fail 'TorrServer runs, but seedpipe is the only torrent engine' }
if (-not (Test-Path (Join-Path $data 'moviestracker.log'))) { Fail 'no log in the data folder' }

Step "seedpipe's API stays on this computer"
$cmd = (Get-CimInstance Win32_Process -Filter "Name = 'seedpipe.exe'").CommandLine
if ($cmd -notmatch '--listen 127\.0\.0\.1:(\d+)') { Fail "cannot find seedpipe's API port in: $cmd" }
$apiPort = [int]$Matches[1]
$listen = @(Get-NetTCPConnection -State Listen -LocalPort $apiPort | Select-Object -ExpandProperty LocalAddress -Unique)
if ($listen.Count -ne 1 -or $listen[0] -ne '127.0.0.1') { Fail "seedpipe's API listens on $($listen -join ', ')" }

Step 'First-run setup from this computer'
if ((Location '/movies') -ne "$base/setup") { Fail 'a fresh install does not send visitors to setup' }
$secret = -join ((1..32) | ForEach-Object { '{0:x}' -f (Get-Random -Maximum 16) })
$body = @{ accepted = $true; username = 'ci'; password = $secret } | ConvertTo-Json -Compress
$jar = Join-Path ([IO.Path]::GetTempPath()) 'moviestracker-e2e-cookies.txt'
$body | & curl.exe -fsS -c $jar -X POST "$base/api/setup" -H 'Content-Type: application/json' -H 'Datastar-Request: true' --data-binary '@-' | Out-Null
if ((Location '/setup') -ne "$base/login") { Fail 'setup did not create the administrator' }

Step "Upgrade in place keeps the accounts and removes an earlier release's TorrServer"
# Leave behind what an earlier release installed: TorrServer, its licences,
# and the GStreamer it unpacked.
foreach ($file in $torrServerFiles) { Set-Content -Path (Join-Path $app $file) -Value 'from an earlier release' }
# A TorrServer a crash of that release left running (a program that just
# waits, named like it), and one the person runs from elsewhere, which is
# not Moviestracker's to stop.
$oldTorrServer = Join-Path $app 'torrserver.exe'
$ownTorrServer = Join-Path ([IO.Path]::GetTempPath()) 'own-torrserver\torrserver.exe'
New-Item -ItemType Directory -Force -Path (Split-Path $ownTorrServer) | Out-Null
foreach ($exe in $oldTorrServer, $ownTorrServer) { Copy-Item (Join-Path $env:SystemRoot 'System32\PING.EXE') $exe -Force }
$leftover = Start-Process -FilePath $oldTorrServer -ArgumentList '-n', '600', '127.0.0.1' -WindowStyle Hidden -PassThru
$own = Start-Process -FilePath $ownTorrServer -ArgumentList '-n', '600', '127.0.0.1' -WindowStyle Hidden -PassThru
$oldGStreamer = Join-Path $env:LOCALAPPDATA 'TorrServer\gst-lib-e2e'
New-Item -ItemType Directory -Force -Path $oldGStreamer | Out-Null
Set-Content -Path (Join-Path $oldGStreamer 'libgstreamer-1.0-0.dll') -Value 'from an earlier release'
Install
if (-not $leftover.HasExited) { Fail "the upgrade left the earlier release's TorrServer running" }
if ($own.HasExited) { Fail 'the upgrade stopped a TorrServer run from another folder' }
Stop-Process -Id $own.Id -Force
$own.WaitForExit(10000) | Out-Null
Remove-Item -Recurse -Force (Split-Path $ownTorrServer)
if ((Location '/setup') -ne "$base/login") { Fail 'the upgrade lost the administrator' }
foreach ($file in $torrServerFiles) {
  if (Test-Path (Join-Path $app $file)) { Fail "the upgrade left $file behind" }
}
if (Test-Path $oldGStreamer) { Fail "the upgrade left TorrServer's GStreamer behind" }
if (Running 'torrserver') { Fail 'TorrServer runs after the upgrade' }

Step 'Quit stops Moviestracker, its server and seedpipe'
$p = Start-Process -FilePath (Join-Path $app 'Moviestracker.exe') -ArgumentList '--quit' -PassThru
if (-not $p.WaitForExit(60000)) { Fail '--quit did not return' }
if ($p.ExitCode -ne 0) { Fail "--quit exited with $($p.ExitCode)" }
foreach ($name in $everyProgram) { if (Running $name) { Fail "$name still runs after Quit" } }
if (Healthy) { Fail 'something still answers on 8095' }

Step 'Opening it again starts everything'
Start-Process -FilePath (Join-Path $app 'Moviestracker.exe')
Wait-Until 'Moviestracker answers' { Healthy }
Wait-Until 'seedpipe runs again' { Running 'seedpipe' }
if (Running 'torrserver') { Fail 'TorrServer runs, but seedpipe is the only torrent engine' }

Step 'seedpipe converts MKV with the GStreamer Moviestracker downloads'
function Post($path, $json) {
  $json | & curl.exe -fsS -b $jar -X POST "$base$path" -H 'Content-Type: application/json' -H 'Datastar-Request: true' --data-binary '@-' | Out-Null
  if ($LASTEXITCODE -ne 0) { Fail "POST $path failed" }
}
function SourcesPage { (& curl.exe -fsS -b $jar "$base/settings/sources") -join "`n" }
if (-not (SourcesPage).Contains('Install GStreamer (')) { Fail 'the Sources page does not offer GStreamer for seedpipe' }
Post '/api/gstreamer/install' '{}'
Wait-Until 'seedpipe runs with the downloaded GStreamer' {
  $page = SourcesPage
  if ($page.Contains('GStreamer was not installed')) { Fail "the install failed: $([regex]::Match($page, 'GStreamer was not installed</p>\s*<p>([^<]*)').Groups[1].Value)" }
  $page.Contains('is ready: the torrent server runs with it')
} 600
$gstreamer = @(Get-ChildItem (Join-Path $data 'gstreamer') -Force)
if ($gstreamer.Count -ne 1) { Fail "the install left $($gstreamer.Name -join ', ')" }
Write-Host "GStreamer $($gstreamer[0].Name), $([math]::Round((Get-ChildItem $gstreamer[0].FullName -Recurse -File | Measure-Object Length -Sum).Sum / 1MB)) MB"
# The check seedpipe starts with does not convert anything: do that here.
$env:MT_TEST_HLS_WORKER = Join-Path $app 'seedpipe-hls-worker.exe'
$env:MT_TEST_GSTREAMER = $gstreamer[0].FullName
Push-Location (Join-Path $PSScriptRoot '..\..')
$out = (& go test -count=1 -v -run '^TestTheRealHLSWorker' ./internal/seedpipe) -join "`n"
$code = $LASTEXITCODE
Pop-Location
Write-Host $out
if ($code -ne 0 -or -not $out.Contains('--- PASS: TestTheRealHLSWorker')) { Fail 'the HLS worker does not convert an MKV with the downloaded GStreamer' }

Step "Uninstall keeps settings, removes the programs, seedpipe's torrents and the GStreamers"
Uninstall @()
foreach ($name in $everyProgram) { if (Running $name) { Fail "$name still runs" } }
if (Get-ItemProperty $runKey -Name Moviestracker -ErrorAction SilentlyContinue) { Fail 'start at sign-in is left behind' }
if (Test-Path (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Moviestracker.lnk')) { Fail 'the Start menu shortcut is left behind' }
if (Test-Path (Join-Path $data 'seedpipe')) { Fail "seedpipe's data is left behind" }
if (Test-Path (Join-Path $data 'engine')) { Fail "TorrServer's data is left behind" }
if (Get-ChildItem (Join-Path $env:LOCALAPPDATA 'TorrServer') -Filter 'gst-lib-*' -ErrorAction SilentlyContinue) { Fail "TorrServer's GStreamer is left behind" }
if (Test-Path (Join-Path $data 'gstreamer')) { Fail 'the downloaded GStreamer is left behind' }
if (-not (Test-Path (Join-Path $data 'moviestracker.json'))) { Fail 'the settings were not kept' }

Step 'Reinstall picks the settings up again'
Install
if ((Location '/setup') -ne "$base/login") { Fail 'the reinstall lost the administrator' }

Step 'Uninstall /PURGE removes everything'
Uninstall @('/PURGE')
if (Test-Path $data) { Fail "$data is left behind after /PURGE" }
if (Healthy) { Fail 'something still answers on 8095' }

Remove-Item $jar -ErrorAction SilentlyContinue
Write-Host "`nThe Windows install, seedpipe, upgrade, quit, uninstall and purge all work."
# The last check expects curl to fail; that is not the result of this script.
exit 0
