# agent-onboard isolated delivery, bootstrap, release, R2, and Worker User-Agent routing verification suite.
# Runs identically under Windows PowerShell 5.1 (`powershell`) and PowerShell 7+ (`pwsh`).
# Strictly obeys .agents/rules/testing-hygiene.md: zero touches to host .codex, .claude,
# %LOCALAPPDATA%\agent-onboard, go env -w, or HKCU\Environment\Path; all runtime state
# stays inside an isolated temp directory cleaned up unconditionally in `finally`.

[CmdletBinding()]
param(
    [switch]$CheckStaticOnly
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$psEditionLabel = "PS $($PSVersionTable.PSVersion)"

function Assert-AsciiNoBomFile {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$Label
    )
    $bytes = [System.IO.File]::ReadAllBytes($Path)
    if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
        throw "$Label must not contain a UTF-8 BOM."
    }
    $nonAscii = @()
    for ($i = 0; $i -lt $bytes.Length; $i++) {
        if ($bytes[$i] -gt 0x7F) {
            $nonAscii += "offset $i (0x$($bytes[$i].ToString('X2')))"
            if ($nonAscii.Count -ge 5) { break }
        }
    }
    if ($nonAscii.Count -gt 0) {
        throw "$Label contains non-ASCII byte(s): $($nonAscii -join ', ')"
    }
    return $bytes
}

function Assert-PowerShellSyntaxFile {
    param([Parameter(Mandatory = $true)][string]$Path)
    $tokens = $null
    $errors = $null
    $ast = [System.Management.Automation.Language.Parser]::ParseFile($Path, [ref]$tokens, [ref]$errors)
    if ($errors -and $errors.Count -gt 0) {
        $msgs = $errors | ForEach-Object { "$($_.Extent.StartLineNumber):$($_.Extent.StartColumnNumber) $($_.Message)" }
        throw "PowerShell syntax error(s) in ${Path}:`n$($msgs -join "`n")"
    }
    return $ast
}

function Assert-WorkflowNoRunInterpolation {
    param([Parameter(Mandatory = $true)][string]$WorkflowPath)
    $lines = [System.IO.File]::ReadAllLines($WorkflowPath)
    $inRunBlock = $false
    $runIndent = -1
    for ($idx = 0; $idx -lt $lines.Length; $idx++) {
        $line = $lines[$idx]
        $lineNo = $idx + 1
        if ($inRunBlock) {
            if ($line -match '^\s*$') { continue }
            $indent = ($line -replace '^(\s*).*$', '$1').Length
            if ($indent -le $runIndent) {
                $inRunBlock = $false
                $runIndent = -1
            } else {
                if ($line.IndexOf('${{', [System.StringComparison]::Ordinal) -ge 0) {
                    throw "${WorkflowPath}:${lineNo} contains forbidden GitHub Actions expression interpolation inside a 'run:' block: $($line.Trim())"
                }
                continue
            }
        }

        if ($line -match '^(\s*)(?:-\s+)?run:\s*(.*)$') {
            $keyIndent = $Matches[1].Length
            $rhs = $Matches[2].Trim()
            if ($rhs -match '^[|>][-+]?\s*(?:#.*)?$') {
                $inRunBlock = $true
                $runIndent = $keyIndent
            } elseif ($rhs.IndexOf('${{', [System.StringComparison]::Ordinal) -ge 0) {
                throw "${WorkflowPath}:${lineNo} contains forbidden inline 'run:' expression interpolation: $($line.Trim())"
            }
        }
    }
}

function Get-FreeLoopbackPort {
    param([System.Net.IPAddress]$Address = [System.Net.IPAddress]::Loopback)
    $tcp = [System.Net.Sockets.TcpListener]::new($Address, 0)
    $tcp.Start()
    $port = $tcp.LocalEndpoint.Port
    $tcp.Stop()
    return $port
}

function Invoke-ScriptInRunspace {
    param(
        [Parameter(Mandatory = $true)][string]$ScriptText,
        [string[]]$Arguments = @(),
        [string]$LanguageMode = 'FullLanguage',
        [switch]$StrictModeLatest,
        [int]$SetSecurityProtocol = -1
    )

    $rs = [runspacefactory]::CreateRunspace()
    $rs.Open()
    $ps = $null
    try {
        if ($LanguageMode -ne 'FullLanguage') {
            $rs.SessionStateProxy.LanguageMode = $LanguageMode
        }
        $ps = [powershell]::Create()
        $ps.Runspace = $rs
        if ($LanguageMode -eq 'FullLanguage') {
            [void]$ps.AddScript({
                param($Code, $ArgList, $UseStrict, $ProtoInt)
                if ($ProtoInt -ge 0) {
                    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]$ProtoInt
                }
                if ($UseStrict) {
                    Set-StrictMode -Version Latest
                }
                $sb = [scriptblock]::Create($Code)
                & $sb @ArgList
            }).AddArgument($ScriptText).AddArgument($Arguments).AddArgument([bool]$StrictModeLatest).AddArgument($SetSecurityProtocol)
        } else {
            [void]$ps.AddScript($ScriptText)
            foreach ($a in $Arguments) {
                [void]$ps.AddArgument($a)
            }
        }
        $out = @($ps.Invoke() | ForEach-Object { "$_" })
        $errs = @($ps.Streams.Error | ForEach-Object { "$_" })
        $info = @($ps.Streams.Information | ForEach-Object { "$_" })
        return @{
            HadErrors = [bool]($ps.HadErrors -or $errs.Count -gt 0)
            Output    = ($out -join "`n")
            Errors    = ($errs -join '; ')
            Info      = ($info -join "`n")
        }
    } finally {
        if ($ps) { $ps.Dispose() }
        $rs.Close()
        $rs.Dispose()
    }
}

# ============================================================================
# 1. Static Hygiene Gate (ASCII, No-BOM, All scripts/*.ps1 AST, Workflows, SSOT)
# ============================================================================
Write-Host "[$psEditionLabel] [1/10] Running static script & workflow hygiene gate..."

$installScriptPath = Join-Path $repoRoot 'scripts\install.ps1'
$shellInstallScriptPath = Join-Path $repoRoot 'scripts\install.sh'
$webBuilderPath = Join-Path $repoRoot 'scripts\build-web.ps1'
$workerJsPath = Join-Path $repoRoot 'web\worker.js'
$releaseBuilderPath = Join-Path $repoRoot 'scripts\build-release.ps1'
$publishR2Path = Join-Path $repoRoot 'scripts\publish-r2.ps1'
$templateHtmlPath = Join-Path $repoRoot 'web\index.template.html'
$releaseYmlPath = Join-Path $repoRoot '.github\workflows\release.yml'
$ciYmlPath = Join-Path $repoRoot '.github\workflows\ci.yml'

$installBytes = Assert-AsciiNoBomFile -Path $installScriptPath -Label 'scripts/install.ps1'
$shellBytes = Assert-AsciiNoBomFile -Path $shellInstallScriptPath -Label 'scripts/install.sh'
if ([System.Array]::IndexOf($shellBytes, [byte]0x0D) -ge 0) {
    throw "scripts/install.sh must use LF line endings only (found CR byte)."
}
$shellScriptText = [System.Text.Encoding]::ASCII.GetString($shellBytes)
if ($shellScriptText -notmatch "d\.get\('artifacts'\)" -or $shellScriptText -notmatch '\.artifacts\[\$p\]' -or $shellScriptText -notmatch 'key == "artifacts"') {
    throw "scripts/install.sh must parse top-level 'artifacts' in python3, jq, and awk parsers."
}
if ($shellScriptText -match 'd\.get\(''targets''\)|\.targets\[\$p\]|key == "targets"') {
    throw "scripts/install.sh still references legacy top-level 'targets' key."
}
[void](Assert-AsciiNoBomFile -Path $webBuilderPath -Label 'scripts/build-web.ps1')
[void](Assert-AsciiNoBomFile -Path $publishR2Path -Label 'scripts/publish-r2.ps1')
if (-not (Test-Path -LiteralPath $workerJsPath)) {
    throw "Cloudflare Worker router web/worker.js not found."
}
$tmplBytes = [System.IO.File]::ReadAllBytes($templateHtmlPath)
if ($tmplBytes.Length -ge 3 -and $tmplBytes[0] -eq 0xEF -and $tmplBytes[1] -eq 0xBB -and $tmplBytes[2] -eq 0xBF) {
    throw "web/index.template.html must not contain a UTF-8 BOM."
}

$installScriptText = [System.Text.Encoding]::ASCII.GetString($installBytes)
if ($installScriptText -match 'Codex CLI') {
    throw "scripts/install.ps1 must not contain stale 'Codex CLI' branding."
}

$allScripts = @(Get-ChildItem -LiteralPath (Join-Path $repoRoot 'scripts') -Filter '*.ps1' -File | Sort-Object Name)
if ($allScripts.Count -lt 6) {
    throw "Expected at least 6 scripts in scripts/, found $($allScripts.Count)."
}
foreach ($sf in $allScripts) {
    [void](Assert-PowerShellSyntaxFile -Path $sf.FullName)
}

Assert-WorkflowNoRunInterpolation -WorkflowPath $releaseYmlPath
Assert-WorkflowNoRunInterpolation -WorkflowPath $ciYmlPath

$releaseYmlText = [System.IO.File]::ReadAllText($releaseYmlPath, [System.Text.Encoding]::UTF8)
if ($releaseYmlText.IndexOf('\Av(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)', [System.StringComparison]::Ordinal) -lt 0) {
    throw ".github/workflows/release.yml is missing strict SemVer 2.0.0 tag validation regex."
}
if ($releaseYmlText.IndexOf('Format-AssetMB', [System.StringComparison]::Ordinal) -lt 0 -or
    $releaseYmlText.IndexOf("'--notes', `$notesHeader, '--generate-notes'", [System.StringComparison]::Ordinal) -lt 0) {
    throw ".github/workflows/release.yml is missing dynamic release notes archive size header (--notes + --generate-notes)."
}

$selfUpdateGoPath = Join-Path $repoRoot 'internal\selfupdate\update.go'
$engineGoPath = Join-Path $repoRoot 'internal\engine\engine.go'
if (-not (Test-Path -LiteralPath $selfUpdateGoPath)) {
    throw "Mirror SSOT check failed: internal/selfupdate/update.go not found."
}
$selfUpdateGoText = [System.IO.File]::ReadAllText($selfUpdateGoPath, [System.Text.Encoding]::UTF8)
foreach ($defaultBase in @('https://get.dingjiai.com', 'https://github.com/dingjiai/agent-onboard/releases/latest/download')) {
    if ($installScriptText.IndexOf('get.dingjiai.com', [System.StringComparison]::Ordinal) -lt 0) {
        throw "scripts/install.ps1 missing primary mirror domain."
    }
    if ($selfUpdateGoText.IndexOf($defaultBase, [System.StringComparison]::Ordinal) -lt 0) {
        throw "Mirror SSOT drift: internal/selfupdate/update.go missing '$defaultBase'."
    }
}
if (Test-Path -LiteralPath $engineGoPath) {
    $engineGoText = [System.IO.File]::ReadAllText($engineGoPath, [System.Text.Encoding]::UTF8)
    if ($engineGoText.IndexOf('DefaultUpdateBases', [System.StringComparison]::Ordinal) -ge 0 -and
        $engineGoText.IndexOf('selfupdate.DefaultUpdateBases', [System.StringComparison]::Ordinal) -lt 0) {
        throw "Mirror SSOT drift: internal/engine/engine.go must delegate DefaultUpdateBases to selfupdate.DefaultUpdateBases."
    }
    if ($engineGoText.IndexOf('get.dingjiai.com', [System.StringComparison]::Ordinal) -ge 0) {
        throw "Mirror SSOT drift: internal/engine/engine.go must not hardcode mirror URLs."
    }
}

