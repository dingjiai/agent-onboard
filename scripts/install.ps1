# agent-onboard Windows bootstrap script (detect arch -> download -> verify SHA-256 -> launch)
# Kept strictly 7-bit ASCII (no BOM) so both `irm ... | iex` and `powershell -File`
# work reliably on all Windows 10/11 locales and PowerShell 5.1/7+.
$isFileInvoke = ($null -ne $PSCommandPath -and $PSCommandPath -ne '')

& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    $langMode = "$($ExecutionContext.SessionState.LanguageMode)"
    if ($langMode -eq 'FullLanguage') {
        try {
            [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
        } catch {}
    }

    Write-Host ""
    Write-Host "Starting agent-onboard (Codex CLI & App onboarding tool)..." -ForegroundColor Cyan
    Write-Host "No admin rights, no system changes, no VPN required." -ForegroundColor Gray

    $rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $rawArch = "$rawArch" -replace '^\s+|\s+$', ''
    $arch = $null
    switch ($rawArch) {
        'ARM64' { $arch = 'arm64' }
        'AMD64' { $arch = 'amd64' }
        default {
            Write-Host "`n[Unsupported Arch] Detected '$rawArch'. Only 64-bit Windows (amd64 / arm64) is supported." -ForegroundColor Red
            if ($isFileInvoke) { exit 1 }
            return
        }
    }

    $primaryBase = 'https://get.dingjiai.com'
    $customMirror = ''
    if ($env:AGENT_ONBOARD_MIRROR) {
        $customMirror = ("$($env:AGENT_ONBOARD_MIRROR)" -replace '^\s+|\s+$', '') -replace '/+$', ''
    }
    $allowLocalHttp = $false
    if ($customMirror) {
        $manifestBases = @($customMirror)
        if ($customMirror -match '^http://') {
            $allowLocalHttp = $true
        }
    } else {
        $manifestBases = @($primaryBase)
        if ($primaryBase -eq "https://get.dingjiai.com") {
            $manifestBases += 'https://github.com/dingjiai/agent-onboard/releases/latest/download'
        }
    }

    $exePath = $null
    $tmpPath = $null
    $failed = $false

    try {
        $localAppData = $env:LOCALAPPDATA
        if (-not $localAppData -and $env:USERPROFILE) {
            $localAppData = Join-Path $env:USERPROFILE 'AppData\Local'
        }
        if (-not $localAppData) {
            throw 'Neither LOCALAPPDATA nor USERPROFILE environment variable is set.'
        }

        $manifest = $null
        $manifestErrors = @()
        for ($m = 0; $m -lt $manifestBases.Count; $m++) {
            $base = $manifestBases[$m]
            $manifestUrl = "$base/manifest.json"
            for ($attempt = 1; $attempt -le 3; $attempt++) {
                try {
                    $manifest = Invoke-RestMethod -Uri $manifestUrl -UseBasicParsing -TimeoutSec 15
                    if ($manifest -is [string]) {
                        $manifest = $manifest | ConvertFrom-Json
                    }
                    if ($manifest -and $manifest.artifacts) {
                        break
                    }
                    throw "Manifest from $manifestUrl is missing artifacts."
                } catch {
                    $errMsg = $_.Exception.Message
                    if (-not $errMsg) { $errMsg = "$_" }
                    $manifestErrors += "${manifestUrl} (attempt $attempt/3): $errMsg"
                    $manifest = $null
                    if ($attempt -lt 3) {
                        Write-Host "Manifest fetch hiccup ($manifestUrl), retrying ($($attempt + 1)/3) in 2s..." -ForegroundColor Yellow
                        Start-Sleep -Seconds 2
                    }
                }
            }
            if ($manifest) { break }
            if ($m -lt ($manifestBases.Count - 1)) {
                Write-Host "Mirror $base unavailable, trying next mirror..." -ForegroundColor Yellow
            }
        }
        if (-not $manifest) {
            throw "Failed to fetch manifest.json from all mirrors: $($manifestErrors -join '; ')"
        }

        $art = $manifest.artifacts."windows/$arch"
        $expectedSha256 = ''
        if ($art -and $art.sha256) {
            $expectedSha256 = "$($art.sha256)" -replace '\s+', ''
        }
        if (-not $art -or -not $expectedSha256) {
            throw "No release artifact found for windows/$arch in manifest."
        }

        $rawUrls = @()
        if ($art.urls) {
            foreach ($u in @($art.urls)) {
                if ($u) {
                    $cleanU = "$u" -replace '^\s+|\s+$', ''
                    if ($cleanU -and ($rawUrls -notcontains $cleanU)) {
                        $rawUrls += $cleanU
                    }
                }
            }
        }
        if ($art.url) {
            $cleanUrl = "$($art.url)" -replace '^\s+|\s+$', ''
            if ($cleanUrl -and ($rawUrls -notcontains $cleanUrl)) {
                $rawUrls += $cleanUrl
            }
        }

        $candidateUrls = @()
        $rejectedUrls = @()
        foreach ($u in $rawUrls) {
            $isHttps = ($u -match '^https://')
            $isAllowedLocal = ($allowLocalHttp -and ($u -match '^http://(127\.0\.0\.1|localhost)(:|/|$)'))
            if ($isHttps -or $isAllowedLocal) {
                $candidateUrls += $u
            } else {
                $rejectedUrls += $u
            }
        }
        if ($candidateUrls.Count -eq 0) {
            if ($rejectedUrls.Count -gt 0) {
                throw "Rejected insecure artifact URL(s) for windows/${arch}: $($rejectedUrls -join ', ')"
            }
            throw "No download URL found for windows/$arch in manifest."
        }

        $destDir = Join-Path $localAppData 'agent-onboard\bin'
        New-Item -ItemType Directory -Force -Path $destDir | Out-Null
        $exePath = Join-Path $destDir 'agent-onboard.exe'
        $tmpPath = "$exePath.part"
        $oldPath = "$exePath.old"

        $needDownload = $true
        if (Test-Path -LiteralPath $exePath) {
            try {
                $cachedHash = (Get-FileHash -LiteralPath $exePath -Algorithm SHA256).Hash
                if ($cachedHash -and ($cachedHash -eq $expectedSha256)) {
                    Write-Host "Using cached agent-onboard $($manifest.version) (windows/$arch)."
                    $needDownload = $false
                }
            } catch {
                $needDownload = $true
            }
        }

        if ($needDownload) {
            Write-Host "Downloading agent-onboard $($manifest.version) (windows/$arch)..."
            $downloaded = $false
            $downloadErrors = @()
            for ($uIdx = 0; $uIdx -lt $candidateUrls.Count; $uIdx++) {
                $url = $candidateUrls[$uIdx]
                for ($attempt = 1; $attempt -le 3; $attempt++) {
                    try {
                        if (Test-Path -LiteralPath $tmpPath) {
                            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                        }
                        Push-Location -LiteralPath $destDir
                        try {
                            Invoke-WebRequest -Uri $url -OutFile 'agent-onboard.exe.part' -UseBasicParsing -TimeoutSec 60
                        } finally {
                            Pop-Location
                        }
                        $actualHash = (Get-FileHash -LiteralPath $tmpPath -Algorithm SHA256).Hash
                        if (-not $actualHash -or ($actualHash -ne $expectedSha256)) {
                            if (Test-Path -LiteralPath $tmpPath) {
                                Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                            }
                            throw "SHA-256 verification failed (expected $expectedSha256, got $actualHash). Removed untrusted file."
                        }
                        $downloaded = $true
                        break
                    } catch {
                        $errMsg = $_.Exception.Message
                        if (-not $errMsg) { $errMsg = "$_" }
                        $downloadErrors += "${url} (attempt $attempt/3): $errMsg"
                        if (Test-Path -LiteralPath $tmpPath) {
                            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                        }
                        if ($attempt -lt 3) {
                            Write-Host "Download hiccup, retrying ($($attempt + 1)/3) in 2s..." -ForegroundColor Yellow
                            Start-Sleep -Seconds 2
                        }
                    }
                }
                if ($downloaded) { break }
                if ($uIdx -lt ($candidateUrls.Count - 1)) {
                    Write-Host "Download source unavailable, trying next mirror..." -ForegroundColor Yellow
                }
            }
            if (-not $downloaded) {
                throw "Download failed across all sources: $($downloadErrors -join '; ')"
            }

            $movedOld = $false
            $lastMoveErr = $null
            if (Test-Path -LiteralPath $exePath) {
                if (Test-Path -LiteralPath $oldPath) {
                    Remove-Item -LiteralPath $oldPath -Force -ErrorAction SilentlyContinue
                }
                for ($r = 1; $r -le 5; $r++) {
                    try {
                        Move-Item -LiteralPath $exePath -Destination $oldPath -Force
                        $movedOld = $true
                        break
                    } catch {
                        $lastMoveErr = $_
                        if ($r -lt 5) {
                            Start-Sleep -Milliseconds 300
                        }
                    }
                }
                if (-not $movedOld) {
                    $moveErrMsg = $lastMoveErr.Exception.Message
                    if (-not $moveErrMsg) { $moveErrMsg = "$lastMoveErr" }
                    throw "Could not replace existing $exePath (file may be in use or locked by antivirus): $moveErrMsg"
                }
            }

            try {
                Move-Item -LiteralPath $tmpPath -Destination $exePath -Force
            } catch {
                if ($movedOld -and (Test-Path -LiteralPath $oldPath) -and (-not (Test-Path -LiteralPath $exePath))) {
                    try {
                        Move-Item -LiteralPath $oldPath -Destination $exePath -Force
                    } catch {}
                }
                throw
            }
            if ($movedOld -and (Test-Path -LiteralPath $oldPath)) {
                Remove-Item -LiteralPath $oldPath -Force -ErrorAction SilentlyContinue
            }

            if (-not (Test-Path -LiteralPath $exePath)) {
                throw "Downloaded binary disappeared immediately after install ($exePath). Antivirus or Windows Defender may have quarantined it. Please allowlist '$destDir' or download manually from https://github.com/dingjiai/agent-onboard/releases"
            }
        }
    } catch {
        $failed = $true
        $errMsg = $_.Exception.Message
        if (-not $errMsg) { $errMsg = "$_" }
        Write-Host "`n[Download Failed] $errMsg" -ForegroundColor Red
        if ($langMode -ne 'FullLanguage') {
            Write-Host "[Restricted Shell] PowerShell is running in $langMode mode (often set by enterprise policy), which may block scripted downloads or file hashing." -ForegroundColor Yellow
        }
        Write-Host "If DNS is blocked or intercepted, try Windows built-in curl with DoH (Windows 11 / curl 7.62+):" -ForegroundColor Yellow
        Write-Host "  curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $primaryBase/install.ps1 | Out-String | iex" -ForegroundColor Yellow
        Write-Host "On Windows 10 (curl 7.55.1 lacks --doh-url) or if curl fails, download the .zip/.exe manually from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
    } finally {
        if ($tmpPath -and (Test-Path -LiteralPath $tmpPath)) {
            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
        }
    }

    if ($failed) {
        if ($isFileInvoke) { exit 1 }
        return
    }

    & $exePath @args
    if ($isFileInvoke) { exit $LASTEXITCODE }
} @args
