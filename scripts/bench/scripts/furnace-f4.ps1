# Furnace F4: Dirty System, Dirty Dependencies, Dirty Configs, Weird Paths, Restricted/No-PowerShell
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$exe = $script:ExeMain
$mock = Start-BenchMockAPI -HttpPort 18084 -HttpsPort 18447

function New-FakeNodeDir {
    param([string]$Dir, [string]$Version, [switch]$BrokenNpm)
    New-Item -ItemType Directory -Force -Path $Dir | Out-Null
    # Create fake node.cmd and npm.cmd (Windows PATH lookup finds .cmd)
    Set-Content -LiteralPath (Join-Path $Dir 'node.cmd') -Value "@echo off`r`nif `"%~1`"==`"-v`" (echo v$Version & exit /b 0)`r`nif `"%~1`"==`"--version`" (echo v$Version & exit /b 0)`r`nexit /b 0" -Encoding ASCII
    if ($BrokenNpm) {
        Set-Content -LiteralPath (Join-Path $Dir 'npm.cmd') -Value "@echo off`r`necho BROKEN_NPM_SHIM 1>&2`r`nexit /b 99" -Encoding ASCII
    } else {
        Set-Content -LiteralPath (Join-Path $Dir 'npm.cmd') -Value "@echo off`r`nif `"%~1`"==`"-v`" (echo 10.9.0 & exit /b 0)`r`nexit /b 0" -Encoding ASCII
    }
}

