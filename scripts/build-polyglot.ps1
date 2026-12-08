# agent-onboard HTML+PowerShell Polyglot builder & verifier.
# Combines web/index.template.html with scripts/install.ps1 (verbatim/channel-rewritten for stable,
# or beta-channel rewritten when -Beta is set) into a single 7-bit ASCII, no-BOM
# document that renders as a clean landing page in browsers AND executes directly
# via `irm https://get.dingjiai.com | iex` in Windows PowerShell 5.1 and PowerShell 7+.
# Optionally emits the standalone channel-rewritten `install.ps1` via -ScriptOutputPath.

[CmdletBinding()]
param(
    [string]$TemplatePath = '',

    [string]$InstallScriptPath = '',

    [Parameter(Mandatory = $true)]
    [string]$OutputPath,

    [string]$ScriptOutputPath = '',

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

function Assert-AsciiNoBomBytes {
    param(
        [Parameter(Mandatory = $true)][byte[]]$Bytes,
        [Parameter(Mandatory = $true)][string]$Label
    )

    if ($Bytes.Length -ge 3 -and $Bytes[0] -eq 0xEF -and $Bytes[1] -eq 0xBB -and $Bytes[2] -eq 0xBF) {
        throw "$Label must not contain a UTF-8 BOM."
    }
    $nonAscii = @()
    for ($i = 0; $i -lt $Bytes.Length; $i++) {
        if ($Bytes[$i] -gt 0x7F) {
            $nonAscii += "offset $i (0x$($Bytes[$i].ToString('X2')))"
            if ($nonAscii.Count -ge 5) { break }
        }
    }
    if ($nonAscii.Count -gt 0) {
        throw "$Label contains non-ASCII byte(s): $($nonAscii -join ', ')"
    }
}

function ConvertTo-HtmlAsciiEncoded {
    param([Parameter(Mandatory = $true)][AllowEmptyString()][string]$Value)
    if ([string]::IsNullOrEmpty($Value)) { return '' }
    $sb = [System.Text.StringBuilder]::new($Value.Length + 16)
    for ($i = 0; $i -lt $Value.Length; $i++) {
        $ch = $Value[$i]
        $code = [int][char]$ch
        switch ($code) {
            38 { [void]$sb.Append('&amp;') }
            60 { [void]$sb.Append('&lt;') }
            62 { [void]$sb.Append('&gt;') }
            34 { [void]$sb.Append('&quot;') }
            39 { [void]$sb.Append('&#39;') }
            default {
                if ($code -lt 32 -and $code -ne 9 -and $code -ne 10) {
                    throw "Control character 0x$($code.ToString('X2')) is not allowed in polyglot template value."
                } elseif ($code -gt 126) {
                    [void]$sb.AppendFormat('&#x{0:X4};', $code)
                } else {
                    [void]$sb.Append($ch)
                }
            }
        }
    }
    return $sb.ToString()
}

# Strict input validation for Repo, PublicBaseUrl, and Version (DL-P1-4).
$Repo = $Repo.Trim()
if (-not [regex]::IsMatch($Repo, '\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z')) {
    throw "Invalid -Repo '$Repo': expected 'owner/name' with alphanumeric, '.', '_', or '-' characters."
}

$base = $PublicBaseUrl.Trim().TrimEnd('/')
if ([string]::IsNullOrWhiteSpace($base)) {
    $base = 'https://get.dingjiai.com'
}
if (-not [regex]::IsMatch($base, '\Ahttps://(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]*)?\z')) {
    throw "Invalid -PublicBaseUrl '$PublicBaseUrl': must be a clean https:// URL without quotes, spaces, query, or fragment."
}

$verTrimmed = $Version.Trim()
$semver2Regex = '\Av?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*)?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?\z'
if (-not [string]::IsNullOrWhiteSpace($verTrimmed)) {
    if (-not [regex]::IsMatch($verTrimmed, $semver2Regex)) {
        throw "Invalid -Version '$Version': must match strict SemVer 2.0.0 (e.g. v0.1.5 or v0.1.5-rc.1)."
    }
}

if (-not (Test-Path -LiteralPath $TemplatePath)) {
    throw "HTML template not found: $TemplatePath"
}
if (-not (Test-Path -LiteralPath $InstallScriptPath)) {
    throw "Install script not found: $InstallScriptPath"
}

$templateBytes = [System.IO.File]::ReadAllBytes($TemplatePath)
Assert-AsciiNoBomBytes -Bytes $templateBytes -Label $TemplatePath

$installBytes = [System.IO.File]::ReadAllBytes($InstallScriptPath)
Assert-AsciiNoBomBytes -Bytes $installBytes -Label $InstallScriptPath

$templateText = ([System.Text.Encoding]::ASCII.GetString($templateBytes) -replace "`r`n", "`n" -replace "`r", "`n").TrimEnd("`n")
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

# Guard PS body against HTML-comment premature closing and Cloudflare email obfuscation patterns.
if ($psBody.IndexOf('-->', [System.StringComparison]::Ordinal) -ge 0) {
    throw "PowerShell body must not contain '-->' (would close the polyglot HTML comment prematurely)."
}
if ($psBody.IndexOf('--!>', [System.StringComparison]::Ordinal) -ge 0) {
    throw "PowerShell body must not contain '--!>' (would close the polyglot HTML comment prematurely)."
}
$emailRegex = [regex]'[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'
if ($emailRegex.IsMatch($psBody)) {
    $m = $emailRegex.Match($psBody).Value
    throw "PowerShell body contains email-like pattern '$m' which could be mangled by HTML email obfuscators."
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
    Write-Host "Built & verified channel bootstrap script: $scriptOutAbs ($($scriptOutBytes.Length) bytes, 7-bit ASCII, no BOM, 0 AST errors)."
}

$versionDisplay = if ([string]::IsNullOrWhiteSpace($verTrimmed)) { 'latest' } else { $verTrimmed }
$releasesUrl = if ([string]::IsNullOrWhiteSpace($verTrimmed)) {
    "https://github.com/$Repo/releases"
} else {
    "https://github.com/$Repo/releases/tag/$verTrimmed"
}
$repoUrl = "https://github.com/$Repo"

if (-not $releasesUrl.StartsWith('https://', [System.StringComparison]::Ordinal) -or
    -not $repoUrl.StartsWith('https://', [System.StringComparison]::Ordinal)) {
    throw "Template URLs must strictly use https:// scheme."
}

if ($Beta) {
    $channelBadge = 'Beta Pre-release'
    $channelClass = 'badge-beta'
    $channelNoteClass = 'note-beta'
    $channelNote = '&#x5F53;&#x524D;&#x4E3A;&#x9884;&#x53D1;&#x5E03;&#x6D4B;&#x8BD5;&#x901A;&#x9053;&#xFF08;Beta Pre-release&#xFF09;&#xFF0C;&#x4EC5;&#x4F9B;&#x6D4B;&#x8BD5;&#x9A8C;&#x8BC1;&#x4F7F;&#x7528;&#xFF0C;&#x53EF;&#x80FD;&#x672A;&#x7ECF;&#x6B63;&#x5F0F;&#x751F;&#x4EA7;&#x7B7E;&#x540D;&#x3002;'
    $installCmd = "irm $base/beta | iex"
    $fallbackCmd = "irm $base/beta/install.ps1 | iex"
    $dohCmd = "curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $base/beta/install.ps1 | Out-String | iex"
} else {
    $channelBadge = 'Stable'
    $channelClass = 'badge-stable'
    $channelNoteClass = 'note-stable'
    $channelNote = '&#x5F53;&#x524D;&#x4E3A;&#x6B63;&#x5F0F;&#x7A33;&#x5B9A;&#x901A;&#x9053;&#xFF08;Stable&#xFF09;&#x3002;&#x76F4;&#x63A5;&#x901A;&#x8FC7;&#x6D4F;&#x89C8;&#x5668;&#x6253;&#x5F00;&#x6B64;&#x9875;&#x53EF;&#x67E5;&#x770B;&#x6307;&#x5F15;&#xFF0C;&#x5728; PowerShell &#x4E2D;&#x6267;&#x884C; irm &#x5373;&#x53EF;&#x81EA;&#x52A8;&#x5B89;&#x88C5;&#x3002;'
    $installCmd = "irm $base | iex"
    $fallbackCmd = "irm $base/install.ps1 | iex"
    $dohCmd = "curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $base/install.ps1 | Out-String | iex"
}

$replacements = [ordered]@{
    '{{CHANNEL_BADGE}}'      = (ConvertTo-HtmlAsciiEncoded $channelBadge)
    '{{CHANNEL_CLASS}}'      = (ConvertTo-HtmlAsciiEncoded $channelClass)
    '{{CHANNEL_NOTE_CLASS}}' = (ConvertTo-HtmlAsciiEncoded $channelNoteClass)
    '{{CHANNEL_NOTE}}'       = $channelNote
    '{{VERSION_DISPLAY}}'    = (ConvertTo-HtmlAsciiEncoded $versionDisplay)
    '{{INSTALL_CMD}}'        = (ConvertTo-HtmlAsciiEncoded $installCmd)
    '{{FALLBACK_CMD}}'       = (ConvertTo-HtmlAsciiEncoded $fallbackCmd)
    '{{DOH_CMD}}'            = (ConvertTo-HtmlAsciiEncoded $dohCmd)
    '{{RELEASES_URL}}'       = (ConvertTo-HtmlAsciiEncoded $releasesUrl)
    '{{REPO_URL}}'           = (ConvertTo-HtmlAsciiEncoded $repoUrl)
}

$renderedHtml = $templateText
foreach ($key in $replacements.Keys) {
    $renderedHtml = $renderedHtml.Replace($key, $replacements[$key])
}

if ($renderedHtml -match '\{\{[A-Z0-9_]+\}\}') {
    throw "Unresolved placeholder(s) remaining in rendered HTML: $($Matches[0])"
}
if ($renderedHtml.IndexOf('#>', [System.StringComparison]::Ordinal) -ge 0) {
    throw "Rendered HTML prefix must not contain '#>' (would terminate the opening PowerShell block comment prematurely)."
}
if ($emailRegex.IsMatch($renderedHtml)) {
    $m = $emailRegex.Match($renderedHtml).Value
    throw "Rendered HTML contains email-like pattern '$m' which could trigger HTML email obfuscators."
}

# Exact polyglot structure:
#   <#
#   <html ...>...
#   <!--
#   #>
#   <PS script>
#   <#
#   -->
#   </body>
#   </html>
#   <!--
#   #>
$polyglot = "<#`n$renderedHtml`n<!--`n#>`n$psBody`n<#`n-->`n</body>`n</html>`n<!--`n#>`n"

$outDir = Split-Path -Parent $outAbs
if (-not [string]::IsNullOrWhiteSpace($outDir)) {
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null
}

[System.IO.File]::WriteAllText($outAbs, $polyglot, $utf8NoBom)

# Self-verify written artifact on disk.
$outBytes = [System.IO.File]::ReadAllBytes($outAbs)
Assert-AsciiNoBomBytes -Bytes $outBytes -Label $outAbs

if ($outBytes.Length -lt 2 -or $outBytes[0] -ne 0x3C -or $outBytes[1] -ne 0x23) {
    throw "Polyglot output must begin with '<#' at byte 0."
}

$outTokens = $null
$outErrors = $null
[void][System.Management.Automation.Language.Parser]::ParseFile($outAbs, [ref]$outTokens, [ref]$outErrors)
if ($outErrors -and $outErrors.Count -gt 0) {
    $msgs = $outErrors | ForEach-Object { "$($_.Extent.StartLineNumber):$($_.Extent.StartColumnNumber) $($_.Message)" }
    throw "PowerShell syntax error(s) in generated polyglot ${outAbs}:`n$($msgs -join "`n")"
}
if (-not $outTokens -or $outTokens.Count -lt 20) {
    throw "Generated polyglot parsed with unexpectedly few PowerShell tokens ($($outTokens.Count))."
}

# Confirm XML parser rejects the polyglot (prevents PS 5.1 irm TryConvertToXml coercion to XmlDocument).
$xmlParsed = $false
try {
    $xmlDoc = [System.Xml.XmlDocument]::new()
    $xmlDoc.LoadXml($polyglot)
    $xmlParsed = $true
} catch {
    $xmlParsed = $false
}
if ($xmlParsed) {
    throw "Generated polyglot unexpectedly parsed as valid XML; PS 5.1 irm could coerce it to [XmlDocument]."
}

$channelLabel = if ($Beta) { 'beta' } else { 'stable' }
Write-Host "Built & verified polyglot ($channelLabel): $outAbs ($($outBytes.Length) bytes, 7-bit ASCII, no BOM, $($outTokens.Count) PS tokens, 0 AST errors, non-XML)."
