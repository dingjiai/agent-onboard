# Host orchestrator for agent-onboard exhaustive Windows Sandbox + WSL bench suite.
# Zero changes to tracked repo files: all artifacts live under .vm/bench/ (gitignored).
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File .vm\bench\run-bench.ps1 -Profile smoke
#   powershell -NoProfile -ExecutionPolicy Bypass -File .vm\bench\run-bench.ps1 -Profile full
#   powershell -NoProfile -ExecutionPolicy Bypass -File .vm\bench\run-bench.ps1 -Profile full -Furnaces f1,f2,f3a,f3b,f4,f5,wsl

param(
    [ValidateSet('smoke', 'full')][string]$Profile = 'full',
    [string[]]$Furnaces = @('f1', 'f2', 'f3a', 'f3b', 'f4', 'f5', 'wsl'),
    [int]$FurnaceTimeoutMinutes = 120,
    [string]$WslDistro = '',
    [switch]$SkipBuild,
    [switch]$OpenReportDir
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$benchRoot = $PSScriptRoot
$repoRoot  = (Resolve-Path -LiteralPath (Join-Path $benchRoot '..\..')).Path
$payloadDir = Join-Path $benchRoot 'payload'
$runId     = "run-" + (Get-Date).ToString('yyyyMMdd-HHmmss') + "-$Profile"
$runDir    = Join-Path (Join-Path $benchRoot 'runs') $runId

New-Item -ItemType Directory -Force -Path $payloadDir, $runDir | Out-Null

function Build-BenchBinaries {
    Write-Host "[1/4] Building candidate agent-onboard and bench-helper binaries..."
    $helperSrc = Join-Path $benchRoot 'helper'
    $origCgo  = $env:CGO_ENABLED
    $origGoos = $env:GOOS
    $origArch = $env:GOARCH
    try {
        $env:CGO_ENABLED = '0'

        # Windows amd64 agent-onboard (main, old=0.2.10, new=0.2.99)
        $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
        Push-Location -LiteralPath $repoRoot
        & go build -ldflags "-s -w -X 'main.version=0.2.19-bench'" -o (Join-Path $payloadDir 'agent-onboard.exe') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build windows main failed" }
        & go build -ldflags "-s -w -X 'main.version=0.2.10'" -o (Join-Path $payloadDir 'agent-onboard-old.exe') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build windows old failed" }
        & go build -ldflags "-s -w -X 'main.version=0.2.99'" -o (Join-Path $payloadDir 'agent-onboard-new.exe') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build windows new failed" }

        # Linux amd64 agent-onboard (main, old, new) for WSL
        $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
        & go build -ldflags "-s -w -X 'main.version=0.2.19-bench'" -o (Join-Path $payloadDir 'agent-onboard-linux') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build linux main failed" }
        & go build -ldflags "-s -w -X 'main.version=0.2.10'" -o (Join-Path $payloadDir 'agent-onboard-linux-old') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build linux old failed" }
        & go build -ldflags "-s -w -X 'main.version=0.2.99'" -o (Join-Path $payloadDir 'agent-onboard-linux-new') ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build linux new failed" }
        Pop-Location

        # bench-helper (Windows + Linux)
        Push-Location -LiteralPath $helperSrc
        $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
        & go build -ldflags "-s -w" -o (Join-Path $payloadDir 'bench-helper.exe') .
        if ($LASTEXITCODE -ne 0) { throw "go build bench-helper.exe failed" }
        $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
        & go build -ldflags "-s -w" -o (Join-Path $payloadDir 'bench-helper-linux') .
        if ($LASTEXITCODE -ne 0) { throw "go build bench-helper-linux failed" }
        Pop-Location
    } finally {
        $env:CGO_ENABLED = $origCgo
        $env:GOOS = $origGoos
        $env:GOARCH = $origArch
    }

    Write-Host "Binaries built in $payloadDir"
}

function Read-SharedLines {
    param([Parameter(Mandatory = $true)][string]$Path)
    $share = [System.IO.FileShare]::ReadWrite -bor [System.IO.FileShare]::Delete
    try {
        $fs = [System.IO.File]::Open($Path, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, $share)
        $sr = New-Object System.IO.StreamReader($fs, [System.Text.Encoding]::UTF8)
        try {
            $out = New-Object System.Collections.Generic.List[string]
            while (-not $sr.EndOfStream) {
                $ln = $sr.ReadLine()
                if ($ln) { $out.Add($ln) }
            }
            return $out.ToArray()
        } finally { $sr.Dispose() }
    } catch {
        Write-Warning ("Read-SharedLines failed for {0}: {1}" -f $Path, $_.Exception.Message)
        return @()
    }
}

function Write-HostDoneFlag {
    param(
        [Parameter(Mandatory = $true)][string]$Furnace,
        [Parameter(Mandatory = $true)][string]$Status,
        [string]$Notes = ''
    )
    $path = Join-Path $runDir ("done-$Furnace.json")
    $payload = [ordered]@{
        furnace     = $Furnace
        status      = $Status
        finished_at = (Get-Date).ToUniversalTime().ToString('o')
        total       = 0
        pass        = 0
        fail        = 0
        warn        = 0
        skip        = 0
        notes       = $Notes
    } | ConvertTo-Json
    Set-Content -LiteralPath $path -Value $payload -Encoding UTF8
}

function Sync-BenchScripts {
    $dstScripts = Join-Path $payloadDir 'scripts'
    if (Test-Path -LiteralPath $dstScripts) { Remove-Item -LiteralPath $dstScripts -Recurse -Force }
    Copy-Item -LiteralPath (Join-Path $benchRoot 'scripts') -Destination $dstScripts -Recurse -Force
}

function Stop-WindowsSandboxCleanly {
    param([int]$GraceSeconds = 20, [int]$CooldownSeconds = 15)
    $names = @('WindowsSandboxClient', 'WindowsSandbox', 'WindowsSandboxServer', 'WindowsSandboxRemoteSession', 'vmmemCmZygote')
    $deadline = (Get-Date).AddSeconds($GraceSeconds)
    while ((Get-Date) -lt $deadline) {
        $alive = @(Get-Process -Name $names -ErrorAction SilentlyContinue)
        if ($alive.Count -eq 0) { break }
        Start-Sleep -Seconds 1
    }
    foreach ($n in @('WindowsSandboxClient', 'WindowsSandbox', 'WindowsSandboxRemoteSession')) {
        Get-Process -Name $n -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    }
    # Wait for background container teardown (vmmemCmZygote / WindowsSandboxServer) before next launch
    $teardownDeadline = (Get-Date).AddSeconds(25)
    while ((Get-Date) -lt $teardownDeadline) {
        $bg = @(Get-Process -Name 'WindowsSandboxServer', 'vmmemCmZygote' -ErrorAction SilentlyContinue)
        if ($bg.Count -eq 0) { break }
        Start-Sleep -Seconds 2
    }
    if ($CooldownSeconds -gt 0) {
        Start-Sleep -Seconds $CooldownSeconds
    }
}

function Invoke-SandboxFurnace {
    param(
        [Parameter(Mandatory = $true)][string]$Furnace,
        [bool]$EnableNetworking = $true
    )
    Write-Host ""
    Write-Host "============================================================"
    Write-Host " Launching Windows Sandbox Furnace: $Furnace (Net=$EnableNetworking, Profile=$Profile)"
    Write-Host " Output: $runDir"
    Write-Host "============================================================"

    # Ensure no leftover sandbox instance is running
    Stop-WindowsSandboxCleanly -GraceSeconds 10 -CooldownSeconds 5

    $netVal = if ($EnableNetworking) { 'Enable' } else { 'Disable' }
    $wsbPath = Join-Path $runDir "furnace-$Furnace.wsb"
    $doneFlag = Join-Path $runDir "done-$Furnace.json"
    $consoleLog = Join-Path $runDir "console-$Furnace.log"
    Remove-Item -LiteralPath $doneFlag, $consoleLog -Force -ErrorAction SilentlyContinue

    $wsbXml = @"
<Configuration>
  <VGpu>Disable</VGpu>
  <Networking>$netVal</Networking>
  <MemoryInMB>6144</MemoryInMB>
  <MappedFolders>
    <MappedFolder>
      <HostFolder>$payloadDir</HostFolder>
      <SandboxFolder>C:\bench-in</SandboxFolder>
      <ReadOnly>true</ReadOnly>
    </MappedFolder>
    <MappedFolder>
      <HostFolder>$repoRoot</HostFolder>
      <SandboxFolder>C:\repo-ro</SandboxFolder>
      <ReadOnly>true</ReadOnly>
    </MappedFolder>
    <MappedFolder>
      <HostFolder>$runDir</HostFolder>
      <SandboxFolder>C:\bench-out</SandboxFolder>
      <ReadOnly>false</ReadOnly>
    </MappedFolder>
  </MappedFolders>
  <LogonCommand>
    <Command>powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\bench-in\scripts\sandbox-bootstrap.ps1 -Furnace $Furnace -Profile $Profile</Command>
  </LogonCommand>
</Configuration>
"@
    Set-Content -LiteralPath $wsbPath -Value $wsbXml -Encoding ASCII

    $maxBootAttempts = 3
    $booted = $false
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    for ($attempt = 1; $attempt -le $maxBootAttempts; $attempt++) {
        Write-Host "  Launching Sandbox attempt $attempt/$maxBootAttempts for furnace $Furnace..."
        Start-Process -FilePath 'WindowsSandbox.exe' -ArgumentList "`"$wsbPath`""
        $bootDeadline = (Get-Date).AddSeconds(65)
        while ((Get-Date) -lt $bootDeadline) {
            if ((Test-Path -LiteralPath $consoleLog) -or (Test-Path -LiteralPath $doneFlag)) {
                $booted = $true
                break
            }
            Start-Sleep -Seconds 2
        }
        if ($booted) { break }
        Write-Warning "Sandbox boot attempt $attempt/$maxBootAttempts did not start console-$Furnace.log within 65s (Windows Sandbox container busy). Retrying after cooldown..."
        Stop-WindowsSandboxCleanly -GraceSeconds 5 -CooldownSeconds 20
    }
    if (-not $booted) {
        $msg = "Furnace $Furnace failed to boot Windows Sandbox after $maxBootAttempts attempts."
        Write-Warning $msg
        Write-HostDoneFlag -Furnace $Furnace -Status 'BOOT_FAILED' -Notes $msg
        Stop-WindowsSandboxCleanly -GraceSeconds 5 -CooldownSeconds 10
        return
    }

    $deadline = (Get-Date).AddMinutes($FurnaceTimeoutMinutes)
    $lastLines = 0
    $resultsFile = Join-Path $runDir ("results-$Furnace.jsonl")
    $drainResults = {
        if (-not (Test-Path -LiteralPath $resultsFile)) { return }
        $allLines = @(Read-SharedLines -Path $resultsFile)
        while ($lastLines -lt $allLines.Count) {
            try {
                $o = $allLines[$lastLines] | ConvertFrom-Json
                Write-Host ("  [{0}] {1} ({2}ms) {3}" -f $o.status, $o.case_id, $o.duration_ms, $o.summary)
                $lastLines++
            } catch { break }
        }
    }

    while ((Get-Date) -lt $deadline) {
        . $drainResults
        if (Test-Path -LiteralPath $doneFlag) {
            . $drainResults
            $sw.Stop()
            $info = Get-Content -LiteralPath $doneFlag -Raw | ConvertFrom-Json
            Write-Host ("Furnace {0} finished in {1:N1}m: status={2} pass={3} fail={4} warn={5} skip={6}" -f $Furnace, $sw.Elapsed.TotalMinutes, $info.status, $info.pass, $info.fail, $info.warn, $info.skip)
            Start-Sleep -Seconds 5
            Stop-WindowsSandboxCleanly -GraceSeconds 20 -CooldownSeconds 15
            return
        }
        Start-Sleep -Seconds 5
    }

    $sw.Stop()
    $msg = "Furnace $Furnace timed out after $FurnaceTimeoutMinutes minutes!"
    Write-Warning "$msg Terminating Sandbox..."
    if (-not (Test-Path -LiteralPath $doneFlag)) {
        Write-HostDoneFlag -Furnace $Furnace -Status 'TIMED_OUT' -Notes $msg
    }
    Stop-WindowsSandboxCleanly -GraceSeconds 10 -CooldownSeconds 15
}

function Convert-ToWslPath([string]$WinPath) {
    $full = (Resolve-Path -LiteralPath $WinPath).Path
    $drive = $full.Substring(0, 1).ToLowerInvariant()
    $rest = ($full.Substring(2)) -replace '\\', '/'
    return "/mnt/$drive$rest"
}

function Find-UsableWslDistro {
    if ($WslDistro) { return $WslDistro }
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $raw = & wsl.exe -l -q 2>$null
        if ($LASTEXITCODE -ne 0 -or -not $raw) { return '' }
        foreach ($line in $raw) {
            # wsl.exe -l -q emits UTF-16LE with NUL bytes in PS 5.1
            $name = ($line -replace "`0", '').Trim()
            if (-not $name) { continue }
            if ($name -match '(?i)^docker-desktop') { continue }
            return $name
        }
    } finally {
        $ErrorActionPreference = $prevEap
    }
    return ''
}

