# agent-onboard upstream mirror and dependency source health checker.
# Reads mirror pools and pinned versions directly from internal/catalog/catalog.go (SSOT).
# Pure 7-bit ASCII, compatible with Windows PowerShell 5.1 and PowerShell 7+.
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check-sources.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check-sources.ps1 -TimeoutSec 15 -JsonOut report.json

[CmdletBinding()]
param(
    [int]$TimeoutSec = 12,
    [string]$JsonOut = ''
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$catalogPath = Join-Path $repoRoot 'internal\catalog\catalog.go'
$agyPath = Join-Path $repoRoot 'internal\install\antigravity.go'
$updPath = Join-Path $repoRoot 'internal\selfupdate\update.go'

if (-not (Test-Path -LiteralPath $catalogPath)) {
    throw "catalog.go not found at $catalogPath"
}

$catalogSrc = [System.IO.File]::ReadAllText($catalogPath)
$agySrc = [System.IO.File]::ReadAllText($agyPath)
$updSrc = [System.IO.File]::ReadAllText($updPath)

function Get-GoConst {
    param([string]$Source, [string]$Name)
    $m = [regex]::Match($Source, "(?m)\b$([regex]::Escape($Name))\s*=\s*`"([^`"]+)`"")
    if (-not $m.Success) { throw "Go const $Name not found" }
    return $m.Groups[1].Value
}

function Get-GoStringSlice {
    param([string]$Source, [string]$Name)
    $m = [regex]::Match($Source, "(?s)\b$([regex]::Escape($Name))\s*=\s*\[\]string\{(.*?)\}")
    if (-not $m.Success) { throw "Go slice $Name not found" }
    $items = @()
    foreach ($qm in [regex]::Matches($m.Groups[1].Value, '"([^"]+)"')) {
        $items += $qm.Groups[1].Value
    }
    return $items
}

$nodeVer = Get-GoConst $catalogSrc 'PinnedNodeLTSBaseline'
$gitTag  = Get-GoConst $catalogSrc 'PinnedGitTag'
$gitVer  = Get-GoConst $catalogSrc 'PinnedGitVersion'
$pwshTag = Get-GoConst $catalogSrc 'PinnedPwshTag'
$pwshVer = Get-GoConst $catalogSrc 'PinnedPwshVersion'
$agyBase = Get-GoConst $agySrc 'DefaultAntigravityManifestBase'

$npmMirrors  = Get-GoStringSlice $catalogSrc 'DefaultNpmRegistries'
$nodeMirrors = Get-GoStringSlice $catalogSrc 'DefaultNodeMirrors'
$gitMirrors  = Get-GoStringSlice $catalogSrc 'DefaultGitMirrors'
$pwshMirrors = Get-GoStringSlice $catalogSrc 'DefaultPwshMirrors'
$agyMirrors  = Get-GoStringSlice $catalogSrc 'DefaultAntigravityMirrors'
$updBases    = Get-GoStringSlice $updSrc 'DefaultUpdateBases'

$ua = 'agent-onboard/1.0'
$checks = New-Object System.Collections.Generic.List[object]

function Add-Check {
    param([string]$Group, [string]$Name, [string]$Url, [string]$Mode = 'range', [bool]$Optional = $false)
    $checks.Add([pscustomobject]@{ Group = $Group; Name = $Name; Url = $Url; Mode = $Mode; Optional = $Optional })
}

foreach ($u in $updBases) {
    Add-Check 'selfupdate' $u ($u.TrimEnd('/') + '/manifest.json') 'get' $false
}
foreach ($u in $npmMirrors) {
    $b = $u.TrimEnd('/')
    Add-Check 'npm-ping' $b ($b + '/-/ping') 'get' $false
    Add-Check 'npm-pkg'  ($b + ' (@openai/codex)') ($b + '/@openai/codex/latest') 'get' $false
}
foreach ($u in $nodeMirrors) {
    $b = $u.TrimEnd('/')
    Add-Check 'node-index' $b ($b + '/index.json') 'range' $false
    Add-Check 'node-zip'   ($b + " (v$nodeVer)") ($b + "/v$nodeVer/node-v$nodeVer-win-x64.zip") 'range' $false
}
foreach ($u in $gitMirrors) {
    $b = $u.TrimEnd('/')
    Add-Check 'git-bin' ($b + " ($gitTag)") ($b + "/$gitTag/PortableGit-$gitVer-64-bit.7z.exe") 'range' $false
}
foreach ($u in $pwshMirrors) {
    $b = $u.TrimEnd('/')
    Add-Check 'pwsh-bin' ($b + " ($pwshTag)") ($b + "/$pwshTag/PowerShell-$pwshVer-win-x64.zip") 'range' $false
}
foreach ($u in $agyMirrors) {
    $b = $u.TrimEnd('/')
    $isOpt = ($b -ne $agyBase.TrimEnd('/'))
    foreach ($plat in @('windows_amd64', 'linux_amd64', 'darwin_arm64')) {
        Add-Check 'antigravity' "$b ($plat)" "$b/$plat.json" 'get' $isOpt
    }
}
Add-Check 'codex-app' 'openai-msix' 'https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix' 'range' $true

$results = New-Object System.Collections.Generic.List[object]
$failCount = 0
$warnCount = 0

Write-Host "Probing $($checks.Count) upstream sources (Node=$nodeVer, Git=$gitTag, Pwsh=$pwshTag, UA=$ua)..."
Write-Host ""

foreach ($c in $checks) {
    $curlArgs = @('-sS', '-L', '-A', $ua, '--connect-timeout', "$TimeoutSec", '--max-time', "$($TimeoutSec + 6)", '-o', 'NUL', '-w', '%{http_code} %{time_total}')
    if ($c.Mode -eq 'range') {
        $curlArgs += @('-r', '0-63')
    }
    $curlArgs += $c.Url

    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $rawOut = & curl.exe @curlArgs 2>&1
        $ec = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $prevEap
    }
    $sw.Stop()

    $outText = ($rawOut -join ' ').Trim()
    $httpCode = 0
    if ($outText -match '^(\d{3})\s+') {
        $httpCode = [int]$Matches[1]
    }

    $ok = ($ec -eq 0) -and ($httpCode -ge 200) -and ($httpCode -lt 300)
    $status = if ($ok) { 'PASS' } elseif ($c.Optional) { 'WARN'; $warnCount++ } else { 'FAIL'; $failCount++ }

    $row = [ordered]@{
        group       = $c.Group
        name        = $c.Name
        url         = $c.Url
        status      = $status
        http_code   = $httpCode
        curl_exit   = $ec
        latency_ms  = [int64]$sw.ElapsedMilliseconds
        detail      = if ($ok) { 'ok' } else { $outText }
    }
    $results.Add([pscustomobject]$row)
    Write-Host ("[{0,-4}] [{1,-11}] HTTP={2,-3} {3,5}ms  {4}" -f $status, $c.Group, $httpCode, $sw.ElapsedMilliseconds, $c.Name)
}

Write-Host ""
Write-Host ("Summary: total={0} pass={1} fail={2} warn={3}" -f $results.Count, ($results.Count - $failCount - $warnCount), $failCount, $warnCount)

if ($JsonOut) {
    Set-Content -LiteralPath $JsonOut -Value ($results | ConvertTo-Json -Depth 4) -Encoding UTF8
    Write-Host "JSON saved to: $JsonOut"
}

if ($failCount -gt 0) {
    exit 1
}
exit 0
