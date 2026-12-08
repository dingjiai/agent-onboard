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

    function Parse-ProxyEndpoint {
        param([string]$Raw, [int]$DefaultPort = 80)
        if (-not $Raw) { return $null }
        $s = "$Raw" -replace '^\s+|\s+$', ''
        if (-not $s) { return $null }
        $port = $DefaultPort
        if ($s -match '^([A-Za-z][A-Za-z0-9+.-]*)://(.*)$') {
            $scheme = $Matches[1]
            $s = $Matches[2]
            if ($scheme -eq 'https') { $port = 443 }
            elseif ($scheme -eq 'http') { $port = 80 }
            elseif ($scheme -like 'socks*') { $port = 1080 }
        }
        $s = ($s -replace '[/?#].*$', '') -replace '^.*@', ''
        if (-not $s) { return $null }
        $h = ''
        if ($s -match '^\[([^\]]+)\](?::([0-9]{1,5}))?$') {
            $h = $Matches[1] -replace '^\s+|\s+$', ''
            if ($Matches[2]) { $port = [int]$Matches[2] }
        } elseif ($s -match '^\[') {
            return $null
        } elseif ($s -match '^([^:\[\]\s]+):([0-9]{1,5})$') {
            $h = $Matches[1]
            $port = [int]$Matches[2]
        } elseif ($s -match '^([^:\[\]\s]+)$') {
            $h = $Matches[1]
        } else {
            return $null
        }
        if (-not $h -or $port -lt 1 -or $port -gt 65535) { return $null }
        $disp = if ($h -like '*:*') { "[$h]:$port" } else { "${h}:$port" }
        return @{ Host = $h; Port = $port; Display = $disp }
    }

    function Resolve-WinInetProxyTarget {
        param($RegProps)
        if ($null -eq $RegProps) { return $null }
        $pe = Get-Prop $RegProps 'ProxyEnable'
        $psVal = Get-Prop $RegProps 'ProxyServer'
        if ($null -ne $pe -and "$pe" -match '^[0-9]+$' -and ([int]$pe) -ne 0 -and $psVal) {
            $psText = "$psVal" -replace '^\s+|\s+$', ''
            if ($psText) {
                if ($psText -match '(^|;)\s*[A-Za-z][A-Za-z0-9+.-]*=') {
                    $map = @{}
                    foreach ($entry in ($psText -split ';')) {
                        $e = "$entry" -replace '^\s+|\s+$', ''
                        if ($e -match '^([A-Za-z][A-Za-z0-9+.-]*)=(.+)$') {
                            $map[$Matches[1]] = $Matches[2]
                        }
                    }
                    foreach ($k in @('https', 'http')) {
                        if ($map[$k]) {
                            $ep = Parse-ProxyEndpoint -Raw $map[$k] -DefaultPort 80
                            if ($null -ne $ep) { return $ep }
                        }
                    }
                    foreach ($k in ($map.Keys | Sort-Object)) {
                        if ($k -like 'socks*') {
                            $ep = Parse-ProxyEndpoint -Raw $map[$k] -DefaultPort 1080
                            if ($null -ne $ep) { return $ep }
                        }
                    }
                } else {
                    $ep = Parse-ProxyEndpoint -Raw $psText -DefaultPort 80
                    if ($null -ne $ep) { return $ep }
                }
            }
        }
        $pac = Get-Prop $RegProps 'AutoConfigURL'
        if ($pac) {
            $pacText = "$pac" -replace '^\s+|\s+$', ''
            if ($pacText -match '^https?://') {
                return (Parse-ProxyEndpoint -Raw $pacText -DefaultPort 80)
            }
        }
        return $null
    }

    function Test-TcpEndpoint {
        param([string]$TargetHost, [int]$Port, [int]$TimeoutMs = 500)
        if (-not $TargetHost -or $Port -lt 1 -or $Port -gt 65535) { return $false }
        $client = $null
        $waitHandle = $null
        try {
            if ($TargetHost -like '*:*') {
                $client = New-Object System.Net.Sockets.TcpClient([Net.Sockets.AddressFamily]::InterNetworkV6)
            } else {
                $client = New-Object System.Net.Sockets.TcpClient
            }
            $iar = $client.BeginConnect($TargetHost, $Port, $null, $null)
            $waitHandle = $iar.AsyncWaitHandle
            if (-not $waitHandle.WaitOne($TimeoutMs, $false)) { return $false }
            $client.EndConnect($iar)
            return $true
        } catch {
            return $false
        } finally {
            if ($null -ne $waitHandle) { try { $waitHandle.Close() } catch {} }
            if ($null -ne $client) { try { $client.Close() } catch {} }
        }
    }

    function Try-EnableDirectFallback {
        param($ErrRecord, [int]$Attempt, [string]$LangMode)
        if ($null -ne (Get-Prop (Get-Prop $ErrRecord 'Exception') 'Response')) { return $null }
        foreach ($ev in @($env:HTTPS_PROXY, $env:HTTP_PROXY, $env:ALL_PROXY)) {
            if ($ev -and (("$ev" -replace '^\s+|\s+$', '') -ne '')) { return $null }
        }
        if ($LangMode -ne 'FullLanguage' -and $Attempt -lt 2) { return $null }
        $regProps = Get-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings' -ErrorAction SilentlyContinue
        $ep = Resolve-WinInetProxyTarget $regProps
        if ($null -eq $ep) { return $null }
        if ($LangMode -eq 'FullLanguage') {
            if (Test-TcpEndpoint -TargetHost $ep['Host'] -Port $ep['Port'] -TimeoutMs 500) { return $null }
        }
        $res = $null
        if ($PSVersionTable.PSVersion.Major -ge 6) {
            $res = @{ Mode = 'noproxy'; OrigWebProxy = $null; ChangedWebProxy = $false; CurlExe = '' }
        } elseif ($LangMode -eq 'FullLanguage') {
            try {
                $orig = [Net.WebRequest]::DefaultWebProxy
                [Net.WebRequest]::DefaultWebProxy = [Net.GlobalProxySelection]::GetEmptyWebProxy()
                $res = @{ Mode = 'emptyproxy'; OrigWebProxy = $orig; ChangedWebProxy = $true; CurlExe = '' }
            } catch {
                return $null
            }
        } else {
            $sysRoot = if ($env:SystemRoot) { $env:SystemRoot } else { 'C:\Windows' }
            $cPath = Join-Path $sysRoot 'System32\curl.exe'
            if (Test-Path -LiteralPath $cPath) {
                $res = @{ Mode = 'curl'; OrigWebProxy = $null; ChangedWebProxy = $false; CurlExe = $cPath }
            }
        }
        if ($null -ne $res) {
            Write-Host "[Proxy Fallback] Detected unreachable Windows system proxy ($($ep['Display'])); retrying directly..." -ForegroundColor Yellow
        }
        return $res
    }

    function Invoke-CurlDirect {
        param([string]$CurlPath, [string]$Url, [int]$MaxTime, [string]$OutFile = '')
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            if ($OutFile) {
                $out = & $CurlPath -fsSL --noproxy '*' --connect-timeout 15 --max-time $MaxTime -o $OutFile $Url 2>&1
            } else {
                $out = & $CurlPath -fsSL --noproxy '*' --connect-timeout 15 --max-time $MaxTime $Url 2>&1
            }
            $rc = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $prevEap
        }
        if ($rc -ne 0) { throw "curl.exe failed with exit code $rc" }
        return $out
    }

    function Get-ActiveAntivirusNames {
        param([object[]]$Products = $null)
        $names = @()
        try {
            if ($null -eq $Products) {
                $Products = @(Get-CimInstance -Namespace 'root\SecurityCenter2' -ClassName 'AntiVirusProduct' -OperationTimeoutSec 3 -ErrorAction Stop)
            }
            foreach ($av in @($Products)) {
                $st = Get-Prop $av 'productState'
                if ($null -ne $st -and "$st" -match '^[0-9]+$' -and (([int]$st -band 0xF000) -eq 0x1000)) {
                    $dn = Get-Prop $av 'displayName'
                    if ($dn) {
                        $clean = "$dn" -replace '^\s+|\s+$', ''
                        if ($clean -and ($names -notcontains $clean)) {
                            $names += $clean
                        }
                    }
                }
            }
        } catch {}
        return $names
    }

    function Get-FileSha256 {
        param([string]$Path, [string]$LangMode, [string]$CertutilPath = '')
        $firstErr = ''
        try {
            $h = (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash
            if ($h) { return @{ Ok = $true; Hash = $h; Fatal = $false; Err = '' } }
        } catch {
            $firstErr = if ($_.Exception -and $_.Exception.Message) { $_.Exception.Message } else { "$_" }
        }
        $item = Get-Item -LiteralPath $Path -ErrorAction SilentlyContinue
        if ($null -eq $item) {
            return @{ Ok = $false; Hash = ''; Fatal = $false; Err = "File missing before SHA-256 verification: $Path" }
        }
        if ($item.Length -eq 0) {
            return @{ Ok = $true; Hash = 'E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855'; Fatal = $false; Err = '' }
        }
        if ($LangMode -ne 'FullLanguage') {
            $sysRoot = if ($env:SystemRoot) { $env:SystemRoot } else { 'C:\Windows' }
            $certExe = if ($CertutilPath) { $CertutilPath } else { Join-Path $sysRoot 'System32\certutil.exe' }
            if (Test-Path -LiteralPath $certExe) {
                $prevEap = $ErrorActionPreference
                $ErrorActionPreference = 'Continue'
                $lines = @()
                $rc = -1
                try {
                    $lines = & $certExe -hashfile $Path SHA256 2>&1
                    $rc = $LASTEXITCODE
                } catch {} finally {
                    $ErrorActionPreference = $prevEap
                }
                if ($rc -eq 0) {
                    foreach ($ln in @($lines)) {
                        $clean = "$ln" -replace '\s+', ''
                        if ($clean -match '^[0-9a-fA-F]{64}$') {
                            return @{ Ok = $true; Hash = $clean; Fatal = $false; Err = '' }
                        }
                    }
                }
            }
            return @{ Ok = $false; Hash = ''; Fatal = $true; Err = "SHA-256 verification unavailable in $LangMode mode ($firstErr; certutil.exe fallback failed)." }
        }
        return @{ Ok = $false; Hash = ''; Fatal = $false; Err = "SHA-256 computation failed: $firstErr" }
    }

    Write-Host ""
    Write-Host "Starting agent-onboard (AI coding agent onboarding tool)..." -ForegroundColor Cyan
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
    $directMode = 'none'
    $origWebProxy = $null
    $changedWebProxy = $false
    $curlExe = ''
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
                $inNetCall = $false
                try {
                    if ($directMode -eq 'curl') {
                        $inNetCall = $true
                        $rawLines = Invoke-CurlDirect -CurlPath $curlExe -Url $manifestUrl -MaxTime 15
                        $inNetCall = $false
                        $manifest = ($rawLines -join "`n") | ConvertFrom-Json
                    } else {
                        $reqParams = @{ Uri = $manifestUrl; UseBasicParsing = $true; TimeoutSec = 15 }
                        if ($directMode -eq 'noproxy') { $reqParams['NoProxy'] = $true }
                        $inNetCall = $true
                        $manifest = Invoke-RestMethod @reqParams
                        $inNetCall = $false
                        if ($manifest -is [string]) {
                            $manifest = $manifest | ConvertFrom-Json
                        }
                    }
                    if ($manifest -and (Get-Prop $manifest 'artifacts')) {
                        break
                    }
                    throw "Manifest from $manifestUrl is missing artifacts."
                } catch {
                    if ($inNetCall -and $directMode -eq 'none') {
                        $fb = Try-EnableDirectFallback -ErrRecord $_ -Attempt $attempt -LangMode $langMode
                        if ($null -ne $fb) {
                            $directMode = $fb['Mode']
                            if ($fb['ChangedWebProxy']) {
                                $origWebProxy = $fb['OrigWebProxy']
                                $changedWebProxy = $true
                            }
                            $curlExe = $fb['CurlExe']
                            $manifest = $null
                            $attempt--
                            continue
                        }
                    }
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
                $cachedRes = Get-FileSha256 -Path $exePath -LangMode $langMode
                if ($cachedRes['Ok'] -and $cachedRes['Hash'] -and ($cachedRes['Hash'] -eq $expectedSha256)) {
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
            $hashFatal = $false
            $downloadErrors = @()
            for ($uIdx = 0; $uIdx -lt $candidateUrls.Count; $uIdx++) {
                $url = $candidateUrls[$uIdx]
                for ($attempt = 1; $attempt -le 3; $attempt++) {
                    $inNetCall = $false
                    try {
                        if (Test-Path -LiteralPath $tmpPath) {
                            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                        }
                        Push-Location -LiteralPath $destDir
                        try {
                            if ($directMode -eq 'curl') {
                                $inNetCall = $true
                                $null = Invoke-CurlDirect -CurlPath $curlExe -Url $url -MaxTime 300 -OutFile 'agent-onboard.exe.part'
                                $inNetCall = $false
                            } else {
                                $dlParams = @{ Uri = $url; OutFile = 'agent-onboard.exe.part'; UseBasicParsing = $true; TimeoutSec = 300 }
                                if ($directMode -eq 'noproxy') { $dlParams['NoProxy'] = $true }
                                $inNetCall = $true
                                Invoke-WebRequest @dlParams
                                $inNetCall = $false
                            }
                        } finally {
                            Pop-Location
                        }
                        $hashRes = Get-FileSha256 -Path $tmpPath -LangMode $langMode
                        if (-not $hashRes['Ok']) {
                            if ($hashRes['Fatal']) { $hashFatal = $true }
                            throw $hashRes['Err']
                        }
                        $actualHash = $hashRes['Hash']
                        if (-not $actualHash -or ($actualHash -ne $expectedSha256)) {
                            if (Test-Path -LiteralPath $tmpPath) {
                                Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                            }
                            throw "SHA-256 verification failed (expected $expectedSha256, got $actualHash). Removed untrusted file."
                        }
                        $downloaded = $true
                        break
                    } catch {
                        if (Test-Path -LiteralPath $tmpPath) {
                            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
                        }
                        if ($inNetCall -and $directMode -eq 'none') {
                            $fb = Try-EnableDirectFallback -ErrRecord $_ -Attempt $attempt -LangMode $langMode
                            if ($null -ne $fb) {
                                $directMode = $fb['Mode']
                                if ($fb['ChangedWebProxy']) {
                                    $origWebProxy = $fb['OrigWebProxy']
                                    $changedWebProxy = $true
                                }
                                $curlExe = $fb['CurlExe']
                                $attempt--
                                continue
                            }
                        }
                        $errMsg = $_.Exception.Message
                        if (-not $errMsg) { $errMsg = "$_" }
                        $downloadErrors += "${url} (attempt $attempt/3): $errMsg"
                        if ($hashFatal) { break }
                        if ($attempt -lt 3) {
                            Write-Host "Download hiccup, retrying ($($attempt + 1)/3) in 2s..." -ForegroundColor Yellow
                            Start-Sleep -Seconds 2
                        }
                    }
                }
                if ($downloaded -or $hashFatal) { break }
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
        $activeAvs = @(Get-ActiveAntivirusNames)
        if ($activeAvs.Count -gt 0) {
            $avTarget = if ($destDir) { $destDir } else { '%LOCALAPPDATA%\agent-onboard\bin' }
            Write-Host "[Active Antivirus] Detected: $($activeAvs -join ', '). If download or launch was blocked/quarantined, allowlist '$avTarget' in your security software." -ForegroundColor Yellow
        }
        if ($langMode -ne 'FullLanguage') {
            Write-Host "[Restricted Shell] PowerShell is in $langMode mode (caused by __PSLockdownPolicy, WDAC, or AppLocker), which can block scripted downloads or SHA-256 hashing." -ForegroundColor Yellow
            Write-Host "  Fix: If __PSLockdownPolicy is set, unset it and reopen PowerShell; on WDAC/AppLocker-managed PCs, download the standalone .zip directly from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
        }
        Write-Host "If DNS is blocked or intercepted, try Windows built-in curl with DoH (Windows 11 / curl 7.62+):" -ForegroundColor Yellow
        Write-Host "  curl.exe -fsSL --doh-url https://1.1.1.1/dns-query $primaryBase/install.ps1 | Out-String | iex" -ForegroundColor Yellow
        Write-Host "On Windows 10 (curl 7.55.1 lacks --doh-url) or if curl fails, download the .zip/.exe manually from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
    } finally {
        if ($changedWebProxy) {
            try {
                [Net.WebRequest]::DefaultWebProxy = $origWebProxy
            } catch {}
        }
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
        $activeAvs = @(Get-ActiveAntivirusNames)
        if ($activeAvs.Count -gt 0) {
            Write-Host "[Active Antivirus] Detected: $($activeAvs -join ', '). If download or launch was blocked/quarantined, allowlist '$destDir' in your security software." -ForegroundColor Yellow
        }
        Write-Host "Antivirus, Windows Defender, or Smart App Control may have blocked or quarantined the binary." -ForegroundColor Yellow
        Write-Host "Please allowlist '$destDir' or download manually from https://github.com/dingjiai/agent-onboard/releases" -ForegroundColor Yellow
        if ($isFileInvoke) { exit 1 }
        return
    }
    if ($isFileInvoke) { exit $launchExit }
} @args