function Invoke-WslSuite {
    Write-Host ""
    Write-Host "============================================================"
    Write-Host " Launching Linux Suite (Profile=$Profile)"
    Write-Host "============================================================"
    $distro = Find-UsableWslDistro
    if ($distro) {
        Write-Host "  Using WSL distribution: $distro"
        $inWsl     = Convert-ToWslPath $payloadDir
        $repoWsl   = Convert-ToWslPath $repoRoot
        $outWsl    = Convert-ToWslPath $runDir
        $scriptWsl = Convert-ToWslPath (Join-Path $benchRoot 'scripts\w1-wsl-linux.sh')
        & wsl.exe -d $distro -- bash $scriptWsl $inWsl $repoWsl $outWsl $Profile
        if ($LASTEXITCODE -ne 0) {
            Write-Warning "WSL suite exited with code $LASTEXITCODE (results preserved in $runDir)"
            if (-not (Test-Path -LiteralPath (Join-Path $runDir 'done-wsl.json'))) {
                Write-HostDoneFlag -Furnace 'wsl' -Status 'CRASHED' -Notes "WSL suite exited with code $LASTEXITCODE without done-wsl.json"
            }
        }
        return
    }

    # Fallback: disposable Docker ubuntu:24.04 container when only docker-desktop exists in WSL
    $hasDocker = [bool](Get-Command 'docker.exe' -ErrorAction SilentlyContinue)
    if ($hasDocker) {
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        & docker.exe info 2>&1 | Out-Null
        $dockerUp = ($LASTEXITCODE -eq 0)
        $ErrorActionPreference = $prevEap
        if ($dockerUp) {
            Write-Host "  No non-Docker WSL distro found; running Linux suite in disposable Docker ubuntu:24.04 container..."
            $cmd = 'apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq bash ca-certificates curl libatomic1 python3 tar gzip >/dev/null && bash /bench-in/scripts/w1-wsl-linux.sh /bench-in /repo-ro /bench-out ' + $Profile
            & docker.exe run --rm `
                -v "${payloadDir}:/bench-in:ro" `
                -v "${repoRoot}:/repo-ro:ro" `
                -v "${runDir}:/bench-out:rw" `
                ubuntu:24.04 bash -lc $cmd
            if ($LASTEXITCODE -ne 0) {
                Write-Warning "Docker Linux suite exited with code $LASTEXITCODE (results preserved in $runDir)"
                if (-not (Test-Path -LiteralPath (Join-Path $runDir 'done-wsl.json'))) {
                    Write-HostDoneFlag -Furnace 'wsl' -Status 'CRASHED' -Notes "Docker Linux suite exited with code $LASTEXITCODE without done-wsl.json"
                }
            }
            return
        }
    }

    Write-Warning "Skipped Linux suite: no Ubuntu/Debian WSL distro installed (only docker-desktop found) and Docker daemon is not running. Install Ubuntu via 'wsl --install -d Ubuntu' or start Docker Desktop."
}

