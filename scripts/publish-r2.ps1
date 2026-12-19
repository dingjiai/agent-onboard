# agent-onboard Cloudflare R2 atomic secret validator, versioned artifact uploader,
# and live channel pointer promoter with transient retry/backoff.
# Compatible with Windows PowerShell 5.1 and PowerShell 7+ (pwsh).
# Kept strictly 7-bit ASCII (no BOM).
#
# Modes:
#   -Mode validate         : Atomically validate the 5 R2 secrets from env vars
#                            (0/5 = clean skip; 1..4/5 = fail fast; 5/5 = enabled).
#   -Mode upload-versioned : Upload immutable versioned artifacts under releases/<Version>/.
#   -Mode promote-channel  : Promote live stable release pointers (/manifest.json, /install.ps1,
#                            /install.sh, /index.html) after GitHub Release succeeds, with anti-downgrade check.

[CmdletBinding()]
param(
    [ValidateSet('validate', 'upload-versioned', 'promote-channel')]
    [string]$Mode = 'validate',

    [string]$Version = '',

    [string]$DistDir = 'dist',

    [switch]$IsSigned,

    [string]$AwsCliPath = 'aws',

    [ValidateRange(1, 10)]
    [int]$MaxAttempts = 3,

    [ValidateRange(0, 60000)]
    [int]$BaseDelayMs = 1000,

    [ValidateSet('amd64', 'arm64')]
    [string[]]$Arches = @('amd64', 'arm64'),

    [string]$GithubOutputPath = ''
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

$stableTagRegex = '\Av(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)\z'

function Compare-StableTag {
    param([string]$A, [string]$B)
    if ($A -cnotmatch $stableTagRegex) { return $null }
    $aParts = @([int64]$Matches[1], [int64]$Matches[2], [int64]$Matches[3])
    if ($B -cnotmatch $stableTagRegex) { return $null }
    $bParts = @([int64]$Matches[1], [int64]$Matches[2], [int64]$Matches[3])
    for ($i = 0; $i -lt 3; $i++) {
        if ($aParts[$i] -lt $bParts[$i]) { return -1 }
        if ($aParts[$i] -gt $bParts[$i]) { return 1 }
    }
    return 0
}

function Test-R2ObjectMissingError {
    param([string]$ErrorText)
    if ([string]::IsNullOrWhiteSpace($ErrorText)) { return $false }
    # Match explicit AWS CLI / S3 / R2 missing-object responses only; fail closed on
    # generic errors (e.g., command not found, auth/5xx/network failures, NoSuchBucket).
    return ($ErrorText -match '(?i)(?:\bNoSuchKey\b|\(404\)|HTTP Status Code:\s*404|Key\s+"[^"]*"\s+does not exist|when calling the (?:Head|Get)Object operation:\s*Not Found)')
}

$secretNames = @(
    'R2_PUBLIC_BASE_URL',
    'R2_ACCOUNT_ID',
    'R2_ACCESS_KEY_ID',
    'R2_SECRET_ACCESS_KEY',
    'R2_BUCKET'
)

$present = @()
$missing = @()
$values = @{}

foreach ($name in $secretNames) {
    $raw = [System.Environment]::GetEnvironmentVariable($name)
    $trimmed = if ($null -ne $raw) { $raw.Trim() } else { '' }
    if (-not [string]::IsNullOrWhiteSpace($trimmed)) {
        $present += $name
        $values[$name] = $trimmed
    } else {
        $missing += $name
    }
}

$ghOut = if (-not [string]::IsNullOrWhiteSpace($GithubOutputPath)) {
    $GithubOutputPath
} elseif (-not [string]::IsNullOrWhiteSpace($env:GITHUB_OUTPUT)) {
    $env:GITHUB_OUTPUT
} else {
    ''
}

function Write-GithubOutputLine {
    param([string]$Key, [string]$Val)
    if ([string]::IsNullOrWhiteSpace($ghOut)) { return }
    if ($Key -match '[\r\n=]' -or $Val -match '[\r\n]') {
        throw "Refusing to write newline/control character into GITHUB_OUTPUT for key '$Key'."
    }
    $utf8NoBom = [System.Text.UTF8Encoding]::new($false)
    [System.IO.File]::AppendAllText($ghOut, "${Key}=${Val}`n", $utf8NoBom)
}

if ($present.Count -eq 0) {
    Write-GithubOutputLine -Key 'r2_enabled' -Val 'false'
    Write-GithubOutputLine -Key 'r2_public_base_url' -Val ''
    Write-Host "Cloudflare R2 secrets not configured (0/5); skipping R2 ($Mode)."
    exit 0
}

if ($present.Count -lt $secretNames.Count) {
    throw "Partial Cloudflare R2 configuration detected ($($present.Count)/5 secrets configured; missing: $($missing -join ', ')). Configure all 5 R2 secrets (R2_PUBLIC_BASE_URL, R2_ACCOUNT_ID, R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY, R2_BUCKET) or leave all 5 unset."
}

$publicBase = $values['R2_PUBLIC_BASE_URL'].TrimEnd('/')
if (-not [regex]::IsMatch($publicBase, '\Ahttps://(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]*)?\z')) {
    throw "Invalid R2_PUBLIC_BASE_URL '$publicBase': must be a valid https:// base URL without query, fragment, quotes, or spaces."
}

$accountId = $values['R2_ACCOUNT_ID']
if (-not [regex]::IsMatch($accountId, '\A[A-Za-z0-9-]+\z')) {
    throw "Invalid R2_ACCOUNT_ID format (expected alphanumeric/hyphen identifier)."
}

$bucket = $values['R2_BUCKET']
if (-not [regex]::IsMatch($bucket, '\A[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]\z')) {
    throw "Invalid R2_BUCKET '$bucket': must be a valid S3/R2 bucket name."
}

Write-GithubOutputLine -Key 'r2_enabled' -Val 'true'
Write-GithubOutputLine -Key 'r2_public_base_url' -Val $publicBase

if ($Mode -eq 'validate') {
    Write-Host "Verified Cloudflare R2 configuration (5/5 secrets present, bucket=$bucket, publicBase=$publicBase)."
    exit 0
}

$ver = $Version.Trim()
if (-not [regex]::IsMatch($ver, $stableTagRegex)) {
    throw "Invalid -Version '$Version' for R2 publish: only stable SemVer vX.Y.Z tags are allowed (no prerelease or build metadata)."
}

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$distAbs = if ([System.IO.Path]::IsPathRooted($DistDir)) {
    $DistDir
} else {
    Join-Path $repoRoot $DistDir
}
if (-not (Test-Path -LiteralPath $distAbs)) {
    throw "DistDir not found: $distAbs"
}

$endpoint = "https://$accountId.r2.cloudflarestorage.com"

function Invoke-R2UploadWithRetry {
    param(
        [Parameter(Mandatory = $true)][string]$LocalPath,
        [Parameter(Mandatory = $true)][string]$Key,
        [Parameter(Mandatory = $true)][string]$ContentType,
        [Parameter(Mandatory = $true)][string]$CacheControl
    )

    if (-not (Test-Path -LiteralPath $LocalPath)) {
        throw "Local artifact missing before R2 upload: $LocalPath"
    }

    $lastExit = -1
    $lastErr = ''
    for ($attempt = 1; $attempt -le $MaxAttempts; $attempt++) {
        Write-Host "Uploading $LocalPath -> s3://$bucket/$Key ($ContentType | $CacheControl) [attempt $attempt/$MaxAttempts]"
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        $outLines = @()
        try {
            $outLines = & $AwsCliPath s3 cp $LocalPath "s3://$bucket/$Key" `
                --endpoint-url $endpoint `
                --content-type $ContentType `
                --cache-control $CacheControl 2>&1
            $lastExit = $LASTEXITCODE
            $lastErr = ($outLines | ForEach-Object { "$_" }) -join "`n"
        } catch {
            $lastExit = 1
            $lastErr = if ($_.Exception -and $_.Exception.Message) { $_.Exception.Message } else { "$_" }
        } finally {
            $ErrorActionPreference = $prevEap
        }

        if ($lastExit -eq 0) {
            if (-not [string]::IsNullOrWhiteSpace($lastErr)) {
                Write-Host $lastErr
            }
            return
        }

        if ($attempt -lt $MaxAttempts) {
            $delayMs = [int]($BaseDelayMs * [Math]::Pow(2, $attempt - 1))
            Write-Host "Transient R2 upload failure for '$Key' (exit $lastExit); retrying in ${delayMs}ms..." -ForegroundColor Yellow
            if ($delayMs -gt 0) {
                Start-Sleep -Milliseconds $delayMs
            }
        }
    }

    throw "R2 upload failed for '$Key' after $MaxAttempts attempt(s) (last exit $lastExit): $lastErr"
}

function Assert-R2ObjectAbsent {
    param([Parameter(Mandatory = $true)][string]$Key)

    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $outLines = @()
    $headExit = -1
    $headErr = ''
    try {
        $outLines = & $AwsCliPath s3api head-object `
            --bucket $bucket `
            --key $Key `
            --endpoint-url $endpoint 2>&1
        $headExit = $LASTEXITCODE
        $headErr = if ($null -ne $outLines) { ($outLines | ForEach-Object { "$_" }) -join "`n" } else { '' }
    } catch {
        $headExit = 1
        $headErr = if ($_.Exception -and $_.Exception.Message) { $_.Exception.Message } else { "$_" }
    } finally {
        $ErrorActionPreference = $prevEap
    }

    if ($headExit -eq 0) {
        throw "Refusing to overwrite existing R2 object 's3://$bucket/$Key'. Published versioned release objects are immutable; cut a new version tag instead."
    }
    if (Test-R2ObjectMissingError -ErrorText $headErr) {
        return
    }
    throw "Failed to verify remote absence of 's3://$bucket/$Key' before upload (exit $headExit): $headErr"
}

function Get-ReleaseArtifactNames {
    param([Parameter(Mandatory = $true)][string]$Arch)
    switch ($Arch) {
        'amd64' { return @{ Exe = 'agent-onboard.exe'; Zip = 'agent-onboard-x64.zip' } }
        'arm64' { return @{ Exe = 'agent-onboard-arm64.exe'; Zip = 'agent-onboard-arm64.zip' } }
        default { throw "Unsupported release architecture: '$Arch'" }
    }
}

$uploadPlan = @()
if ($Mode -eq 'upload-versioned') {
    foreach ($arch in $Arches) {
        $names = Get-ReleaseArtifactNames -Arch $arch
        $exeName = $names['Exe']
        $zipName = $names['Zip']
        $uploadPlan += @{
            LocalPath    = (Join-Path $distAbs $exeName)
            Key          = "releases/$ver/$exeName"
            ContentType  = 'application/octet-stream'
            CacheControl = 'public, max-age=31536000, immutable'
        }
        $uploadPlan += @{
            LocalPath    = (Join-Path $distAbs $zipName)
            Key          = "releases/$ver/$zipName"
            ContentType  = 'application/zip'
            CacheControl = 'public, max-age=31536000, immutable'
        }
    }
    foreach ($unixOS in @('darwin', 'linux')) {
        foreach ($arch in $Arches) {
            $binName = "agent-onboard-$unixOS-$arch"
            $uploadPlan += @{
                LocalPath    = (Join-Path $distAbs $binName)
                Key          = "releases/$ver/$binName"
                ContentType  = 'application/octet-stream'
                CacheControl = 'public, max-age=31536000, immutable'
            }
        }
    }
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'checksums.txt')
        Key          = "releases/$ver/checksums.txt"
        ContentType  = 'text/plain; charset=utf-8'
        CacheControl = 'public, max-age=31536000, immutable'
    }
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'manifest.json')
        Key          = "releases/$ver/manifest.json"
        ContentType  = 'application/json; charset=utf-8'
        CacheControl = 'public, max-age=300'
    }
} elseif ($Mode -eq 'promote-channel') {
    # Upload bootstrap scripts & landing page first, then flip manifest.json pointer last.
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'install.ps1')
        Key          = 'install.ps1'
        ContentType  = 'text/plain; charset=utf-8'
        CacheControl = 'public, max-age=300'
    }
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'install.sh')
        Key          = 'install.sh'
        ContentType  = 'text/plain; charset=utf-8'
        CacheControl = 'public, max-age=300'
    }
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'index.html')
        Key          = 'index.html'
        ContentType  = 'text/html; charset=utf-8'
        CacheControl = 'public, max-age=300'
    }
    $uploadPlan += @{
        LocalPath    = (Join-Path $distAbs 'manifest.json')
        Key          = 'manifest.json'
        ContentType  = 'application/json; charset=utf-8'
        CacheControl = 'public, max-age=300'
    }
}