Write-Host "[$psEditionLabel] Verified $($allScripts.Count) scripts/*.ps1 ASTs, 7-bit ASCII no-BOM invariants, and 0 workflow run-interpolations."

# Verify Get-UriText preserves percent-encoded characters (e.g. %20 / %3B) on [System.Uri] (pwsh 7+ & PS 5.1 CLM).
$installAst = [System.Management.Automation.Language.Parser]::ParseInput($installScriptText, [ref]$null, [ref]$null)
$uriFnText = @{}
foreach ($fnAst in $installAst.FindAll({ param($n) $n -is [System.Management.Automation.Language.FunctionDefinitionAst] }, $true)) {
    if ($fnAst.Name -in @('Get-Prop', 'Get-UriText')) {
        $uriFnText[$fnAst.Name] = $fnAst.Extent.Text
    }
}
if (-not $uriFnText.ContainsKey('Get-Prop') -or -not $uriFnText.ContainsKey('Get-UriText')) {
    throw "scripts/install.ps1 must define Get-Prop and Get-UriText."
}
$uriCheckCode = $uriFnText['Get-Prop'] + "`n" + $uriFnText['Get-UriText'] + "`n" + @'
$raw = 'https://objects.githubusercontent.com/dl?response-content-disposition=attachment%3B%20filename%3Dagent-onboard.exe'
$u = New-Object System.Uri($raw)
$got = Get-UriText $u
if ($got -ne $raw) { throw "Get-UriText altered percent-encoded URI: got=$got want=$raw" }
'@
& ([ScriptBlock]::Create($uriCheckCode))

if ($CheckStaticOnly) {
    Write-Host "[$psEditionLabel] Static-only delivery check passed."
    exit 0
}

# ============================================================================
# Hermetic Sandbox Setup (100% isolated from host machine state)
# ============================================================================
Add-Type -AssemblyName System.IO.Compression.FileSystem

$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("ao-test-delivery-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null

$savedEnv = @{}
$managedEnvNames = @(
    'LOCALAPPDATA',
    'USERPROFILE',
    'HOME',
    'CODEX_HOME',
    'CLAUDE_CONFIG_DIR',
    'AGENT_ONBOARD_HOME',
    'AGENT_ONBOARD_MIRROR',
    'AGENT_ONBOARD_NO_PAUSE',
    'AGENT_ONBOARD_FORCE',
    'HTTP_PROXY',
    'HTTPS_PROXY',
    'ALL_PROXY',
    'NO_PROXY',
    'http_proxy',
    'https_proxy',
    'all_proxy',
    'no_proxy',
    'CGO_ENABLED',
    'GOOS',
    'GOARCH',
    'R2_PUBLIC_BASE_URL',
    'R2_ACCOUNT_ID',
    'R2_ACCESS_KEY_ID',
    'R2_SECRET_ACCESS_KEY',
    'R2_BUCKET',
    'AWS_ACCESS_KEY_ID',
    'AWS_SECRET_ACCESS_KEY',
    'AWS_DEFAULT_REGION',
    'GITHUB_OUTPUT',
    'AGENT_ONBOARD_SKIP_PATH'
)
foreach ($evName in $managedEnvNames) {
    $savedEnv[$evName] = [System.Environment]::GetEnvironmentVariable($evName, 'Process')
}

$origSecProto = [Net.ServicePointManager]::SecurityProtocol
$origWebProxy = [Net.WebRequest]::DefaultWebProxy
$getRawUserPath = {
    $k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $false)
    try {
        if ($null -eq $k) { return '' }
        $v = $k.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        if ($null -eq $v) { return '' }
        return [string]$v
    } finally {
        if ($null -ne $k) { $k.Dispose() }
    }
}
$origUserPath = & $getRawUserPath

$srvListener = $null
$srvPs = $null
$srvAsync = $null

try {
    # Isolate process env vars into temp sandbox & clear ambient proxies/R2 vars.
    $sandboxProfile = Join-Path $tmpDir 'userprofile'
    $sandboxLocalAppData = Join-Path $tmpDir 'localappdata'
    New-Item -ItemType Directory -Force -Path $sandboxProfile | Out-Null
    New-Item -ItemType Directory -Force -Path $sandboxLocalAppData | Out-Null

    foreach ($clearName in @(
        'CODEX_HOME', 'CLAUDE_CONFIG_DIR', 'AGENT_ONBOARD_HOME', 'AGENT_ONBOARD_MIRROR',
        'AGENT_ONBOARD_FORCE', 'HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY', 'NO_PROXY',
        'http_proxy', 'https_proxy', 'all_proxy', 'no_proxy',
        'R2_PUBLIC_BASE_URL', 'R2_ACCOUNT_ID', 'R2_ACCESS_KEY_ID', 'R2_SECRET_ACCESS_KEY', 'R2_BUCKET',
        'GITHUB_OUTPUT'
    )) {
        [System.Environment]::SetEnvironmentVariable($clearName, $null, 'Process')
    }
    $env:USERPROFILE = $sandboxProfile
    $env:HOME = $sandboxProfile
    $env:LOCALAPPDATA = $sandboxLocalAppData
    $env:AGENT_ONBOARD_NO_PAUSE = '1'
    $env:AGENT_ONBOARD_SKIP_PATH = '1'

    $rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = if ($rawArch -eq 'ARM64') { 'arm64' } else { 'amd64' }

    # Build two isolated test binaries (v0.1.4 and v0.2.0) with CGO_ENABLED=0 for anti-downgrade & bootstrap tests.
    Write-Host "[$psEditionLabel] Building isolated test binaries (v0.1.4 & v0.2.0, CGO_ENABLED=0)..."
    $exeV14 = Join-Path $tmpDir 'agent-onboard-v0.1.4.exe'
    $exeV20 = Join-Path $tmpDir 'agent-onboard-v0.2.0.exe'
    Push-Location -LiteralPath $repoRoot
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS = 'windows'
        $env:GOARCH = $arch
        & go build -ldflags "-s -w -X 'main.version=v0.1.4'" -o $exeV14 ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build v0.1.4 mock binary failed with exit $LASTEXITCODE" }
        & go build -ldflags "-s -w -X 'main.version=v0.2.0'" -o $exeV20 ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build v0.2.0 mock binary failed with exit $LASTEXITCODE" }
    } finally {
        [System.Environment]::SetEnvironmentVariable('CGO_ENABLED', $savedEnv['CGO_ENABLED'], 'Process')
        [System.Environment]::SetEnvironmentVariable('GOOS', $savedEnv['GOOS'], 'Process')
        [System.Environment]::SetEnvironmentVariable('GOARCH', $savedEnv['GOARCH'], 'Process')
        Pop-Location
    }

    $exeV14Bytes = [System.IO.File]::ReadAllBytes($exeV14)
    $exeV14Sha = (Get-FileHash -LiteralPath $exeV14 -Algorithm SHA256).Hash
    $exeV20Bytes = [System.IO.File]::ReadAllBytes($exeV20)
    $exeV20Sha = (Get-FileHash -LiteralPath $exeV20 -Algorithm SHA256).Hash

    # Extract AST functions from scripts/install.ps1 so tests exercise real production functions.
    $installAst = Assert-PowerShellSyntaxFile -Path $installScriptPath
    $fnMap = @{}
    foreach ($fn in $installAst.FindAll({ param($n) $n -is [System.Management.Automation.Language.FunctionDefinitionAst] }, $true)) {
        $fnMap[$fn.Name] = $fn.Extent.Text
    }
    $requiredFunctions = @(
        'Get-Prop',
        'Get-UriText',
        'Move-FileWithRetry',
        'Test-LoopbackHttpUrl',
        'Assert-SafeResponseUri',
        'Compare-AsciiOrdinal',
        'Parse-SemVer2',
        'Compare-NumericToken',
        'Compare-SemVer2',
        'Get-InstalledBinaryVersion',
        'Parse-ProxyEndpoint',
        'Resolve-WinInetProxyTarget',
        'Test-TcpEndpoint',
        'Try-EnableDirectFallback',
        'Invoke-CurlDirect',
        'Get-ActiveAntivirusNames',
        'Get-FileSha256'
    )
    foreach ($reqFn in $requiredFunctions) {
        if (-not $fnMap.ContainsKey($reqFn)) {
            throw "scripts/install.ps1 missing expected function '$reqFn'."
        }
    }

    # Stand up shared thread-safe loopback HTTP test server.
    $srvPort = Get-FreeLoopbackPort
    $srvListener = [System.Net.HttpListener]::new()
    $srvListener.Prefixes.Add("http://127.0.0.1:$srvPort/")
    $srvListener.Start()

    $srvState = [System.Collections.Hashtable]::Synchronized(@{
        ManifestBytes       = [byte[]]@()
        ManifestContentType = 'application/json; charset=utf-8'
        ManifestStatus      = 200
        ManifestRedirect    = ''
        ExeBytes            = $exeV20Bytes
        ExeRedirect         = ''
        ReqLog              = [System.Collections.ArrayList]::Synchronized([System.Collections.ArrayList]::new())
    })

    $srvPs = [powershell]::Create()
    [void]$srvPs.AddScript({
        param($Listener, $State)
        while ($Listener.IsListening) {
            $ctx = $null
            try {
                $ctx = $Listener.GetContext()
            } catch {
                break
            }
            $path = $ctx.Request.Url.AbsolutePath
            [void]$State['ReqLog'].Add($path)
            $resp = $ctx.Response
            try {
                if ($path -like '*/manifest.json') {
                    if ($State['ManifestRedirect']) {
                        $resp.StatusCode = 302
                        $resp.RedirectLocation = "$($State['ManifestRedirect'])"
                        $resp.Close()
                        continue
                    }
                    $resp.StatusCode = [int]$State['ManifestStatus']
                    $resp.ContentType = "$($State['ManifestContentType'])"
                    $payload = [byte[]]$State['ManifestBytes']
                } else {
                    if ($State['ExeRedirect']) {
                        $resp.StatusCode = 302
                        $resp.RedirectLocation = "$($State['ExeRedirect'])"
                        $resp.Close()
                        continue
                    }
                    $resp.StatusCode = 200
                    $resp.ContentType = 'application/octet-stream'
                    $payload = [byte[]]$State['ExeBytes']
                }
                $resp.ContentLength64 = $payload.Length
                if ($payload.Length -gt 0) {
                    $resp.OutputStream.Write($payload, 0, $payload.Length)
                }
                $resp.OutputStream.Close()
            } catch {
                try { $resp.Abort() } catch {}
            }
        }
    }).AddArgument($srvListener).AddArgument($srvState)
    $srvAsync = $srvPs.BeginInvoke()

    # ========================================================================
    # 2. StrictMode + url-only manifest + SecurityProtocol preservation + cache
    # ========================================================================
    Write-Host "[$psEditionLabel] [2/10] Testing StrictMode, url-only manifest, SecurityProtocol preservation, and cache hit..."
    $strictLocal = Join-Path $tmpDir 'local-strict'
    New-Item -ItemType Directory -Force -Path $strictLocal | Out-Null
    $env:LOCALAPPDATA = $strictLocal
    $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$srvPort"

    $strictManifest = "{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV20Sha`"}}}"
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes($strictManifest)
    $srvState['ManifestContentType'] = 'application/json; charset=utf-8'
    $srvState['ManifestStatus'] = 200
    $srvState['ManifestRedirect'] = ''
    $srvState['ExeBytes'] = $exeV20Bytes
    $srvState['ExeRedirect'] = ''
    $srvState['ReqLog'].Clear()

    $protoTestValues = if ($PSVersionTable.PSVersion.Major -lt 6) { @(0, 240) } else { @(0, 192) }
    foreach ($protoInt in $protoTestValues) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]$protoInt
        $runRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version') -StrictModeLatest -SetSecurityProtocol $protoInt
        if ($runRes['HadErrors']) {
            throw "install.ps1 under StrictMode (proto=$protoInt) failed: $($runRes['Errors'])"
        }
        if ($runRes['Output'] -notmatch 'agent-onboard\s+v0\.2\.0') {
            throw "install.ps1 --version output mismatch: $($runRes['Output'])"
        }
        $afterInt = [int][Net.ServicePointManager]::SecurityProtocol
        if ($afterInt -ne $protoInt) {
            throw "SecurityProtocol mutated: expected $protoInt, got $afterInt"
        }
    }
    [Net.ServicePointManager]::SecurityProtocol = $origSecProto
    $progCheckCode = @"