# Normalize comma-separated furnace list if user passed -Furnaces "f1,f2"
$furnaceList = @()
foreach ($f in $Furnaces) {
    foreach ($part in ($f -split ',')) {
        $t = $part.Trim().ToLowerInvariant()
        if ($t) { $furnaceList += $t }
    }
}

if (-not $SkipBuild) {
    Build-BenchBinaries
}
Sync-BenchScripts

$totalSw = [System.Diagnostics.Stopwatch]::StartNew()
foreach ($f in $furnaceList) {
    switch ($f) {
        'f1'  { Invoke-SandboxFurnace -Furnace 'f1'  -EnableNetworking $true }
        'f2'  { Invoke-SandboxFurnace -Furnace 'f2'  -EnableNetworking $true }
        'f3a' { Invoke-SandboxFurnace -Furnace 'f3a' -EnableNetworking $true }
        'f3b' { Invoke-SandboxFurnace -Furnace 'f3b' -EnableNetworking $false }
        'f4'    { Invoke-SandboxFurnace -Furnace 'f4'  -EnableNetworking $true }
        'f5'    { Invoke-SandboxFurnace -Furnace 'f5'  -EnableNetworking $true }
        'wsl'   { Invoke-WslSuite }
        'linux' { Invoke-WslSuite }
        default { Write-Warning "Unknown furnace id: $f (valid: f1,f2,f3a,f3b,f4,f5,wsl,linux)" }
    }
}
$totalSw.Stop()

Write-Host ""
Write-Host "[4/4] Generating aggregated report..."
& (Join-Path $payloadDir 'bench-helper.exe') report -run-dir $runDir
if ($LASTEXITCODE -ne 0) {
    throw "bench-helper.exe report failed with exit code $LASTEXITCODE"
}
Write-Host ("ALL DONE in {0:N1} minutes! Report: {1}" -f $totalSw.Elapsed.TotalMinutes, (Join-Path $runDir 'report.md'))
if ($OpenReportDir) {
    Start-Process -FilePath 'explorer.exe' -ArgumentList "`"$runDir`""
}
