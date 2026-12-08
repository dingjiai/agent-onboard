# agent-onboard Windows bootstrap script (detect arch -> download -> verify SHA-256 -> launch)
# Kept strictly 7-bit ASCII (no BOM) so both `irm ... | iex` and `powershell -File`
# work reliably on all Windows 10/11 locales and PowerShell 5.1/7+.
$isFileInvoke = (Test-Path Variable:PSCommandPath) -and ($null -ne $PSCommandPath -and $PSCommandPath -ne '')

& {
    Set-StrictMode -Off
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    function Get-Prop {
        param($Obj, [string]$Name)
        if ($null -eq $Obj) { return $null }
        $p = $Obj.PSObject.Properties[$Name]
        if ($null -ne $p) { return $p.Value }
        return $null
    }

    function Move-FileWithRetry {
        param(
            [string]$Src,
            [string]$Dst,
            [int]$MaxAttempts = 5,
            [int]$BaseDelayMs = 300
        )
        $lastErr = $null
        for ($r = 1; $r -le $MaxAttempts; $r++) {
            try {
                Move-Item -LiteralPath $Src -Destination $Dst -Force
                return
            } catch {
                $lastErr = $_
                if ($r -lt $MaxAttempts) {
                    Start-Sleep -Milliseconds ($BaseDelayMs * $r)
                }
            }
        }
        $msg = if ($lastErr -and $lastErr.Exception -and $lastErr.Exception.Message) { $lastErr.Exception.Message } else { "$lastErr" }
        throw "Could not replace '$Dst' (file may be in use or locked by antivirus): $msg"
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

    $langMode = "$($ExecutionContext.SessionState.LanguageMode)"
    $origSecProto = $null
    $changedSecProto = $false
    $exePath = $null
    $tmpPath = $null
    $destDir = $null
    $failed = $false

    try {
        if ($langMode -eq 'FullLanguage') {
            try {
                $origSecProto = [Net.ServicePointManager]::SecurityProtocol
                $origInt = [int]$origSecProto
                if ($origInt -ne 0 -and (($origInt -band 3072) -eq 0)) {
                    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]($origInt -bor 3072)
                    $changedSecProto = $true
                }
            } catch {}
        }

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
                    if ($manifest -and (Get-Prop $manifest 'artifacts')) {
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

        $artifacts = Get-Prop $manifest 'artifacts'
        $art = Get-Prop $artifacts "windows/$arch"
        $rawSha256 = Get-Prop $art 'sha256'
        $expectedSha256 = ''
        if ($rawSha256) {
            $expectedSha256 = "$rawSha256" -replace '\s+', ''
        }
        if (-not $art -or -not $expectedSha256) {
            throw "No release artifact found for windows/$arch in manifest."
        }

        $rawUrls = @()
        $artUrls = Get-Prop $art 'urls'
        if ($artUrls) {
            foreach ($u in @($artUrls)) {
                if ($u) {
                    $cleanU = "$u" -replace '^\s+|\s+$', ''
                    if ($cleanU -and ($rawUrls -notcontains $cleanU)) {
                        $rawUrls += $cleanU
                    }
                }
            }
        }
        $artUrl = Get-Prop $art 'url'
        if ($artUrl) {
            $cleanUrl = "$artUrl" -replace '^\s+|\s+$', ''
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

        $manifestVersion = Get-Prop $manifest 'version'
        $needDownload = $true
        if (Test-Path -LiteralPath $exePath) {
            try {
                $cachedHash = (Get-FileHash -LiteralPath $exePath -Algorithm SHA256).Hash
                if ($cachedHash -and ($cachedHash -eq $expectedSha256)) {
                    Write-Host "Using cached agent-onboard $manifestVersion (windows/$arch)."
                    $needDownload = $false
                }
            } catch {
                $needDownload = $true
            }
        }

        if ($needDownload) {
            Write-Host "Downloading agent-onboard $manifestVersion (windows/$arch)..."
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
            if (Test-Path -LiteralPath $exePath) {
                if (Test-Path -LiteralPath $oldPath) {
                    Remove-Item -LiteralPath $oldPath -Force -ErrorAction SilentlyContinue
                }
                Move-FileWithRetry -Src $exePath -Dst $oldPath -MaxAttempts 5 -BaseDelayMs 300
                $movedOld = $true
            }

            try {
                Move-FileWithRetry -Src $tmpPath -Dst $exePath -MaxAttempts 5 -BaseDelayMs 300
            } catch {
                if ($movedOld -and (Test-Path -LiteralPath $oldPath) -and (-not (Test-Path -LiteralPath $exePath))) {
                    try {
                        Move-FileWithRetry -Src $oldPath -Dst $exePath -MaxAttempts 3 -BaseDelayMs 300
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
        if ($changedSecProto -and $null -ne $origSecProto) {
            try {
                [Net.ServicePointManager]::SecurityProtocol = $origSecProto
            } catch {}
        }
        if ($tmpPath -and (Test-Path -LiteralPath $tmpPath)) {
            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
        }
    }

    if ($failed) {
        if ($isFileInvoke) { exit 1 }
        return
    }

    $launchExit = 0
    try {
        if ($PSVersionTable.PSVersion.Major -ge 7) {
            $PSNativeCommandUseErrorActionPreference = $false
        }
        & $exePath @args
        if (Test-Path Variable:LASTEXITCODE) {
            $launchExit = $LASTEXITCODE
        }
    } catch {
        $launchErr = $_.Exception.Message
        if (-not $launchErr) { $launchErr = "$_" }
        Write-Host "`n[Launch Failed] Could not start ${exePath}: $launchErr" -ForegroundColor Red
        Write-Host "Antivirus, Windows Defender, or Smart App Control may have blocked or quarantined the binary." -ForegroundColor Yellow
        Write-Host "Please allowlist '$destDir' or download manually from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
        if ($isFileInvoke) { exit 1 }
        return
    }
    if ($isFileInvoke) { exit $launchExit }
} @args