# Pre-validate all local files exist before touching remote bucket.
foreach ($item in $uploadPlan) {
    if (-not (Test-Path -LiteralPath $item['LocalPath'])) {
        throw "Required local release file missing before R2 '$Mode': $($item['LocalPath'])"
    }
}

$localManifestPath = Join-Path $distAbs 'manifest.json'
$localManifestRaw = [System.IO.File]::ReadAllText($localManifestPath, [System.Text.Encoding]::UTF8)
try {
    $localManifestObj = $localManifestRaw | ConvertFrom-Json
} catch {
    throw "Failed to parse local manifest '$localManifestPath' as JSON: $($_.Exception.Message)"
}
$localManifestVer = if ($null -ne $localManifestObj -and $localManifestObj.PSObject.Properties['version'] -and ($localManifestObj.version -is [string])) {
    $localManifestObj.version
} else {
    ''
}
if ($localManifestVer -cne $ver) {
    throw "Local manifest version mismatch in '$localManifestPath': expected '$ver', got '$localManifestVer'."
}

$origAwsKeyId = [System.Environment]::GetEnvironmentVariable('AWS_ACCESS_KEY_ID', 'Process')
$origAwsSecret = [System.Environment]::GetEnvironmentVariable('AWS_SECRET_ACCESS_KEY', 'Process')
$origAwsRegion = [System.Environment]::GetEnvironmentVariable('AWS_DEFAULT_REGION', 'Process')