`$global:ProgressPreference = 'Continue'
`$sb = [scriptblock]::Create(@'
$installScriptText
'@)
& `$sb --version | Out-Null
"`$global:ProgressPreference"
"@
    $progRes = Invoke-ScriptInRunspace -ScriptText $progCheckCode -StrictModeLatest
    if ($progRes['HadErrors'] -or $progRes['Output'].Trim() -ne 'Continue') {
        throw "install.ps1 failed to restore global:ProgressPreference: Output='$($progRes['Output'])' Errors='$($progRes['Errors'])'"
    }
    $strictBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    if ($strictBinReqs.Count -ne 1) {
        throw "Expected 1 binary download + 2 cache hits across 3 runs, got $($strictBinReqs.Count) downloads."
    }

    # ========================================================================
    # 3. FullLanguage & ConstrainedLanguage Helper Unit Suite
    # ========================================================================
    Write-Host "[$psEditionLabel] [3/10] Testing helpers in FullLanguage and ConstrainedLanguage runspaces..."
    $shaTestDir = Join-Path $tmpDir ("$([char]0x6D4B)$([char]0x8BD5) [1] dir")
    New-Item -ItemType Directory -Force -Path $shaTestDir | Out-Null
    $shaSampleFile = Join-Path $shaTestDir 'sample [1].bin'
    [System.IO.File]::WriteAllBytes($shaSampleFile, [System.Text.Encoding]::ASCII.GetBytes('agent-onboard-sha256-test'))
    $shaSampleExpected = (Get-FileHash -LiteralPath $shaSampleFile -Algorithm SHA256).Hash
    $shaEmptyFile = Join-Path $shaTestDir 'empty [1].bin'
    [System.IO.File]::WriteAllBytes($shaEmptyFile, [byte[]]@())
    $shaMissingFile = Join-Path $shaTestDir 'missing [1].bin'

    $helperSuiteCode = @"
param([string]`$Mode, [string]`$SampleFile, [string]`$SampleExpected, [string]`$EmptyFile, [string]`$MissingFile)
Set-StrictMode -Version Latest
`$isFile = (Test-Path Variable:PSCommandPath) -and (`$null -ne `$PSCommandPath -and `$PSCommandPath -ne '') -and (`$null -ne `$MyInvocation.MyCommand.Path -and `$MyInvocation.MyCommand.Path -eq `$PSCommandPath)
Set-StrictMode -Off
$($fnMap['Get-Prop'])
$($fnMap['Get-UriText'])
$($fnMap['Test-LoopbackHttpUrl'])
$($fnMap['Assert-SafeResponseUri'])
$($fnMap['Compare-AsciiOrdinal'])
$($fnMap['Parse-SemVer2'])
$($fnMap['Compare-NumericToken'])
$($fnMap['Compare-SemVer2'])
$($fnMap['Parse-ProxyEndpoint'])
$($fnMap['Resolve-WinInetProxyTarget'])
$($fnMap['Try-EnableDirectFallback'])
$($fnMap['Get-ActiveAntivirusNames'])
$($fnMap['Get-FileSha256'])

`$obj = '{"url":"https://example.test/bin.exe"}' | ConvertFrom-Json
if (`$isFile -or (`$null -ne (Get-Prop `$obj 'urls')) -or ((Get-Prop `$obj 'url') -ne 'https://example.test/bin.exe')) {
    throw 'Get-Prop / PSCommandPath check failed.'
}

foreach (`$goodLoop in @('http://127.0.0.1:8080/a', 'http://localhost/manifest.json', 'http://[::1]:18999/bin.exe', 'http://[::1]')) {
    if (-not (Test-LoopbackHttpUrl `$goodLoop)) { throw "Test-LoopbackHttpUrl rejected valid loopback '`$goodLoop'" }
}
foreach (`$badLoop in @('', 'https://127.0.0.1:8080/a', 'http://127.0.0.2:8080/a', 'http://evil.com/a', 'http://127.0.0.1:0/a', 'http://127.0.0.1:65536/a')) {
    if (Test-LoopbackHttpUrl `$badLoop) { throw "Test-LoopbackHttpUrl accepted disallowed URL '`$badLoop'" }
}

