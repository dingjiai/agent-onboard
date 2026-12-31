# Common telemetry, snapshot, invariant, and process helpers for Windows Sandbox furnaces.
# Pure ASCII for 100% Windows PowerShell 5.1 + PowerShell 7 compatibility.

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$script:BenchSecretCodex   = 'sk-bench-secret-codex-998877665544332211'
$script:BenchSecretClaude  = 'sk-ant-bench-secret-claude-1122334455667788'
$script:BenchSecretGemini  = 'AIzaBenchSecretGeminiKey9988776655443322'
$script:BenchSecretProxy   = 'BenchProxySecretPass2026'
$script:AllBenchSecrets    = @(
    $script:BenchSecretCodex,
    $script:BenchSecretClaude,
    $script:BenchSecretGemini,
    $script:BenchSecretProxy
)

function Initialize-BenchContext {
    param(
        [Parameter(Mandatory = $true)][string]$Furnace,
        [Parameter(Mandatory = $true)][string]$InDir,
        [Parameter(Mandatory = $true)][string]$OutDir,
        [string]$Profile = 'full'
    )
    $script:BenchFurnace = $Furnace
    $script:BenchInDir   = $InDir
    $script:BenchOutDir  = $OutDir
    $script:BenchProfile = $Profile
    $script:ResultsFile  = Join-Path $OutDir ("results-$Furnace.jsonl")
    $script:ArtifactsDir = Join-Path (Join-Path $OutDir 'artifacts') $Furnace
    $script:CaseCounter  = 0
    $script:PassCount    = 0
    $script:FailCount    = 0
    $script:WarnCount    = 0
    $script:SkipCount    = 0

    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    New-Item -ItemType Directory -Force -Path $script:ArtifactsDir | Out-Null

    $script:ExeMain    = Join-Path $InDir 'agent-onboard.exe'
    $script:ExeOld     = Join-Path $InDir 'agent-onboard-old.exe'
    $script:ExeNew     = Join-Path $InDir 'agent-onboard-new.exe'
    $script:HelperExe  = Join-Path $InDir 'bench-helper.exe'
    $script:RepoRoDir  = 'C:\repo-ro'
}

function Get-UserConfigPaths {
    $homeDir = $env:USERPROFILE
    return @(
        (Join-Path $homeDir '.codex'),
        (Join-Path $homeDir '.claude'),
        (Join-Path $homeDir '.claude.json'),
        (Join-Path $homeDir '.gemini\antigravity-cli'),
        (Join-Path $homeDir '.gemini\config')
    )
}

function Get-DirectorySizeMB {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path)) { return 0.0 }
    $sum = (Get-ChildItem -LiteralPath $Path -Recurse -File -Force -ErrorAction SilentlyContinue | Measure-Object -Property Length -Sum).Sum
    if ($null -eq $sum) { return 0.0 }
    return [math]::Round(($sum / 1MB), 3)
}

function Get-Sha256Hex {
    param([string]$Path)
    try {
        if (-not (Test-Path -LiteralPath $Path -ErrorAction SilentlyContinue)) { return '' }
        $sha = [System.Security.Cryptography.SHA256]::Create()
        try {
            $fs = [System.IO.File]::OpenRead($Path)
            try {
                $bytes = $sha.ComputeHash($fs)
                return ([System.BitConverter]::ToString($bytes) -replace '-', '').ToLowerInvariant()
            } finally {
                $fs.Dispose()
            }
        } finally {
            $sha.Dispose()
        }
    } catch {
        return ''
    }
}

function Get-ConfigDigestMap {
    $map = @{}
    foreach ($root in (Get-UserConfigPaths)) {
        if (-not (Test-Path -LiteralPath $root)) { continue }
        $item = Get-Item -LiteralPath $root -Force -ErrorAction SilentlyContinue
        if ($null -eq $item) { continue }
        if ($item.PSIsContainer) {
            Get-ChildItem -LiteralPath $root -Recurse -File -Force -ErrorAction SilentlyContinue | ForEach-Object {
                # Ignore ephemeral scratch files created by codex.exe --version itself
                if ($_.FullName -match '(?i)\\\.codex\\tmp\\arg0-windows\\') { return }
                $map[$_.FullName] = Get-Sha256Hex $_.FullName
            }
        } else {
            $map[$root] = Get-Sha256Hex $root
        }
    }
    return $map
}