try {
    $assertDirtyNodeJSON = {
        param($r, [string]$wantVer, [int]$wantMajor)
        if ($r.ExitCode -ne 0 -or ($r.Combined -match 'panic:|runtime error:')) { return @{ Ok = $false; Detail = "exit=$($r.ExitCode)" } }
        try {
            $obj = $r.StdOut | ConvertFrom-Json
            $item = @($obj.report.items | Where-Object { $_.id -eq 'nodejs' }) | Select-Object -First 1
            $wantSt = if ($wantMajor -lt 18) { 'warn' } else { 'pass' }
            $ok = ("$($obj.schema_version)" -eq '3') -and ($obj.report.node_found -eq $true) -and ($obj.report.node_major -eq $wantMajor) `
                -and ("$($obj.report.node_version)" -match [regex]::Escape($wantVer)) -and ($null -ne $item) -and ("$($item.status)" -eq $wantSt)
            return @{ Ok = $ok; Detail = "node=$($obj.report.node_version) major=$($obj.report.node_major) status=$($item.status)" }
        } catch { return @{ Ok = $false; Detail = "json err: $($_.Exception.Message)" } }
    }

    # 1. Dirty Node v16 / v18 / v20 + multiple Nodes in PATH (assert exact doctor --json fields)
    foreach ($ver in @('16.20.2', '18.20.4', '20.18.0')) {
        $fakeDir = Join-Path $env:TEMP ("ao-f4-node-" + ($ver -replace '\.', '_'))
        New-FakeNodeDir -Dir $fakeDir -Version $ver
        $wantMajor = [int]($ver.Split('.')[0])
        Invoke-BenchCase -CaseId "f4-dirty-node-$ver-doctor" -Suite 'f4' -Dimension 'dirty-deps' -Target 'node' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -Env @{ PATH = "$fakeDir;$env:PATH" } -TimeoutSec 45
            $chk = & $assertDirtyNodeJSON $r $ver $wantMajor
            return @{ Status = $(if ($chk.Ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "dirty node v$ver $($chk.Detail)"; Output = $r.Combined }
        }
    }

    # 2. Broken npm shim + two competing Node directories in PATH
    $fakeBroken = Join-Path $env:TEMP 'ao-f4-broken-npm'
    New-FakeNodeDir -Dir $fakeBroken -Version '16.14.0' -BrokenNpm
    Invoke-BenchCase -CaseId 'f4-broken-npm-shim-doctor' -Suite 'f4' -Dimension 'dirty-deps' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -Env @{ PATH = "$fakeBroken;$env:PATH" } -TimeoutSec 45
        $chk = & $assertDirtyNodeJSON $r '16.14.0' 16
        return @{ Status = $(if ($chk.Ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "broken npm $($chk.Detail)"; Output = $r.Combined }
    }

    # 3. External non-npm CLI takeover protection (must NOT silently overwrite external codex.cmd/claude.cmd)
    $extBin = Join-Path $env:TEMP 'ao-f4-ext-cli'
    New-Item -ItemType Directory -Force -Path $extBin | Out-Null
    $extCodex = Join-Path $extBin 'codex.cmd'
    $extMarker = 'EXTERNAL_NON_NPM_CODEX_MARKER'
    Set-Content -LiteralPath $extCodex -Value "@echo off`r`necho 0.1.0`r`nrem $extMarker" -Encoding ASCII
    Invoke-BenchCase -CaseId 'f4-external-nonnpm-takeover-guard' -Suite 'f4' -Dimension 'dirty-deps' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -Env @{ PATH = "$extBin;$env:PATH" } -TimeoutSec 120
        $preserved = (Test-Path -LiteralPath $extCodex) -and ((Get-Content -LiteralPath $extCodex -Raw) -match $extMarker)
        $noPanic = ($r.Combined -notmatch 'panic:|runtime error:')
        $rejectedTakeover = ($r.ExitCode -ne 0)
        $ok = $preserved -and $rejectedTakeover -and $noPanic
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "external non-npm preserved=$preserved rejected=$rejectedTakeover exit=$($r.ExitCode)"; Output = $r.Combined }
    }

    # 4. Dirty User Configs: custom keys/comments, UTF-8 BOM, corrupted JSON/TOML, existing auth.json
    Invoke-BenchCase -CaseId 'f4-dirty-config-codex-preserve-custom-and-auth' -Suite 'f4' -Dimension 'dirty-config' -Target 'codex-cli' -Body {
        Reset-SandboxAppState
        $codexDir = Join-Path $env:USERPROFILE '.codex'
        New-Item -ItemType Directory -Force -Path $codexDir | Out-Null
        $origToml = "# User custom comment`r`ncustom_flag = true`r`nmodel = `"old-model`"`r`n"
        $cfgPath = Join-Path $codexDir 'config.toml'
        $authPath = Join-Path $codexDir 'auth.json'
        Set-Content -LiteralPath $cfgPath -Value $origToml -Encoding UTF8
        Set-Content -LiteralPath $authPath -Value '{"tokens":{"access_token":"existing-user-oauth"}}' -Encoding UTF8
        $authHashBefore = Get-Sha256Hex $authPath

        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'codex-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok/v1", '--model', 'gpt-5.4') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex } -TimeoutSec 30
        $authHashAfter = Get-Sha256Hex $authPath
        $newCfg = Get-Content -LiteralPath $cfgPath -Raw
        $customKept = $newCfg.Contains('custom_flag')
        $noBackupDir = -not (Test-Path -LiteralPath (Join-Path $codexDir 'backup-agent-onboard'))
        $ok = ($r.ExitCode -eq 0) -and ($authHashBefore -eq $authHashAfter) -and $customKept -and $noBackupDir
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "authUntouched=$($authHashBefore -eq $authHashAfter) customKept=$customKept noBackupDir=$noBackupDir"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f4-dirty-config-claude-utf8-bom' -Suite 'f4' -Dimension 'dirty-config' -Target 'claude-cli' -Body {
        $claudeDir = Join-Path $env:USERPROFILE '.claude'
        New-Item -ItemType Directory -Force -Path $claudeDir | Out-Null
        $cfgPath = Join-Path $claudeDir 'settings.json'
        $bomBytes = [byte[]](0xEF, 0xBB, 0xBF) + [System.Text.Encoding]::UTF8.GetBytes('{"customUserPref":"keep-me","env":{"FOO":"BAR"}}')
        [System.IO.File]::WriteAllBytes($cfgPath, $bomBytes)
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'claude-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok", '--model', 'claude-sonnet-4-5') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretClaude } -TimeoutSec 30
        $raw = Get-Content -LiteralPath $cfgPath -Raw
        $kept = $raw.Contains('keep-me') -and $raw.Contains('FOO')
        $ok = ($r.ExitCode -eq 0) -and $kept
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "BOM handled & custom keys kept=$kept exit=$($r.ExitCode)"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f4-dirty-config-corrupt-json-handling' -Suite 'f4' -Dimension 'dirty-config' -Target 'claude-cli' -Body {
        $claudeDir = Join-Path $env:USERPROFILE '.claude'
        New-Item -ItemType Directory -Force -Path $claudeDir | Out-Null
        $cfgPath = Join-Path $claudeDir 'settings.json'
        $corruptBak = Join-Path $claudeDir 'settings.json.corrupt'
        Remove-Item -LiteralPath $corruptBak -Force -ErrorAction SilentlyContinue
        Set-Content -LiteralPath $cfgPath -Value '{broken json truncated' -Encoding ASCII
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'claude-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok", '--model', 'claude-sonnet-4-5') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretClaude } -TimeoutSec 30
        $bakSaved = Test-Path -LiteralPath $corruptBak
        $validJson = $false
        try {
            $null = (Get-Content -LiteralPath $cfgPath -Raw -Encoding UTF8 | ConvertFrom-Json)
            $validJson = $true
        } catch {}
        $ok = ($r.ExitCode -eq 0) -and $bakSaved -and $validJson
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "corrupt backedUp=$bakSaved repairedValidJSON=$validJson exit=$($r.ExitCode)"; Output = $r.Combined }
    }

    # 5. Bloated Dirty HKCU PATH (>2500 chars, duplicates, nonexistent dirs, spaces, Chinese chars)
    $cnName = ([string][char]0x6D4B + [char]0x8BD5 + ' ' + [char]0x7A7A + [char]0x95F4 + ' (v1)')
    $cnDir = Join-Path $env:TEMP $cnName
    New-Item -ItemType Directory -Force -Path $cnDir | Out-Null
    $cnExe = Join-Path $cnDir 'agent-onboard.exe'
    Copy-Item -LiteralPath $script:ExeMain -Destination $cnExe -Force

    $origPath = Get-UserPathValue
    try {
        $bloat = @()
        for ($i = 1; $i -le 45; $i++) {
            $bloat += "C:\NonExistent Dirty Path $i\bin"
        }
        $bloat += $cnDir
        $bloat += $cnDir # intentional duplicate
        Set-UserPathValue (($bloat -join ';') + ';' + $origPath)

        Invoke-BenchCase -CaseId 'f4-chinese-space-path-and-bloated-hkcu-path' -Suite 'f4' -Dimension 'dirty-system' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
            Reset-SandboxAppState -KeepUserConfigs
            $r1 = Invoke-BenchProcess -FilePath $cnExe -Arguments @('doctor', '--json') -TimeoutSec 60 -WorkingDirectory $cnDir
            $r2 = Invoke-BenchProcess -FilePath $cnExe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420 -WorkingDirectory $cnDir
            $r3 = Invoke-BenchProcess -FilePath $cnExe -Arguments @('uninstall', '--target', 'codex-cli', '--yes') -TimeoutSec 60 -WorkingDirectory $cnDir
            $r4 = Invoke-BenchProcess -FilePath $cnExe -Arguments @('uninstall', '--target', 'node', '--yes') -TimeoutSec 60 -WorkingDirectory $cnDir
            $ok = ($r1.ExitCode -eq 0) -and ($r2.ExitCode -eq 0) -and ($r3.ExitCode -eq 0) -and ($r4.ExitCode -eq 0)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r2.ExitCode; Summary = "doctor=$($r1.ExitCode) install=$($r2.ExitCode) uninst_codex=$($r3.ExitCode) uninst_node=$($r4.ExitCode)"; Output = ($r1.Combined + "`n---`n" + $r2.Combined + "`n---`n" + $r3.Combined + "`n---`n" + $r4.Combined) }
        }
    } finally {
        Set-UserPathValue $origPath
    }

    # 6. No-PowerShell / Restricted ExecutionPolicy / Pure cmd.exe Environment!
    function Save-F4DiagLogs {
        param([string]$CaseId)
        $logDir = Join-Path $env:LOCALAPPDATA 'agent-onboard\logs'
        if (-not (Test-Path -LiteralPath $logDir)) { return }
        Get-ChildItem -LiteralPath $logDir -Filter '*.jsonl' -File -ErrorAction SilentlyContinue | ForEach-Object {
            Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $script:ArtifactsDir "$CaseId-$($_.Name)") -Force -ErrorAction SilentlyContinue
        }
    }

    Reset-SandboxAppState
    Invoke-BenchCase -CaseId 'f4-no-powershell-in-path-pure-cmd' -Suite 'f4' -Dimension 'no-powershell' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        # Strip ALL PowerShell directories from PATH so powershell.exe & pwsh.exe are NOT discoverable via PATH!
        $minimalPath = ($env:PATH -split ';' | Where-Object { $_ -and ($_ -notmatch '(?i)powershell') }) -join ';'
        $cmdScript = Join-Path $env:TEMP 'ao-f4-nocmdps.cmd'
        $docOut = Join-Path $env:TEMP 'ao-f4-nocmdps-doctor.json'
        Remove-Item -LiteralPath $docOut -Force -ErrorAction SilentlyContinue
        $cmdBody = @"