foreach (`$goodVer in @('v0.1.4', '0.1.4', 'v0.0.0-ci', '0.2.0-vmnew', 'v1.2.3-rc.1+build.2026', 'v1.0.0-0a.1')) {
    if (`$null -eq (Parse-SemVer2 `$goodVer)) { throw "Parse-SemVer2 rejected valid SemVer '`$goodVer'" }
}
foreach (`$badVer in @('', 'latest', '0.1', 'v0.1', 'v1', '0.1.2.3', 'V0.1.4', 'vV0.1.4', 'v01.02.03', '01.02.03', '+0.+1.+5', 'v0.1.5-', 'v0.1.5-..1', 'v0.1.5-01', 'v0.1.5+')) {
    if (`$null -ne (Parse-SemVer2 `$badVer)) { throw "Parse-SemVer2 accepted invalid SemVer '`$badVer'" }
}

`$orderedVers = @('0.1.4', 'v0.2.0-Beta', 'v0.2.0-alpha', 'v0.2.0-alpha.1', '0.2.0-beta.2', '0.2.0-beta.11', '0.2.0-rc.1', 'v0.2.0')
for (`$i = 0; `$i -lt (`$orderedVers.Count - 1); `$i++) {
    `$a = `$orderedVers[`$i]
    `$b = `$orderedVers[`$i + 1]
    if ((Compare-SemVer2 -A `$a -B `$b) -ne -1) { throw "Expected `$a < `$b in SemVer 2.0.0 precedence" }
    if ((Compare-SemVer2 -A `$b -B `$a) -ne 1) { throw "Expected `$b > `$a in SemVer 2.0.0 precedence" }
}
if ((Compare-SemVer2 -A 'v1.2.3+build.1' -B '1.2.3+build.99') -ne 0) {
    throw 'Expected SemVer build metadata to be ignored in precedence.'
}

`$epCases = @(
    @{ In = '127.0.0.1:7890'; Def = 80; H = '127.0.0.1'; P = 7890; D = '127.0.0.1:7890' },
    @{ In = 'http://user:p@ss@127.0.0.1:7890/path?x=1#y'; Def = 80; H = '127.0.0.1'; P = 7890; D = '127.0.0.1:7890' },
    @{ In = 'http://pac.local:8080/a/@b.pac'; Def = 80; H = 'pac.local'; P = 8080; D = 'pac.local:8080' },
    @{ In = 'https://proxy.local/wpad.dat'; Def = 80; H = 'proxy.local'; P = 443; D = 'proxy.local:443' },
    @{ In = 'socks5://127.0.0.1'; Def = 80; H = '127.0.0.1'; P = 1080; D = '127.0.0.1:1080' },
    @{ In = '[::1]:7890'; Def = 80; H = '::1'; P = 7890; D = '[::1]:7890' },
    @{ In = 'https://[::1]/proxy.pac'; Def = 80; H = '::1'; P = 443; D = '[::1]:443' },
    @{ In = 'http://u:p@w@[::1]:8080/a/@b'; Def = 80; H = '::1'; P = 8080; D = '[::1]:8080' }
)
foreach (`$c in `$epCases) {
    `$r = Parse-ProxyEndpoint -Raw `$c['In'] -DefaultPort `$c['Def']
    if (`$null -eq `$r -or `$r['Host'] -ne `$c['H'] -or `$r['Port'] -ne `$c['P'] -or `$r['Display'] -ne `$c['D']) {
        throw "Parse-ProxyEndpoint mismatch for '`$(`$c['In'])'"
    }
}
foreach (`$bad in @('', '   ', '127.0.0.1:0', '127.0.0.1:65536', '127.0.0.1:999999', '[::1]:abc', '[]:8080')) {
    if (`$null -ne (Parse-ProxyEndpoint -Raw `$bad -DefaultPort 80)) {
        throw "Parse-ProxyEndpoint should reject '`$bad'"
    }
}

`$regCases = @(
    @{ Json = '{"ProxyEnable":1,"ProxyServer":"127.0.0.1:7890"}'; D = '127.0.0.1:7890' },
    @{ Json = '{"ProxyEnable":1,"ProxyServer":"https=127.0.0.1"}'; D = '127.0.0.1:80' },
    @{ Json = '{"ProxyEnable":1,"ProxyServer":"http=127.0.0.1:8080;https=127.0.0.1:8443;socks=127.0.0.1:1080"}'; D = '127.0.0.1:8443' },
    @{ Json = '{"ProxyEnable":1,"ProxyServer":"http=127.0.0.1:8080;socks=127.0.0.1:1080"}'; D = '127.0.0.1:8080' },
    @{ Json = '{"ProxyEnable":1,"ProxyServer":"socks=127.0.0.1"}'; D = '127.0.0.1:1080' },
    @{ Json = '{"ProxyEnable":0,"ProxyServer":"127.0.0.1:7890","AutoConfigURL":"http://pac.local:8080/a/@b.pac"}'; D = 'pac.local:8080' },
    @{ Json = '{"ProxyEnable":0,"AutoConfigURL":"https://pac.local/wpad.dat"}'; D = 'pac.local:443' },
    @{ Json = '{"ProxyEnable":0,"AutoConfigURL":"file:///C:/proxy.pac"}'; D = `$null },
    @{ Json = '{"ProxyEnable":0,"ProxyServer":""}'; D = `$null }
)
foreach (`$rc in `$regCases) {
    `$rp = `$rc['Json'] | ConvertFrom-Json
    `$res = Resolve-WinInetProxyTarget `$rp
    if (`$null -eq `$rc['D']) {
        if (`$null -ne `$res) { throw "Expected null for `$(`$rc['Json'])" }
    } elseif (`$null -eq `$res -or `$res['Display'] -ne `$rc['D']) {
        throw "Resolve-WinInetProxyTarget mismatch for `$(`$rc['Json'])"
    }
}

`$httpErr = '{"Exception":{"Response":{"StatusCode":500}}}' | ConvertFrom-Json
if (`$null -ne (Try-EnableDirectFallback -ErrRecord `$httpErr -Attempt 1 -LangMode 'FullLanguage')) {
    throw 'Try-EnableDirectFallback must not trigger when Exception.Response is non-null.'
}
`$netErr = '{"Exception":{"Message":"refused"}}' | ConvertFrom-Json
if (`$null -ne (Try-EnableDirectFallback -ErrRecord `$netErr -Attempt 1 -LangMode 'ConstrainedLanguage')) {
    throw 'Try-EnableDirectFallback must wait until attempt 2 in ConstrainedLanguage.'
}

`$mockAvs = '[
    {"displayName":"AV-Active1","productState":397312},
    {"displayName":"  AV-Active2  ","productState":266240},
    {"displayName":"AV-Active1","productState":397328},
    {"displayName":"AV-Off","productState":393472},
    {"displayName":"AV-Snoozed","productState":401408},
    {"displayName":"AV-Unknown","productState":405504},
    {"displayName":"AV-Null","productState":null}
]' | ConvertFrom-Json
`$activeNames = @(Get-ActiveAntivirusNames -Products `$mockAvs)
if (`$activeNames.Count -ne 2 -or `$activeNames[0] -ne 'AV-Active1' -or `$activeNames[1] -ne 'AV-Active2') {
    throw "Get-ActiveAntivirusNames bitmask filter mismatch: `$(`$activeNames -join ', ')"
}

Set-StrictMode -Version Latest
`$hOk = Get-FileSha256 -Path `$SampleFile -LangMode `$Mode
if (-not `$hOk['Ok'] -or `$hOk['Fatal'] -or (`$hOk['Hash'] -ne `$SampleExpected)) {
    throw "Get-FileSha256 valid file check failed (`$Mode)"
}
`$hEmpty = Get-FileSha256 -Path `$EmptyFile -LangMode `$Mode
if (-not `$hEmpty['Ok'] -or `$hEmpty['Fatal'] -or (`$hEmpty['Hash'] -ne 'E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855')) {
    throw "Get-FileSha256 0-byte file check failed (`$Mode)"
}
`$hMiss = Get-FileSha256 -Path `$MissingFile -LangMode `$Mode
if (`$hMiss['Ok'] -or `$hMiss['Fatal']) {
    throw "Get-FileSha256 missing file check failed (`$Mode)"
}
if (`$Mode -ne 'FullLanguage') {
    if (`$PSVersionTable.PSVersion.Major -ge 6) {
        # In PowerShell 7+, Get-FileHash is a compiled C# cmdlet and succeeds natively in CLM even without certutil.exe.
        `$hNativeClm = Get-FileSha256 -Path `$SampleFile -LangMode `$Mode -CertutilPath 'C:\nonexistent-certutil.exe'
        if (-not `$hNativeClm['Ok'] -or (`$hNativeClm['Hash'] -ne `$SampleExpected)) {
            throw "Expected PS 7+ compiled Get-FileHash to succeed natively in CLM."
        }
        # Also test the certutil fallback + blocked-certutil fast-fail when Get-FileHash itself is blocked/unavailable.
        function Get-FileHash { throw 'Simulated JEA/cmdlet restriction' }
    }
    `$hBlk = Get-FileSha256 -Path `$SampleFile -LangMode `$Mode -CertutilPath 'C:\nonexistent-certutil.exe'
    if (`$hBlk['Ok'] -or (-not `$hBlk['Fatal'])) {
        throw "Get-FileSha256 blocked certutil check failed (`$Mode)"
    }
}
'OK'
"@

    foreach ($mode in @('FullLanguage', 'ConstrainedLanguage')) {
        $hRes = Invoke-ScriptInRunspace -ScriptText $helperSuiteCode -Arguments @($mode, $shaSampleFile, $shaSampleExpected, $shaEmptyFile, $shaMissingFile) -LanguageMode $mode
        if ($hRes['HadErrors'] -or $hRes['Output'] -ne 'OK') {
            throw "$mode helper verification failed: Output='$($hRes['Output'])' Errors='$($hRes['Errors'])'"
        }
    }
    Write-Host "[$psEditionLabel] Verified FullLanguage + ConstrainedLanguage helpers (SemVer 2.0.0, proxy, loopback URL, AV, SHA-256)."

    # ========================================================================
    # 4. Real Functional Security, Anti-Downgrade, Fallback, Redirect & Proxy Suite
    # ========================================================================
    Write-Host "[$psEditionLabel] [4/10] Testing real anti-downgrade, malformed SHA-256, R2->GitHub fallback, redirect downgrade block, curl -g, and dead-proxy fallback..."

    # (4a) Pre-download malformed SHA-256 rejection (0 binary downloads)
    $badShaLocal = Join-Path $tmpDir 'local-badsha'
    New-Item -ItemType Directory -Force -Path $badShaLocal | Out-Null
    $env:LOCALAPPDATA = $badShaLocal
    $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$srvPort"
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"not-a-64-char-hex-digest`"}}}")
    $srvState['ManifestStatus'] = 200
    $srvState['ManifestRedirect'] = ''
    $srvState['ExeRedirect'] = ''
    $srvState['ReqLog'].Clear()

    $badShaRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version')
    $badShaBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    if ($badShaBinReqs.Count -ne 0) {
        throw "Malformed SHA-256 should be rejected BEFORE any binary download, but saw $($badShaBinReqs.Count) binary request(s)."
    }
    if (Test-Path -LiteralPath (Join-Path $badShaLocal 'agent-onboard\bin\agent-onboard.exe')) {
        throw "Malformed SHA-256 must not install binary."
    }

    # (4b) SemVer 2.0.0 anti-downgrade & invalid remote SemVer rejection + -Force override
    $dgLocal = Join-Path $tmpDir 'local-downgrade'
    $dgBinDir = Join-Path $dgLocal 'agent-onboard\bin'
    New-Item -ItemType Directory -Force -Path $dgBinDir | Out-Null
    $dgExe = Join-Path $dgBinDir 'agent-onboard.exe'
    Copy-Item -LiteralPath $exeV20 -Destination $dgExe -Force
    $env:LOCALAPPDATA = $dgLocal
    $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$srvPort"

    # Attempt 1: remote v0.1.4 < installed v0.2.0 -> MUST refuse with 0 binary downloads
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.1.4`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV14Sha`"}}}")
    $srvState['ExeBytes'] = $exeV14Bytes
    $srvState['ReqLog'].Clear()

    $dgRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version')
    $dgBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    if ($dgBinReqs.Count -ne 0) {
        throw "Anti-downgrade failed: expected 0 binary downloads when refusing v0.2.0 -> v0.1.4, got $($dgBinReqs.Count)."
    }
    $stillVer = (& $dgExe --version) -join "`n"
    if ($stillVer -notmatch 'v0\.2\.0') {
        throw "Anti-downgrade failed: installed binary mutated ($stillVer)."
    }

    # Attempt 2: invalid remote SemVer (leading zero v01.02.03) -> MUST refuse with 0 binary downloads
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v01.02.03`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV20Sha`"}}}")
    $srvState['ReqLog'].Clear()
    [void](Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version'))
    $invBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    if ($invBinReqs.Count -ne 0) {
        throw "Invalid SemVer manifest should be rejected with 0 binary downloads, got $($invBinReqs.Count)."
    }

    # Attempt 3: explicit -Force allows v0.2.0 -> v0.1.4 and strips -Force before launching binary
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.1.4`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV14Sha`"}}}")
    $srvState['ExeBytes'] = $exeV14Bytes
    $srvState['ReqLog'].Clear()
    $forceRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('-Force', '--version')
    if ($forceRes['HadErrors'] -or $forceRes['Output'] -notmatch 'v0\.1\.4') {
        throw "-Force override failed: Output='$($forceRes['Output'])' Errors='$($forceRes['Errors'])'"
    }

    # Attempt 4: normal upgrade v0.1.4 -> v0.2.0 succeeds without -Force
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV20Sha`"}}}")
    $srvState['ExeBytes'] = $exeV20Bytes
    $upRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version')
    if ($upRes['HadErrors'] -or $upRes['Output'] -notmatch 'v0\.2\.0') {
        throw "Normal upgrade v0.1.4 -> v0.2.0 failed: Output='$($upRes['Output'])' Errors='$($upRes['Errors'])'"
    }

    # Attempt 4b: prerelease remote manifest v0.3.0-beta.1 refused on stable-only channel without -Force
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.3.0-beta.1`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/agent-onboard.exe`",`"sha256`":`"$exeV20Sha`"}}}")
    $preRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version')
    if (-not $preRes['HadErrors'] -and ($preRes['Info'] -notmatch 'prerelease')) {
        throw "Prerelease manifest v0.3.0-beta.1 should have been rejected: Output='$($preRes['Output'])' Info='$($preRes['Info'])'"
    }

    # (4c) Custom R2 primary mirror -> GitHub Releases mirror fallback (DL-P1-3)
    $customR2Html = Join-Path $tmpDir 'r2-custom\index.html'
    $customR2Ps1 = Join-Path $tmpDir 'r2-custom\install.ps1'
    & $webBuilderPath `
        -OutputPath $customR2Html `
        -ScriptOutputPath $customR2Ps1 `
        -PublicBaseUrl 'https://r2.custom.example.com' `
        -Repo 'dingjiai/agent-onboard' `
        -Version 'v0.2.0'
    $customR2Text = [System.IO.File]::ReadAllText($customR2Ps1, [System.Text.Encoding]::ASCII)
    if ($customR2Text.IndexOf("`$primaryBase = 'https://r2.custom.example.com'", [System.StringComparison]::Ordinal) -lt 0 -or
        $customR2Text.IndexOf('releases/latest/download', [System.StringComparison]::Ordinal) -lt 0) {
        throw "Custom R2 stable install.ps1 dropped primary base / GitHub Releases fallback marker."
    }

    # Test real runtime failover from failing primary mirror (503) to secondary GitHub fallback (application/octet-stream)
    $deadPrimaryPort = Get-FreeLoopbackPort
    $deadListener = [System.Net.HttpListener]::new()
    $deadListener.Prefixes.Add("http://127.0.0.1:$deadPrimaryPort/")
    $deadListener.Start()
    $deadPs = [powershell]::Create()
    $deadAsync = $null
    try {
        [void]$deadPs.AddScript({
            param($L)
            while ($L.IsListening) {
                try {
                    $c = $L.GetContext()
                    $c.Response.StatusCode = 503
                    $c.Response.Close()
                } catch { break }
            }
        }).AddArgument($deadListener)
        $deadAsync = $deadPs.BeginInvoke()

        $srvState['ManifestContentType'] = 'application/octet-stream'
        $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"urls`":[`"http://127.0.0.1:$deadPrimaryPort/agent-onboard.exe`",`"http://127.0.0.1:$srvPort/agent-onboard.exe`"],`"sha256`":`"$exeV20Sha`"}}}")
        $srvState['ExeBytes'] = $exeV20Bytes

        # Rewrite custom R2 script in-memory ONLY to route the 2 mirrors to deadPrimaryPort & srvPort (speeding up 2s retry sleep to 10ms)
        $failoverScript = $customR2Text.
            Replace("'https://r2.custom.example.com'", "'http://127.0.0.1:$deadPrimaryPort'").
            Replace('"https://github.com/$repo/releases/latest/download"', "'http://127.0.0.1:$srvPort'").
            Replace("`$primaryBase -notmatch '^https://'", '$false').
            Replace("`$allowLocalHttp = `$false", "`$allowLocalHttp = `$true").
            Replace('Start-Sleep -Seconds 2', 'Start-Sleep -Milliseconds 10')

        $fbLocal = Join-Path $tmpDir 'local-r2-fallback'
        New-Item -ItemType Directory -Force -Path $fbLocal | Out-Null
        $env:LOCALAPPDATA = $fbLocal
        [System.Environment]::SetEnvironmentVariable('AGENT_ONBOARD_MIRROR', $null, 'Process')

        $fbRes = Invoke-ScriptInRunspace -ScriptText $failoverScript -Arguments @('--version')
        if ($fbRes['HadErrors'] -or $fbRes['Output'] -notmatch 'v0\.2\.0') {
            throw "R2 -> GitHub Releases failover failed: Output='$($fbRes['Output'])' Errors='$($fbRes['Errors'])' Info='$($fbRes['Info'])'"
        }
    } finally {
        $srvState['ManifestContentType'] = 'application/json; charset=utf-8'
        try { $deadListener.Stop() } catch {}
        try { $deadListener.Close() } catch {}
        if ($deadAsync) { try { [void]$deadPs.EndInvoke($deadAsync) } catch {} }
        try { $deadPs.Dispose() } catch {}
    }

    # (4d) HTTPS -> HTTP redirect downgrade block + cross-host 302 redirect block + curl -g / --proto-redir =https
    $redirCheckCode = @"
param([string]`$LiveHttpUrl)
`$ErrorActionPreference = 'Stop'
$($fnMap['Get-Prop'])
$($fnMap['Get-UriText'])
$($fnMap['Test-LoopbackHttpUrl'])
$($fnMap['Assert-SafeResponseUri'])
`$p = @{ Uri = `$LiveHttpUrl; TimeoutSec = 10 }
if (`$PSVersionTable.PSVersion.Major -lt 6) { `$p['UseBasicParsing'] = `$true }
`$realResp = Invoke-WebRequest @p
`$threwDowngrade = & {
    try {
        Assert-SafeResponseUri -RequestedUrl 'https://get.dingjiai.com/manifest.json' -WebResponse `$realResp -AllowLocalHttp `$false
        return `$false
    } catch {
        return ("`$_" -match 'HTTPS->HTTP redirect downgrade')
    }
}
if (-not `$threwDowngrade) { throw 'Assert-SafeResponseUri failed to block HTTPS->HTTP downgrade on real WebResponse.' }
'OK'
"@
    foreach ($mode in @('FullLanguage', 'ConstrainedLanguage')) {
        $rcRes = Invoke-ScriptInRunspace -ScriptText $redirCheckCode -Arguments @("http://127.0.0.1:$srvPort/manifest.json") -LanguageMode $mode
        if ($rcRes['HadErrors'] -or $rcRes['Output'] -ne 'OK') {
            throw "HTTPS->HTTP redirect check failed in ${mode}: Output='$($rcRes['Output'])' Errors='$($rcRes['Errors'])'"
        }
    }

    # Real end-to-end HTTP 302 redirect from allowlisted 127.0.0.1 -> non-allowlisted 127.0.0.2
    $evilTcp = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Parse('127.0.0.2'), 0)
    $evilTcp.Start()
    $evilPort = $evilTcp.LocalEndpoint.Port
    $evilPs = [powershell]::Create()
    $evilAsync = $null
    try {
        [void]$evilPs.AddScript({
            param($Tcp, $Payload)
            while ($true) {
                $client = $null
                try { $client = $Tcp.AcceptTcpClient() } catch { break }
                try {
                    $s = $client.GetStream()
                    $r = [System.IO.StreamReader]::new($s, [System.Text.Encoding]::ASCII, $false, 1024, $true)
                    while ($true) {
                        $ln = $r.ReadLine()
                        if ($null -eq $ln -or $ln -eq '') { break }
                    }
                    $hdr = [System.Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Type: application/octet-stream`r`nContent-Length: $($Payload.Length)`r`nConnection: close`r`n`r`n")
                    $s.Write($hdr, 0, $hdr.Length)
                    $s.Write($Payload, 0, $Payload.Length)
                    $s.Flush()
                } catch {} finally {
                    $client.Close()
                }
            }
        }).AddArgument($evilTcp).AddArgument($exeV20Bytes)
        $evilAsync = $evilPs.BeginInvoke()

        $redirLocal = Join-Path $tmpDir 'local-redir-block'
        New-Item -ItemType Directory -Force -Path $redirLocal | Out-Null
        $env:LOCALAPPDATA = $redirLocal
        $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$srvPort"
        $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"url`":`"http://127.0.0.1:$srvPort/redir.exe`",`"sha256`":`"$exeV20Sha`"}}}")
        $srvState['ExeRedirect'] = "http://127.0.0.2:$evilPort/evil.exe"

        $fastRedirScript = $installScriptText.Replace('Start-Sleep -Seconds 2', 'Start-Sleep -Milliseconds 10')
        [void](Invoke-ScriptInRunspace -ScriptText $fastRedirScript -Arguments @('--version'))
        if (Test-Path -LiteralPath (Join-Path $redirLocal 'agent-onboard\bin\agent-onboard.exe')) {
            throw "302 redirect to non-allowlisted host 127.0.0.2 should have been blocked!"
        }
        $redirParts = @(Get-ChildItem -LiteralPath (Join-Path $redirLocal 'agent-onboard\bin') -Filter '*.part*' -ErrorAction SilentlyContinue)
        if ($redirParts.Count -gt 0) {
            throw "Blocked 302 redirect left .part file(s) behind: $($redirParts.Name -join ', ')"
        }
    } finally {
        $srvState['ExeRedirect'] = ''
        try { $evilTcp.Stop() } catch {}
        if ($evilAsync) { try { [void]$evilPs.EndInvoke($evilAsync) } catch {} }
        try { $evilPs.Dispose() } catch {}
    }

    # Verify Invoke-CurlDirect argv (-g, --proto =https, --proto-redir =https, --) & insecure mirror rejection
    $mockCurlLog = Join-Path $tmpDir 'mock-curl.log'
    $mockCurlCmd = Join-Path $tmpDir 'mock-curl.cmd'
    [System.IO.File]::WriteAllText($mockCurlCmd, "@echo off`r`necho %*>> `"$mockCurlLog`"`r`necho {`"ok`":true}`r`nexit /b 0`r`n", [System.Text.Encoding]::ASCII)
    $curlArgTestCode = @"
