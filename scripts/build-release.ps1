# agent-onboard single-source Windows release build, verification, and packaging script.
# Compatible with Windows PowerShell 5.1 and PowerShell 7+ (pwsh).
#
# Phases:
#   -Phase build   : Stamp dynamic winres metadata, build windows/amd64 & windows/arm64 .exe,
#                    verify PE VersionInfo + embedded manifest XML, clean up temp & .syso files.
#   -Phase package : Verify Authenticode signatures (strict | test | none), create .zip archives,
#                    generate checksums.txt and backward-compatible manifest.json.
#   -Phase verify  : Cross-check staged dist/ binaries, checksums.txt, and manifest.json for a stable vX.Y.Z tag.
#   -Phase all     : Run build followed by package.

[CmdletBinding()]
param(
    [ValidateSet('build', 'package', 'verify', 'all')]
    [string]$Phase = 'all',

    [Parameter(Mandatory = $true)]
    [string]$Version,

    [string]$OutputDir = 'dist',

    [string]$Repo = 'dingjiai/agent-onboard',

    [string]$PublicBaseUrl = '',

    [ValidateSet('strict', 'test', 'none')]
    [string]$VerifySignedMode = 'none',

    [string]$ExpectedSignerSubject = 'SignPath Foundation',

    [ValidateSet('amd64', 'arm64')]
    [string[]]$Arches = @('amd64', 'arm64')
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

if ($Phase -eq 'build' -and $VerifySignedMode -ne 'none') {
    throw "-VerifySignedMode '$VerifySignedMode' cannot be used with -Phase build (binaries are unsigned until signed before -Phase package)."
}

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$outDirAbs = if ([System.IO.Path]::IsPathRooted($OutputDir)) {
    $OutputDir
} else {
    Join-Path $repoRoot $OutputDir
}

$Version = $Version.Trim()
if ([string]::IsNullOrWhiteSpace($Version)) {
    throw "Version must not be empty."
}
$semver2Regex = '\Av?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*)?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?\z'
if (-not [regex]::IsMatch($Version, $semver2Regex)) {
    throw "Version '$Version' must be strict SemVer 2.0.0 (e.g. v1.0.0 or v0.1.5-rc.1; no leading zeros or malformed prerelease)."
}
$Repo = $Repo.Trim()
if (-not [regex]::IsMatch($Repo, '\A[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z')) {
    throw "Invalid Repo '$Repo': expected 'owner/name'."
}
if (-not [string]::IsNullOrWhiteSpace($PublicBaseUrl)) {
    $trimmedBase = $PublicBaseUrl.Trim().TrimEnd('/')
    if (-not [regex]::IsMatch($trimmedBase, '\Ahttps://(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]*)?\z')) {
        throw "Invalid PublicBaseUrl '$PublicBaseUrl': must be a clean https:// base URL."
    }
}
$cleanVer = if ($Version.StartsWith('v', [System.StringComparison]::Ordinal)) { $Version.Substring(1) } else { $Version }
if ($cleanVer -match '\A(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)') {
    $numVer = "$($Matches[1]).$($Matches[2]).$($Matches[3]).0"
} else {
    throw "Version '$Version' failed numeric core extraction."
}

$utf8NoBom = [System.Text.UTF8Encoding]::new($false)

function Get-ReleaseArtifactNames {
    param([Parameter(Mandatory = $true)][string]$Arch)
    switch ($Arch) {
        'amd64' { return @{ Exe = 'agent-onboard.exe'; Zip = 'agent-onboard-x64.zip' } }
        'arm64' { return @{ Exe = 'agent-onboard-arm64.exe'; Zip = 'agent-onboard-arm64.zip' } }
        default { throw "Unsupported release architecture: '$Arch'" }
    }
}

function Assert-PEEmbeddedMetadata {
    param(
        [Parameter(Mandatory = $true)][string]$ExePath,
        [Parameter(Mandatory = $true)][string]$ExpectedCleanVersion,
        [Parameter(Mandatory = $true)][string]$ExpectedNumericVersion
    )

    if (-not (Test-Path -LiteralPath $ExePath)) {
        throw "Expected binary not found: $ExePath"
    }

    $vi = (Get-Item -LiteralPath $ExePath).VersionInfo
    if ($vi.ProductName -ne 'agent-onboard') {
        throw "PE ProductName mismatch on ${ExePath}: expected 'agent-onboard', got '$($vi.ProductName)'"
    }
    if ($vi.ProductVersion -ne $ExpectedCleanVersion) {
        throw "PE ProductVersion mismatch on ${ExePath}: expected '$ExpectedCleanVersion', got '$($vi.ProductVersion)'"
    }
    if ($vi.FileVersion -ne $ExpectedNumericVersion) {
        throw "PE FileVersion mismatch on ${ExePath}: expected '$ExpectedNumericVersion', got '$($vi.FileVersion)'"
    }

    $rawBytes = [System.IO.File]::ReadAllBytes($ExePath)
    $asciiText = [System.Text.Encoding]::ASCII.GetString($rawBytes)
    $expectedVerAttr = 'version="' + $ExpectedNumericVersion + '"'
    if ($asciiText.IndexOf('assemblyIdentity', [System.StringComparison]::Ordinal) -lt 0) {
        throw "Embedded PE manifest XML missing assemblyIdentity in $ExePath"
    }
    if ($asciiText.IndexOf('DingJiaAI.agent-onboard', [System.StringComparison]::Ordinal) -lt 0) {
        throw "Embedded PE manifest XML missing DingJiaAI.agent-onboard identity in $ExePath"
    }
    if ($asciiText.IndexOf($expectedVerAttr, [System.StringComparison]::Ordinal) -lt 0) {
        throw "Embedded PE manifest XML missing $expectedVerAttr in $ExePath"
    }
    if ($asciiText.IndexOf('asInvoker', [System.StringComparison]::Ordinal) -lt 0) {
        throw "Embedded PE manifest XML missing asInvoker execution level in $ExePath"
    }

    Write-Host "Verified PE metadata & manifest ($ExePath): ProductVersion=$($vi.ProductVersion), FileVersion=$($vi.FileVersion), manifest=$expectedVerAttr + asInvoker"
}

function Assert-AuthenticodeGate {
    param(
        [Parameter(Mandatory = $true)][string]$ExePath,
        [Parameter(Mandatory = $true)][string]$Mode,
        [Parameter(Mandatory = $true)][string]$SignerSubject
    )

    if ($Mode -eq 'none') {
        Write-Host "Authenticode verification skipped (VerifySignedMode=none): $ExePath"
        return
    }

    $sig = Get-AuthenticodeSignature -LiteralPath $ExePath
    $signerSubj = if ($null -ne $sig.SignerCertificate) { $sig.SignerCertificate.Subject } else { '<none>' }
    $tsSubj = if ($null -ne $sig.TimeStamperCertificate) { $sig.TimeStamperCertificate.Subject } else { '<none>' }

    if ($Mode -eq 'strict') {
        if ($sig.Status -ne 'Valid') {
            throw "Strict Authenticode gate failed for ${ExePath}: Status=$($sig.Status) ($($sig.StatusMessage))"
        }
        if ($null -eq $sig.SignerCertificate) {
            throw "Strict Authenticode gate failed for ${ExePath}: SignerCertificate is null."
        }
        if ($null -eq $sig.TimeStamperCertificate) {
            throw "Strict Authenticode gate failed for ${ExePath}: TimeStamperCertificate (RFC 3161 timestamp) is missing."
        }
        $expectedSubj = if ($null -ne $SignerSubject) { $SignerSubject.Trim() } else { '' }
        if ([string]::IsNullOrWhiteSpace($expectedSubj) -or ($expectedSubj -notmatch '[A-Za-z0-9]')) {
            throw "Strict Authenticode gate failed for ${ExePath}: ExpectedSignerSubject '$SignerSubject' must contain literal alphanumeric subject text."
        }
        $rdnMatches = $false
        $parts = @()
        $buf = New-Object System.Text.StringBuilder
        $inQuotes = $false
        for ($i = 0; $i -lt $signerSubj.Length; $i++) {
            $ch = $signerSubj[$i]
            if ($ch -eq '\' -and -not $inQuotes -and ($i + 1 -lt $signerSubj.Length)) {
                $i++
                [void]$buf.Append($signerSubj[$i])
                continue
            }
            if ($ch -eq '"') {
                if ($inQuotes -and ($i + 1 -lt $signerSubj.Length) -and $signerSubj[$i + 1] -eq '"') {
                    [void]$buf.Append('"')
                    $i++
                    continue
                }
                $inQuotes = -not $inQuotes
                continue
            }
            if ($ch -eq ',' -and -not $inQuotes) {
                $parts += $buf.ToString().Trim()
                [void]$buf.Clear()
                continue
            }
            [void]$buf.Append($ch)
        }
        if ($buf.Length -gt 0) {
            $parts += $buf.ToString().Trim()
        }
        foreach ($part in $parts) {
            if ($part -match '\A(CN|O)\s*=\s*(.+)\z') {
                $rdnVal = $Matches[2].Trim()
                if ([string]::Equals($rdnVal, $expectedSubj, [System.StringComparison]::OrdinalIgnoreCase)) {
                    $rdnMatches = $true
                    break
                }
            }
        }
        if (-not $rdnMatches) {
            throw "Strict Authenticode gate failed for ${ExePath}: Signer subject '$signerSubj' does not match exact CN=/O= RDN '$expectedSubj'."
        }
        Write-Host "Verified strict Authenticode ($ExePath): Status=$($sig.Status), Signer=$signerSubj, Timestamp=$tsSubj"
        return
    }

    if ($Mode -eq 'test') {
        if ($null -eq $sig.SignerCertificate) {
            throw "Test Authenticode gate failed for ${ExePath}: SignerCertificate is null (Status=$($sig.Status))."
        }
        if ($sig.Status -in @('NotSigned', 'HashMismatch')) {
            throw "Test Authenticode gate failed for ${ExePath}: Status=$($sig.Status) ($($sig.StatusMessage))"
        }
        Write-Host "Verified test Authenticode ($ExePath): Status=$($sig.Status), Signer=$signerSubj, Timestamp=$tsSubj"
        return
    }

    throw "Unknown VerifySignedMode: $Mode"
}

function Invoke-BuildPhase {
    New-Item -ItemType Directory -Force -Path $outDirAbs | Out-Null

    $winresSourcePath = Join-Path $repoRoot 'winres\winres.json'
    if (-not (Test-Path -LiteralPath $winresSourcePath)) {
        throw "winres template not found: $winresSourcePath"
    }

    $winresText = [System.IO.File]::ReadAllText($winresSourcePath, [System.Text.Encoding]::UTF8)
    $winresObj = $winresText | ConvertFrom-Json

    # Dynamically stamp BOTH RT_MANIFEST identity version and RT_VERSION fields.
    $winresObj.RT_MANIFEST.'#1'.'0409'.identity.version = $numVer
    $winresObj.RT_VERSION.'#1'.'0000'.fixed.file_version = $numVer
    $winresObj.RT_VERSION.'#1'.'0000'.fixed.product_version = $numVer
    $winresObj.RT_VERSION.'#1'.'0000'.info.'0409'.FileVersion = $numVer
    $winresObj.RT_VERSION.'#1'.'0000'.info.'0409'.ProductVersion = $cleanVer

    # Stage winres.json and its relative icon assets together in an isolated temp directory
    # because go-winres always joins RT_GROUP_ICON paths relative to the input JSON directory.
    $tempWinresDir = Join-Path ([System.IO.Path]::GetTempPath()) ("ao-winres-" + [System.Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tempWinresDir -Force | Out-Null

    if ($winresObj.PSObject.Properties['RT_GROUP_ICON'] -and
        $winresObj.RT_GROUP_ICON.PSObject.Properties['#1'] -and
        $winresObj.RT_GROUP_ICON.'#1'.PSObject.Properties['0000']) {
        $iconRel = "$($winresObj.RT_GROUP_ICON.'#1'.'0000')"
        if (-not [string]::IsNullOrWhiteSpace($iconRel) -and -not [System.IO.Path]::IsPathRooted($iconRel)) {
            $iconAbs = Join-Path (Join-Path $repoRoot 'winres') $iconRel
            if (-not (Test-Path -LiteralPath $iconAbs)) {
                throw "winres icon file not found: $iconAbs"
            }
            $iconName = [System.IO.Path]::GetFileName($iconAbs)
            Copy-Item -LiteralPath $iconAbs -Destination (Join-Path $tempWinresDir $iconName) -Force
            $winresObj.RT_GROUP_ICON.'#1'.'0000' = $iconName
        }
    }

    $tempWinresJson = Join-Path $tempWinresDir 'winres.json'
    $stampedJson = ($winresObj | ConvertTo-Json -Depth 10) -replace "`r`n", "`n"
    [System.IO.File]::WriteAllText($tempWinresJson, $stampedJson + "`n", $utf8NoBom)

    $origCgo = [System.Environment]::GetEnvironmentVariable('CGO_ENABLED', 'Process')
    $origGoos = [System.Environment]::GetEnvironmentVariable('GOOS', 'Process')
    $origGoarch = [System.Environment]::GetEnvironmentVariable('GOARCH', 'Process')
    $sysoDir = Join-Path $repoRoot 'cmd\agent-onboard'

    Push-Location -LiteralPath $repoRoot
    try {
        # Clear any stale .syso before generating fresh resources.
        Get-ChildItem -LiteralPath $sysoDir -Filter 'rsrc_*.syso' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue

        $archList = $Arches -join ','
        Write-Host "Generating Windows PE resources (Version=$Version, FileVersion=$numVer, ProductVersion=$cleanVer, Arches=$archList)..."
        & go run github.com/tc-hib/go-winres@v0.3.3 make `
            --in $tempWinresJson `
            --out cmd/agent-onboard/rsrc `
            --arch $archList
        if ($LASTEXITCODE -ne 0) {
            throw "go-winres failed with exit code $LASTEXITCODE"
        }

        $commit = 'none'
        try {
            $gitOut = & git rev-parse --short HEAD 2>$null
            if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace("$gitOut")) {
                $commit = "$gitOut".Trim()
            }
        } catch {
            $commit = 'none'
        }
        $buildDate = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
        $ldflags = "-s -w -X 'main.version=$Version' -X 'main.commit=$commit' -X 'main.date=$buildDate'"

        foreach ($arch in $Arches) {
            $env:CGO_ENABLED = '0'
            $env:GOOS = 'windows'
            $env:GOARCH = $arch

            $names = Get-ReleaseArtifactNames -Arch $arch
            $exeName = $names['Exe']
            $exePath = Join-Path $outDirAbs $exeName
            Write-Host "Building $exeName..."
            & go build -trimpath -ldflags $ldflags -o $exePath ./cmd/agent-onboard
            if ($LASTEXITCODE -ne 0) {
                throw "go build failed for windows/$arch with exit code $LASTEXITCODE"
            }

            Assert-PEEmbeddedMetadata -ExePath $exePath -ExpectedCleanVersion $cleanVer -ExpectedNumericVersion $numVer
        }

        # Clear Windows .syso resources before cross-compiling Unix headless CLI binaries.
        Get-ChildItem -LiteralPath $sysoDir -Filter 'rsrc_*.syso' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue

        foreach ($unixOS in @('darwin', 'linux')) {
            foreach ($arch in $Arches) {
                $env:CGO_ENABLED = '0'
                $env:GOOS = $unixOS
                $env:GOARCH = $arch

                $binName = "agent-onboard-$unixOS-$arch"
                $binPath = Join-Path $outDirAbs $binName
                Write-Host "Building $binName..."
                & go build -trimpath -ldflags $ldflags -o $binPath ./cmd/agent-onboard
                if ($LASTEXITCODE -ne 0) {
                    throw "go build failed for $unixOS/$arch with exit code $LASTEXITCODE"
                }
            }
        }
    } finally {
        [System.Environment]::SetEnvironmentVariable('CGO_ENABLED', $origCgo, 'Process')
        [System.Environment]::SetEnvironmentVariable('GOOS', $origGoos, 'Process')
        [System.Environment]::SetEnvironmentVariable('GOARCH', $origGoarch, 'Process')
        Pop-Location

        if (Test-Path -LiteralPath $tempWinresDir) {
            Remove-Item -LiteralPath $tempWinresDir -Recurse -Force -ErrorAction SilentlyContinue
        }
        Get-ChildItem -LiteralPath $sysoDir -Filter 'rsrc_*.syso' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue
    }
}

function Invoke-PackagePhase {
    if (-not (Test-Path -LiteralPath $outDirAbs)) {
        throw "OutputDir does not exist for package phase: $outDirAbs"
    }

    Add-Type -AssemblyName System.IO.Compression
    Add-Type -AssemblyName System.IO.Compression.FileSystem

    $docFiles = @('LICENSE', 'README.md', 'README.en.md')
    foreach ($doc in $docFiles) {
        $docPath = Join-Path $repoRoot $doc
        if (-not (Test-Path -LiteralPath $docPath)) {
            throw "Required release documentation file missing: $docPath"
        }
    }

    $publicBase = $PublicBaseUrl.Trim().TrimEnd('/')
    $checksumLines = @()
    $artifacts = [ordered]@{}

    foreach ($arch in $Arches) {
        $names = Get-ReleaseArtifactNames -Arch $arch
        $exeName = $names['Exe']
        $exePath = Join-Path $outDirAbs $exeName
        if (-not (Test-Path -LiteralPath $exePath)) {
            throw "Missing binary for packaging: $exePath"
        }

        Assert-PEEmbeddedMetadata -ExePath $exePath -ExpectedCleanVersion $cleanVer -ExpectedNumericVersion $numVer
        Assert-AuthenticodeGate -ExePath $exePath -Mode $VerifySignedMode -SignerSubject $ExpectedSignerSubject

        $exeHash = (Get-FileHash -LiteralPath $exePath -Algorithm SHA256).Hash.ToLowerInvariant()

        # Package canonical .zip AFTER signing & Authenticode verification.
        $zipName = $names['Zip']
        $zipPath = Join-Path $outDirAbs $zipName
        if (Test-Path -LiteralPath $zipPath) {
            Remove-Item -LiteralPath $zipPath -Force
        }

        $zipArchive = [System.IO.Compression.ZipFile]::Open($zipPath, [System.IO.Compression.ZipArchiveMode]::Create)
        try {
            [void][System.IO.Compression.ZipFileExtensions]::CreateEntryFromFile(
                $zipArchive, $exePath, 'agent-onboard.exe', [System.IO.Compression.CompressionLevel]::Optimal
            )
            foreach ($doc in $docFiles) {
                $docPath = Join-Path $repoRoot $doc
                [void][System.IO.Compression.ZipFileExtensions]::CreateEntryFromFile(
                    $zipArchive, $docPath, $doc, [System.IO.Compression.CompressionLevel]::Optimal
                )
            }
        } finally {
            $zipArchive.Dispose()
        }

        $zipHash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        Write-Host "Packaged $zipName (sha256=$zipHash)"

        $checksumLines += "$exeHash  $exeName"
        $checksumLines += "$zipHash  $zipName"

        $exeGithubUrl = "https://github.com/$Repo/releases/download/$Version/$exeName"
        $zipGithubUrl = "https://github.com/$Repo/releases/download/$Version/$zipName"

        if (-not [string]::IsNullOrWhiteSpace($publicBase)) {
            $exeR2Url = "$publicBase/releases/$Version/$exeName"
            $exePrimaryUrl = $exeR2Url
            $exeUrls = @($exeR2Url, $exeGithubUrl)

            $zipR2Url = "$publicBase/releases/$Version/$zipName"
            $zipPrimaryUrl = $zipR2Url
            $zipUrls = @($zipR2Url, $zipGithubUrl)
        } else {
            $exePrimaryUrl = $exeGithubUrl
            $exeUrls = @($exeGithubUrl)

            $zipPrimaryUrl = $zipGithubUrl
            $zipUrls = @($zipGithubUrl)
        }

        $artifacts["windows/$arch"] = [ordered]@{
            url    = $exePrimaryUrl
            urls   = $exeUrls
            sha256 = $exeHash
            zip    = [ordered]@{
                url    = $zipPrimaryUrl
                urls   = $zipUrls
                sha256 = $zipHash
            }
        }
    }

    foreach ($unixOS in @('darwin', 'linux')) {
        foreach ($arch in $Arches) {
            $binName = "agent-onboard-$unixOS-$arch"
            $binPath = Join-Path $outDirAbs $binName
            if (-not (Test-Path -LiteralPath $binPath)) {
                throw "Missing Unix binary for packaging: $binPath"
            }
            $binHash = (Get-FileHash -LiteralPath $binPath -Algorithm SHA256).Hash.ToLowerInvariant()
            $checksumLines += "$binHash  $binName"

            $binGithubUrl = "https://github.com/$Repo/releases/download/$Version/$binName"
            if (-not [string]::IsNullOrWhiteSpace($publicBase)) {
                $binR2Url = "$publicBase/releases/$Version/$binName"
                $binPrimaryUrl = $binR2Url
                $binUrls = @($binR2Url, $binGithubUrl)
            } else {
                $binPrimaryUrl = $binGithubUrl
                $binUrls = @($binGithubUrl)
            }

            $artifacts["$unixOS/$arch"] = [ordered]@{
                url    = $binPrimaryUrl
                urls   = $binUrls
                sha256 = $binHash
            }
        }
    }

    $checksumsPath = Join-Path $outDirAbs 'checksums.txt'
    $checksumsText = ($checksumLines -join "`n") + "`n"
    [System.IO.File]::WriteAllText($checksumsPath, $checksumsText, $utf8NoBom)

    $manifestObj = [ordered]@{
        version   = $Version
        artifacts = $artifacts
    }
    $manifestPath = Join-Path $outDirAbs 'manifest.json'
    $manifestText = (($manifestObj | ConvertTo-Json -Depth 10) -replace "`r`n", "`n") + "`n"
    [System.IO.File]::WriteAllText($manifestPath, $manifestText, $utf8NoBom)

    Write-Host "Generated $checksumsPath and $manifestPath"
}

function Invoke-VerifyPhase {
    $stableTagRegex = '\Av(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)\z'
    if (-not [regex]::IsMatch($Version, $stableTagRegex)) {
        throw "Invalid release tag '$Version': only stable vX.Y.Z tags may be published."
    }

    $expectedFiles = @(
        'agent-onboard.exe',
        'agent-onboard-arm64.exe',
        'agent-onboard-x64.zip',
        'agent-onboard-arm64.zip',
        'agent-onboard-darwin-amd64',
        'agent-onboard-darwin-arm64',
        'agent-onboard-linux-amd64',
        'agent-onboard-linux-arm64'
    )

    $checksumsPath = Join-Path $outDirAbs 'checksums.txt'
    $checksumMap = @{}
    foreach ($line in (Get-Content -LiteralPath $checksumsPath)) {
        $trimmed = $line.Trim()
        if (-not $trimmed) { continue }
        if ($trimmed -match '\A([0-9a-fA-F]{64})\s\s+(.+)\z') {
            $entryName = $Matches[2]
            if ($checksumMap.ContainsKey($entryName)) {
                throw "Duplicate entry '$entryName' in $checksumsPath."
            }
            $checksumMap[$entryName] = $Matches[1].ToLowerInvariant()
        } else {
            throw "Malformed line in ${checksumsPath}: '$trimmed'"
        }
    }
    if ($checksumMap.Count -ne $expectedFiles.Count) {
        throw "Unexpected entry count in ${checksumsPath}: expected $($expectedFiles.Count), got $($checksumMap.Count)."
    }

    foreach ($name in $expectedFiles) {
        $filePath = Join-Path $outDirAbs $name
        if (-not (Test-Path -LiteralPath $filePath)) {
            throw "Missing release file: $filePath"
        }
        $actual = (Get-FileHash -LiteralPath $filePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if (-not ($checksumMap.Keys -ccontains $name) -or ($checksumMap[$name] -cne $actual)) {
            $exp = if ($checksumMap.ContainsKey($name)) { $checksumMap[$name] } else { '<missing>' }
            throw "Checksum mismatch on '$name': expected '$exp', got '$actual'."
        }
    }

    $manifestPath = Join-Path $outDirAbs 'manifest.json'
    $manifest = [System.IO.File]::ReadAllText($manifestPath, [System.Text.Encoding]::UTF8) | ConvertFrom-Json
    $manifestVer = if ($null -ne $manifest -and $manifest.PSObject.Properties['version'] -and ($manifest.version -is [string])) { $manifest.version } else { '' }
    if ($manifestVer -cne $Version) {
        throw "$manifestPath version mismatch: expected '$Version', got '$manifestVer'."
    }
    if ($null -eq $manifest.PSObject.Properties['artifacts'] -or $null -eq $manifest.artifacts) {
        throw "$manifestPath is missing 'artifacts' object."
    }
    $manifestChecks = @(
        @{ Key = 'windows/amd64'; IsZip = $false; File = 'agent-onboard.exe' },
        @{ Key = 'windows/amd64'; IsZip = $true;  File = 'agent-onboard-x64.zip' },
        @{ Key = 'windows/arm64'; IsZip = $false; File = 'agent-onboard-arm64.exe' },
        @{ Key = 'windows/arm64'; IsZip = $true;  File = 'agent-onboard-arm64.zip' },
        @{ Key = 'darwin/amd64';  IsZip = $false; File = 'agent-onboard-darwin-amd64' },
        @{ Key = 'darwin/arm64';  IsZip = $false; File = 'agent-onboard-darwin-arm64' },
        @{ Key = 'linux/amd64';   IsZip = $false; File = 'agent-onboard-linux-amd64' },
        @{ Key = 'linux/arm64';   IsZip = $false; File = 'agent-onboard-linux-arm64' }
    )
    $expectedArtKeys = @($manifestChecks | ForEach-Object { $_.Key } | Select-Object -Unique)
    $actualArtKeys = @($manifest.artifacts.PSObject.Properties | ForEach-Object { $_.Name })
    if ($actualArtKeys.Count -ne $expectedArtKeys.Count) {
        throw "$manifestPath artifacts count mismatch: expected $($expectedArtKeys.Count), got $($actualArtKeys.Count)."
    }
    foreach ($mc in $manifestChecks) {
        $artProp = $manifest.artifacts.PSObject.Properties[$mc.Key]
        if ($null -eq $artProp -or $null -eq $artProp.Value) {
            throw "$manifestPath missing artifact key '$($mc.Key)'."
        }
        $entry = if ($mc.IsZip) {
            $zipProp = $artProp.Value.PSObject.Properties['zip']
            if ($null -eq $zipProp -or $null -eq $zipProp.Value) {
                throw "$manifestPath missing zip entry for '$($mc.Key)'."
            }
            $zipProp.Value
        } else {
            $artProp.Value
        }
        $shaProp = $entry.PSObject.Properties['sha256']
        $sha = if ($null -ne $shaProp -and ($shaProp.Value -is [string])) { $shaProp.Value } else { '' }
        if ($sha -cne $checksumMap[$mc.File]) {
            throw "$manifestPath sha256 mismatch for '$($mc.File)' ($($mc.Key)): manifest='$sha', checksums='$($checksumMap[$mc.File])'."
        }
        $urlProp = $entry.PSObject.Properties['url']
        $url = if ($null -ne $urlProp -and ($urlProp.Value -is [string])) { $urlProp.Value } else { '' }
        if (($url -notmatch '\Ahttps://[^\s?#]+\z') -or (-not $url.EndsWith("/$Version/$($mc.File)", [System.StringComparison]::Ordinal))) {
            throw "$manifestPath invalid url for '$($mc.File)' ($($mc.Key)): '$url'."
        }
        $urlsProp = $entry.PSObject.Properties['urls']
        if ($null -ne $urlsProp -and $null -ne $urlsProp.Value) {
            foreach ($u in @($urlsProp.Value)) {
                if (($u -isnot [string]) -or ($u -notmatch '\Ahttps://[^\s?#]+\z') -or (-not $u.EndsWith("/$Version/$($mc.File)", [System.StringComparison]::Ordinal))) {
                    throw "$manifestPath invalid urls entry for '$($mc.File)' ($($mc.Key)): '$u'."
                }
            }
        }
    }

    Write-Host "Verified $checksumsPath and $manifestPath ($($expectedFiles.Count) files) for $Version."
}

if ($Phase -in @('build', 'all')) {
    Invoke-BuildPhase
}
if ($Phase -in @('package', 'all')) {
    Invoke-PackagePhase
}
if ($Phase -eq 'verify') {
    Invoke-VerifyPhase
}