try {
    $env:AWS_ACCESS_KEY_ID = $values['R2_ACCESS_KEY_ID']
    $env:AWS_SECRET_ACCESS_KEY = $values['R2_SECRET_ACCESS_KEY']
    $env:AWS_DEFAULT_REGION = 'auto'

    if ($Mode -eq 'upload-versioned') {
        # Refuse overwriting any existing immutable versioned object before uploading anything.
        foreach ($item in $uploadPlan) {
            Assert-R2ObjectAbsent -Key $item['Key']
        }
    } elseif ($Mode -eq 'promote-channel') {
        # Anti-downgrade/overwrite guard: fail closed on fetch/parse errors and non-stable live versions.
        $liveTmp = Join-Path ([System.IO.Path]::GetTempPath()) ("ao-r2-live-manifest-" + [System.Guid]::NewGuid().ToString('N') + '.json')
        try {
            $prevEap = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            $fetchOut = @()
            $fetchExit = -1
            $fetchErr = ''
            try {
                $fetchOut = & $AwsCliPath s3 cp "s3://$bucket/manifest.json" $liveTmp --endpoint-url $endpoint 2>&1
                $fetchExit = $LASTEXITCODE
                $fetchErr = if ($null -ne $fetchOut) { ($fetchOut | ForEach-Object { "$_" }) -join "`n" } else { '' }
            } catch {
                $fetchExit = 1
                $fetchErr = if ($_.Exception -and $_.Exception.Message) { $_.Exception.Message } else { "$_" }
            } finally {
                $ErrorActionPreference = $prevEap
            }
            if ($fetchExit -eq 0) {
                if (-not (Test-Path -LiteralPath $liveTmp)) {
                    throw "Refusing R2 channel promotion: live manifest download reported success but output file is missing."
                }
                try {
                    $liveObj = [System.IO.File]::ReadAllText($liveTmp, [System.Text.Encoding]::UTF8) | ConvertFrom-Json
                } catch {
                    throw "Refusing R2 channel promotion: failed to parse live manifest.json as JSON: $($_.Exception.Message)"
                }
                $liveVer = if ($null -ne $liveObj -and $liveObj.PSObject.Properties['version'] -and ($liveObj.version -is [string])) { $liveObj.version } else { '' }
                if ($liveVer -cnotmatch $stableTagRegex) {
                    throw "Refusing R2 channel promotion: live manifest version '$liveVer' is not a valid stable SemVer tag vX.Y.Z."
                }
                $cmp = Compare-StableTag -A $ver -B $liveVer
                if ($null -eq $cmp) {
                    throw "Refusing R2 channel promotion: failed to compare target version '$ver' against live version '$liveVer'."
                }
                if ($cmp -lt 0) {
                    throw "Refusing R2 channel downgrade: target version '$ver' is older than live manifest version '$liveVer'."
                }
                if ($cmp -eq 0) {
                    throw "Refusing R2 channel overwrite: target version '$ver' is already live in manifest.json. Cut a new version tag instead."
                }
            } elseif (Test-R2ObjectMissingError -ErrorText $fetchErr) {
                Write-Host "Live R2 manifest.json does not exist yet (first publish); proceeding with promotion of '$ver'."
            } else {
                throw "Refusing R2 channel promotion: failed to fetch live manifest.json (exit $fetchExit): $fetchErr"
            }
        } finally {
            if (Test-Path -LiteralPath $liveTmp) {
                Remove-Item -LiteralPath $liveTmp -Force -ErrorAction SilentlyContinue
            }
        }
    }

    foreach ($item in $uploadPlan) {
        Invoke-R2UploadWithRetry `
            -LocalPath $item['LocalPath'] `
            -Key $item['Key'] `
            -ContentType $item['ContentType'] `
            -CacheControl $item['CacheControl']
    }

    if ($Mode -eq 'upload-versioned') {
        Write-Host "Uploaded $($uploadPlan.Count) versioned release artifact(s) to R2 /releases/$ver/."
    } elseif ($IsSigned) {
        Write-Host "Stable signed release promoted to R2 root /install.ps1, /install.sh, /index.html, and /manifest.json."
    } else {
        Write-Host "Stable unsigned community release promoted to R2 root /install.ps1, /install.sh, /index.html, and /manifest.json."
    }
} finally {
    [System.Environment]::SetEnvironmentVariable('AWS_ACCESS_KEY_ID', $origAwsKeyId, 'Process')
    [System.Environment]::SetEnvironmentVariable('AWS_SECRET_ACCESS_KEY', $origAwsSecret, 'Process')
    [System.Environment]::SetEnvironmentVariable('AWS_DEFAULT_REGION', $origAwsRegion, 'Process')
}