@echo off
set AGENT_ONBOARD_CLI=1
set PATH=$minimalPath
where powershell.exe >nul 2>&1
if %ERRORLEVEL%==0 echo WARN_PS_STILL_ON_PATH
"$exe" version || exit /b 11
"$exe" doctor --json >"$docOut"
if errorlevel 1 (
  echo DOCTOR_JSON_OUTPUT:
  type "$docOut"
  exit /b 12
)
"$exe" install --target codex-cli || exit /b 13
"$exe" verify --target codex-cli --base-url $($mock.HttpBase)/mode/ok/v1 --model gpt-5.4 || exit /b 14
"$exe" uninstall --target codex-cli --yes || exit /b 15
"$exe" uninstall --target node --yes || exit /b 16
echo PURE_CMD_NO_PS_OK
"@
        Set-Content -LiteralPath $cmdScript -Value $cmdBody -Encoding ASCII
        $r = Invoke-BenchProcess -FilePath 'cmd.exe' -Arguments @('/c', $cmdScript) -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex; PATH = $minimalPath } -TimeoutSec 480
        $ok = ($r.ExitCode -eq 0) -and ($r.Combined -match 'PURE_CMD_NO_PS_OK')
        if (-not $ok) { Save-F4DiagLogs -CaseId 'f4-no-powershell-in-path-pure-cmd' }
        Remove-Item -LiteralPath $docOut -Force -ErrorAction SilentlyContinue
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "pure cmd.exe without PowerShell in PATH ok=$ok"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f4-powershell-restricted-policy' -Suite 'f4' -Dimension 'no-powershell' -AssertZeroConfigWrite -Body {
        # Test under -ExecutionPolicy Restricted (default corporate Windows lock-down); keep doctor --json stdout on failure.
        $r = Invoke-BenchProcess -FilePath 'powershell.exe' -Arguments @('-NoProfile', '-ExecutionPolicy', 'Restricted', '-Command', "& '$exe' doctor --json; exit `$LASTEXITCODE") -TimeoutSec 60
        $ok = ($r.ExitCode -eq 0)
        if (-not $ok) { Save-F4DiagLogs -CaseId 'f4-powershell-restricted-policy' }
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "ExecutionPolicy Restricted run exit=$($r.ExitCode)"; Output = $r.Combined }
    }
} finally {
    try { if ($mock.Process -and -not $mock.Process.HasExited) { $mock.Process.Kill() } } catch {}
}