param([string]`$CurlCmd)
$($fnMap['Invoke-CurlDirect'])
`$null = Invoke-CurlDirect -CurlPath `$CurlCmd -Url 'https://get.dingjiai.com/manifest.json' -MaxTime 15
`$null = Invoke-CurlDirect -CurlPath `$CurlCmd -Url 'http://[::1]:18999/manifest.json' -MaxTime 15
'OK'
"@
    $curlRes = Invoke-ScriptInRunspace -ScriptText $curlArgTestCode -Arguments @($mockCurlCmd)
    if ($curlRes['HadErrors']) { throw "Invoke-CurlDirect test failed: $($curlRes['Errors'])" }
    $curlLogLines = [System.IO.File]::ReadAllLines($mockCurlLog)
    if ($curlLogLines.Count -ne 2 -or
        $curlLogLines[0] -notmatch '-g\b.*--proto =https --proto-redir =https -- https://get\.dingjiai\.com/manifest\.json' -or
        $curlLogLines[1] -notmatch '-g\b.*--proto =http,https --proto-redir =https -- http://\[::1\]:18999/manifest\.json') {
        throw "Invoke-CurlDirect missing required -g / --proto-redir / -- flags: $($curlLogLines -join ' | ')"
    }

    $insecLocal = Join-Path $tmpDir 'local-insecure-mirror'
    New-Item -ItemType Directory -Force -Path $insecLocal | Out-Null
    $env:LOCALAPPDATA = $insecLocal
    $env:AGENT_ONBOARD_MIRROR = 'http://remote.attacker.invalid'
    [void](Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version'))
    if (Test-Path -LiteralPath (Join-Path $insecLocal 'agent-onboard\bin\agent-onboard.exe')) {
        throw "Remote http:// AGENT_ONBOARD_MIRROR must be rejected!"
    }

    # (4e) Real Try-EnableDirectFallback execution & DefaultWebProxy restoration (zero HKCU mutation!)
    $closedProxyPort = Get-FreeLoopbackPort
    $proxyFbCode = @"
param([int]`$ClosedPort)
$($fnMap['Get-Prop'])
$($fnMap['Parse-ProxyEndpoint'])
$($fnMap['Resolve-WinInetProxyTarget'])
$($fnMap['Test-TcpEndpoint'])
$($fnMap['Try-EnableDirectFallback'])

`$deadReg = [pscustomobject]@{ ProxyEnable = 1; ProxyServer = "127.0.0.1:`$ClosedPort" }
`$netErr = '{"Exception":{"Message":"Unable to connect"}}' | ConvertFrom-Json

`$clmFb = Try-EnableDirectFallback -ErrRecord `$netErr -Attempt 2 -LangMode 'ConstrainedLanguage' -RegProps `$deadReg
if (`$PSVersionTable.PSVersion.Major -ge 6) {
    if (`$null -eq `$clmFb -or `$clmFb['Mode'] -ne 'noproxy' -or `$clmFb['ChangedWebProxy']) {
        throw 'Expected PS 7+ CLM dead-proxy fallback to select native -NoProxy.'
    }
    `$pwshFb = Try-EnableDirectFallback -ErrRecord `$netErr -Attempt 1 -LangMode 'FullLanguage' -RegProps `$deadReg
    if (`$null -eq `$pwshFb -or `$pwshFb['Mode'] -ne 'noproxy' -or `$pwshFb['ChangedWebProxy']) {
        throw 'Expected PS 7+ FullLanguage dead-proxy fallback to select -NoProxy without mutating DefaultWebProxy.'
    }
} else {
    if (`$null -eq `$clmFb -or `$clmFb['Mode'] -ne 'curl' -or -not `$clmFb['CurlExe']) {
        throw 'Expected PS 5.1 CLM dead-proxy fallback to select curl.exe.'
    }
    `$orig = [Net.WebRequest]::DefaultWebProxy
    try {
        `$sentinel = [System.Net.WebProxy]::new('http://127.0.0.1:9')
        foreach (`$initProxy in @(`$sentinel, `$null)) {
            [Net.WebRequest]::DefaultWebProxy = `$initProxy
            `$fb = Try-EnableDirectFallback -ErrRecord `$netErr -Attempt 1 -LangMode 'FullLanguage' -RegProps `$deadReg
            if (`$null -eq `$fb -or `$fb['Mode'] -ne 'emptyproxy' -or -not `$fb['ChangedWebProxy']) {
                throw 'Expected PS 5.1 FullLanguage dead-proxy fallback to return emptyproxy.'
            }
            if (`$null -eq [Net.WebRequest]::DefaultWebProxy) {
                throw 'Expected non-null empty web proxy while fallback is active.'
            }
            [Net.WebRequest]::DefaultWebProxy = `$fb['OrigWebProxy']
            if (`$null -eq `$initProxy) {
                if (`$null -ne [Net.WebRequest]::DefaultWebProxy) {
                    throw 'Failed to restore null DefaultWebProxy.'
                }
            } elseif (-not [object]::ReferenceEquals([Net.WebRequest]::DefaultWebProxy, `$initProxy)) {
                throw 'Failed to restore sentinel DefaultWebProxy.'
            }
        }
    } finally {
        [Net.WebRequest]::DefaultWebProxy = `$orig
    }
}
'OK'
"@
    $pfbRes = Invoke-ScriptInRunspace -ScriptText $proxyFbCode -Arguments @("$closedProxyPort")
    if ($pfbRes['HadErrors'] -or $pfbRes['Output'] -ne 'OK') {
        throw "Real Try-EnableDirectFallback verification failed: Output='$($pfbRes['Output'])' Errors='$($pfbRes['Errors'])'"
    }

    # ========================================================================
    # 5. Test-TcpEndpoint against live & closed loopback listeners (IPv4 + IPv6)
    # ========================================================================
    Write-Host "[$psEditionLabel] [5/10] Testing Test-TcpEndpoint (IPv4 + IPv6)..."
    $tcpTestCode = @"
