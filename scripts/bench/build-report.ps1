# Aggregates results.jsonl from all Windows Sandbox furnaces + WSL into metrics.csv and report.md.
# Pure ASCII for Windows PowerShell 5.1 + PowerShell 7 compatibility.

param(
    [Parameter(Mandatory = $true)][string]$RunDir
)

$ErrorActionPreference = 'Stop'

$resultsPath = Join-Path $RunDir 'results.jsonl'
$csvPath     = Join-Path $RunDir 'metrics.csv'
$reportPath  = Join-Path $RunDir 'report.md'

if (-not (Test-Path -LiteralPath $resultsPath)) {
    Write-Warning "No results.jsonl found in $RunDir"
    exit 0
}

$records = @()
foreach ($line in (Get-Content -LiteralPath $resultsPath -Encoding UTF8)) {
    if ([string]::IsNullOrWhiteSpace($line)) { continue }
    try {
        $records += ($line | ConvertFrom-Json)
    } catch {}
}

if ($records.Count -eq 0) {
    Write-Warning "results.jsonl is empty in $RunDir"
    exit 0
}

# Export CSV for Excel / pandas analysis
$records | Select-Object timestamp, platform, furnace, case_id, suite, round, dimension, target, mirror, network_profile, status, duration_ms, exit_code, disk_delta_mb, npm_cache_mb, leak_check_pass, path_diff, config_diff, summary, error_snippet, artifact_path |
    Export-Csv -LiteralPath $csvPath -NoTypeInformation -Encoding UTF8

function Get-Percentile {
    param([double[]]$Values, [double]$Pct)
    if (-not $Values -or $Values.Count -eq 0) { return 0 }
    $sorted = @($Values | Sort-Object)
    $idx = [math]::Ceiling(($Pct / 100.0) * $sorted.Count) - 1
    if ($idx -lt 0) { $idx = 0 }
    if ($idx -ge $sorted.Count) { $idx = $sorted.Count - 1 }
    return [math]::Round($sorted[$idx], 1)
}

$total = $records.Count
$pass  = @($records | Where-Object { $_.status -eq 'PASS' }).Count
$fail  = @($records | Where-Object { $_.status -eq 'FAIL' }).Count
$warn  = @($records | Where-Object { $_.status -eq 'WARN' }).Count
$skip  = @($records | Where-Object { $_.status -eq 'SKIP' }).Count
$passRate = if ($total -gt 0) { [math]::Round(($pass * 100.0 / $total), 2) } else { 0 }
$totalSec = [math]::Round((($records | Measure-Object -Property duration_ms -Sum).Sum / 1000.0), 1)
$secretLeaks = @($records | Where-Object { $_.leak_check_pass -eq $false }).Count
$invViolations = @($records | Where-Object { $_.error_snippet -match 'INVARIANT VIOLATION' }).Count

$md = New-Object System.Collections.Generic.List[string]
$md.Add("# agent-onboard Exhaustive Real-World Bench Report")
$md.Add("")
$md.Add("- **Run Directory**: ``$RunDir``")
$md.Add("- **Generated At**: $(Get-Date -Format 'yyyy-MM-dd HH:mm:ss zzz')")
$md.Add("- **Total Cases**: **$total** (PASS: **$pass** | FAIL: **$fail** | WARN: **$warn** | SKIP: **$skip** | Pass Rate: **$passRate%**)")
$md.Add("- **Cumulative Case Execution Time**: **${totalSec}s** (~$([math]::Round($totalSec / 60.0, 1)) min)")
$md.Add("- **Security & Invariant Audit**: Secret Leaks = **$secretLeaks** | Config-Touch Violations = **$invViolations**")
$md.Add("")

