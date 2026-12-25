# agent-onboard Windows bootstrap script (detect arch -> download -> verify SHA-256 -> launch)
# Kept strictly 7-bit ASCII (no BOM) so both `irm ... | iex` and `powershell -File`
# work reliably on all Windows 10/11 locales and PowerShell 5.1/7+.
$isFileInvoke = (Test-Path Variable:PSCommandPath) -and ($null -ne $PSCommandPath -and $PSCommandPath -ne '') -and ($null -ne $MyInvocation.MyCommand.Path -and $MyInvocation.MyCommand.Path -eq $PSCommandPath)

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
                Move-Item -LiteralPath $Src -Destination $Dst -Force -ErrorAction Stop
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

    function Test-LoopbackHttpUrl {
        param([string]$Url)
        if (-not $Url -or ($Url -match '[\s\x00-\x1f\x7f]')) { return $false }
        if ($Url -notmatch '^http://(127\.0\.0\.1|localhost|\[::1\])(?::([0-9]{1,5}))?(/|$)') {
            return $false
        }
        if ($Matches[2]) {
            $p = [int]$Matches[2]
            if ($p -lt 1 -or $p -gt 65535) { return $false }
        }
        return $true
    }

    function Test-SafeHttpsUrl {
        param([string]$Url)
        if (-not $Url -or ($Url -match '[\s\x00-\x1f\x7f]')) { return $false }
        if ($Url -notmatch '^https://([^/?#\\]+)(?:[/?#]|$)') { return $false }
        $auth = $Matches[1]
        if (-not $auth -or ($auth -match '[@\\]') -or ($auth -match ':$')) { return $false }
        if ($auth -match '^\[([^\]]+)\](?::([1-9][0-9]{0,4}))?$') {
            if ($Matches[2] -and ([int]$Matches[2] -gt 65535)) { return $false }
            return ($Matches[1] -match '^[0-9A-Fa-f:.]+$')
        }
        if ($auth -match '^[^:\[\]\s]+(?::([1-9][0-9]{0,4}))?$') {
            if ($Matches[1] -and ([int]$Matches[1] -gt 65535)) { return $false }
            return $true
        }
        return $false
    }

    function Invoke-WebRequestSafe {
        param(
            [Parameter(Mandatory = $true)][string]$Uri,
            [Parameter(Mandatory = $true)][int]$TimeoutSec,
            [Parameter(Mandatory = $true)][bool]$AllowLocalHttp,
            [string]$OutFile = '',
            [switch]$NoProxy
        )
        $maxHops = 10
        $initialHttps = ($Uri -match '^https://')
        $curUrl = $Uri
        for ($hop = 0; $hop -le $maxHops; $hop++) {
            if ($initialHttps) {
                if (-not (Test-SafeHttpsUrl $curUrl)) {
                    throw "Blocked insecure HTTPS->HTTP redirect downgrade ($Uri -> $curUrl)."
                }
            } elseif (-not (Test-SafeHttpsUrl $curUrl) -and -not ($AllowLocalHttp -and (Test-LoopbackHttpUrl $curUrl))) {
                throw "Blocked insecure redirect target ($Uri -> $curUrl)."
            }

            $reqParams = @{
                Uri                = $curUrl
                TimeoutSec         = $TimeoutSec
                MaximumRedirection = 0
                ErrorAction        = 'SilentlyContinue'
                ErrorVariable      = 'iwrErr'
            }
            if ($PSVersionTable.PSVersion.Major -lt 6) { $reqParams['UseBasicParsing'] = $true }
            if ($NoProxy) { $reqParams['NoProxy'] = $true }
            if ($OutFile) {
                $reqParams['OutFile'] = $OutFile
                $reqParams['PassThru'] = $true
            }

            $iwrErr = $null
            $resp = $null
            $caughtErr = $null
            try {
                $resp = Invoke-WebRequest @reqParams
            } catch {
                $caughtErr = $_
            }

            $statusCode = 0
            $headersObj = $null
            if ($null -ne $resp) {
                $scRaw = Get-Prop $resp 'StatusCode'
                if ($null -ne $scRaw) { try { $statusCode = [int]$scRaw } catch { $statusCode = 0 } }
                $headersObj = Get-Prop $resp 'Headers'
            } else {
                $errRecord = if ($null -ne $caughtErr) { $caughtErr } elseif ($iwrErr -and $iwrErr.Count -gt 0) { $iwrErr[0] } else { $null }
                if ($null -ne $errRecord) {
                    $er = Get-Prop (Get-Prop $errRecord 'Exception') 'Response'
                    if ($null -ne $er) {
                        $scRaw = Get-Prop $er 'StatusCode'
                        if ($null -ne $scRaw) { try { $statusCode = [int]$scRaw } catch { $statusCode = 0 } }
                        $headersObj = Get-Prop $er 'Headers'
                    } else {
                        throw $errRecord
                    }
                }
            }

            if ($statusCode -in @(301, 302, 303, 307, 308)) {
                if ($OutFile -and (Test-Path -LiteralPath $OutFile)) {
                    Remove-Item -LiteralPath $OutFile -Force -ErrorAction SilentlyContinue
                }
                if ($hop -ge $maxHops) {
                    throw "Too many redirects (exceeded $maxHops hops) for $Uri."
                }
                $rawLoc = $null
                if ($null -ne $headersObj) {
                    try { $rawLoc = $headersObj['Location'] } catch { $rawLoc = $null }
                    if (-not $rawLoc) {
                        $locProp = Get-Prop $headersObj 'Location'
                        if ($null -ne $locProp) { $rawLoc = $locProp }
                    }
                }
                if ($rawLoc -is [array]) {
                    $rawLoc = if ($rawLoc.Count -gt 0) { $rawLoc[0] } else { $null }
                }
                $locStr = (Get-UriText $rawLoc) -replace '^\s+|\s+$', ''
                if (-not $locStr -or ($locStr -match '[\s\x00-\x1f\x7f]')) {
                    throw "Invalid redirect Location header from $curUrl."
                }
                $nextUrl = ''
                if ($locStr -match '^[A-Za-z][A-Za-z0-9+.-]*:') {
                    $nextUrl = $locStr
                } elseif ($curUrl -match '^(https?)://([^/?#]+)(.*)$') {
                    $bScheme = $Matches[1]
                    $bAuth = $Matches[2]
                    $bRest = $Matches[3]
                    $bOrigin = "${bScheme}://${bAuth}"
                    if ($locStr -match '^//') {
                        $nextUrl = "${bScheme}:$locStr"
                    } elseif ($locStr -match '^/') {
                        $nextUrl = "$bOrigin$locStr"
                    } elseif ($locStr -match '^\?') {
                        $bPath = $bRest -replace '[?#].*$', ''
                        if (-not $bPath) { $bPath = '/' }
                        $nextUrl = "$bOrigin$bPath$locStr"
                    } else {
                        $bPath = $bRest -replace '[?#].*$', ''
                        if (-not $bPath) { $bPath = '/' }
                        $bDir = if ($bPath -match '^(.*/)') { $Matches[1] } else { '/' }
                        $lPath = $locStr -replace '[?#].*$', ''
                        $lTail = $locStr.Substring($lPath.Length)
                        $normSegs = @()
                        foreach ($seg in @("$bDir$lPath" -split '/')) {
                            if ($seg -eq '' -or $seg -eq '.') { continue }
                            if ($seg -eq '..') {
                                if ($normSegs.Count -le 1) { $normSegs = @() } else { $normSegs = @($normSegs[0..($normSegs.Count - 2)]) }
                            } else {
                                $normSegs += $seg
                            }
                        }
                        $joined = '/' + ($normSegs -join '/')
                        if ($lPath.EndsWith('/') -and -not $joined.EndsWith('/')) { $joined += '/' }
                        $nextUrl = "$bOrigin$joined$lTail"
                    }
                }
                if (-not $nextUrl) {
                    throw "Invalid redirect Location '$locStr' from $curUrl."
                }
                $curUrl = $nextUrl
                continue
            }

            if ($null -ne $caughtErr) { throw $caughtErr }
            if ($null -eq $resp) {
                if ($iwrErr -and $iwrErr.Count -gt 0) { throw $iwrErr[0] }
                throw "Empty HTTP response from $curUrl."
            }
            return $resp
        }
    }

    function Get-UriText {
        param($Value)
        if ($null -eq $Value) { return '' }
        $orig = Get-Prop $Value 'OriginalString'
        if ($null -ne $orig -and "$orig") { return "$orig" }
        return "$Value"
    }

    function Assert-SafeResponseUri {
        param([string]$RequestedUrl, $WebResponse, [bool]$AllowLocalHttp)
        $finalUri = ''
        if ($null -ne $WebResponse) {
            $br = Get-Prop $WebResponse 'BaseResponse'
            if ($null -ne $br) {
                $ru = Get-Prop $br 'ResponseUri'
                if ($null -ne $ru) {
                    $finalUri = Get-UriText $ru
                } else {
                    $rm = Get-Prop $br 'RequestMessage'
                    if ($null -ne $rm) {
                        $rmUri = Get-Prop $rm 'RequestUri'
                        if ($null -ne $rmUri) { $finalUri = Get-UriText $rmUri }
                    }
                }
            }
        }
        if (-not $finalUri) { return }
        if ($RequestedUrl -match '^https://') {
            if ($finalUri -notmatch '^https://' -or $finalUri -match '^https://[^/?#]*[@\\]') {
                throw "Blocked insecure HTTPS->HTTP redirect downgrade ($RequestedUrl -> $finalUri)."
            }
            return
        }
        if ($finalUri -match '^https://' -and $finalUri -notmatch '^https://[^/?#]*[@\\]') { return }
        if ($AllowLocalHttp -and (Test-LoopbackHttpUrl $finalUri)) { return }
        throw "Blocked insecure redirect target ($RequestedUrl -> $finalUri)."
    }

    function Compare-AsciiOrdinal {
        param([string]$Left, [string]$Right)
        $lenL = if ($null -ne $Left) { $Left.Length } else { 0 }
        $lenR = if ($null -ne $Right) { $Right.Length } else { 0 }
        $min = if ($lenL -lt $lenR) { $lenL } else { $lenR }
        for ($i = 0; $i -lt $min; $i++) {
            $cL = [int][char]$Left[$i]
            $cR = [int][char]$Right[$i]
            if ($cL -lt $cR) { return -1 }
            if ($cL -gt $cR) { return 1 }
        }
        if ($lenL -lt $lenR) { return -1 }
        if ($lenL -gt $lenR) { return 1 }
        return 0
    }

    function Parse-SemVer2 {
        param([string]$Raw)
        if (-not $Raw) { return $null }
        $s = "$Raw" -replace '^\s+|\s+$', ''
        if (-not $s -or ($s -match '[\r\n]')) { return $null }
        if ($s -cnotmatch '^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?$') {
            return $null
        }
        $majStr = "$($Matches[1])"
        $minStr = "$($Matches[2])"
        $patStr = "$($Matches[3])"
        $pre = if ($Matches[4]) { "$($Matches[4])" } else { '' }
        $bld = if ($Matches[5]) { "$($Matches[5])" } else { '' }

        $preParts = @()
        if ($pre) {
            $preParts = @($pre -split '\.')
            foreach ($id in $preParts) {
                if (-not $id) { return $null }
                if ($id -cnotmatch '^[0-9A-Za-z-]+$') { return $null }
                if ($id -cmatch '^[0-9]+$' -and $id.Length -gt 1 -and $id -cmatch '^0') {
                    return $null
                }
            }
        }
        if ($bld) {
            $bldParts = @($bld -split '\.')
            foreach ($bid in $bldParts) {
                if (-not $bid) { return $null }
                if ($bid -cnotmatch '^[0-9A-Za-z-]+$') { return $null }
            }
        }
        return @{
            Major    = $majStr
            Minor    = $minStr
            Patch    = $patStr
            Pre      = $pre
            PreParts = $preParts
        }
    }

    function Compare-NumericToken {
        param([string]$A, [string]$B)
        if ($A.Length -lt $B.Length) { return -1 }
        if ($A.Length -gt $B.Length) { return 1 }
        return (Compare-AsciiOrdinal -Left $A -Right $B)
    }

    function Compare-SemVer2 {
        param([string]$A, [string]$B)
        $pa = Parse-SemVer2 $A
        $pb = Parse-SemVer2 $B
        if ($null -eq $pa -or $null -eq $pb) { return $null }

        foreach ($seg in @('Major', 'Minor', 'Patch')) {
            $c = Compare-NumericToken -A $pa[$seg] -B $pb[$seg]
            if ($c -ne 0) { return $c }
        }

        if ($pa['Pre'] -ceq $pb['Pre']) { return 0 }
        if (-not $pa['Pre']) { return 1 }
        if (-not $pb['Pre']) { return -1 }

        $sa = @($pa['PreParts'])
        $sb = @($pb['PreParts'])
        $minCount = if ($sa.Count -lt $sb.Count) { $sa.Count } else { $sb.Count }
        for ($i = 0; $i -lt $minCount; $i++) {
            $ia = $sa[$i]
            $ib = $sb[$i]
            if ($ia -ceq $ib) { continue }
            $numA = ($ia -cmatch '^[0-9]+$')
            $numB = ($ib -cmatch '^[0-9]+$')
            if ($numA -and $numB) {
                return (Compare-NumericToken -A $ia -B $ib)
            }
            if ($numA) { return -1 }
            if ($numB) { return 1 }
            return (Compare-AsciiOrdinal -Left $ia -Right $ib)
        }
        if ($sa.Count -lt $sb.Count) { return -1 }
        if ($sa.Count -gt $sb.Count) { return 1 }
        return 0
    }

    function Get-InstalledBinaryVersion {
        param([string]$ExePath)
        if (-not $ExePath -or -not (Test-Path -LiteralPath $ExePath)) { return '' }
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        $outLines = @()
        $rc = -1
        try {
            if ($PSVersionTable.PSVersion.Major -ge 7) {
                $PSNativeCommandUseErrorActionPreference = $false
            }
            $outLines = & $ExePath --version 2>&1
            if (Test-Path Variable:LASTEXITCODE) {
                $rc = $LASTEXITCODE
            }
        } catch {
            $rc = -1
        } finally {
            $ErrorActionPreference = $prevEap
        }
        if ($rc -ne 0) { return '' }
        foreach ($ln in @($outLines)) {
            $text = "$ln" -replace '^\s+|\s+$', ''
            if ($text -match '^agent-onboard\s+([^\s\(]+)') {
                return "$($Matches[1])"
            }
        }
        return ''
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
                $client = [System.Net.Sockets.TcpClient]::new([Net.Sockets.AddressFamily]::InterNetworkV6)
            } else {
                $client = [System.Net.Sockets.TcpClient]::new()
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
        param($ErrRecord, [int]$Attempt, [string]$LangMode, $RegProps = $null)
        if ($null -ne (Get-Prop (Get-Prop $ErrRecord 'Exception') 'Response')) { return $null }
        foreach ($ev in @($env:HTTPS_PROXY, $env:HTTP_PROXY, $env:ALL_PROXY)) {
            if ($ev -and (("$ev" -replace '^\s+|\s+$', '') -ne '')) { return $null }
        }
        if ($LangMode -ne 'FullLanguage' -and $Attempt -lt 2) { return $null }
        if ($null -eq $RegProps) {
            $RegProps = Get-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings' -ErrorAction SilentlyContinue
        }
        $ep = Resolve-WinInetProxyTarget $RegProps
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
        $curlArgs = @('-g', '-fsSL', '--noproxy', '*', '--connect-timeout', '15', '--max-time', "$MaxTime")
        if ($Url -match '^https://') {
            $curlArgs += @('--proto', '=https', '--proto-redir', '=https')
        } else {
            $curlArgs += @('--proto', '=http,https', '--proto-redir', '=https')
        }
        if ($OutFile) {
            $curlArgs += @('-o', $OutFile)
        }
        $curlArgs += @('--', $Url)
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            $out = & $CurlPath @curlArgs 2>&1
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
            $h = (Get-FileHash -LiteralPath $Path -Algorithm SHA256 -ErrorAction Stop).Hash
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

    function Get-AllowedCandidateUrls {
        param(
            [Parameter(Mandatory = $true)]$Artifact,
            [Parameter(Mandatory = $true)][bool]$AllowLocalHttp
        )
        $rawUrls = @()
        $artUrls = Get-Prop $Artifact 'urls'
        if ($artUrls) {
            foreach ($u in @($artUrls)) {
                if ($u) {
                    $cleanU = "$u" -replace '^\s+|\s+$', ''
                    if ($cleanU -and ($rawUrls -notcontains $cleanU)) { $rawUrls += $cleanU }
                }
            }
        }
        $artUrl = Get-Prop $Artifact 'url'
        if ($artUrl) {
            $cleanUrl = "$artUrl" -replace '^\s+|\s+$', ''
            if ($cleanUrl -and ($rawUrls -notcontains $cleanUrl)) { $rawUrls += $cleanUrl }
        }
        $allowed = @()
        $rejected = @()
        foreach ($u in $rawUrls) {
            $isHttps = (Test-SafeHttpsUrl $u)
            $isAllowedLocal = ($AllowLocalHttp -and (Test-LoopbackHttpUrl $u))
            if ($isHttps -or $isAllowedLocal) { $allowed += $u } else { $rejected += $u }
        }
        return @{ Allowed = $allowed; Rejected = $rejected }
    }

    function Invoke-MirrorFetchWithRetry {
        param(
            [Parameter(Mandatory = $true)][string[]]$Urls,
            [Parameter(Mandatory = $true)][int]$TimeoutSec,
            [Parameter(Mandatory = $true)][bool]$AllowLocalHttp,
            [Parameter(Mandatory = $true)][string]$LangMode,
            [Parameter(Mandatory = $true)][hashtable]$NetState,
            [string]$OutDir = '',
            [string]$OutFileName = '',
            [string]$Label = 'Download',
            [scriptblock]$Validate = $null
        )
        $errors = @()
        $outFullPath = if ($OutDir -and $OutFileName) { Join-Path $OutDir $OutFileName } else { '' }
        for ($uIdx = 0; $uIdx -lt $Urls.Count; $uIdx++) {
            $url = $Urls[$uIdx]
            $fatal = $false
            for ($attempt = 1; $attempt -le 3; $attempt++) {
                $inNetCall = $false
                try {
                    $payload = $null
                    if ($outFullPath) {
                        if (Test-Path -LiteralPath $outFullPath) {
                            Remove-Item -LiteralPath $outFullPath -Force -ErrorAction SilentlyContinue
                        }
                        Push-Location -LiteralPath $OutDir
                        $dlResp = $null
                        try {
                            if ($NetState['DirectMode'] -eq 'curl') {
                                $inNetCall = $true
                                $null = Invoke-CurlDirect -CurlPath $NetState['CurlExe'] -Url $url -MaxTime $TimeoutSec -OutFile $OutFileName
                                $inNetCall = $false
                            } else {
                                $noProxyFlag = ($NetState['DirectMode'] -eq 'noproxy')
                                $inNetCall = $true
                                $dlResp = Invoke-WebRequestSafe -Uri $url -TimeoutSec $TimeoutSec -AllowLocalHttp $AllowLocalHttp -OutFile $OutFileName -NoProxy:$noProxyFlag
                                $inNetCall = $false
                            }
                        } finally {
                            Pop-Location
                        }
                        if ($NetState['DirectMode'] -ne 'curl') {
                            Assert-SafeResponseUri -RequestedUrl $url -WebResponse $dlResp -AllowLocalHttp $AllowLocalHttp
                        }
                        $payload = $outFullPath
                    } else {
                        if ($NetState['DirectMode'] -eq 'curl') {
                            $inNetCall = $true
                            $rawLines = Invoke-CurlDirect -CurlPath $NetState['CurlExe'] -Url $url -MaxTime $TimeoutSec
                            $inNetCall = $false
                            $payload = ($rawLines -join "`n")
                        } else {
                            $noProxyFlag = ($NetState['DirectMode'] -eq 'noproxy')
                            $inNetCall = $true
                            $resp = Invoke-WebRequestSafe -Uri $url -TimeoutSec $TimeoutSec -AllowLocalHttp $AllowLocalHttp -NoProxy:$noProxyFlag
                            $inNetCall = $false
                            Assert-SafeResponseUri -RequestedUrl $url -WebResponse $resp -AllowLocalHttp $AllowLocalHttp
                            $rawContent = $resp.Content
                            $text = ''
                            if ($rawContent -is [byte[]] -or ($rawContent -is [array] -and $rawContent.Count -gt 0 -and $rawContent[0] -is [byte])) {
                                $byteArr = [byte[]]$rawContent
                                $startIdx = 0
                                if ($byteArr.Length -ge 3 -and $byteArr[0] -eq 0xEF -and $byteArr[1] -eq 0xBB -and $byteArr[2] -eq 0xBF) {
                                    $startIdx = 3
                                }
                                if ($startIdx -lt $byteArr.Length) {
                                    $slice = if ($startIdx -eq 0) { $byteArr } else { [byte[]]($byteArr[$startIdx..($byteArr.Length - 1)]) }
                                    if ($LangMode -eq 'FullLanguage') {
                                        $text = [System.Text.Encoding]::UTF8.GetString($slice)
                                    } else {
                                        $tmpDir = if ($env:TEMP) { $env:TEMP } elseif ($env:TMP) { $env:TMP } else { '.' }
                                        $tmpDecode = Join-Path $tmpDir ("ao-utf8-$PID-" + (Get-Random) + '.tmp')
                                        try {
                                            if ($PSVersionTable.PSVersion.Major -ge 6) {
                                                Set-Content -LiteralPath $tmpDecode -Value $slice -AsByteStream -Force
                                            } else {
                                                Set-Content -LiteralPath $tmpDecode -Value $slice -Encoding Byte -Force
                                            }
                                            $text = Get-Content -LiteralPath $tmpDecode -Encoding UTF8 -Raw
                                            if ($null -eq $text) { $text = '' }
                                        } finally {
                                            if (Test-Path -LiteralPath $tmpDecode) {
                                                Remove-Item -LiteralPath $tmpDecode -Force -ErrorAction SilentlyContinue
                                            }
                                        }
                                    }
                                }
                            } else {
                                $text = "$rawContent"
                                $bomChar = [string][char]0xFEFF
                                if ($text -like "$bomChar*") {
                                    $text = $text -replace "^$bomChar", ''
                                }
                            }
                            $payload = $text
                        }
                    }

                    if ($null -ne $Validate) {
                        $valRes = & $Validate $payload $url
                        if ($valRes -is [hashtable] -and $valRes.ContainsKey('Fatal') -and $valRes['Fatal']) {
                            $fatal = $true
                            throw $valRes['Err']
                        }
                        return @{ Ok = $true; Value = $valRes; Errors = $errors }
                    }
                    return @{ Ok = $true; Value = $payload; Errors = $errors }
                } catch {
                    if ($outFullPath -and (Test-Path -LiteralPath $outFullPath)) {
                        Remove-Item -LiteralPath $outFullPath -Force -ErrorAction SilentlyContinue
                    }
                    if ($inNetCall -and $NetState['DirectMode'] -eq 'none' -and ("$($_.Exception.Message)" -notmatch '^(Blocked insecure |Too many redirects |Invalid redirect )')) {
                        $fb = Try-EnableDirectFallback -ErrRecord $_ -Attempt $attempt -LangMode $LangMode
                        if ($null -ne $fb) {
                            $NetState['DirectMode'] = $fb['Mode']
                            if ($fb['ChangedWebProxy']) {
                                $NetState['OrigWebProxy'] = $fb['OrigWebProxy']
                                $NetState['ChangedWebProxy'] = $true
                            }
                            $NetState['CurlExe'] = $fb['CurlExe']
                            $attempt--
                            continue
                        }
                    }
                    $errMsg = $_.Exception.Message
                    if (-not $errMsg) { $errMsg = "$_" }
                    $errors += "${url} (attempt $attempt/3): $errMsg"
                    if ($fatal) { break }
                    if ($attempt -lt 3) {
                        Write-Host "$Label hiccup ($url), retrying ($($attempt + 1)/3) in 2s..." -ForegroundColor Yellow
                        Start-Sleep -Seconds 2
                    }
                }
            }
            if ($fatal) { break }
            if ($uIdx -lt ($Urls.Count - 1)) {
                Write-Host "Source unavailable ($url), trying next mirror..." -ForegroundColor Yellow
            }
        }
        return @{ Ok = $false; Value = $null; Errors = $errors }
    }

    $forceBootstrap = $false
    if ($env:AGENT_ONBOARD_FORCE) {
        $rawForceEnv = "$($env:AGENT_ONBOARD_FORCE)" -replace '^\s+|\s+$', ''
        if ($rawForceEnv -match '^(1|true|yes)$') {
            $forceBootstrap = $true
        }
    }
    $forwardArgs = @()
    foreach ($a in @($args)) {
        $aStr = "$a"
        if ($aStr -cmatch '^-[Ff][Oo][Rr][Cc][Ee](:(\$?[Tt][Rr][Uu][Ee]|1))?$') {
            $forceBootstrap = $true
        } elseif ($aStr -cmatch '^-[Ff][Oo][Rr][Cc][Ee]:(\$?[Ff][Aa][Ll][Ss][Ee]|0)$') {
            $forceBootstrap = $false
        } else {
            $forwardArgs += $a
        }
    }

    Write-Host ""
    Write-Host "Starting agent-onboard (AI coding agent onboarding tool)..." -ForegroundColor Cyan
    Write-Host "No admin rights, no system changes, no VPN required." -ForegroundColor Gray

    $rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $rawArch = "$rawArch" -replace '^\s+|\s+$', ''
    $rtArch = ''
    try {
        $rtArch = "$([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture)" -replace '^\s+|\s+$', ''
    } catch {
        $rtArch = ''
    }
    $arch = $null
    if ($rawArch -ieq 'ARM64' -or $rtArch -ieq 'Arm64') {
        $arch = 'arm64'
    } elseif ($rawArch -ieq 'AMD64' -or $rtArch -ieq 'X64') {
        $arch = 'amd64'
    } else {
        $detectedArch = if ($rawArch) { $rawArch } elseif ($rtArch) { $rtArch } else { 'unknown' }
        Write-Host "`n[Unsupported Arch] Detected '$detectedArch'. Only 64-bit Windows (amd64 / arm64) is supported." -ForegroundColor Red
        if ($isFileInvoke) { exit 1 }
        return
    }

    $repo = 'dingjiai/agent-onboard'
    $primaryBase = 'https://get.dingjiai.com'
    $customMirror = ''
    if ($env:AGENT_ONBOARD_MIRROR) {
        $customMirror = ("$($env:AGENT_ONBOARD_MIRROR)" -replace '^\s+|\s+$', '') -replace '/+$', ''
    }
    $allowLocalHttp = $false
    $manifestBases = @()

    $langMode = "$($ExecutionContext.SessionState.LanguageMode)"
    $origSecProto = $null
    $changedSecProto = $false
    $origProgressPref = $global:ProgressPreference
    $global:ProgressPreference = 'SilentlyContinue'
    $netState = @{
        DirectMode      = 'none'
        OrigWebProxy    = $null
        ChangedWebProxy = $false
        CurlExe         = ''
    }
    $exePath = $null
    $tmpPath = $null
    $zipTmpPath = $null
    $destDir = $null
    $failed = $false

    try {
        if ($customMirror) {
            if (Test-SafeHttpsUrl $customMirror) {
                $manifestBases = @($customMirror)
            } elseif (Test-LoopbackHttpUrl $customMirror) {
                $manifestBases = @($customMirror)
                $allowLocalHttp = $true
            } else {
                throw "Rejected insecure AGENT_ONBOARD_MIRROR '$customMirror': must use https:// (http:// is allowed only for loopback 127.0.0.1, localhost, or [::1])."
            }
        } else {
            if ($primaryBase -notmatch '^https://') {
                throw "Rejected insecure primary mirror '$primaryBase': must use https://."
            }
            $manifestBases = @($primaryBase)
            $ghFallback = "https://github.com/$repo/releases/latest/download"
            if ($manifestBases -notcontains $ghFallback) {
                $manifestBases += $ghFallback
            }
        }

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

        $customHome = ''
        if ($env:AGENT_ONBOARD_HOME) {
            $customHome = "$($env:AGENT_ONBOARD_HOME)" -replace '^\s+|\s+$', ''
        }
        $appHome = ''
        if ($customHome) {
            $appHome = $customHome
        } else {
            $localAppData = $env:LOCALAPPDATA
            if (-not $localAppData -and $env:USERPROFILE) {
                $localAppData = Join-Path $env:USERPROFILE 'AppData\Local'
            }
            if (-not $localAppData) {
                throw 'Neither AGENT_ONBOARD_HOME, LOCALAPPDATA, nor USERPROFILE environment variable is set.'
            }
            $appHome = Join-Path $localAppData 'agent-onboard'
        }

        $manifestUrls = @($manifestBases | ForEach-Object { "$_/manifest.json" })
        $manifestRes = Invoke-MirrorFetchWithRetry -Urls $manifestUrls -TimeoutSec 15 -AllowLocalHttp $allowLocalHttp -LangMode $langMode -NetState $netState -Label 'Manifest fetch' -Validate {
            param($rawText, $reqUrl)
            $parsed = $rawText | ConvertFrom-Json
            if (-not $parsed -or -not (Get-Prop $parsed 'artifacts')) {
                throw "Manifest from $reqUrl is missing artifacts."
            }
            return $parsed
        }
        if (-not $manifestRes['Ok'] -or -not $manifestRes['Value']) {
            throw "Failed to fetch manifest.json from all mirrors: $($manifestRes['Errors'] -join '; ')"
        }
        $manifest = $manifestRes['Value']

        $manifestVersion = Get-Prop $manifest 'version'
        $manifestVerStr = if ($null -ne $manifestVersion) { "$manifestVersion" -replace '^\s+|\s+$', '' } else { '' }
        $parsedRemoteVer = Parse-SemVer2 $manifestVerStr
        if (-not $forceBootstrap -and $null -eq $parsedRemoteVer) {
            throw "Refusing invalid or non-SemVer 2.0.0 manifest version '$manifestVerStr'. Pass -Force to override."
        }
        if (-not $forceBootstrap -and $null -ne $parsedRemoteVer -and $parsedRemoteVer['Pre'] -ne '') {
            throw "Refusing prerelease manifest version '$manifestVerStr' on stable-only channel. Pass -Force to override."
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
        if ($expectedSha256 -notmatch '^[0-9a-fA-F]{64}$') {
            throw "Invalid SHA-256 digest '$expectedSha256' for windows/$arch in manifest (expected 64 hex characters)."
        }

        $exeUrlInfo = Get-AllowedCandidateUrls -Artifact $art -AllowLocalHttp $allowLocalHttp
        $candidateUrls = $exeUrlInfo['Allowed']
        $rejectedUrls = $exeUrlInfo['Rejected']
        if ($candidateUrls.Count -eq 0) {
            if ($rejectedUrls.Count -gt 0) {
                throw "Rejected insecure artifact URL(s) for windows/${arch}: $($rejectedUrls -join ', ')"
            }
            throw "No download URL found for windows/$arch in manifest."
        }

        $zipUrls = @()
        $expectedZipSha256 = ''
        $zipArt = Get-Prop $art 'zip'
        if ($zipArt) {
            $rawZipSha = Get-Prop $zipArt 'sha256'
            if ($rawZipSha) {
                $cleanZipSha = "$rawZipSha" -replace '\s+', ''
                if ($cleanZipSha -match '^[0-9a-fA-F]{64}$') {
                    $zipUrlInfo = Get-AllowedCandidateUrls -Artifact $zipArt -AllowLocalHttp $allowLocalHttp
                    if ($zipUrlInfo['Allowed'].Count -gt 0) {
                        $zipUrls = $zipUrlInfo['Allowed']
                        $expectedZipSha256 = $cleanZipSha
                    }
                }
            }
        }

        $destDir = Join-Path $appHome 'bin'
        New-Item -ItemType Directory -Force -Path $destDir | Out-Null
        $tmpTag = "$PID-$(Get-Random -Minimum 10000 -Maximum 99999)"
        $exePartName = "agent-onboard.$tmpTag.exe.part"
        $zipPartName = "agent-onboard.$tmpTag.part.zip"
        $exePath = Join-Path $destDir 'agent-onboard.exe'
        $tmpPath = Join-Path $destDir $exePartName
        $zipTmpPath = Join-Path $destDir $zipPartName
        $oldPath = "$exePath.old"

        $needDownload = $true
        if (Test-Path -LiteralPath $exePath) {
            if (-not $forceBootstrap) {
                $installedVerStr = Get-InstalledBinaryVersion -ExePath $exePath
                if ($installedVerStr) {
                    $isLocalDev = ($installedVerStr -ceq 'dev') -or ($installedVerStr -cmatch '-dev$')
                    if (-not $isLocalDev) {
                        if ($null -eq (Parse-SemVer2 $installedVerStr)) {
                            throw "Installed agent-onboard reported unrecognized version '$installedVerStr'; refusing overwrite without -Force."
                        }
                        $verCmp = Compare-SemVer2 -A $manifestVerStr -B $installedVerStr
                        if ($null -eq $verCmp -or $verCmp -lt 0) {
                            throw "Refusing to downgrade installed agent-onboard ($installedVerStr) to older manifest version '$manifestVerStr'. Pass -Force to override."
                        }
                    }
                }
            }

            try {
                $cachedRes = Get-FileSha256 -Path $exePath -LangMode $langMode
                if ($cachedRes['Ok'] -and $cachedRes['Hash'] -and ($cachedRes['Hash'] -eq $expectedSha256)) {
                    Write-Host "Using cached agent-onboard $manifestVerStr (windows/$arch)."
                    $needDownload = $false
                }
            } catch {
                $needDownload = $true
            }
        }

        if ($needDownload) {
            Write-Host "Downloading agent-onboard $manifestVerStr (windows/$arch)..."
            $downloaded = $false
            $downloadErrors = @()

            if ($zipUrls.Count -gt 0 -and $expectedZipSha256 -and $langMode -eq 'FullLanguage') {
                $zipRes = Invoke-MirrorFetchWithRetry -Urls $zipUrls -TimeoutSec 300 -AllowLocalHttp $allowLocalHttp -LangMode $langMode -NetState $netState -OutDir $destDir -OutFileName $zipPartName -Label 'ZIP download' -Validate {
                    param($dlPath, $reqUrl)
                    $hashRes = Get-FileSha256 -Path $dlPath -LangMode $langMode
                    if (-not $hashRes['Ok']) {
                        if ($hashRes['Fatal']) { return @{ Fatal = $true; Err = $hashRes['Err'] } }
                        throw $hashRes['Err']
                    }
                    if (-not $hashRes['Hash'] -or ($hashRes['Hash'] -ne $expectedZipSha256)) {
                        throw "SHA-256 verification failed for archive (expected $expectedZipSha256, got $($hashRes['Hash'])). Removed untrusted file."
                    }
                    $zipObj = $null
                    $inStream = $null
                    $outStream = $null
                    try {
                        Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop
                        $zipObj = [System.IO.Compression.ZipFile]::OpenRead($dlPath)
                        $maxEntries = 256
                        $maxTotalBytes = 268435456L
                        if ($zipObj.Entries.Count -gt $maxEntries) {
                            return @{ Fatal = $true; Err = "Archive rejected: too many entries ($($zipObj.Entries.Count))." }
                        }
                        [int64]$declaredTotal = 0
                        $exeEntry = $null
                        foreach ($entry in $zipObj.Entries) {
                            $fn = "$($entry.FullName)"
                            if (-not $fn -or ($fn -match '[\x00]') -or ($fn -match '^[A-Za-z]:') -or ($fn -match '^[/\\]')) {
                                return @{ Fatal = $true; Err = "Archive rejected: unsafe entry path '$fn'." }
                            }
                            $normFn = $fn -replace '\\', '/'
                            if (($normFn -split '/') -contains '..') {
                                return @{ Fatal = $true; Err = "Archive rejected: path traversal entry '$fn'." }
                            }
                            $extAttr = Get-Prop $entry 'ExternalAttributes'
                            if ($null -ne $extAttr -and ((([int]$extAttr) -shr 16) -band 0xF000) -eq 0xA000) {
                                return @{ Fatal = $true; Err = "Archive rejected: symlink entry '$fn'." }
                            }
                            $declaredTotal += [int64]$entry.Length
                            if ($declaredTotal -gt $maxTotalBytes) {
                                return @{ Fatal = $true; Err = 'Archive rejected: uncompressed size exceeds 256 MiB limit.' }
                            }
                            $leaf = ($normFn -split '/')[-1]
                            if (-not $exeEntry -and -not $normFn.EndsWith('/') -and $leaf -ieq 'agent-onboard.exe') {
                                $exeEntry = $entry
                            }
                        }
                        if (-not $exeEntry) {
                            return @{ Fatal = $true; Err = 'Archive did not contain agent-onboard.exe.' }
                        }
                        $inStream = $exeEntry.Open()
                        $outStream = [System.IO.File]::Open($tmpPath, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
                        $buf = New-Object byte[] 65536
                        [int64]$written = 0
                        while (($n = $inStream.Read($buf, 0, $buf.Length)) -gt 0) {
                            $written += $n
                            if ($written -gt $maxTotalBytes) {
                                return @{ Fatal = $true; Err = 'Archive rejected: extracted binary exceeds 256 MiB limit.' }
                            }
                            $outStream.Write($buf, 0, $n)
                        }
                    } catch {
                        return @{ Fatal = $true; Err = "Safe ZIP extraction failed for verified archive: $($_.Exception.Message)" }
                    } finally {
                        if ($null -ne $outStream) { try { $outStream.Dispose() } catch {} }
                        if ($null -ne $inStream) { try { $inStream.Dispose() } catch {} }
                        if ($null -ne $zipObj) { try { $zipObj.Dispose() } catch {} }
                    }
                    $exeHashRes = Get-FileSha256 -Path $tmpPath -LangMode $langMode
                    if (-not $exeHashRes['Ok']) {
                        if ($exeHashRes['Fatal']) { return @{ Fatal = $true; Err = $exeHashRes['Err'] } }
                        throw $exeHashRes['Err']
                    }
                    if (-not $exeHashRes['Hash'] -or ($exeHashRes['Hash'] -ne $expectedSha256)) {
                        return @{ Fatal = $true; Err = "Extracted binary SHA-256 mismatch (expected $expectedSha256, got $($exeHashRes['Hash']))." }
                    }
                    return $tmpPath
                }
                if (Test-Path -LiteralPath $zipTmpPath) { Remove-Item -LiteralPath $zipTmpPath -Force -ErrorAction SilentlyContinue }
                if ($zipRes['Ok']) {
                    $downloaded = $true
                } else {
                    if ($tmpPath -and (Test-Path -LiteralPath $tmpPath)) { Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue }
                    $downloadErrors += $zipRes['Errors']
                    Write-Host "Archive download unavailable, falling back to direct .exe download..." -ForegroundColor Yellow
                }
            }

            if (-not $downloaded) {
                $exeRes = Invoke-MirrorFetchWithRetry -Urls $candidateUrls -TimeoutSec 300 -AllowLocalHttp $allowLocalHttp -LangMode $langMode -NetState $netState -OutDir $destDir -OutFileName $exePartName -Label 'Download' -Validate {
                    param($dlPath, $reqUrl)
                    $hashRes = Get-FileSha256 -Path $dlPath -LangMode $langMode
                    if (-not $hashRes['Ok']) {
                        if ($hashRes['Fatal']) { return @{ Fatal = $true; Err = $hashRes['Err'] } }
                        throw $hashRes['Err']
                    }
                    if (-not $hashRes['Hash'] -or ($hashRes['Hash'] -ne $expectedSha256)) {
                        throw "SHA-256 verification failed (expected $expectedSha256, got $($hashRes['Hash'])). Removed untrusted file."
                    }
                    return $dlPath
                }
                if ($exeRes['Ok']) {
                    $downloaded = $true
                } else {
                    $downloadErrors += $exeRes['Errors']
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
                throw "Downloaded binary disappeared immediately after install ($exePath). Antivirus or Windows Defender may have quarantined it. Please allowlist '$destDir' or download manually from https://github.com/$repo/releases"
            }
        }
        if ($env:AGENT_ONBOARD_SKIP_PATH -ne '1' -and $ExecutionContext.SessionState.LanguageMode -eq 'FullLanguage') {
            try {
                $pathUpdated = $false
                $envKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
                try {
                    $userPath = ''
                    $origKind = $null
                    if ($null -ne $envKey) {
                        $rawVal = $envKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
                        if ($null -ne $rawVal) { $userPath = [string]$rawVal }
                        try { $origKind = $envKey.GetValueKind('Path') } catch { $origKind = $null }
                    }
                    $entries = @()
                    if ($userPath) {
                        $segBuf = New-Object System.Text.StringBuilder
                        $inQuote = $false
                        for ($ci = 0; $ci -lt $userPath.Length; $ci++) {
                            $ch = $userPath[$ci]
                            if ($ch -eq '"') {
                                $inQuote = -not $inQuote
                                [void]$segBuf.Append($ch)
                            } elseif ($ch -eq ';' -and -not $inQuote) {
                                $seg = $segBuf.ToString()
                                if ($seg -and $seg.Trim() -ne '') { $entries += $seg }
                                $segBuf.Length = 0
                            } else {
                                [void]$segBuf.Append($ch)
                            }
                        }
                        if ($segBuf.Length -gt 0) {
                            $seg = $segBuf.ToString()
                            if ($seg -and $seg.Trim() -ne '') { $entries += $seg }
                        }
                    }
                    $normDest = $destDir.TrimEnd('\')
                    $rest = @()
                    foreach ($entry in $entries) {
                        $trimmedEntry = $entry.Trim().Trim('"')
                        $expandedEntry = [System.Environment]::ExpandEnvironmentVariables($trimmedEntry).TrimEnd('\')
                        if ($trimmedEntry.TrimEnd('\').Equals($normDest, [System.StringComparison]::OrdinalIgnoreCase) -or
                            $expandedEntry.Equals($normDest, [System.StringComparison]::OrdinalIgnoreCase)) {
                            continue
                        }
                        $rest += $entry
                    }
                    $newEntries = @($destDir) + $rest
                    $newUserPath = $newEntries -join ';'
                    $targetKind = [Microsoft.Win32.RegistryValueKind]::ExpandString
                    if ($origKind -eq [Microsoft.Win32.RegistryValueKind]::String -and ($destDir -notmatch '%[^%]+%')) {
                        $targetKind = [Microsoft.Win32.RegistryValueKind]::String
                    }
                    if ($null -ne $envKey -and $newUserPath -ne $userPath) {
                        $envKey.SetValue('Path', $newUserPath, $targetKind)
                        $pathUpdated = $true
                    }
                } finally {
                    if ($null -ne $envKey) { $envKey.Dispose() }
                }
                if ($pathUpdated) {
                    try {
                        if (-not ('AgentOnboardNativeWin32' -as [type])) {
                            $nativeSrc = 'using System; using System.Runtime.InteropServices; public static class AgentOnboardNativeWin32 { [DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Unicode)] public static extern IntPtr SendMessageTimeoutW(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult); }'
                            Add-Type -TypeDefinition $nativeSrc -ErrorAction Stop
                        }
                        $broadcastResult = [UIntPtr]::Zero
                        [void][AgentOnboardNativeWin32]::SendMessageTimeoutW([IntPtr]0xFFFF, 0x001A, [UIntPtr]::Zero, 'Environment', 0x0002, 1000, [ref]$broadcastResult)
                    } catch {}
                }
                $procEntries = @()
                if ($env:PATH) { $procEntries = @($env:PATH -split ';' | Where-Object { $_ -and $_.Trim() -ne '' }) }
                $existsInProc = $false
                foreach ($pe in $procEntries) {
                    if ($pe.Trim().Trim('"').TrimEnd('\').Equals($normDest, [System.StringComparison]::OrdinalIgnoreCase)) {
                        $existsInProc = $true
                        break
                    }
                }
                if (-not $existsInProc) {
                    $env:PATH = if ($env:PATH) { "$destDir;$env:PATH" } else { $destDir }
                }
            } catch {
                Write-Host "[PATH Warning] Could not add '$destDir' to user PATH: $($_.Exception.Message)" -ForegroundColor Yellow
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
            Write-Host "  Fix: If __PSLockdownPolicy is set, unset it and reopen PowerShell; on WDAC/AppLocker-managed PCs, download the standalone .zip directly from https://github.com/$repo/releases" -ForegroundColor Yellow
        }
        Write-Host "If DNS is blocked or intercepted, try Windows built-in curl with DoH (Windows 11 / curl 7.62+):" -ForegroundColor Yellow
        Write-Host "  curl.exe --proto =https --proto-redir =https -fsSL --doh-url https://1.1.1.1/dns-query $primaryBase/install.ps1 | Out-String | iex" -ForegroundColor Yellow
        Write-Host "On Windows 10 (curl 7.55.1 lacks --doh-url) or if curl fails, download the .zip/.exe manually from https://github.com/$repo/releases" -ForegroundColor Yellow
    } finally {
        $global:ProgressPreference = $origProgressPref
        if ($netState['ChangedWebProxy']) {
            try {
                [Net.WebRequest]::DefaultWebProxy = $netState['OrigWebProxy']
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
        if ($zipTmpPath -and (Test-Path -LiteralPath $zipTmpPath)) {
            Remove-Item -LiteralPath $zipTmpPath -Force -ErrorAction SilentlyContinue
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
        & $exePath @forwardArgs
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
        Write-Host "Please allowlist '$destDir' or download manually from https://github.com/$repo/releases" -ForegroundColor Yellow
        if ($isFileInvoke) { exit 1 }
        return
    }
    if ($isFileInvoke) { exit $launchExit }
} @args
