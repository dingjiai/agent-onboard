# agent-onboard landing page & pure PowerShell bootstrap builder.
# Replaces legacy HTML+PS1 polyglot splicing with two clean, separate artifacts
# served via Cloudflare Worker User-Agent routing (web/worker.js):
#   1. OutputPath       : Standard UTF-8 (no BOM) <!DOCTYPE html> landing page
#   2. ScriptOutputPath : Pure 7-bit ASCII (no BOM) PowerShell install.ps1 (zero HTML tags)
# Kept strictly 7-bit ASCII (no BOM) for Windows PowerShell 5.1 & PowerShell 7+ compatibility.

[CmdletBinding()]
param(
    [string]$TemplatePath = '',

    [string]$InstallScriptPath = '',

    [string]$ShellScriptPath = '',

    [Parameter(Mandatory = $true)]
    [string]$OutputPath,

    [string]$ScriptOutputPath = '',

    [string]$ShellOutputPath = '',

    [string]$PublicBaseUrl = 'https://get.dingjiai.com',

    [string]$Repo = 'dingjiai/agent-onboard',

    [string]$Version = '',

    [switch]$Beta
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path

if ([string]::IsNullOrWhiteSpace($TemplatePath)) {
    $TemplatePath = Join-Path $repoRoot 'web\index.template.html'
} elseif (-not [System.IO.Path]::IsPathRooted($TemplatePath)) {
    $TemplatePath = Join-Path $repoRoot $TemplatePath
}

if ([string]::IsNullOrWhiteSpace($InstallScriptPath)) {
    $InstallScriptPath = Join-Path $repoRoot 'scripts\install.ps1'
} elseif (-not [System.IO.Path]::IsPathRooted($InstallScriptPath)) {
    $InstallScriptPath = Join-Path $repoRoot $InstallScriptPath
}

if ([string]::IsNullOrWhiteSpace($ShellScriptPath)) {
    $ShellScriptPath = Join-Path $repoRoot 'scripts\install.sh'
} elseif (-not [System.IO.Path]::IsPathRooted($ShellScriptPath)) {
    $ShellScriptPath = Join-Path $repoRoot $ShellScriptPath
}

$outAbs = if ([System.IO.Path]::IsPathRooted($OutputPath)) {
    $OutputPath
} else {
    Join-Path $repoRoot $OutputPath
}

$scriptOutAbs = ''
if (-not [string]::IsNullOrWhiteSpace($ScriptOutputPath)) {
    $scriptOutAbs = if ([System.IO.Path]::IsPathRooted($ScriptOutputPath)) {
        $ScriptOutputPath
    } else {
        Join-Path $repoRoot $ScriptOutputPath
    }
}

$shellOutAbs = ''
if (-not [string]::IsNullOrWhiteSpace($ShellOutputPath)) {
    $shellOutAbs = if ([System.IO.Path]::IsPathRooted($ShellOutputPath)) {
        $ShellOutputPath
    } else {
        Join-Path $repoRoot $ShellOutputPath
    }
}

function Assert-AsciiNoBomBytes {
    param(
        [Parameter(Mandatory = $true)][byte[]]$Bytes,
        [Parameter(Mandatory = $true)][string]$Label
    )
    if ($Bytes.Length -ge 3 -and $Bytes[0] -eq 0xEF -and $Bytes[1] -eq 0xBB -and $Bytes[2] -eq 0xBF) {
        throw "$Label must not contain a UTF-8 BOM."
    }
    for ($i = 0; $i -lt $Bytes.Length; $i++) {
        if ($Bytes[$i] -gt 0x7F) {
            throw "$Label contains non-ASCII byte at offset $i (0x$($Bytes[$i].ToString('X2')))."
        }
    }
}

function Escape-HtmlText {
    param([Parameter(Mandatory = $true)][AllowEmptyString()][string]$Value)
    if ([string]::IsNullOrEmpty($Value)) { return '' }
    return $Value.Replace('&', '&amp;').Replace('<', '&lt;').Replace('>', '&gt;').Replace('"', '&quot;').Replace("'", '&#39;')
}

$Repo = $Repo.Trim()
if (-not [regex]::IsMatch($Repo, '\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z')) {
    throw "Invalid -Repo '$Repo': expected 'owner/name'."
}

$base = $PublicBaseUrl.Trim().TrimEnd('/')
if ([string]::IsNullOrWhiteSpace($base)) {
    $base = 'https://get.dingjiai.com'
}
if (-not [regex]::IsMatch($base, '\Ahttps://(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]*)?\z')) {
    throw "Invalid -PublicBaseUrl '$PublicBaseUrl': must be a clean https:// URL."
}

$verTrimmed = $Version.Trim()
$semver2Regex = '\Av?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*)?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?\z'
if (-not [string]::IsNullOrWhiteSpace($verTrimmed) -and -not [regex]::IsMatch($verTrimmed, $semver2Regex)) {
    throw "Invalid -Version '$Version': must match strict SemVer 2.0.0."
}

if (-not (Test-Path -LiteralPath $TemplatePath)) {
    throw "HTML template not found: $TemplatePath"
}
if (-not (Test-Path -LiteralPath $InstallScriptPath)) {
    throw "Install script not found: $InstallScriptPath"
}

$utf8Strict = [System.Text.UTF8Encoding]::new($false, $true)
$templateBytes = [System.IO.File]::ReadAllBytes($TemplatePath)
if ($templateBytes.Length -ge 3 -and $templateBytes[0] -eq 0xEF -and $templateBytes[1] -eq 0xBB -and $templateBytes[2] -eq 0xBF) {
    throw "$TemplatePath must not contain a UTF-8 BOM."
}
$templateText = ($utf8Strict.GetString($templateBytes) -replace "`r`n", "`n" -replace "`r", "`n").TrimEnd("`n")

$installBytes = [System.IO.File]::ReadAllBytes($InstallScriptPath)
Assert-AsciiNoBomBytes -Bytes $installBytes -Label $InstallScriptPath
$psBody = ([System.Text.Encoding]::ASCII.GetString($installBytes) -replace "`r`n", "`n" -replace "`r", "`n").TrimEnd("`n")

$repoMarker = "`$repo = 'dingjiai/agent-onboard'"
if ($Repo -ne 'dingjiai/agent-onboard' -and $psBody.IndexOf($repoMarker, [System.StringComparison]::Ordinal) -ge 0) {
    $psBody = $psBody.Replace($repoMarker, "`$repo = '$Repo'")
}

$channelStableMarker = "`$channel = 'stable'"
$channelBetaMarker = "`$channel = 'beta'"
$defaultBaseLiteral = "'https://get.dingjiai.com'"

if ($Beta) {
    if ($psBody.IndexOf($channelStableMarker, [System.StringComparison]::Ordinal) -ge 0) {
        $psBody = $psBody.Replace($channelStableMarker, $channelBetaMarker)
    }
    $betaTarget = "'$base/beta'"
    if ($psBody.IndexOf($defaultBaseLiteral, [System.StringComparison]::Ordinal) -ge 0) {
        $psBody = $psBody.Replace($defaultBaseLiteral, $betaTarget)
    } elseif ($psBody.IndexOf($betaTarget, [System.StringComparison]::Ordinal) -lt 0) {
        throw "Beta rewrite failed: install script does not contain $defaultBaseLiteral or $betaTarget."
    }
} elseif ($base -ne 'https://get.dingjiai.com') {
    if ($psBody.IndexOf($defaultBaseLiteral, [System.StringComparison]::Ordinal) -ge 0) {
        $psBody = $psBody.Replace($defaultBaseLiteral, "'$base'")
    } elseif ($psBody.IndexOf("'$base'", [System.StringComparison]::Ordinal) -lt 0) {
        throw "Custom base rewrite failed: install script does not contain $defaultBaseLiteral or '$base'."
    }
}

$psTokens = $null
$psErrors = $null
[void][System.Management.Automation.Language.Parser]::ParseInput($psBody, [ref]$psTokens, [ref]$psErrors)
if ($psErrors -and $psErrors.Count -gt 0) {
    $msgs = $psErrors | ForEach-Object { "$($_.Extent.StartLineNumber):$($_.Extent.StartColumnNumber) $($_.Message)" }
    throw "PowerShell syntax error(s) in install script body:`n$($msgs -join "`n")"
}

$utf8NoBom = [System.Text.UTF8Encoding]::new($false)

if (-not [string]::IsNullOrWhiteSpace($scriptOutAbs)) {
    $scriptOutDir = Split-Path -Parent $scriptOutAbs
    if (-not [string]::IsNullOrWhiteSpace($scriptOutDir)) {
        New-Item -ItemType Directory -Force -Path $scriptOutDir | Out-Null
    }
    [System.IO.File]::WriteAllText($scriptOutAbs, $psBody + "`n", $utf8NoBom)
    $scriptOutBytes = [System.IO.File]::ReadAllBytes($scriptOutAbs)
    Assert-AsciiNoBomBytes -Bytes $scriptOutBytes -Label $scriptOutAbs
    $sTokens = $null
    $sErrors = $null
    [void][System.Management.Automation.Language.Parser]::ParseFile($scriptOutAbs, [ref]$sTokens, [ref]$sErrors)
    if ($sErrors -and $sErrors.Count -gt 0) {
        $msgs = $sErrors | ForEach-Object { "$($_.Extent.StartLineNumber):$($_.Extent.StartColumnNumber) $($_.Message)" }
        throw "PowerShell syntax error(s) in generated script ${scriptOutAbs}:`n$($msgs -join "`n")"
    }
    Write-Host "Built & verified pure bootstrap script: $scriptOutAbs ($($scriptOutBytes.Length) bytes, 7-bit ASCII, no BOM, 0 AST errors)."
}

if (-not [string]::IsNullOrWhiteSpace($shellOutAbs)) {
    if (-not (Test-Path -LiteralPath $ShellScriptPath)) {
        throw "Shell install script not found: $ShellScriptPath"
    }
    $shBytes = [System.IO.File]::ReadAllBytes($ShellScriptPath)
    Assert-AsciiNoBomBytes -Bytes $shBytes -Label $ShellScriptPath
    $shBody = ([System.Text.Encoding]::ASCII.GetString($shBytes) -replace "`r`n", "`n" -replace "`r", "`n").TrimEnd("`n")

    $shRepoMarker = "REPO='dingjiai/agent-onboard'"
    if ($Repo -ne 'dingjiai/agent-onboard' -and $shBody.IndexOf($shRepoMarker, [System.StringComparison]::Ordinal) -ge 0) {
        $shBody = $shBody.Replace($shRepoMarker, "REPO='$Repo'")
    }
    if ($Beta) {
        $shBody = $shBody.Replace("CHANNEL='stable'", "CHANNEL='beta'")
        $shBody = $shBody.Replace("'https://get.dingjiai.com'", "'$base/beta'")
    } elseif ($base -ne 'https://get.dingjiai.com') {
        $shBody = $shBody.Replace("'https://get.dingjiai.com'", "'$base'")
    }

    $shOutDir = Split-Path -Parent $shellOutAbs
    if (-not [string]::IsNullOrWhiteSpace($shOutDir)) {
        New-Item -ItemType Directory -Force -Path $shOutDir | Out-Null
    }
    [System.IO.File]::WriteAllText($shellOutAbs, $shBody + "`n", $utf8NoBom)
    $shOutBytes = [System.IO.File]::ReadAllBytes($shellOutAbs)
    Assert-AsciiNoBomBytes -Bytes $shOutBytes -Label $shellOutAbs
    Write-Host "Built & verified pure POSIX shell bootstrap script: $shellOutAbs ($($shOutBytes.Length) bytes, 7-bit ASCII, no BOM, LF)."
}

$versionDisplay = if ([string]::IsNullOrWhiteSpace($verTrimmed)) { 'latest' } else { $verTrimmed }
$releasesUrl = if ([string]::IsNullOrWhiteSpace($verTrimmed)) {
    "https://github.com/$Repo/releases"
} else {
    "https://github.com/$Repo/releases/tag/$verTrimmed"
}
$repoUrl = "https://github.com/$Repo"

if ($Beta) {
    $canonicalUrl = "$base/beta"
    $titlePrefix = '[Beta] '
    $robotsMeta = 'noindex, nofollow'
    $channelBadge = 'Beta Pre-release'
    $channelClass = 'badge-beta'
    $betaBannerHtml = '<div class="channel-note" data-i18n="betaNote">Beta Pre-release channel: for testing and verification only.</div>'
    $installCmd = "irm $base/beta | iex"
    $fallbackCmd = "irm $base/beta/install.ps1 | iex"
    $unixInstallCmd = "curl -fsSL $base/beta/install.sh | sh"
    $dohCmd = "curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $base/beta/install.ps1 | Out-String | iex"
    $downloadBase = if ([string]::IsNullOrWhiteSpace($verTrimmed)) {
        "https://github.com/$Repo/releases/latest/download"
    } else {
        "https://github.com/$Repo/releases/download/$verTrimmed"
    }
} else {
    $canonicalUrl = "$base/"
    $titlePrefix = ''
    $robotsMeta = 'index, follow, max-snippet:-1, max-image-preview:large'
    $channelBadge = 'Stable'
    $channelClass = 'badge-stable'
    $betaBannerHtml = ''
    $installCmd = "irm $base | iex"
    $fallbackCmd = "irm $base/install.ps1 | iex"
    $unixInstallCmd = "curl -fsSL $base/install.sh | sh"
    $dohCmd = "curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $base/install.ps1 | Out-String | iex"
    $downloadBase = "https://github.com/$Repo/releases/latest/download"
}

$downloadX64Url = "$downloadBase/agent-onboard.exe"
$downloadArm64Url = "$downloadBase/agent-onboard-arm64.exe"

$replacements = [ordered]@{
    '{{TITLE_PREFIX}}'       = (Escape-HtmlText $titlePrefix)
    '{{ROBOTS_META}}'        = (Escape-HtmlText $robotsMeta)
    '{{CANONICAL_URL}}'      = (Escape-HtmlText $canonicalUrl)
    '{{CHANNEL_BADGE}}'      = (Escape-HtmlText $channelBadge)
    '{{CHANNEL_CLASS}}'      = (Escape-HtmlText $channelClass)
    '{{BETA_BANNER}}'        = $betaBannerHtml
    '{{VERSION_DISPLAY}}'    = (Escape-HtmlText $versionDisplay)
    '{{INSTALL_CMD}}'        = (Escape-HtmlText $installCmd)
    '{{FALLBACK_CMD}}'       = (Escape-HtmlText $fallbackCmd)
    '{{UNIX_INSTALL_CMD}}'   = (Escape-HtmlText $unixInstallCmd)
    '{{DOH_CMD}}'            = (Escape-HtmlText $dohCmd)
    '{{DOWNLOAD_X64_URL}}'   = (Escape-HtmlText $downloadX64Url)
    '{{DOWNLOAD_ARM64_URL}}' = (Escape-HtmlText $downloadArm64Url)
    '{{RELEASES_URL}}'       = (Escape-HtmlText $releasesUrl)
    '{{REPO_URL}}'           = (Escape-HtmlText $repoUrl)
}

$renderedHtml = $templateText
foreach ($key in $replacements.Keys) {
    $renderedHtml = $renderedHtml.Replace($key, $replacements[$key])
}
if ($renderedHtml -match '\{\{[A-Z0-9_]+\}\}') {
    throw "Unresolved placeholder(s) remaining in rendered HTML: $($Matches[0])"
}
if (-not $renderedHtml.StartsWith('<!DOCTYPE html>', [System.StringComparison]::OrdinalIgnoreCase)) {
    throw "Rendered landing page must start with <!DOCTYPE html>."
}

$outDir = Split-Path -Parent $outAbs
if (-not [string]::IsNullOrWhiteSpace($outDir)) {
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null
}
[System.IO.File]::WriteAllText($outAbs, $renderedHtml + "`n", $utf8NoBom)
$channelLabel = if ($Beta) { 'beta' } else { 'stable' }
Write-Host "Built & verified standard UTF-8 landing page ($channelLabel): $outAbs."