function Compare-DigestMap {
    param([hashtable]$Before, [hashtable]$After)
    $diffs = @()
    foreach ($k in $After.Keys) {
        if (-not $Before.ContainsKey($k)) { $diffs += "ADDED:$k" }
        elseif ($Before[$k] -ne $After[$k]) { $diffs += "MODIFIED:$k" }
    }
    foreach ($k in $Before.Keys) {
        if (-not $After.ContainsKey($k)) { $diffs += "DELETED:$k" }
    }
    return $diffs
}

function Get-UserPathValue {
    try {
        $v = (Get-ItemProperty -Path 'HKCU:\Environment' -Name Path -ErrorAction SilentlyContinue).Path
        if ($null -eq $v) { return '' }
        return [string]$v
    } catch {
        return ''
    }
}

function Set-UserPathValue {
    param([string]$Value)
    if ([string]::IsNullOrEmpty($Value)) {
        Remove-ItemProperty -Path 'HKCU:\Environment' -Name Path -ErrorAction SilentlyContinue
    } else {
        Set-ItemProperty -Path 'HKCU:\Environment' -Name Path -Value $Value -Type ExpandString
    }
}

function Reset-SandboxAppState {
    param([switch]$KeepUserConfigs)
    $appHome = Join-Path $env:LOCALAPPDATA 'agent-onboard'
    if (Test-Path -LiteralPath $appHome) {
        Remove-Item -LiteralPath $appHome -Recurse -Force -ErrorAction SilentlyContinue
    }
    if (-not $KeepUserConfigs) {
        foreach ($p in (Get-UserConfigPaths)) {
            if (Test-Path -LiteralPath $p) {
                Remove-Item -LiteralPath $p -Recurse -Force -ErrorAction SilentlyContinue
            }
        }
        $gemDir = Join-Path $env:USERPROFILE '.gemini'
        if ((Test-Path -LiteralPath $gemDir) -and (@(Get-ChildItem -LiteralPath $gemDir -Force -ErrorAction SilentlyContinue).Count -eq 0)) {
            Remove-Item -LiteralPath $gemDir -Force -ErrorAction SilentlyContinue
        }
    }
    # Clear managed PATH entries from HKCU\Environment\Path
    $cur = Get-UserPathValue
    if ($cur) {
        $kept = @($cur -split ';' | Where-Object { $_ -and ($_ -notmatch '(?i)agent-onboard') })
        Set-UserPathValue ($kept -join ';')
    }
}

