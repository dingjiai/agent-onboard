# Furnace F5: Non-Admin Standard User, Read-Only Dir, Antivirus File-Lock/Quarantine Simulation, Multi-Round Soak
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$soakRounds = if ($Profile -eq 'smoke') { 2 } else { 8 }
$exe = $script:ExeMain
$mock = Start-BenchMockAPI -HttpPort 18085 -HttpsPort 18448

try {
    # 1. Create a genuine Non-Admin Standard User inside Windows Sandbox & run lifecycle under non-elevated credentials!
    Invoke-BenchCase -CaseId 'f5-nonadmin-standard-user-lifecycle' -Suite 'f5' -Dimension 'permissions' -Target 'codex-cli+agy' -Body {
        $stdUser = 'ao_stduser'
        $stdPass = 'BenchStd!2026#'
        $prevEap = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            & net.exe user $stdUser $stdPass /add /y 2>&1 | Out-Null
            # Ensure NOT in Administrators group (exit 2 / error 1377 when already not a member is expected)
            & net.exe localgroup Administrators $stdUser /delete 2>&1 | Out-Null
            & net.exe localgroup Users $stdUser /add 2>&1 | Out-Null
        } finally {
            $ErrorActionPreference = $prevEap
        }

        $sharedWork = 'C:\ao-std-work'
        New-Item -ItemType Directory -Force -Path $sharedWork | Out-Null
        & icacls.exe $sharedWork /grant "${stdUser}:(OI)(CI)F" /T 2>&1 | Out-Null
        $stdExe = Join-Path $sharedWork 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeMain -Destination $stdExe -Force

        $stdScript = Join-Path $sharedWork 'run-std.ps1'
        $stdResult = Join-Path $sharedWork 'std-result.txt'
        $body = @"
`$ErrorActionPreference = 'Stop'
`$env:AGENT_ONBOARD_CLI = '1'
`$env:AGENT_ONBOARD_API_KEY = '$($script:BenchSecretCodex)'
`$log = @()
`$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
`$log += "IS_ADMIN=`$isAdmin"
& '$stdExe' doctor --json | Out-Null; `$log += "DOCTOR=`$LASTEXITCODE"
& '$stdExe' install --target antigravity-cli 2>&1 | Out-Null; `$log += "INSTALL_AGY=`$LASTEXITCODE"
& '$stdExe' configure --target codex-cli --yes --base-url '$($mock.HttpBase)/mode/ok/v1' --model gpt-5.4 2>&1 | Out-Null; `$log += "CFG=`$LASTEXITCODE"
& '$stdExe' verify --target codex-cli --base-url '$($mock.HttpBase)/mode/ok/v1' --model gpt-5.4 2>&1 | Out-Null; `$log += "VERIFY=`$LASTEXITCODE"
& '$stdExe' uninstall --target antigravity-cli --yes 2>&1 | Out-Null; `$log += "UNINSTALL_AGY=`$LASTEXITCODE"
Set-Content -LiteralPath '$stdResult' -Value (`$log -join "`n") -Encoding ASCII
"@
        Set-Content -LiteralPath $stdScript -Value $body -Encoding ASCII

        $secPass = ConvertTo-SecureString $stdPass -AsPlainText -Force
        $cred = New-Object System.Management.Automation.PSCredential ($stdUser, $secPass)
        $p = Start-Process -FilePath 'powershell.exe' -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $stdScript) -Credential $cred -WorkingDirectory $sharedWork -Wait -PassThru -WindowStyle Hidden
        $resText = if (Test-Path -LiteralPath $stdResult) { Get-Content -LiteralPath $stdResult -Raw } else { 'NO_RESULT_FILE' }
        $ok = ($resText -match 'IS_ADMIN=False') -and ($resText -match 'DOCTOR=0') -and ($resText -match 'INSTALL_AGY=0') -and ($resText -match 'CFG=0') -and ($resText -match 'VERIFY=0') -and ($resText -match 'UNINSTALL_AGY=0')
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $p.ExitCode; Summary = "stdUser non-admin lifecycle ok=$ok"; Output = $resText }
    }

    # 2. Read-only Binary Directory: self-update must report clear permission error (no silent crash)
    Invoke-BenchCase -CaseId 'f5-readonly-dir-selfupdate' -Suite 'f5' -Dimension 'permissions' -Target 'self' -AssertZeroConfigWrite -Body {
        $roDir = Join-Path $env:TEMP 'ao-f5-ro-bin'
        New-Item -ItemType Directory -Force -Path $roDir | Out-Null
        $roExe = Join-Path $roDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeOld -Destination $roExe -Force
        & icacls.exe $roDir /deny "${env:USERNAME}:(W,WD,AD)" 2>&1 | Out-Null
        try {
            $r = Invoke-BenchProcess -FilePath $roExe -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.99") -TimeoutSec 60
            $noPanic = ($r.Combined -notmatch 'panic:|runtime error:')
            $ok = ($r.ExitCode -ne 0) -and $noPanic
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "readonly dir rejected cleanly=$ok exit=$($r.ExitCode)"; Output = $r.Combined }
        } finally {
            & icacls.exe $roDir /remove:d $env:USERNAME 2>&1 | Out-Null
        }
    }

    # 3. Antivirus File-Lock Contention Simulation during install, self-update, and self-uninstall
    Invoke-BenchCase -CaseId 'f5-av-lock-during-install-and-uninstall' -Suite 'f5' -Dimension 'antivirus-sim' -Target 'antigravity-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $appHome = Join-Path $env:LOCALAPPDATA 'agent-onboard'
        New-Item -ItemType Directory -Force -Path $appHome | Out-Null
        $avProc = Start-Process -FilePath $script:HelperExe -ArgumentList @('av-lock', '-dir', $appHome, '-duration', '180', '-hold-ms', '80', '-interval-ms', '30') -WindowStyle Hidden -PassThru
        try {
            $r1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'antigravity-cli') -TimeoutSec 300
            $r2 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'antigravity-cli', '--yes') -TimeoutSec 120
            $ok = ($r1.ExitCode -eq 0) -and ($r2.ExitCode -eq 0)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'WARN' }); ExitCode = $r2.ExitCode; Summary = "under AV lock: install=$($r1.ExitCode) uninstall=$($r2.ExitCode)"; Output = ("INSTALL:`n" + $r1.Combined + "`nUNINSTALL:`n" + $r2.Combined) }
        } finally {
            try { if (-not $avProc.HasExited) { $avProc.Kill() } } catch {}
        }
    }

    Invoke-BenchCase -CaseId 'f5-av-lock-during-selfupdate' -Suite 'f5' -Dimension 'antivirus-sim' -Target 'self' -AssertZeroConfigWrite -Body {
        $avDir = Join-Path $env:TEMP 'ao-f5-av-upd'
        New-Item -ItemType Directory -Force -Path $avDir | Out-Null
        $avExe = Join-Path $avDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeOld -Destination $avExe -Force
        $avProc = Start-Process -FilePath $script:HelperExe -ArgumentList @('av-lock', '-dir', $avDir, '-duration', '60', '-hold-ms', '60', '-interval-ms', '30') -WindowStyle Hidden -PassThru
        try {
            $r = Invoke-BenchProcess -FilePath $avExe -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.99") -TimeoutSec 60
            $ver = Invoke-BenchProcess -FilePath $avExe -Arguments @('version') -TimeoutSec 15
            $ok = ($r.ExitCode -eq 0) -and ($ver.StdOut -match '0\.2\.99')
            return @{ Status = $(if ($ok) { 'PASS' } else { 'WARN' }); ExitCode = $r.ExitCode; Summary = "selfupdate under AV lock ok=$ok"; Output = ($r.Combined + "`nVER:`n" + $ver.Combined) }
        } finally {
            try { if (-not $avProc.HasExited) { $avProc.Kill() } } catch {}
        }
    }

    # 4. Simulated AV Quarantine (binary deleted after install -> doctor / reinstall must recover cleanly)
    Invoke-BenchCase -CaseId 'f5-av-quarantine-recovery' -Suite 'f5' -Dimension 'antivirus-sim' -Target 'antigravity-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $r1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'antigravity-cli') -TimeoutSec 300
        # Simulate AV silently deleting agy.exe
        Get-ChildItem -Path (Join-Path $env:LOCALAPPDATA 'agent-onboard') -Filter 'agy.exe' -Recurse -ErrorAction SilentlyContinue | Remove-Item -Force
        $rDoc = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json', '--target', 'antigravity-cli') -TimeoutSec 45
        $rReinstall = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'antigravity-cli') -TimeoutSec 300
        $ok = ($r1.ExitCode -eq 0) -and ($rDoc.ExitCode -eq 0) -and ($rReinstall.ExitCode -eq 0)
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $rReinstall.ExitCode; Summary = "quarantine recovery doctor=$($rDoc.ExitCode) reinstall=$($rReinstall.ExitCode)"; Output = ($rDoc.Combined + "`nREINSTALL:`n" + $rReinstall.Combined) }
    }

    # 5. Multi-Round End-to-End Lifecycle Soak (Idempotency, Latency Drift, Zero-Residual Check)
    for ($round = 1; $round -le $soakRounds; $round++) {
        Reset-SandboxAppState
        $pathBaseline = Get-UserPathValue

        Invoke-BenchCase -CaseId "f5-soak-r$round-full-lifecycle" -Suite 'f5' -Round $round -Dimension 'soak' -Target 'codex+claude+agy' -Body {
            $steps = @()
            $rInst1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
            $steps += "inst_codex=$($rInst1.ExitCode)($($rInst1.DurationMs)ms)"
            $rInst2 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'claude-cli') -TimeoutSec 420
            $steps += "inst_claude=$($rInst2.ExitCode)($($rInst2.DurationMs)ms)"
            $rInst3 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'antigravity-cli') -TimeoutSec 420
            $steps += "inst_agy=$($rInst3.ExitCode)($($rInst3.DurationMs)ms)"

            # Verify zero user configs touched after all 3 installs
            $cfgAfterInstall = Get-ConfigDigestMap
            $zeroCfg = ($cfgAfterInstall.Count -eq 0)
            $steps += "zeroCfgAfterInstall=$zeroCfg"

            $rCfg1 = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'codex-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok/v1", '--model', 'gpt-5.4') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex } -TimeoutSec 30
            $rCfg2 = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'claude-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok", '--model', 'claude-sonnet-4-5') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretClaude } -TimeoutSec 30
            $rCfg3 = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'antigravity-cli', '--yes', '--base-url', "$($mock.HttpBase)/mode/ok", '--model', 'gemini-2.5-pro') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretGemini } -TimeoutSec 30
            $steps += "cfg=$($rCfg1.ExitCode)/$($rCfg2.ExitCode)/$($rCfg3.ExitCode)"

            $rVer1 = Invoke-BenchProcess -FilePath $exe -Arguments @('verify', '--target', 'codex-cli', '--base-url', "$($mock.HttpBase)/mode/ok/v1", '--model', 'gpt-5.4') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex } -TimeoutSec 45
            $rVer2 = Invoke-BenchProcess -FilePath $exe -Arguments @('verify', '--target', 'claude-cli', '--base-url', "$($mock.HttpBase)/mode/bearer-only", '--model', 'claude-sonnet-4-5') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretClaude } -TimeoutSec 45
            $rVer3 = Invoke-BenchProcess -FilePath $exe -Arguments @('verify', '--target', 'antigravity-cli', '--base-url', "$($mock.HttpBase)/mode/ok", '--model', 'gemini-2.5-pro') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretGemini } -TimeoutSec 45
            $steps += "verify=$($rVer1.ExitCode)/$($rVer2.ExitCode)/$($rVer3.ExitCode)"

            # Uninstall all 4 components cleanly
            $rUn1 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'codex-cli', '--yes') -TimeoutSec 90
            $rUn2 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'claude-cli', '--yes') -TimeoutSec 90
            $rUn3 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'antigravity-cli', '--yes') -TimeoutSec 90
            $rUn4 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'node', '--yes') -TimeoutSec 90
            $steps += "uninst=$($rUn1.ExitCode)/$($rUn2.ExitCode)/$($rUn3.ExitCode)/$($rUn4.ExitCode)"

            $pathAfter = Get-UserPathValue
            $pathClean = ($pathAfter -notmatch '(?i)agent-onboard')
            $steps += "pathClean=$pathClean"

            $allOk = $zeroCfg -and $pathClean -and ($rInst1.ExitCode -eq 0) -and ($rInst2.ExitCode -eq 0) -and ($rInst3.ExitCode -eq 0) `
                -and ($rCfg1.ExitCode -eq 0) -and ($rCfg2.ExitCode -eq 0) -and ($rCfg3.ExitCode -eq 0) `
                -and ($rVer1.ExitCode -eq 0) -and ($rVer2.ExitCode -eq 0) -and ($rVer3.ExitCode -eq 0) `
                -and ($rUn1.ExitCode -eq 0) -and ($rUn2.ExitCode -eq 0) -and ($rUn3.ExitCode -eq 0) -and ($rUn4.ExitCode -eq 0)
            $summaryStr = ($steps -join ' | ')
            $outParts = @($summaryStr)
            foreach ($pair in @(
                @{ n = 'inst_codex'; r = $rInst1 }, @{ n = 'inst_claude'; r = $rInst2 }, @{ n = 'inst_agy'; r = $rInst3 },
                @{ n = 'cfg_codex'; r = $rCfg1 }, @{ n = 'cfg_claude'; r = $rCfg2 }, @{ n = 'cfg_agy'; r = $rCfg3 },
                @{ n = 'ver_codex'; r = $rVer1 }, @{ n = 'ver_claude'; r = $rVer2 }, @{ n = 'ver_agy'; r = $rVer3 },
                @{ n = 'uninst_codex'; r = $rUn1 }, @{ n = 'uninst_claude'; r = $rUn2 }, @{ n = 'uninst_agy'; r = $rUn3 }, @{ n = 'uninst_node'; r = $rUn4 }
            )) {
                if ($pair.r.ExitCode -ne 0) {
                    $outParts += ("--- FAIL {0} (exit={1}, {2}ms) ---`n{3}" -f $pair.n, $pair.r.ExitCode, $pair.r.DurationMs, $pair.r.Combined)
                }
            }
            return @{ Status = $(if ($allOk) { 'PASS' } else { 'FAIL' }); Summary = $summaryStr; Output = ($outParts -join "`n") }
        }
    }
} finally {
    try { if ($mock.Process -and -not $mock.Process.HasExited) { $mock.Process.Kill() } } catch {}
}