# 1. Furnace / Platform Overview
$md.Add("## 1. Platform & Furnace Overview")
$md.Add("")
$md.Add("| Platform | Furnace | Total | PASS | FAIL | WARN | SKIP | Pass Rate | Sum Time (s) |")
$md.Add("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
$groups = $records | Group-Object -Property { "$($_.platform)|$($_.furnace)" } | Sort-Object Name
foreach ($g in $groups) {
    $parts = $g.Name -split '\|'
    $gTot = $g.Count
    $gPass = @($g.Group | Where-Object { $_.status -eq 'PASS' }).Count
    $gFail = @($g.Group | Where-Object { $_.status -eq 'FAIL' }).Count
    $gWarn = @($g.Group | Where-Object { $_.status -eq 'WARN' }).Count
    $gSkip = @($g.Group | Where-Object { $_.status -eq 'SKIP' }).Count
    $gRate = if ($gTot -gt 0) { [math]::Round(($gPass * 100.0 / $gTot), 1) } else { 0 }
    $gSec  = [math]::Round((($g.Group | Measure-Object -Property duration_ms -Sum).Sum / 1000.0), 1)
    $md.Add("| $($parts[0]) | $($parts[1]) | $gTot | $gPass | $gFail | $gWarn | $gSkip | ${gRate}% | $gSec |")
}
$md.Add("")

# 2. Dimension Breakdown
$md.Add("## 2. Coverage by Dimension")
$md.Add("")
$md.Add("| Dimension | Total | PASS | FAIL | WARN | SKIP | P50 (ms) | P95 (ms) |")
$md.Add("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
foreach ($g in ($records | Group-Object -Property dimension | Sort-Object Name)) {
    $durs = @($g.Group | ForEach-Object { [double]$_.duration_ms })
    $p50 = Get-Percentile -Values $durs -Pct 50
    $p95 = Get-Percentile -Values $durs -Pct 95
    $gPass = @($g.Group | Where-Object { $_.status -eq 'PASS' }).Count
    $gFail = @($g.Group | Where-Object { $_.status -eq 'FAIL' }).Count
    $gWarn = @($g.Group | Where-Object { $_.status -eq 'WARN' }).Count
    $gSkip = @($g.Group | Where-Object { $_.status -eq 'SKIP' }).Count
    $md.Add("| $($g.Name) | $($g.Count) | $gPass | $gFail | $gWarn | $gSkip | $p50 | $p95 |")
}
$md.Add("")

# 3. Mirror & Download Source Scorecard
$mirrorRecs = @($records | Where-Object { $_.mirror -and $_.mirror.Trim() -ne '' })
if ($mirrorRecs.Count -gt 0) {
    $md.Add("## 3. Mirror & Download Source Scorecard")
    $md.Add("")
    $md.Add("| Platform | Mirror | Target | Runs | PASS | FAIL | Pass Rate | Min (ms) | P50 (ms) | P95 (ms) | Max (ms) | Max npm-cache (MB) |")
    $md.Add("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    $mGroups = $mirrorRecs | Group-Object -Property { "$($_.platform)|$($_.mirror)|$($_.target)" } | Sort-Object Name
    foreach ($g in $mGroups) {
        $p = $g.Name -split '\|'
        $durs = @($g.Group | ForEach-Object { [double]$_.duration_ms })
        $mPass = @($g.Group | Where-Object { $_.status -eq 'PASS' }).Count
        $mFail = @($g.Group | Where-Object { $_.status -eq 'FAIL' }).Count
        $mRate = [math]::Round(($mPass * 100.0 / $g.Count), 1)
        $minV = [math]::Round((($durs | Measure-Object -Minimum).Minimum), 1)
        $maxV = [math]::Round((($durs | Measure-Object -Maximum).Maximum), 1)
        $p50V = Get-Percentile -Values $durs -Pct 50
        $p95V = Get-Percentile -Values $durs -Pct 95
        $maxCache = [math]::Round((($g.Group | Measure-Object -Property npm_cache_mb -Maximum).Maximum), 2)
        $md.Add("| $($p[0]) | $($p[1]) | $($p[2]) | $($g.Count) | $mPass | $mFail | ${mRate}% | $minV | $p50V | $p95V | $maxV | $maxCache |")
    }
    $md.Add("")
}

# 4. Soak Stability Across Rounds
$soakRecs = @($records | Where-Object { $_.dimension -eq 'soak' })
if ($soakRecs.Count -gt 0) {
    $md.Add("## 4. Multi-Round Lifecycle Soak Trend")
    $md.Add("")
    $md.Add("| Platform | Case ID | Round | Status | Duration (ms) | npm-cache (MB) | Summary |")
    $md.Add("| --- | --- | ---: | --- | ---: | ---: | --- |")
    foreach ($sr in $soakRecs) {
        $md.Add("| $($sr.platform) | $($sr.case_id) | $($sr.round) | $($sr.status) | $($sr.duration_ms) | $($sr.npm_cache_mb) | $($sr.summary) |")
    }
    $md.Add("")
}

# 5. Failure & Warning Catalog
$issues = @($records | Where-Object { $_.status -eq 'FAIL' -or $_.status -eq 'WARN' })
$md.Add("## 5. Failure & Warning Catalog ($($issues.Count) items)")
$md.Add("")
if ($issues.Count -eq 0) {
    $md.Add("Zero failures or warnings recorded across all runs.")
} else {
    $md.Add("| Status | Platform | Case ID | Dimension | Mirror / Net | Exit | Error / Summary | Artifact |")
    $md.Add("| --- | --- | --- | --- | --- | ---: | --- | --- |")
    foreach ($it in $issues) {
        $netInfo = if ($it.mirror) { "$($it.mirror) / $($it.network_profile)" } else { "$($it.network_profile)" }
        $msg = if ($it.error_snippet) { $it.error_snippet } else { $it.summary }
        $msg = ($msg -replace '\|', '/' -replace '\r?\n', ' ')
        $art = if ($it.artifact_path) { Split-Path -Leaf $it.artifact_path } else { '-' }
        $md.Add("| **$($it.status)** | $($it.platform) | ``$($it.case_id)`` | $($it.dimension) | $netInfo | $($it.exit_code) | $msg | ``$art`` |")
    }
}
$md.Add("")
$md.Add("## 6. Raw Data Files")
$md.Add("")
$md.Add("- JSONL raw telemetry: ``results.jsonl``")
$md.Add("- Flat CSV for pivot analysis: ``metrics.csv``")
$md.Add("- Failure/warning logs: ``artifacts/``")

Set-Content -LiteralPath $reportPath -Value ($md -join "`r`n") -Encoding UTF8
Write-Host "Generated report: $reportPath (CSV: $csvPath)"