function Invoke-BenchProcess {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [string[]]$Arguments = @(),
        [hashtable]$Env = @{},
        [int]$TimeoutSec = 300,
        [string]$WorkingDirectory = ''
    )
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $FilePath
    $escaped = @()
    foreach ($a in $Arguments) {
        if ($a -match '[\s"]') {
            $escaped += ('"' + ($a -replace '"', '\"') + '"')
        } else {
            $escaped += $a
        }
    }
    $psi.Arguments = ($escaped -join ' ')
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.StandardOutputEncoding = [System.Text.Encoding]::UTF8
    $psi.StandardErrorEncoding = [System.Text.Encoding]::UTF8
    $psi.CreateNoWindow = $true
    if ($WorkingDirectory) { $psi.WorkingDirectory = $WorkingDirectory }

    # Always disable interactive pause / auto-GUI in CLI tests unless overridden
    $psi.EnvironmentVariables['AGENT_ONBOARD_CLI'] = '1'
    foreach ($k in $Env.Keys) {
        if ($null -eq $Env[$k]) {
            if ($psi.EnvironmentVariables.ContainsKey($k)) {
                $psi.EnvironmentVariables.Remove($k)
            }
        } else {
            $psi.EnvironmentVariables[$k] = [string]$Env[$k]
        }
    }

    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $proc = New-Object System.Diagnostics.Process
    $proc.StartInfo = $psi
    $stdoutTask = $null
    $stderrTask = $null
    $timedOut = $false
    try {
        [void]$proc.Start()
        $stdoutTask = $proc.StandardOutput.ReadToEndAsync()
        $stderrTask = $proc.StandardError.ReadToEndAsync()
        if (-not $proc.WaitForExit($TimeoutSec * 1000)) {
            $timedOut = $true
            try { $proc.Kill() } catch {}
            $proc.WaitForExit(5000) | Out-Null
        }
        $sw.Stop()
        $outText = ''
        $errText = ''
        try { if ($stdoutTask.Wait(3000)) { $outText = $stdoutTask.Result } } catch {}
        try { if ($stderrTask.Wait(3000)) { $errText = $stderrTask.Result } } catch {}
        $exitCode = if ($timedOut) { -124 } else { $proc.ExitCode }
        return [pscustomobject]@{
            ExitCode   = $exitCode
            TimedOut   = $timedOut
            DurationMs = [int64]$sw.ElapsedMilliseconds
            StdOut     = $outText
            StdErr     = $errText
            Combined   = ($outText + "`n" + $errText)
        }
    } finally {
        $proc.Dispose()
    }
}

function Write-BenchResult {
    param(
        [Parameter(Mandatory = $true)][string]$CaseId,
        [Parameter(Mandatory = $true)][string]$Suite,
        [int]$Round = 1,
        [string]$Dimension = 'functional',
        [string]$Target = '',
        [string]$Mirror = '',
        [string]$NetworkProfile = 'direct',
        [ValidateSet('PASS', 'FAIL', 'WARN', 'SKIP')][string]$Status = 'PASS',
        [int64]$DurationMs = 0,
        [int]$ExitCode = 0,
        [double]$DiskDeltaMB = 0.0,
        [double]$NpmCacheMB = 0.0,
        [string]$ConfigDiff = '',
        [string]$PathDiff = '',
        [bool]$LeakCheckPass = $true,
        [string]$Summary = '',
        [string]$ErrorSnippet = '',
        [string]$ArtifactPath = ''
    )
    $script:CaseCounter++
    switch ($Status) {
        'PASS' { $script:PassCount++ }
        'FAIL' { $script:FailCount++ }
        'WARN' { $script:WarnCount++ }
        'SKIP' { $script:SkipCount++ }
    }
    $rec = [ordered]@{
        timestamp       = (Get-Date).ToUniversalTime().ToString('o')
        platform        = 'windows-sandbox'
        furnace         = $script:BenchFurnace
        case_id         = $CaseId
        suite           = $Suite
        round           = $Round
        dimension       = $Dimension
        target          = $Target
        mirror          = $Mirror
        network_profile = $NetworkProfile
        status          = $Status
        duration_ms     = $DurationMs
        exit_code       = $ExitCode
        disk_delta_mb   = $DiskDeltaMB
        npm_cache_mb    = $NpmCacheMB
        config_diff     = $ConfigDiff
        path_diff       = $PathDiff
        leak_check_pass = $LeakCheckPass
        summary         = $Summary
        error_snippet   = $ErrorSnippet
        artifact_path   = $ArtifactPath
    }
    $json = ($rec | ConvertTo-Json -Compress -Depth 5)
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    $bytes = $utf8NoBom.GetBytes($json + "`n")
    for ($retry = 1; $retry -le 12; $retry++) {
        try {
            $fs = New-Object System.IO.FileStream($script:ResultsFile, [System.IO.FileMode]::Append, [System.IO.FileAccess]::Write, [System.IO.FileShare]::ReadWrite)
            try {
                $fs.Write($bytes, 0, $bytes.Length)
                $fs.Flush()
            } finally {
                $fs.Dispose()
            }
            break
        } catch {
            if ($retry -eq 12) { throw }
            Start-Sleep -Milliseconds (120 * $retry)
        }
    }
    $tag = "[$Status] [$($script:BenchFurnace)] $CaseId (${DurationMs}ms) $Summary"
    Write-Host $tag
}