$($fnMap['Test-TcpEndpoint'])
`$v4Listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
`$v6Listener = `$null
try {
    `$v4Listener.Start()
    `$v4Port = `$v4Listener.LocalEndpoint.Port
    if (-not (Test-TcpEndpoint -TargetHost '127.0.0.1' -Port `$v4Port -TimeoutMs 500)) {
        throw "Test-TcpEndpoint returned false for live IPv4 listener 127.0.0.1:`$v4Port"
    }
    `$v4Listener.Stop()
    `$sw = [System.Diagnostics.Stopwatch]::StartNew()
    `$v4Closed = Test-TcpEndpoint -TargetHost '127.0.0.1' -Port `$v4Port -TimeoutMs 500
    `$sw.Stop()
    if (`$v4Closed) {
        throw "Test-TcpEndpoint returned true for closed IPv4 port `$v4Port"
    }
    if (`$sw.ElapsedMilliseconds -gt 2000) {
        throw "Test-TcpEndpoint on closed IPv4 port took too long (`$(`$sw.ElapsedMilliseconds) ms)"
    }
    if ([System.Net.Sockets.Socket]::OSSupportsIPv6) {
        `$v6Listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::IPv6Loopback, 0)
        `$v6Listener.Start()
        `$v6Port = `$v6Listener.LocalEndpoint.Port
        `$v6Blocked = `$false
        `$v6Probe = [System.Net.Sockets.TcpClient]::new([Net.Sockets.AddressFamily]::InterNetworkV6)
        try {
            `$v6Probe.Connect([System.Net.IPAddress]::IPv6Loopback, `$v6Port)
        } catch {
            `$inner = if (`$_.Exception.InnerException) { `$_.Exception.InnerException } else { `$_.Exception }
            if (`$inner -is [System.Net.Sockets.SocketException] -and `$inner.SocketErrorCode -eq [System.Net.Sockets.SocketError]::AccessDenied) {
                `$v6Blocked = `$true
            } else {
                throw
            }
        } finally {
            try { `$v6Probe.Close() } catch {}
        }
        if (-not `$v6Blocked) {
            if (-not (Test-TcpEndpoint -TargetHost '::1' -Port `$v6Port -TimeoutMs 500)) {
                throw "Test-TcpEndpoint returned false for live IPv6 listener [::1]:`$v6Port"
            }
        }
        `$v6Listener.Stop()
        if (Test-TcpEndpoint -TargetHost '::1' -Port `$v6Port -TimeoutMs 500) {
            throw "Test-TcpEndpoint returned true for closed IPv6 port `$v6Port"
        }
    }
} finally {
    try { `$v4Listener.Stop() } catch {}
    if (`$v6Listener) { try { `$v6Listener.Stop() } catch {} }
}
'OK'
"@
    $tcpRes = Invoke-ScriptInRunspace -ScriptText $tcpTestCode
    if ($tcpRes['HadErrors'] -or $tcpRes['Output'] -ne 'OK') {
        throw "Test-TcpEndpoint failed: Output='$($tcpRes['Output'])' Errors='$($tcpRes['Errors'])'"
    }

    # ========================================================================
    # 6. Move-FileWithRetry Defender-style transient lock test
    # ========================================================================
    Write-Host "[$psEditionLabel] [6/10] Testing Move-FileWithRetry under transient file lock..."
    $lockSrc = Join-Path $tmpDir 'locked.part'
    $lockDst = Join-Path $tmpDir 'target.exe'
    [System.IO.File]::WriteAllText($lockSrc, 'payload')
    $fsLock = [System.IO.File]::Open($lockSrc, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, [System.IO.FileShare]::ReadWrite)
    $unlockPs = [powershell]::Create()
    $unlockAsync = $null
    try {
        [void]$unlockPs.AddScript({
            param($Stream)
            Start-Sleep -Milliseconds 350
            $Stream.Dispose()
        }).AddArgument($fsLock)
        $unlockAsync = $unlockPs.BeginInvoke()

        $moveRes = Invoke-ScriptInRunspace -ScriptText "$($fnMap['Move-FileWithRetry'])`nMove-FileWithRetry -Src '$lockSrc' -Dst '$lockDst' -MaxAttempts 5 -BaseDelayMs 250`n'OK'"
        [void]$unlockPs.EndInvoke($unlockAsync)
        if ($moveRes['HadErrors'] -or -not (Test-Path -LiteralPath $lockDst) -or (Test-Path -LiteralPath $lockSrc)) {
            throw "Move-FileWithRetry failed: $($moveRes['Errors'])"
        }
    } finally {
        try { $fsLock.Dispose() } catch {}
        try { $unlockPs.Dispose() } catch {}
    }

    # ========================================================================
    # 7. Loopback ConstrainedLanguageMode E2E (cache hit + blocked certutil)
    # ========================================================================
    Write-Host "[$psEditionLabel] [7/10] Testing loopback ConstrainedLanguageMode E2E..."
    $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$srvPort"
    $srvState['ManifestBytes'] = [System.Text.Encoding]::UTF8.GetBytes("{`"version`":`"v0.2.0`",`"artifacts`":{`"windows/$arch`":{`"urls`":[`"http://127.0.0.1:$srvPort/m1/agent-onboard.exe`",`"http://127.0.0.1:$srvPort/m2/agent-onboard.exe`"],`"sha256`":`"$exeV20Sha`"}}}")
    $srvState['ExeBytes'] = $exeV20Bytes
    $srvState['ExeRedirect'] = ''

    $clmLocalOk = Join-Path $tmpDir ("clm-ok-$([char]0x6D4B)$([char]0x8BD5) [1] dir")
    New-Item -ItemType Directory -Force -Path $clmLocalOk | Out-Null
    $env:LOCALAPPDATA = $clmLocalOk
    $srvState['ReqLog'].Clear()
    for ($run = 1; $run -le 2; $run++) {
        $cRes = Invoke-ScriptInRunspace -ScriptText $installScriptText -Arguments @('--version') -LanguageMode 'ConstrainedLanguage'
        if ($cRes['HadErrors'] -or $cRes['Output'] -notmatch 'agent-onboard\s+v0\.2\.0') {
            throw "CLM E2E run $run failed: Output='$($cRes['Output'])' Errors='$($cRes['Errors'])'"
        }
    }
    $okBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    $clmExeOk = Join-Path $clmLocalOk 'agent-onboard\bin\agent-onboard.exe'
    $clmOkParts = @(Get-ChildItem -LiteralPath (Join-Path $clmLocalOk 'agent-onboard\bin') -Filter '*.part*' -ErrorAction SilentlyContinue)
    if ($okBinReqs.Count -ne 1 -or -not (Test-Path -LiteralPath $clmExeOk) -or $clmOkParts.Count -gt 0) {
        throw "CLM download+cache hit check failed (downloads=$($okBinReqs.Count), parts=$($clmOkParts.Count))."
    }

    $blockedScript = $installScriptText.Replace('System32\certutil.exe', 'System32\nonexistent-certutil.exe')
    if ($blockedScript -eq $installScriptText) {
        throw "Failed to inject nonexistent certutil.exe path for CLM fast-fail test."
    }
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        # On PS 7+, compiled Get-FileHash works in CLM; shadow Get-FileHash inside the script to exercise certutil fast-fail.
        $blockedScript = $blockedScript.Replace("function Get-FileSha256 {", "function Get-FileHash { throw 'Simulated JEA restriction' }`n    function Get-FileSha256 {")
    }
    $clmLocalFail = Join-Path $tmpDir ("clm-fail-$([char]0x6D4B)$([char]0x8BD5) [1] dir")
    New-Item -ItemType Directory -Force -Path $clmLocalFail | Out-Null
    $env:LOCALAPPDATA = $clmLocalFail
    $srvState['ReqLog'].Clear()
    $fRes = Invoke-ScriptInRunspace -ScriptText $blockedScript -Arguments @('--version') -LanguageMode 'ConstrainedLanguage'
    $failBinReqs = @($srvState['ReqLog'] | Where-Object { $_ -notlike '*/manifest.json' })
    $clmExeFail = Join-Path $clmLocalFail 'agent-onboard\bin\agent-onboard.exe'
    $clmFailParts = @(Get-ChildItem -LiteralPath (Join-Path $clmLocalFail 'agent-onboard\bin') -Filter '*.part*' -ErrorAction SilentlyContinue)
    if ($failBinReqs.Count -ne 1 -or $clmFailParts.Count -gt 0 -or (Test-Path -LiteralPath $clmExeFail)) {
        throw "CLM blocked-certutil fast-fail failed (downloads=$($failBinReqs.Count), parts=$($clmFailParts.Count))."
    }
    if ($fRes['Info'] -notmatch '\[Restricted Shell\]') {
        throw "CLM blocked-certutil fast-fail missing [Restricted Shell] guidance: $($fRes['Info'])"
    }

    # ========================================================================
    # 8. scripts/publish-r2.ps1 Atomic 5-Secret Gate & Transient Retry/Backoff
    # ========================================================================
    Write-Host "[$psEditionLabel] [8/10] Testing scripts/publish-r2.ps1 secret atomicity & upload retry/backoff..."
    $ghOut0 = Join-Path $tmpDir 'gh-out-0.txt'
    & $publishR2Path -Mode validate -GithubOutputPath $ghOut0
    $ghOut0Text = [System.IO.File]::ReadAllText($ghOut0)
    if ($ghOut0Text -notmatch 'r2_enabled=false') {
        throw "Expected r2_enabled=false when 0/5 R2 secrets are configured, got: $ghOut0Text"
    }

    # Partial config (1/5 and 4/5) MUST fail fast
    $env:R2_PUBLIC_BASE_URL = 'https://get.dingjiai.com'
    $partialFailed = $false
    try {
        & $publishR2Path -Mode validate
    } catch {
        if ("$_" -match 'Partial Cloudflare R2 configuration detected \(1/5') {
            $partialFailed = $true
        }
    }
    if (-not $partialFailed) {
        throw "publish-r2.ps1 failed to reject partial 1/5 R2 secret configuration."
    }

    # Full 5/5 config + transient failure on attempt 1 -> retry succeeds on attempt 2
    $r2Dist = Join-Path $tmpDir 'r2-dist'
    New-Item -ItemType Directory -Force -Path $r2Dist | Out-Null
    foreach ($fn in @(
        'agent-onboard.exe',
        'agent-onboard-x64.zip',
        'agent-onboard-darwin-amd64',
        'agent-onboard-linux-amd64',
        'checksums.txt',
        'manifest.json',
        'install.ps1',
        'install.sh',
        'index.html'
    )) {
        $content = if ($fn -eq 'manifest.json') { '{"version":"v0.2.0"}' } else { "dummy-$fn" }
        [System.IO.File]::WriteAllText((Join-Path $r2Dist $fn), $content)
    }
    $awsCounterFile = Join-Path $tmpDir 'aws-flaky.once'
    $awsLogFile = Join-Path $tmpDir 'aws-calls.log'
    $mockAwsCmd = Join-Path $tmpDir 'mock-aws.cmd'
    $mockAwsBody = @"
@echo off
echo %*>> "$awsLogFile"
if "%~1"=="s3api" if "%~2"=="head-object" goto head_missing
if "%~1"=="s3" if "%~2"=="cp" if "%~3"=="s3://agent-onboard-dist/manifest.json" goto live_missing
if not exist "$awsCounterFile" goto flaky_once
exit /b 0
:head_missing
echo An error occurred (404) when calling the HeadObject operation: Not Found 1>&2
exit /b 1
:live_missing
echo fatal error: An error occurred (404) when calling the HeadObject operation: Key "manifest.json" does not exist 1>&2
exit /b 1
:flaky_once
echo 1> "$awsCounterFile"
echo simulated transient 503 SlowDown 1>&2
exit /b 1
"@
    [System.IO.File]::WriteAllText($mockAwsCmd, $mockAwsBody, [System.Text.Encoding]::ASCII)

    $env:R2_PUBLIC_BASE_URL = 'https://get.dingjiai.com'
    $env:R2_ACCOUNT_ID = 'acct123456'
    $env:R2_ACCESS_KEY_ID = 'test-ak'
    $env:R2_SECRET_ACCESS_KEY = 'test-sk'
    $env:R2_BUCKET = 'agent-onboard-dist'

    # Reject prerelease & malformed tags on R2 publish
    foreach ($badR2Ver in @('v0.3.0-rc.1', 'v01.02.03')) {
        $r2Rejected = $false
        try {
            & $publishR2Path -Mode promote-channel -Version $badR2Ver -DistDir $r2Dist -AwsCliPath $mockAwsCmd -MaxAttempts 1 -BaseDelayMs 0
        } catch {
            if ("$_" -match 'only stable SemVer') { $r2Rejected = $true }
        }
        if (-not $r2Rejected) {
            throw "publish-r2.ps1 failed to reject non-stable/malformed version '$badR2Ver'."
        }
    }

    & $publishR2Path -Mode upload-versioned -Version 'v0.2.0' -DistDir $r2Dist -Arches @('amd64') -AwsCliPath $mockAwsCmd -MaxAttempts 3 -BaseDelayMs 20
    & $publishR2Path -Mode promote-channel -Version 'v0.2.0' -DistDir $r2Dist -AwsCliPath $mockAwsCmd -MaxAttempts 3 -BaseDelayMs 20

    $awsCalls = [System.IO.File]::ReadAllLines($awsLogFile)
    # 6 head-object checks + 6 versioned uploads (+1 retry = 7) + 1 live manifest read + 4 channel pointers = 18 calls
    if ($awsCalls.Count -ne 18) {
        throw "Expected 18 aws invocations (6 head-object + 10 uploads + 1 retry + 1 live manifest check), got $($awsCalls.Count)."
    }
    # Last promoted pointer must be manifest.json (after install.ps1, install.sh, and index.html)
    if ($awsCalls[-1] -notmatch 's3://agent-onboard-dist/manifest\.json') {
        throw "Expected manifest.json to be promoted last, got: $($awsCalls[-1])"
    }

    # Anti-downgrade guard: if live R2 manifest is v0.2.5, promoting v0.2.0 must fail with zero uploads
    $mockAwsLiveLog = Join-Path $tmpDir 'aws-live-calls.log'
    $mockAwsLiveCmd = Join-Path $tmpDir 'mock-aws-live.cmd'
    $mockAwsLiveBody = @"
@echo off
echo %*>> "$mockAwsLiveLog"
if "%~3"=="s3://agent-onboard-dist/manifest.json" (
  echo {"version":"v0.2.5"}> "%~4"
  exit /b 0
)
exit /b 0
"@
    [System.IO.File]::WriteAllText($mockAwsLiveCmd, $mockAwsLiveBody, [System.Text.Encoding]::ASCII)
    $r2DowngradeBlocked = $false
    try {
        & $publishR2Path -Mode promote-channel -Version 'v0.2.0' -DistDir $r2Dist -AwsCliPath $mockAwsLiveCmd -MaxAttempts 1 -BaseDelayMs 0
    } catch {
        if ("$_" -match 'Refusing R2 channel downgrade') { $r2DowngradeBlocked = $true }
    }
    if (-not $r2DowngradeBlocked) {
        throw "publish-r2.ps1 failed to block R2 channel downgrade (v0.2.0 vs live v0.2.5)."
    }
    $liveCalls = [System.IO.File]::ReadAllLines($mockAwsLiveLog)
    if ($liveCalls.Count -ne 1) {
        throw "Downgrade check must abort before any upload, got $($liveCalls.Count) aws calls."
    }
    foreach ($r2Name in @('R2_PUBLIC_BASE_URL', 'R2_ACCOUNT_ID', 'R2_ACCESS_KEY_ID', 'R2_SECRET_ACCESS_KEY', 'R2_BUCKET')) {
        [System.Environment]::SetEnvironmentVariable($r2Name, $null, 'Process')
    }

    # ========================================================================
    # 9. Dry-Run Release Build & Package + Literal Signer Subject & ldflags
    # ========================================================================
    Write-Host "[$psEditionLabel] [9/10] Testing scripts/build-release.ps1 dry-run, SemVer validation & strict ldflags stamping..."
    $badTagRejected = $false
    try {
        & $releaseBuilderPath -Phase build -Version 'v01.02.03' -OutputDir (Join-Path $tmpDir 'bad-rel') -VerifySignedMode none
    } catch {
        if ("$_" -match 'strict SemVer 2\.0\.0') { $badTagRejected = $true }
    }
    if (-not $badTagRejected) {
        throw "build-release.ps1 failed to reject leading-zero SemVer v01.02.03."
    }

    $relDir = Join-Path $tmpDir 'release-dist'
    New-Item -ItemType Directory -Force -Path $relDir | Out-Null
    & $releaseBuilderPath `
        -Phase all `
        -Version 'v0.0.0-ci' `
        -OutputDir $relDir `
        -PublicBaseUrl 'https://get.dingjiai.com' `
        -VerifySignedMode none `
        -ExpectedSignerSubject 'SignPath Foundation'

    $leftoverSyso = @(Get-ChildItem -LiteralPath (Join-Path $repoRoot 'cmd\agent-onboard') -Filter '*.syso' -ErrorAction SilentlyContinue)
    if ($leftoverSyso.Count -gt 0) {
        throw "Unexpected leftover .syso file(s): $($leftoverSyso.Name -join ', ')"
    }

    $expectedReleaseFiles = [ordered]@{
        'amd64' = @{ Exe = 'agent-onboard.exe'; Zip = 'agent-onboard-x64.zip' }
        'arm64' = @{ Exe = 'agent-onboard-arm64.exe'; Zip = 'agent-onboard-arm64.zip' }
    }
    $checksumsText = Get-Content -LiteralPath (Join-Path $relDir 'checksums.txt') -Raw
    foreach ($a in @('amd64', 'arm64')) {
        $exeName = $expectedReleaseFiles[$a]['Exe']
        $zipName = $expectedReleaseFiles[$a]['Zip']
        $exePath = Join-Path $relDir $exeName
        if (-not (Test-Path -LiteralPath $exePath)) { throw "Missing exe: $exePath" }
        $zipPath = Join-Path $relDir $zipName
        if (-not (Test-Path -LiteralPath $zipPath)) { throw "Missing zip: $zipPath" }
        if ($checksumsText -notmatch ("(?m)^[0-9a-f]{64}  " + [regex]::Escape($exeName) + "\r?$")) {
            throw "checksums.txt missing entry for $exeName"
        }
        if ($checksumsText -notmatch ("(?m)^[0-9a-f]{64}  " + [regex]::Escape($zipName) + "\r?$")) {
            throw "checksums.txt missing entry for $zipName"
        }
        $zip = [System.IO.Compression.ZipFile]::OpenRead($zipPath)
        try {
            $entries = @($zip.Entries | ForEach-Object { $_.FullName })
        } finally {
            $zip.Dispose()
        }
        foreach ($req in @('agent-onboard.exe', 'LICENSE', 'README.md', 'README.en.md')) {
            if ($entries -notcontains $req) {
                throw "Zip $zipPath missing required entry '$req' (found: $($entries -join ', '))"
            }
        }
    }

    $relManifest = Get-Content -LiteralPath (Join-Path $relDir 'manifest.json') -Raw | ConvertFrom-Json
    if ($relManifest.version -ne 'v0.0.0-ci') {
        throw "Unexpected manifest version: $($relManifest.version)"
    }
    foreach ($a in @('amd64', 'arm64')) {
        $exeName = $expectedReleaseFiles[$a]['Exe']
        $zipName = $expectedReleaseFiles[$a]['Zip']
        $art = $relManifest.artifacts."windows/$a"
        if (-not $art.url -or ($art.sha256 -notmatch '^[0-9a-f]{64}$') -or -not $art.zip.url -or ($art.zip.sha256 -notmatch '^[0-9a-f]{64}$')) {
            throw "Incomplete manifest artifact entry for windows/$a"
        }
        if (-not $art.url.EndsWith("/releases/v0.0.0-ci/$exeName")) {
            throw "Unexpected manifest exe url for windows/${a}: $($art.url)"
        }
        if (-not $art.zip.url.EndsWith("/releases/v0.0.0-ci/$zipName")) {
            throw "Unexpected manifest zip url for windows/${a}: $($art.zip.url)"
        }
    }
    foreach ($uOS in @('darwin', 'linux')) {
        foreach ($a in @('amd64', 'arm64')) {
            $uBin = "agent-onboard-$uOS-$a"
            if (-not (Test-Path -LiteralPath (Join-Path $relDir $uBin))) {
                throw "Missing Unix release binary: $uBin"
            }
            if ($checksumsText -notmatch ("(?m)^[0-9a-f]{64}  " + [regex]::Escape($uBin) + "\r?$")) {
                throw "checksums.txt missing entry for $uBin"
            }
            $uArt = $relManifest.artifacts."$uOS/$a"
            if (-not $uArt.url -or ($uArt.sha256 -notmatch '^[0-9a-f]{64}$') -or -not $uArt.url.EndsWith("/releases/v0.0.0-ci/$uBin")) {
                throw "Incomplete manifest artifact entry for $uOS/$a"
            }
        }
    }

    # Contract test: execute scripts/install.sh's actual python3 / jq / awk parser blocks against generated manifest.json
    $relManifestPath = Join-Path $relDir 'manifest.json'
    $shSrc = [System.IO.File]::ReadAllText($shellInstallScriptPath, [System.Text.Encoding]::ASCII)
    $pyMatch = [regex]::Match($shSrc, "(?s)<<'PYEOF'\n(.*?)\nPYEOF")
    $jqMatch = [regex]::Match($shSrc, "(?s)jq -r --arg p `"\`$PLATFORM`" '\n(.*?)\n  ' `"\`$MANIFEST_FILE`"")
    $awkMatch = [regex]::Match($shSrc, "(?s)awk -v plat=`"\`$PLATFORM`" '\n(.*?)\n  ' `"\`$MANIFEST_FILE`"")
    if (-not $pyMatch.Success -or -not $jqMatch.Success -or -not $awkMatch.Success) {
        throw "Failed to extract python3/jq/awk manifest parser blocks from scripts/install.sh"
    }
    $installShPlatforms = @('darwin/amd64', 'linux/arm64')
    $parserHits = 0

    $awkExe = (Get-Command awk -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source -First 1)
    if (-not $awkExe) {
        foreach ($cand in @('C:\Program Files\Git\usr\bin\awk.exe', 'C:\Program Files (x86)\Git\usr\bin\awk.exe')) {
            if (Test-Path -LiteralPath $cand) { $awkExe = $cand; break }
        }
    }
    if ($awkExe) {
        $awkFile = Join-Path $tmpDir 'install_sh_parser.awk'
        [System.IO.File]::WriteAllText($awkFile, $awkMatch.Groups[1].Value, [System.Text.UTF8Encoding]::new($false))
        foreach ($plat in $installShPlatforms) {
            $exp = $relManifest.artifacts.$plat
            $lines = @(& $awkExe -v "plat=$plat" -f $awkFile $relManifestPath)
            if ($LASTEXITCODE -ne 0 -or $lines.Count -lt 3 -or $lines[0] -ne $relManifest.version -or $lines[1] -ne $exp.url -or $lines[2] -ne $exp.sha256.ToLowerInvariant()) {
                throw "install.sh awk parser contract failed for ${plat}: got=$($lines -join '|')"
            }
        }
        $parserHits++
    }

    $pyExe = $null
    foreach ($cmdName in @('python3', 'python')) {
        $found = Get-Command $cmdName -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source -First 1
        if ($found -and ($found -notmatch 'WindowsApps\\python3?\.exe$')) { $pyExe = $found; break }
    }
    if ($pyExe) {
        $pyFile = Join-Path $tmpDir 'install_sh_parser.py'
        [System.IO.File]::WriteAllText($pyFile, $pyMatch.Groups[1].Value, [System.Text.UTF8Encoding]::new($false))
        foreach ($plat in $installShPlatforms) {
            $exp = $relManifest.artifacts.$plat
            $lines = @(& $pyExe $pyFile $relManifestPath $plat)
            if ($LASTEXITCODE -ne 0 -or $lines.Count -lt 3 -or $lines[0] -ne $relManifest.version -or $lines[1] -ne $exp.url -or $lines[2] -ne $exp.sha256.ToLowerInvariant()) {
                throw "install.sh python3 parser contract failed for ${plat}: got=$($lines -join '|')"
            }
        }
        $parserHits++
    }

    $jqExe = (Get-Command jq -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source -First 1)
    if ($jqExe) {
        $jqFile = Join-Path $tmpDir 'install_sh_parser.jq'
        [System.IO.File]::WriteAllText($jqFile, $jqMatch.Groups[1].Value.Trim(), [System.Text.UTF8Encoding]::new($false))
        foreach ($plat in $installShPlatforms) {
            $exp = $relManifest.artifacts.$plat
            $lines = @(& $jqExe -r --arg p $plat -f $jqFile $relManifestPath)
            if ($LASTEXITCODE -ne 0 -or $lines.Count -lt 3 -or $lines[0] -ne $relManifest.version -or $lines[1] -ne $exp.url -or $lines[2] -ne $exp.sha256.ToLowerInvariant()) {
                throw "install.sh jq parser contract failed for ${plat}: got=$($lines -join '|')"
            }
        }
        $parserHits++
    }
    if ($parserHits -eq 0) {
        throw "No awk/python3/jq runtime found to execute install.sh manifest contract test."
    }

    # ========================================================================
    # 10. Pure Web/Script Dual-Output Builder + Edge User-Agent Routing Verification
    # ========================================================================
    Write-Host "[$psEditionLabel] [10/10] Testing scripts/build-web.ps1 stable-only separation & User-Agent routing..."
    $webOutDir = Join-Path $tmpDir 'web-dist'
    $stableHtml = Join-Path $webOutDir 'index.html'
    $stablePs1 = Join-Path $webOutDir 'install.ps1'
    $stableSh = Join-Path $webOutDir 'install.sh'

    # Reject prerelease version on public landing page builder
    $webPreRejected = $false
    try {
        & $webBuilderPath -OutputPath $stableHtml -ScriptOutputPath $stablePs1 -Version 'v0.0.0-ci'
    } catch {
        if ("$_" -match 'stable SemVer') { $webPreRejected = $true }
    }
    if (-not $webPreRejected) {
        throw "build-web.ps1 failed to reject prerelease version v0.0.0-ci."
    }

    & $webBuilderPath -OutputPath $stableHtml -ScriptOutputPath $stablePs1 -ShellOutputPath $stableSh -Version 'v0.0.0'
    $shOutBytes = Assert-AsciiNoBomFile -Path $stableSh -Label $stableSh
    if ([System.Array]::IndexOf($shOutBytes, [byte]0x0D) -ge 0) {
        throw "Generated shell script $stableSh must use LF line endings only."
    }

    $stableHtmlText = [System.IO.File]::ReadAllText($stableHtml, [System.Text.Encoding]::UTF8)
    if (-not $stableHtmlText.StartsWith('<!DOCTYPE html>', [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Expected clean <!DOCTYPE html> in $stableHtml."
    }
    if ($stableHtmlText.IndexOf('<#', [System.StringComparison]::Ordinal) -ge 0) {
        throw "Landing page $stableHtml must contain zero PowerShell polyglot block comments."
    }
    foreach ($seoMarker in @('application/ld+json', 'Codex CLI', 'Claude Code', 'index, follow', '<table', '<details', '/llms.txt', 'data-i18n="dlArm64"', 'aria-pressed="true"')) {
        if ($stableHtmlText.IndexOf($seoMarker, [System.StringComparison]::Ordinal) -lt 0) {
            throw "Stable landing page missing required SEO/GEO/a11y marker '$seoMarker'."
        }
    }
    $workerJsText = [System.IO.File]::ReadAllText($workerJsPath, [System.Text.Encoding]::UTF8)
    foreach ($workerMarker in @('X-Frame-Options', 'Referrer-Policy', 'strict-origin-when-cross-origin', 'agent-onboard login', 'install.sh', 'releases\/[A-Za-z0-9._+-]+\/[A-Za-z0-9._-]+')) {
        if ($workerJsText.IndexOf($workerMarker, [System.StringComparison]::Ordinal) -lt 0) {
            throw "web/worker.js missing required contract marker '$workerMarker'."
        }
    }
    if ($workerJsText.IndexOf('beta/install', [System.StringComparison]::Ordinal) -ge 0) {
        throw "web/worker.js must not retain retired beta/install routes."
    }
    [void](Assert-AsciiNoBomFile -Path $stablePs1 -Label $stablePs1)
    [void](Assert-PowerShellSyntaxFile -Path $stablePs1)
    $psText = [System.IO.File]::ReadAllText($stablePs1, [System.Text.Encoding]::ASCII)
    if ($psText.IndexOf('<html', [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
        throw "Bootstrap script $stablePs1 must contain zero HTML markup."
    }

    $edgePort = Get-FreeLoopbackPort
    $edgeListener = [System.Net.HttpListener]::new()
    $edgeListener.Prefixes.Add("http://127.0.0.1:$edgePort/")
    $edgeListener.Start()
    $stablePsBytes = [System.IO.File]::ReadAllBytes($stablePs1)
    $stableHtmlBytes = [System.IO.File]::ReadAllBytes($stableHtml)

    $edgePs = [powershell]::Create()
    $edgeAsync = $null
    try {
        [void]$edgePs.AddScript({
            param($Listener, $StablePs, $StableHtml)
            for ($i = 0; $i -lt 2; $i++) {
                $ctx = $Listener.GetContext()
                $resp = $ctx.Response
                $ua = [string]$ctx.Request.UserAgent
                $isCli = $ua -match '(?i)\b(PowerShell|WindowsPowerShell|curl|Wget)\b'
                if ($isCli) {
                    $resp.ContentType = 'text/plain; charset=utf-8'
                    $payload = $StablePs
                } else {
                    $resp.ContentType = 'text/html; charset=utf-8'
                    $payload = $StableHtml
                }
                $resp.ContentLength64 = $payload.Length
                $resp.OutputStream.Write($payload, 0, $payload.Length)
                $resp.OutputStream.Close()
            }
        }).AddArgument($edgeListener).AddArgument($stablePsBytes).AddArgument($stableHtmlBytes)
        $edgeAsync = $edgePs.BeginInvoke()

        $stableResp = Invoke-RestMethod -Uri "http://127.0.0.1:$edgePort/" -TimeoutSec 10
        $browserReq = [System.Net.HttpWebRequest]::Create("http://127.0.0.1:$edgePort/")
        $browserReq.UserAgent = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36'
        $browserHttpResp = $browserReq.GetResponse()
        $browserStream = New-Object System.IO.StreamReader($browserHttpResp.GetResponseStream(), [System.Text.Encoding]::UTF8)
        $browserBody = $browserStream.ReadToEnd()
        $browserStream.Close()
        $browserHttpResp.Close()

        if (-not $browserBody.StartsWith('<!DOCTYPE html>', [System.StringComparison]::OrdinalIgnoreCase)) {
            throw "Browser User-Agent did not receive clean <!DOCTYPE html> landing page."
        }
        if ($stableResp -isnot [System.String]) {
            throw "Bare irm returned $($stableResp.GetType().FullName) instead of [System.String]."
        }
        $tokens = $null
        $errors = $null
        [void][System.Management.Automation.Language.Parser]::ParseInput($stableResp, [ref]$tokens, [ref]$errors)
        if ($errors -and $errors.Count -gt 0) {
            throw "AST parse error(s) in stable irm response."
        }
        if ($stableResp.IndexOf("'https://get.dingjiai.com'", [System.StringComparison]::Ordinal) -lt 0 -or
            $stableResp.IndexOf('releases/latest/download', [System.StringComparison]::Ordinal) -lt 0) {
            throw "irm stable response missing expected primary base / GitHub fallback markers."
        }
        [void]$edgePs.EndInvoke($edgeAsync)
    } finally {
        try { $edgeListener.Stop() } catch {}
        try { $edgeListener.Close() } catch {}
        try { $edgePs.Dispose() } catch {}
    }

    $finalUserPath = & $getRawUserPath
    if ($finalUserPath -cne $origUserPath) {
        throw "Host HKCU\Environment\Path was mutated during delivery tests! Before='$origUserPath' After='$finalUserPath'"
    }

    Write-Host "[$psEditionLabel] ALL 10 DELIVERY & BOOTSTRAP VERIFICATION SUITES PASSED WITH ZERO HOST TRACES!" -ForegroundColor Green
} finally {
    [Net.ServicePointManager]::SecurityProtocol = $origSecProto
    [Net.WebRequest]::DefaultWebProxy = $origWebProxy
    foreach ($evName in $managedEnvNames) {
        [System.Environment]::SetEnvironmentVariable($evName, $savedEnv[$evName], 'Process')
    }
    if ($srvListener) {
        try { $srvListener.Stop() } catch {}
        try { $srvListener.Close() } catch {}
    }
    if ($srvAsync -and $srvPs) {
        try { [void]$srvPs.EndInvoke($srvAsync) } catch {}
    }
    if ($srvPs) {
        try { $srvPs.Dispose() } catch {}
    }
    Get-ChildItem -LiteralPath (Join-Path $repoRoot 'cmd\agent-onboard') -Filter '*.syso' -ErrorAction SilentlyContinue |
        Remove-Item -Force -ErrorAction SilentlyContinue
    if (Test-Path -LiteralPath $tmpDir) {
        Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
