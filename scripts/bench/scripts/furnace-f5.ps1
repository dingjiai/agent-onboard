# Furnace F5: Multi-Round Soak, Non-Admin Standard User, Read-Only Dir, Antivirus File-Lock/Quarantine Simulation
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$soakRounds = if ($Profile -eq 'smoke') { 2 } else { 8 }
$exe = $script:ExeMain
$mock = Start-BenchMockAPI -HttpPort 18085 -HttpsPort 18448

try {
    # 1. Multi-Round End-to-End Lifecycle Soak (run BEFORE destructive user/icacls/AV-lock cases so sandbox AppControl cannot taint soak runs)
    for ($round = 1; $round -le $soakRounds; $round++) {
        Reset-SandboxAppState

        Invoke-BenchCase -CaseId "f5-soak-r$round-full-lifecycle" -Suite 'f5' -Round $round -Dimension 'soak' -Target 'codex+claude' -Body {
            $steps = @()
            $rInst1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
            $steps += "inst_codex=$($rInst1.ExitCode)($($rInst1.DurationMs)ms)"
            $rInst2 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'claude-cli') -TimeoutSec 420
            $steps += "inst_claude=$($rInst2.ExitCode)($($rInst2.DurationMs)ms)"

            # Verify zero user configs touched after installs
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

            # Uninstall all 3 components cleanly
            $rUn1 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'codex-cli', '--yes') -TimeoutSec 90
            $rUn2 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'claude-cli', '--yes') -TimeoutSec 90
            $rUn4 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'node', '--yes') -TimeoutSec 90
            $steps += "uninst=$($rUn1.ExitCode)/$($rUn2.ExitCode)/$($rUn4.ExitCode)"

            $pathAfter = Get-UserPathValue
            $pathClean = ($pathAfter -notmatch '(?i)agent-onboard')
            $steps += "pathClean=$pathClean"

            $allOk = $zeroCfg -and $pathClean -and ($rInst1.ExitCode -eq 0) -and ($rInst2.ExitCode -eq 0) `
                -and ($rCfg1.ExitCode -eq 0) -and ($rCfg2.ExitCode -eq 0) -and ($rCfg3.ExitCode -eq 0) `
                -and ($rVer1.ExitCode -eq 0) -and ($rVer2.ExitCode -eq 0) -and ($rVer3.ExitCode -eq 0) `
                -and ($rUn1.ExitCode -eq 0) -and ($rUn2.ExitCode -eq 0) -and ($rUn4.ExitCode -eq 0)
            $summaryStr = ($steps -join ' | ')
            $outParts = @($summaryStr)
            foreach ($pair in @(
                @{ n = 'inst_codex'; r = $rInst1 }, @{ n = 'inst_claude'; r = $rInst2 },
                @{ n = 'cfg_codex'; r = $rCfg1 }, @{ n = 'cfg_claude'; r = $rCfg2 }, @{ n = 'cfg_agy'; r = $rCfg3 },
                @{ n = 'ver_codex'; r = $rVer1 }, @{ n = 'ver_claude'; r = $rVer2 }, @{ n = 'ver_agy'; r = $rVer3 },
                @{ n = 'uninst_codex'; r = $rUn1 }, @{ n = 'uninst_claude'; r = $rUn2 }, @{ n = 'uninst_node'; r = $rUn4 }
            )) {
                if ($pair.r.ExitCode -ne 0) {
                    $outParts += ("--- FAIL {0} (exit={1}, {2}ms) ---`n{3}" -f $pair.n, $pair.r.ExitCode, $pair.r.DurationMs, $pair.r.Combined)
                }
            }
            return @{ Status = $(if ($allOk) { 'PASS' } else { 'FAIL' }); Summary = $summaryStr; Output = ($outParts -join "`n") }
        }
    }

    Reset-SandboxAppState

    # 2. Create a genuine Non-Admin Standard User inside Windows Sandbox & run lifecycle under non-elevated credentials!
    Invoke-BenchCase -CaseId 'f5-nonadmin-standard-user-lifecycle' -Suite 'f5' -Dimension 'permissions' -Target 'codex-cli' -Body {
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
& '$stdExe' install --target codex-cli 2>&1 | Out-Null; `$log += "INSTALL_CODEX=`$LASTEXITCODE"
& '$stdExe' configure --target codex-cli --yes --base-url '$($mock.HttpBase)/mode/ok/v1' --model gpt-5.4 2>&1 | Out-Null; `$log += "CFG=`$LASTEXITCODE"
& '$stdExe' verify --target codex-cli --base-url '$($mock.HttpBase)/mode/ok/v1' --model gpt-5.4 2>&1 | Out-Null; `$log += "VERIFY=`$LASTEXITCODE"
& '$stdExe' uninstall --target codex-cli --yes 2>&1 | Out-Null; `$log += "UNINSTALL_CODEX=`$LASTEXITCODE"
& '$stdExe' uninstall --target node --yes 2>&1 | Out-Null; `$log += "UNINSTALL_NODE=`$LASTEXITCODE"
Set-Content -LiteralPath '$stdResult' -Value (`$log -join "`n") -Encoding ASCII
"@
        Set-Content -LiteralPath $stdScript -Value $body -Encoding ASCII

        $secPass = ConvertTo-SecureString $stdPass -AsPlainText -Force
        $cred = New-Object System.Management.Automation.PSCredential ($stdUser, $secPass)
        $p = Start-Process -FilePath 'powershell.exe' -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $stdScript) -Credential $cred -WorkingDirectory $sharedWork -Wait -PassThru -WindowStyle Hidden
        $resText = if (Test-Path -LiteralPath $stdResult) { Get-Content -LiteralPath $stdResult -Raw } else { 'NO_RESULT_FILE' }
        $ok = ($resText -match 'IS_ADMIN=False') -and ($resText -match 'DOCTOR=0') -and ($resText -match 'INSTALL_CODEX=0') -and ($resText -match 'CFG=0') -and ($resText -match 'VERIFY=0') -and ($resText -match 'UNINSTALL_CODEX=0') -and ($resText -match 'UNINSTALL_NODE=0')
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $p.ExitCode; Summary = "stdUser non-admin lifecycle ok=$ok"; Output = $resText }
    }

    # 3. Read-only Binary Directory: self-update must report clear permission error (no silent crash)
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

    # 4. Antivirus File-Lock Contention Simulation during install, self-update, and self-uninstall
    Invoke-BenchCase -CaseId 'f5-av-lock-during-install-and-uninstall' -Suite 'f5' -Dimension 'antivirus-sim' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $appHome = Join-Path $env:LOCALAPPDATA 'agent-onboard'
        New-Item -ItemType Directory -Force -Path $appHome | Out-Null
        $avProc = Start-Process -FilePath $script:HelperExe -ArgumentList @('av-lock', '-dir', $appHome, '-duration', '300', '-hold-ms', '80', '-interval-ms', '30') -WindowStyle Hidden -PassThru
        try {
            $r1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
            $r2 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'codex-cli', '--yes') -TimeoutSec 120
            $ok = ($r1.ExitCode -eq 0) -and ($r2.ExitCode -eq 0)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r2.ExitCode; Summary = "under AV lock: install=$($r1.ExitCode) uninstall=$($r2.ExitCode)"; Output = ("INSTALL:`n" + $r1.Combined + "`nUNINSTALL:`n" + $r2.Combined) }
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
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "selfupdate under AV lock ok=$ok"; Output = ($r.Combined + "`nVER:`n" + $ver.Combined) }
        } finally {
            try { if (-not $avProc.HasExited) { $avProc.Kill() } } catch {}
        }
    }

    $probeCodexDoctor = {
        $dr = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json', '--target', 'codex-cli') -TimeoutSec 45
        $inst = $null; $ver = ''
        if ($dr.ExitCode -eq 0) {
            try {
                $j = $dr.StdOut | ConvertFrom-Json
                if ("$($j.schema_version)" -eq '3') {
                    $ag = $j.report.agents.PSObject.Properties['codex-cli'].Value
                    if ($null -ne $ag) { $inst = [bool]$ag.installed; $ver = "$($ag.version)".Trim() }
                }
            } catch {}
        }
        return [pscustomobject]@{ ExitCode = $dr.ExitCode; Installed = $inst; Version = $ver; Combined = $dr.Combined }
    }

    # 5. Simulated AV Quarantine (binary deleted -> doctor must detect missing -> reinstall must recover cleanly)
    Invoke-BenchCase -CaseId 'f5-av-quarantine-recovery' -Suite 'f5' -Dimension 'antivirus-sim' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $r1 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
        Get-ChildItem -Path (Join-Path $env:LOCALAPPDATA 'agent-onboard\agents\codex-cli\npm') -Filter 'codex*' -Force -ErrorAction SilentlyContinue | Remove-Item -Recurse -Force
        $d1 = & $probeCodexDoctor
        $r2 = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
        $d2 = & $probeCodexDoctor
        $ok = ($r1.ExitCode -eq 0) -and ($d1.Installed -eq $false) -and ($r2.ExitCode -eq 0) -and ($d2.Installed -eq $true) -and ($d2.Version -match '\d+\.\d+\.\d+')
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r2.ExitCode; Summary = "quarantine missing=$($d1.Installed -eq $false) reinstall=$($r2.ExitCode) recovered=$($d2.Installed)($($d2.Version))"; Output = ($d1.Combined + "`nREINSTALL:`n" + $r2.Combined + "`nAFTER:`n" + $d2.Combined) }
    }

    # 6. Crash / Mid-Install Hard-Kill Recovery (taskkill /F /T during throttled download -> clean recovery)
    Invoke-BenchCase -CaseId 'f5-crash-kill-mid-install-recovery' -Suite 'f5' -Dimension 'crash-recovery' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        Reset-SandboxAppState
        $cacheDir = Join-Path $env:LOCALAPPDATA 'agent-onboard\cache'
        $throttle = Start-BenchFaultProxy -Port 18896 -LatencyMs 250 -ThrottleKB 300
        $killed = $false; $killCode = -1
        try {
            $psi = New-Object System.Diagnostics.ProcessStartInfo
            $psi.FileName = $exe; $psi.Arguments = 'install --target codex-cli'; $psi.UseShellExecute = $false; $psi.CreateNoWindow = $true
            $psi.EnvironmentVariables['AGENT_ONBOARD_CLI'] = '1'
            $psi.EnvironmentVariables['HTTP_PROXY'] = $throttle.ProxyURL; $psi.EnvironmentVariables['HTTPS_PROXY'] = $throttle.ProxyURL
            $p = [System.Diagnostics.Process]::Start($psi)
            $sawDownload = $false
            try {
                # cache\ is empty until download begins (state/lock/logs live outside cache\);
                # do not filter Length > 0 because Windows NTFS FindFirstFile may report 0 on open .part files.
                $deadline = (Get-Date).AddSeconds(60)
                while ((-not $p.HasExited) -and ((Get-Date) -lt $deadline)) {
                    if ((Test-Path -LiteralPath $cacheDir) -and (@(Get-ChildItem -LiteralPath $cacheDir -Recurse -File -ErrorAction SilentlyContinue).Count -gt 0)) {
                        $sawDownload = $true
                        Start-Sleep -Milliseconds 1500
                        break
                    }
                    Start-Sleep -Milliseconds 250
                }
                if ($sawDownload -and (-not $p.HasExited)) {
                    & taskkill.exe /F /T /PID $p.Id 2>&1 | Out-Null
                    $killCode = $LASTEXITCODE
                    $exited = $p.WaitForExit(5000)
                    $killed = ($killCode -eq 0) -and $exited -and $p.HasExited
                }
            } finally {
                # Always reap any still-running child tree so a missed window never leaks the instance lock.
                if (-not $p.HasExited) {
                    & taskkill.exe /F /T /PID $p.Id 2>&1 | Out-Null
                    $p.WaitForExit(5000) | Out-Null
                }
                $p.Dispose()
            }
        } finally {
            try {
                if (-not $throttle.Process.HasExited) { $throttle.Process.Kill(); $throttle.Process.WaitForExit(3000) | Out-Null }
            } catch {}
        }

        $rRec = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
        $d = & $probeCodexDoctor
        $rUn1 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'codex-cli', '--yes') -TimeoutSec 90
        $rUn2 = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'node', '--yes') -TimeoutSec 90
        $pathClean = ((Get-UserPathValue) -notmatch '(?i)agent-onboard')
        $ok = $killed -and ($rRec.ExitCode -eq 0) -and ($d.Installed -eq $true) -and ($d.Version -match '\d+\.\d+\.\d+') -and ($rUn1.ExitCode -eq 0) -and ($rUn2.ExitCode -eq 0) -and $pathClean
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $rRec.ExitCode; Summary = "killed=$killed(tk=$killCode) recover=$($rRec.ExitCode) ver=$($d.Version) uninst=$($rUn1.ExitCode)/$($rUn2.ExitCode) pathClean=$pathClean"; Output = ($rRec.Combined + "`nDOCTOR:`n" + $d.Combined) }
    }
} finally {
    try { if ($mock.Process -and -not $mock.Process.HasExited) { $mock.Process.Kill() } } catch {}
}