function Save-BenchArtifact {
    param(
        [Parameter(Mandatory = $true)][string]$CaseId,
        [string]$Content
    )
    $safe = ($CaseId -replace '[^a-zA-Z0-9._-]', '_')
    $p = Join-Path $script:ArtifactsDir ($safe + '.log')
    Set-Content -LiteralPath $p -Value $Content -Encoding UTF8
    return $p
}

function Test-StringHasSecretLeak {
    param([string]$Text)
    if ([string]::IsNullOrEmpty($Text)) { return $false }
    foreach ($sec in $script:AllBenchSecrets) {
        if ($Text.IndexOf($sec, [System.StringComparison]::Ordinal) -ge 0) {
            return $true
        }
    }
    return $false
}

function Invoke-BenchCase {
    param(
        [Parameter(Mandatory = $true)][string]$CaseId,
        [Parameter(Mandatory = $true)][string]$Suite,
        [int]$Round = 1,
        [string]$Dimension = 'functional',
        [string]$Target = '',
        [string]$Mirror = '',
        [string]$NetworkProfile = 'direct',
        [switch]$AssertZeroConfigWrite,
        [Parameter(Mandatory = $true)][scriptblock]$Body
    )
    $appHome = Join-Path $env:LOCALAPPDATA 'agent-onboard'
    $diskBefore = Get-DirectorySizeMB $appHome
    $cfgBefore  = Get-ConfigDigestMap
    $pathBefore = Get-UserPathValue
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $status = 'PASS'
    $summary = ''
    $errSnippet = ''
    $exitCode = 0
    $artPath = ''
    $leakPass = $true

    try {
        $res = & $Body
        if ($res -is [hashtable]) {
            if ($res.ContainsKey('Status'))   { $status = [string]$res['Status'] }
            if ($res.ContainsKey('Summary'))  { $summary = [string]$res['Summary'] }
            if ($res.ContainsKey('ExitCode')) { $exitCode = [int]$res['ExitCode'] }
            if ($res.ContainsKey('Output')) {
                $outStr = [string]$res['Output']
                if (Test-StringHasSecretLeak $outStr) {
                    $leakPass = $false
                    $status = 'FAIL'
                    $errSnippet = 'SECRET LEAK DETECTED IN STDOUT/STDERR'
                }
                if ($status -eq 'FAIL' -or $status -eq 'WARN') {
                    $artPath = Save-BenchArtifact -CaseId $CaseId -Content $outStr
                }
            }
            if ($res.ContainsKey('Error')) { $errSnippet = [string]$res['Error'] }
        } elseif ($res) {
            $summary = [string]$res
        }
    } catch {
        $status = 'FAIL'
        $errSnippet = $_.Exception.Message
        $artPath = Save-BenchArtifact -CaseId $CaseId -Content ($_ | Out-String)
    }
    $sw.Stop()

    $diskAfter = Get-DirectorySizeMB $appHome
    $npmCacheMB = Get-DirectorySizeMB (Join-Path $appHome 'cache\npm-cache')
    $cfgAfter  = Get-ConfigDigestMap
    $cfgDiffs  = Compare-DigestMap -Before $cfgBefore -After $cfgAfter
    $cfgDiffStr = ($cfgDiffs -join '; ')
    $pathAfter = Get-UserPathValue
    $pathDiffStr = if ($pathBefore -ne $pathAfter) { "CHANGED($($pathBefore.Length)->$($pathAfter.Length))" } else { 'UNCHANGED' }

    if ($AssertZeroConfigWrite -and $cfgDiffs.Count -gt 0) {
        $status = 'FAIL'
        $errSnippet = "INVARIANT VIOLATION: user config touched ($cfgDiffStr); $errSnippet"
    }

    Write-BenchResult `
        -CaseId $CaseId -Suite $Suite -Round $Round -Dimension $Dimension `
        -Target $Target -Mirror $Mirror -NetworkProfile $NetworkProfile `
        -Status $status -DurationMs ([int64]$sw.ElapsedMilliseconds) `
        -ExitCode $exitCode -DiskDeltaMB ([math]::Round($diskAfter - $diskBefore, 3)) `
        -NpmCacheMB $npmCacheMB -ConfigDiff $cfgDiffStr -PathDiff $pathDiffStr `
        -LeakCheckPass $leakPass -Summary $summary -ErrorSnippet $errSnippet -ArtifactPath $artPath
}

