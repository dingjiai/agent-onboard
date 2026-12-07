# agent-onboard Windows bootstrap script (detect arch -> download -> verify SHA-256 -> launch)
# Kept strictly 7-bit ASCII (no BOM) so both `irm ... | iex` and `powershell -File`
# work reliably on all Windows 10/11 locales and PowerShell 5.1/7+.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$isFileInvoke = -not [string]::IsNullOrEmpty($PSCommandPath)

if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
    Write-Host "`n[Restricted Shell] PowerShell is running in $($ExecutionContext.SessionState.LanguageMode) mode (often set by enterprise policy)." -ForegroundColor Yellow
    Write-Host "Please download agent-onboard.exe directly from https://github.com/dingjiai/agent-onboard/releases and double-click to run." -ForegroundColor Yellow
    if ($isFileInvoke) { exit 1 }
    return
}

[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

Write-Host ""
Write-Host "Starting agent-onboard (Codex CLI & App onboarding tool)..." -ForegroundColor Cyan
Write-Host "No admin rights, no system changes, no VPN required." -ForegroundColor Gray

$rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
switch ($rawArch.ToUpperInvariant()) {
    'ARM64' { $arch = 'arm64' }
    'AMD64' { $arch = 'amd64' }
    default {
        Write-Host "`n[Unsupported Arch] Detected '$rawArch'. Only 64-bit Windows (amd64 / arm64) is supported." -ForegroundColor Red
        if ($isFileInvoke) { exit 1 }
        return
    }
}

$baseUrl = if ($env:AGENT_ONBOARD_MIRROR) { $env:AGENT_ONBOARD_MIRROR.TrimEnd('/') } else { 'https://get.dingjiai.com' }
$manifestUrl = "$baseUrl/manifest.json"
$exePath = $null

try {
    $manifest = Invoke-RestMethod -Uri $manifestUrl -TimeoutSec 15
    $art = $manifest.artifacts."windows/$arch"
    if (-not $art -or -not $art.url -or -not $art.sha256) {
        throw "No release artifact found for windows/$arch in manifest."
    }
    $destDir = Join-Path $env:LOCALAPPDATA 'agent-onboard\bin'
    New-Item -ItemType Directory -Force -Path $destDir | Out-Null
    $exePath = Join-Path $destDir 'agent-onboard.exe'
    $tmpPath = "$exePath.part"

    Write-Host "Downloading agent-onboard $($manifest.version) (windows/$arch)..."
    $downloaded = $false
    $lastErr = $null
    for ($attempt = 1; $attempt -le 3; $attempt++) {
        try {
            Remove-Item -Force $tmpPath -ErrorAction SilentlyContinue
            Invoke-WebRequest -Uri $art.url -OutFile $tmpPath -UseBasicParsing -TimeoutSec 60
            $downloaded = $true
            break
        } catch {
            $lastErr = $_
            if ($attempt -lt 3) {
                Write-Host "Download hiccup, retrying ($($attempt + 1)/3) in 2s..." -ForegroundColor Yellow
                Start-Sleep -Seconds 2
            }
        }
    }
    if (-not $downloaded) { throw $lastErr }

    $actual = (Get-FileHash -Path $tmpPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $art.sha256.ToLowerInvariant()) {
        Remove-Item -Force $tmpPath -ErrorAction SilentlyContinue
        throw "SHA-256 verification failed (expected $($art.sha256), got $actual). Removed untrusted file."
    }
    Move-Item -Force $tmpPath $exePath
} catch {
    Write-Host "`n[Download Failed] $($_.Exception.Message)" -ForegroundColor Red
    Write-Host "Please retry or download manually from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
    if ($isFileInvoke) { exit 1 }
    return
}

& $exePath @args
if ($isFileInvoke) { exit $LASTEXITCODE }