function Start-BenchMockAPI {
    param([int]$HttpPort = 18080, [int]$HttpsPort = 18443)
    $ready = Join-Path $env:TEMP "bench-mock-$HttpPort.ready"
    $caPem = Join-Path $env:TEMP "bench-mock-$HttpsPort.pem"
    Remove-Item -LiteralPath $ready, $caPem -Force -ErrorAction SilentlyContinue
    $args = @(
        'mock-api',
        '-addr', "127.0.0.1:$HttpPort",
        '-https-addr', "127.0.0.1:$HttpsPort",
        '-ca-out', $caPem,
        '-bin-win', $script:ExeNew,
        '-ready-file', $ready
    )
    $proc = Start-Process -FilePath $script:HelperExe -ArgumentList $args -WindowStyle Hidden -PassThru
    $deadline = (Get-Date).AddSeconds(15)
    while ((Get-Date) -lt $deadline) {
        if ((Test-Path -LiteralPath $ready) -and (Test-Path -LiteralPath $caPem)) { break }
        Start-Sleep -Milliseconds 150
    }
    if (-not (Test-Path -LiteralPath $ready)) {
        throw "mock-api failed to start on port $HttpPort"
    }
    # Trust disposable sandbox loopback CA inside Windows Sandbox only
    try {
        Import-Certificate -FilePath $caPem -CertStoreLocation 'Cert:\LocalMachine\Root' -ErrorAction SilentlyContinue | Out-Null
    } catch {}
    return [pscustomobject]@{
        Process   = $proc
        HttpBase  = "http://127.0.0.1:$HttpPort"
        HttpsBase = "https://127.0.0.1:$HttpsPort"
        CAPem     = $caPem
    }
}

function Start-BenchFaultProxy {
    param(
        [int]$Port = 18888,
        [string]$AllowHosts = '',
        [string]$BlockHosts = '',
        [int]$LatencyMs = 0,
        [int]$ThrottleKB = 0,
        [int]$DropFirstKB = 0,
        [int]$DropCount = 1,
        [switch]$Blackhole,
        [string]$RequireAuth = ''
    )
    $ready = Join-Path $env:TEMP "bench-proxy-$Port.ready"
    Remove-Item -LiteralPath $ready -Force -ErrorAction SilentlyContinue
    $args = @('fault-proxy', '-addr', "127.0.0.1:$Port", '-ready-file', $ready)
    if ($AllowHosts)   { $args += @('-allow-hosts', $AllowHosts) }
    if ($BlockHosts)   { $args += @('-block-hosts', $BlockHosts) }
    if ($LatencyMs -gt 0)  { $args += @('-latency-ms', "$LatencyMs") }
    if ($ThrottleKB -gt 0) { $args += @('-throttle-kbps', "$ThrottleKB") }
    if ($DropFirstKB -gt 0) { $args += @('-drop-first-kb', "$DropFirstKB", '-drop-count', "$DropCount") }
    if ($Blackhole)    { $args += '-blackhole' }
    if ($RequireAuth)  { $args += @('-require-auth', $RequireAuth) }
    $proc = Start-Process -FilePath $script:HelperExe -ArgumentList $args -WindowStyle Hidden -PassThru
    $deadline = (Get-Date).AddSeconds(10)
    while ((Get-Date) -lt $deadline) {
        if (Test-Path -LiteralPath $ready) { break }
        Start-Sleep -Milliseconds 100
    }
    if (-not (Test-Path -LiteralPath $ready)) {
        throw "fault-proxy failed to start on port $Port"
    }
    return [pscustomobject]@{
        Process  = $proc
        ProxyURL = "http://127.0.0.1:$Port"
    }
}

function Set-HostsBlocklist {
    param([string[]]$HostsToBlock)
    $hostsPath = "$env:SystemRoot\System32\drivers\etc\hosts"
    $markerStart = '# >>> AGENT-ONBOARD-BENCH-BLOCK >>>'
    $markerEnd   = '# <<< AGENT-ONBOARD-BENCH-BLOCK <<<'
    $raw = ''
    if (Test-Path -LiteralPath $hostsPath) {
        $raw = [System.IO.File]::ReadAllText($hostsPath)
    }
    $pattern = "(?s)\r?\n?$([regex]::Escape($markerStart)).*?$([regex]::Escape($markerEnd))\r?\n?"
    $cleaned = [regex]::Replace($raw, $pattern, '')
    if ($HostsToBlock -and $HostsToBlock.Count -gt 0) {
        $lines = @($markerStart)
        foreach ($h in $HostsToBlock) {
            $lines += "0.0.0.0 $h"
            $lines += ":: $h"
        }
        $lines += $markerEnd
        $cleaned = $cleaned.TrimEnd() + "`r`n" + ($lines -join "`r`n") + "`r`n"
    }
    [System.IO.File]::WriteAllText($hostsPath, $cleaned, [System.Text.Encoding]::ASCII)
    & ipconfig.exe /flushdns 2>&1 | Out-Null
}

function Invoke-GlobalRedactionAudit {
    param([string]$CaseId = 'redaction-audit')
    $appLogs = Join-Path $env:LOCALAPPDATA 'agent-onboard\logs'
    $needles = ($script:AllBenchSecrets -join ',')
    Invoke-BenchCase -CaseId $CaseId -Suite $script:BenchFurnace -Dimension 'security' -Body {
        $targets = @()
        if (Test-Path -LiteralPath $appLogs) { $targets += $appLogs }
        $targets += $script:ArtifactsDir
        $totalFiles = 0
        $leaks = 0
        $outAll = ''
        foreach ($t in $targets) {
            $r = Invoke-BenchProcess -FilePath $script:HelperExe -Arguments @('scan-secrets', '-root', $t, '-needles', $needles) -TimeoutSec 60
            $outAll += "=== SCAN $t (exit=$($r.ExitCode)) ===`n$($r.Combined)`n"
            if ($r.ExitCode -ne 0) { $leaks++ }
            try {
                $obj = $r.StdOut | ConvertFrom-Json
                $totalFiles += [int]$obj.files_scanned
            } catch {}
        }
        if ($leaks -gt 0) {
            return @{ Status = 'FAIL'; Summary = "secret leak found across $totalFiles scanned files"; Output = $outAll; Error = 'secret leak in logs/artifacts' }
        }
        return @{ Status = 'PASS'; Summary = "0 leaks across $totalFiles scanned files"; Output = $outAll }
    }
}

function Write-FurnaceDoneFlag {
    param([string]$Status = 'COMPLETED', [string]$Notes = '')
    $flagPath = Join-Path $script:BenchOutDir ("done-$($script:BenchFurnace).json")
    $summary = [ordered]@{
        furnace     = $script:BenchFurnace
        status      = $Status
        finished_at = (Get-Date).ToUniversalTime().ToString('o')
        total       = $script:CaseCounter
        pass        = $script:PassCount
        fail        = $script:FailCount
        warn        = $script:WarnCount
        skip        = $script:SkipCount
        notes       = $Notes
    }
    Set-Content -LiteralPath $flagPath -Value ($summary | ConvertTo-Json -Depth 4) -Encoding UTF8
}
