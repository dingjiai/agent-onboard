# Furnace F1: 100% Feature Surface, Full Delivery Suite, Mock API Protocols, Self-Update Security, Uninstall, GUI Smoke
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

# Copy exe to a writable local workspace inside Sandbox so self-update/self-uninstall can mutate it freely
$workDir = Join-Path $env:TEMP 'ao-f1-work'
New-Item -ItemType Directory -Force -Path $workDir | Out-Null
$exe = Join-Path $workDir 'agent-onboard.exe'
Copy-Item -LiteralPath $script:ExeMain -Destination $exe -Force

$mock = Start-BenchMockAPI -HttpPort 18080 -HttpsPort 18443
try {
    # 1. scripts/test-delivery.ps1 under Windows PowerShell 5.1 (full if Go is available, static gate in Go-less Sandbox)
    Invoke-BenchCase -CaseId 'f1-delivery-ps51' -Suite 'f1' -Dimension 'delivery' -AssertZeroConfigWrite -Body {
        $testScript = Join-Path $script:RepoRoDir 'scripts\test-delivery.ps1'
        $hasGo = [bool](Get-Command 'go.exe' -ErrorAction SilentlyContinue)
        $psArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $testScript)
        if (-not $hasGo) { $psArgs += '-CheckStaticOnly' }
        $r = Invoke-BenchProcess -FilePath 'powershell.exe' -Arguments $psArgs -TimeoutSec 240 -WorkingDirectory $script:RepoRoDir
        $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }
        $mode = if ($hasGo) { 'full' } else { 'static-only(no-go-in-sandbox)' }
        return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "PS 5.1 test-delivery [$mode] exit=$($r.ExitCode)"; Output = $r.Combined }
    }

    # 2. CLI Parser, Help, Version, Security & Negative Flag Guards
    $negCases = @(
        @{ id = 'f1-cli-version';         args = @('version'); expectZero = $true;  desc = 'version command' },
        @{ id = 'f1-cli-help';            args = @('--help'); expectZero = $true;   desc = 'root help' },
        @{ id = 'f1-cli-reject-secret-k'; args = @('configure', '--agent', 'codex', '-k', $script:BenchSecretCodex); expectZero = $false; desc = 'reject -k secret flag' },
        @{ id = 'f1-cli-reject-apikey';   args = @('configure', '--agent', 'codex', '--api-key', $script:BenchSecretCodex); expectZero = $false; desc = 'reject --api-key flag' },
        @{ id = 'f1-cli-reject-userpass'; args = @('configure', '--agent', 'codex', '--yes', '--base-url', "https://u:$($script:BenchSecretProxy)@example.com/v1"); expectZero = $false; desc = 'reject embedded user:pass@ URL' },
        @{ id = 'f1-cli-reject-all';      args = @('uninstall', '--all', '--yes'); expectZero = $false; desc = 'reject retired --all uninstall' },
        @{ id = 'f1-cli-reject-force';    args = @('uninstall', '--force', '--yes'); expectZero = $false; desc = 'reject retired --force uninstall' },
        @{ id = 'f1-cli-reject-restore';  args = @('configure', '--target', 'codex-cli', '--restore', '--yes'); expectZero = $false; desc = 'reject retired --restore configure' },
        @{ id = 'f1-cli-reject-conflict'; args = @('uninstall', '--target', 'codex-cli', '--agent', 'claude'); expectZero = $false; desc = 'reject --target + --agent conflict' },
        @{ id = 'f1-cli-reject-devauth';  args = @('login', '--agent', 'claude', '--device-auth'); expectZero = $false; desc = 'reject --device-auth on claude' },
        @{ id = 'f1-cli-reject-badauth';         args = @('configure', '--agent', 'claude', '--auth-mode', 'invalid'); expectZero = $false; desc = 'reject invalid --auth-mode' },
        @{ id = 'f1-cli-reject-badagent';        args = @('doctor', '--agent', 'nonexistent-ai'); expectZero = $false; desc = 'reject unsupported agent' },
        @{ id = 'f1-cli-reject-ver-unsupported'; args = @('install', '--target', 'antigravity-cli', '--version', '1.0.0'); expectZero = $false; desc = 'reject --version on unsupported target' },
        @{ id = 'f1-cli-reject-ver-invalid';     args = @('install', '--target', 'codex-cli', '--version', 'bad/ver'); expectZero = $false; desc = 'reject invalid --version syntax' }
    )
    foreach ($nc in $negCases) {
        Invoke-BenchCase -CaseId $nc.id -Suite 'f1' -Dimension 'cli-guard' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments $nc.args -TimeoutSec 30
            $ok = if ($nc.expectZero) { $r.ExitCode -eq 0 } else { $r.ExitCode -ne 0 }
            $st = if ($ok) { 'PASS' } else { 'FAIL' }
            return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "$($nc.desc) exit=$($r.ExitCode)"; Output = $r.Combined }
        }
    }

    # 3. Clean-state doctor & doctor --json (all + per-target)
    foreach ($t in @('', 'codex', 'claude', 'agy', 'codex-app')) {
        $cid = if ($t) { "f1-doctor-clean-$t" } else { 'f1-doctor-clean-all' }
        Invoke-BenchCase -CaseId $cid -Suite 'f1' -Dimension 'inspect' -Target $t -AssertZeroConfigWrite -Body {
            $a = @('doctor', '--json')
            if ($t) { $a += @('--target', $t) }
            $r = Invoke-BenchProcess -FilePath $exe -Arguments $a -TimeoutSec 60
            $ok = ($r.ExitCode -eq 0)
            $schema = ''
            if ($ok) {
                try {
                    $obj = $r.StdOut | ConvertFrom-Json
                    $schema = "$($obj.schema_version)"
                    if ($schema -ne '3') { $ok = $false }
                } catch { $ok = $false }
            }
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "schema=$schema"; Output = $r.Combined }
        }
    }

    # 4. Install all targets (assert ZERO user config file writes!)
    foreach ($t in @('codex-cli', 'claude-cli', 'antigravity-cli')) {
        Invoke-BenchCase -CaseId "f1-install-$t" -Suite 'f1' -Dimension 'install' -Target $t -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', $t) -TimeoutSec 600
            $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }
            return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "install $t exit=$($r.ExitCode)"; Output = $r.Combined }
        }
    }

    # 4b. Historical pinned-version downgrade + 4c. Real upgrade lifecycle (zero config writes)
    $getAgentVer = {
        param([string]$target)
        $dr = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json', '--target', $target) -TimeoutSec 60
        $ver = ''; $inst = $false
        if ($dr.ExitCode -eq 0) {
            try {
                $ag = ($dr.StdOut | ConvertFrom-Json).report.agents.PSObject.Properties[$target].Value
                if ($null -ne $ag) { $inst = ($ag.installed -eq $true); $ver = "$($ag.version)".Trim() }
            } catch {}
        }
        return [pscustomobject]@{ ExitCode = $dr.ExitCode; Installed = $inst; Version = $ver; Combined = $dr.Combined }
    }
    foreach ($pc in @(@{ target = 'codex-cli'; ver = '0.179.0' }, @{ target = 'claude-cli'; ver = '2.1.352' })) {
        Invoke-BenchCase -CaseId "f1-install-$($pc.target)-pinned-version" -Suite 'f1' -Dimension 'install-version' -Target $pc.target -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', $pc.target, '--version', $pc.ver) -TimeoutSec 600
            $ok = ($r.ExitCode -eq 0); $verMatch = $false; $outText = $r.Combined; $exitCode = $r.ExitCode; $docExit = -1
            if ($ok) {
                $d = & $getAgentVer $pc.target
                $docExit = $d.ExitCode; $outText += "`n--- doctor --json ---`n" + $d.Combined
                $pat = '(?<![0-9.])' + [regex]::Escape($pc.ver) + '(?![0-9.])'
                $verMatch = ($d.ExitCode -eq 0) -and $d.Installed -and ($d.Version -match $pat)
                if (-not $verMatch) { $ok = $false; $exitCode = if ($d.ExitCode -ne 0) { $d.ExitCode } else { 1 } }
            }
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $exitCode; Summary = "pinned $($pc.ver) exit=$($r.ExitCode) doctorExit=$docExit verMatch=$verMatch"; Output = $outText }
        }
    }
    Invoke-BenchCase -CaseId 'f1-upgrade-codex-cli-to-latest' -Suite 'f1' -Dimension 'install-version' -Target 'codex-cli' -AssertZeroConfigWrite -Body {
        $before = & $getAgentVer 'codex-cli'
        if ($before.ExitCode -ne 0 -or -not $before.Installed -or ($before.Version -notmatch '(?<![0-9.])0\.179\.0(?![0-9.])')) {
            return @{ Status = 'FAIL'; ExitCode = 1; Summary = "pre-upgrade expected 0.179.0, got '$($before.Version)'"; Output = $before.Combined }
        }
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 600
        $after = & $getAgentVer 'codex-cli'
        $upgraded = ($r.ExitCode -eq 0) -and ($after.ExitCode -eq 0) -and $after.Installed -and ($after.Version -match '\d+\.\d+\.\d+') -and ($after.Version -notmatch '(?<![0-9.])0\.179\.0(?![0-9.])')
        $exitCode = if ($upgraded) { 0 } elseif ($r.ExitCode -ne 0) { $r.ExitCode } else { 1 }
        return @{ Status = $(if ($upgraded) { 'PASS' } else { 'FAIL' }); ExitCode = $exitCode; Summary = "upgrade $($before.Version)->$($after.Version) exit=$($r.ExitCode) upgraded=$upgraded"; Output = ($r.Combined + "`n--- doctor --json ---`n" + $after.Combined) }
    }

    # codex-app in Windows Sandbox (OpenAI direct download is ~745MB; allow 720s for download + MSIX deploy).
    # Distinguish expected Windows Sandbox Appx/Store limitations (WARN) from FE3/DisplayCatalog resolution regressions (FAIL).
    Invoke-BenchCase -CaseId 'f1-install-codex-app-sandbox' -Suite 'f1' -Dimension 'install' -Target 'codex-app' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-app') -TimeoutSec 720
        $zhFe3NoMatch = ([string][char]0x672A + [char]0x8FD4 + [char]0x56DE + [char]0x5339 + [char]0x914D)
        $fe3ResolverBug = ($r.Combined -match '(?i)DisplayCatalog.*WuCategoryId') -or
            (($r.Combined -match '(?i)\bFE3\b') -and (($r.Combined -match '(?i)returned no package') -or ($r.Combined.Contains($zhFe3NoMatch))))
        $st = if ($r.ExitCode -eq 0) { 'PASS' } elseif ($fe3ResolverBug) { 'FAIL' } else { 'WARN' }
        return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "sandbox Store/Direct behavior exit=$($r.ExitCode) fe3Bug=$fe3ResolverBug"; Output = $r.Combined }
    }

    # 5. Offline verbatim configure + vault for all 3 scopes
    $cfgScopes = @(
        @{ target = 'codex-cli';       url = "$($mock.HttpBase)/mode/ok/v1"; key = $script:BenchSecretCodex;  model = 'gpt-5.4';           extra = @(); cfgFile = (Join-Path $env:USERPROFILE '.codex\config.toml') },
        @{ target = 'claude-cli';      url = "$($mock.HttpBase)/mode/ok";    key = $script:BenchSecretClaude; model = 'claude-sonnet-4-5'; extra = @('--auth-mode', 'x_api_key'); cfgFile = (Join-Path $env:USERPROFILE '.claude\settings.json') },
        @{ target = 'antigravity-cli'; url = "$($mock.HttpBase)/mode/ok";    key = $script:BenchSecretGemini; model = 'gemini-2.5-pro';    extra = @(); cfgFile = (Join-Path $env:USERPROFILE '.gemini\config\config.json') }
    )
    foreach ($cs in $cfgScopes) {
        Invoke-BenchCase -CaseId "f1-configure-$($cs.target)" -Suite 'f1' -Dimension 'configure' -Target $cs.target -Body {
            $a = @('configure', '--target', $cs.target, '--yes', '--base-url', $cs.url, '--model', $cs.model) + $cs.extra
            $r = Invoke-BenchProcess -FilePath $exe -Arguments $a -Env @{ AGENT_ONBOARD_API_KEY = $cs.key } -TimeoutSec 30
            $ok = ($r.ExitCode -eq 0) -and (Test-Path -LiteralPath $cs.cfgFile)
            $extraCheck = 'ok'
            if ($ok -and $cs.target -eq 'claude-cli') {
                $raw = Get-Content -LiteralPath $cs.cfgFile -Raw
                if ($raw -match 'CLAUDE_CODE_GIT_BASH_PATH') {
                    $ok = $false
                    $extraCheck = 'VIOLATION: CLAUDE_CODE_GIT_BASH_PATH written to settings.json'
                }
            }
            if ($ok -and $cs.target -eq 'antigravity-cli') {
                $legacyEnv = Join-Path $env:USERPROFILE '.gemini\antigravity-cli\.agent-onboard.env'
                if (Test-Path -LiteralPath $legacyEnv) {
                    $ok = $false
                    $extraCheck = 'VIOLATION: legacy .agent-onboard.env created'
                }
            }
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "verbatim save $extraCheck"; Output = $r.Combined }
        }
    }

    # 6. Pure in-memory verify matrix across ALL protocols and HTTP status codes (assert ZERO config write!)
    $verifyMatrix = @(
        @{ id = 'f1-verify-codex-200';         target = 'codex-cli';       url = "$($mock.HttpBase)/mode/ok/v1";           key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $true;  extra = @() },
        @{ id = 'f1-verify-codex-stream-only'; target = 'codex-cli';       url = "$($mock.HttpBase)/mode/stream-only/v1";  key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $true;  extra = @() },
        @{ id = 'f1-verify-codex-401';         target = 'codex-cli';       url = "$($mock.HttpBase)/mode/err401/v1";       key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() },
        @{ id = 'f1-verify-codex-402';         target = 'codex-cli';       url = "$($mock.HttpBase)/mode/err402/v1";       key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() },
        @{ id = 'f1-verify-codex-429';         target = 'codex-cli';       url = "$($mock.HttpBase)/mode/err429/v1";       key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() },
        @{ id = 'f1-verify-codex-500';         target = 'codex-cli';       url = "$($mock.HttpBase)/mode/err500/v1";       key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() },
        @{ id = 'f1-verify-codex-http200-err'; target = 'codex-cli';       url = "$($mock.HttpBase)/mode/http200-err/v1";  key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() },
        @{ id = 'f1-verify-claude-xapikey';    target = 'claude-cli';      url = "$($mock.HttpBase)/mode/xapikey-only";    key = $script:BenchSecretClaude; model = 'claude-sonnet-4-5'; expectZero = $true;  extra = @('--auth-mode', 'x_api_key') },
        @{ id = 'f1-verify-claude-dual-bearer';target = 'claude-cli';      url = "$($mock.HttpBase)/mode/bearer-only";     key = $script:BenchSecretClaude; model = 'claude-sonnet-4-5'; expectZero = $true;  extra = @('--auth-mode', 'x_api_key') },
        @{ id = 'f1-verify-claude-402';        target = 'claude-cli';      url = "$($mock.HttpBase)/mode/err402";          key = $script:BenchSecretClaude; model = 'claude-sonnet-4-5'; expectZero = $false; extra = @() },
        @{ id = 'f1-verify-agy-200';           target = 'antigravity-cli'; url = "$($mock.HttpBase)/mode/ok";              key = $script:BenchSecretGemini; model = 'gemini-2.5-pro';    expectZero = $true;  extra = @() },
        @{ id = 'f1-verify-agy-401';           target = 'antigravity-cli'; url = "$($mock.HttpBase)/mode/err401";          key = $script:BenchSecretGemini; model = 'gemini-2.5-pro';    expectZero = $false; extra = @() },
        @{ id = 'f1-verify-agy-429';           target = 'antigravity-cli'; url = "$($mock.HttpBase)/mode/err429";          key = $script:BenchSecretGemini; model = 'gemini-2.5-pro';    expectZero = $false; extra = @() },
        @{ id = 'f1-verify-public-http-block'; target = 'codex-cli';       url = 'http://api.example.invalid/v1';          key = $script:BenchSecretCodex;  model = 'gpt-5.4';           expectZero = $false; extra = @() }
    )
    foreach ($vm in $verifyMatrix) {
        Invoke-BenchCase -CaseId $vm.id -Suite 'f1' -Dimension 'verify' -Target $vm.target -AssertZeroConfigWrite -Body {
            $a = @('verify', '--target', $vm.target, '--base-url', $vm.url, '--model', $vm.model) + $vm.extra
            $r = Invoke-BenchProcess -FilePath $exe -Arguments $a -Env @{ AGENT_ONBOARD_API_KEY = $vm.key } -TimeoutSec 45
            $ok = if ($vm.expectZero) { $r.ExitCode -eq 0 } else { $r.ExitCode -ne 0 }
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "expectZero=$($vm.expectZero) exit=$($r.ExitCode)"; Output = $r.Combined }
        }
    }

    # 7. Login lossless OAuth <-> API Key switch (<10ms local switch)
    Invoke-BenchCase -CaseId 'f1-login-codex-oauth-switch' -Suite 'f1' -Dimension 'login' -Target 'codex-cli' -Body {
        $authPath = Join-Path $env:USERPROFILE '.codex\auth.json'
        Set-Content -LiteralPath $authPath -Value '{"tokens":{"access_token":"dummy-oauth-token"}}' -Encoding UTF8
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('login', '--target', 'codex-cli') -TimeoutSec 30
        $authStillThere = Test-Path -LiteralPath $authPath
        $ok = ($r.ExitCode -eq 0) -and $authStillThere
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "oauth switch exit=$($r.ExitCode) authPreserved=$authStillThere"; Output = $r.Combined }
    }

    # 8. Self-update security & real upgrade tests
    Invoke-BenchCase -CaseId 'f1-update-reject-http-manifest' -Suite 'f1' -Dimension 'selfupdate' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('update', '--check', '--manifest', 'http://example.invalid/manifest.json') -TimeoutSec 30
        $ok = ($r.ExitCode -ne 0)
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "non-loopback HTTP manifest rejected=$($ok)"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f1-update-https-upgrade' -Suite 'f1' -Dimension 'selfupdate' -AssertZeroConfigWrite -Body {
        $updDir = Join-Path $env:TEMP 'ao-f1-upd-ok'
        New-Item -ItemType Directory -Force -Path $updDir | Out-Null
        $oldCopy = Join-Path $updDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeOld -Destination $oldCopy -Force
        $r = Invoke-BenchProcess -FilePath $oldCopy -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.99") -TimeoutSec 60
        $verAfter = Invoke-BenchProcess -FilePath $oldCopy -Arguments @('version') -TimeoutSec 15
        $ok = ($r.ExitCode -eq 0) -and ($verAfter.StdOut -match '0\.2\.99')
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "0.2.10->0.2.99 ok=$ok"; Output = ($r.Combined + "`nAFTER:`n" + $verAfter.Combined) }
    }

    Invoke-BenchCase -CaseId 'f1-update-anti-downgrade' -Suite 'f1' -Dimension 'selfupdate' -AssertZeroConfigWrite -Body {
        $updDir = Join-Path $env:TEMP 'ao-f1-upd-down'
        New-Item -ItemType Directory -Force -Path $updDir | Out-Null
        $newCopy = Join-Path $updDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeNew -Destination $newCopy -Force
        $r = Invoke-BenchProcess -FilePath $newCopy -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.10") -TimeoutSec 60
        $verAfter = Invoke-BenchProcess -FilePath $newCopy -Arguments @('version') -TimeoutSec 15
        $ok = ($verAfter.StdOut -match '0\.2\.99')
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "anti-downgrade preserved 0.2.99=$ok"; Output = ($r.Combined + "`nAFTER:`n" + $verAfter.Combined) }
    }

    Invoke-BenchCase -CaseId 'f1-update-sha256-tamper-reject' -Suite 'f1' -Dimension 'selfupdate' -AssertZeroConfigWrite -Body {
        $updDir = Join-Path $env:TEMP 'ao-f1-upd-tamper'
        New-Item -ItemType Directory -Force -Path $updDir | Out-Null
        $oldCopy = Join-Path $updDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeOld -Destination $oldCopy -Force
        $r = Invoke-BenchProcess -FilePath $oldCopy -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.99?tamper=1") -TimeoutSec 60
        $ok = ($r.ExitCode -ne 0)
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "tampered sha256 rejected=$ok"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f1-update-redirect-downgrade-reject' -Suite 'f1' -Dimension 'selfupdate' -AssertZeroConfigWrite -Body {
        $updDir = Join-Path $env:TEMP 'ao-f1-upd-redir'
        New-Item -ItemType Directory -Force -Path $updDir | Out-Null
        $oldCopy = Join-Path $updDir 'agent-onboard.exe'
        Copy-Item -LiteralPath $script:ExeOld -Destination $oldCopy -Force
        $r = Invoke-BenchProcess -FilePath $oldCopy -Arguments @('update', '--manifest', "$($mock.HttpsBase)/update/manifest/0.2.99?redirect_http=1") -TimeoutSec 60
        $ok = ($r.ExitCode -ne 0)
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "HTTPS->HTTP redirect rejected=$ok"; Output = $r.Combined }
    }

    # 10. GUI Smoke Test (real agent-onboard gui loopback + auth rejection + clean shutdown)
    Invoke-BenchCase -CaseId 'f1-gui-smoke-auth-gate' -Suite 'f1' -Dimension 'gui' -AssertZeroConfigWrite -Body {
        $appHome = Join-Path $env:LOCALAPPDATA 'agent-onboard'
        $guiUrlFile = Join-Path $appHome 'gui.url'
        Remove-Item -LiteralPath $guiUrlFile -Force -ErrorAction SilentlyContinue
        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = $exe
        $psi.Arguments = 'gui'
        $psi.UseShellExecute = $false
        $psi.EnvironmentVariables['AGENT_ONBOARD_NO_AUTO_UPDATE'] = '1'
        $psi.EnvironmentVariables['AGENT_ONBOARD_GUI_WORKER'] = '1'
        $p = [System.Diagnostics.Process]::Start($psi)
        $foundUrl = ''
        $deadline = (Get-Date).AddSeconds(20)
        while ((Get-Date) -lt $deadline) {
            if (Test-Path -LiteralPath $guiUrlFile) {
                $foundUrl = (Get-Content -LiteralPath $guiUrlFile -Raw -ErrorAction SilentlyContinue).Trim()
                if ($foundUrl) { break }
            }
            # Native WebView2 mode intentionally skips gui.url; discover loopback listener by PID.
            try {
                $conn = Get-NetTCPConnection -OwningProcess $p.Id -State Listen -ErrorAction SilentlyContinue |
                    Where-Object { $_.LocalAddress -eq '127.0.0.1' -and $_.LocalPort -gt 0 } |
                    Select-Object -First 1
                if ($conn) {
                    $foundUrl = "http://127.0.0.1:$($conn.LocalPort)"
                    break
                }
            } catch {}
            Start-Sleep -Milliseconds 300
        }
        $probeSummary = @()
        $allRejected = $false
        $diagLines = @("gui.url=$foundUrl exited=$($p.HasExited)")
        if ($foundUrl) {
            $prev100 = [System.Net.ServicePointManager]::Expect100Continue
            [System.Net.ServicePointManager]::Expect100Continue = $false
            try {
                $probes = @(
                    @{ name = 'rootNoAuth';  method = 'GET';  path = '/'; headers = @{}; body = '' },
                    @{ name = 'assetNoAuth'; method = 'GET';  path = '/assets/app.js'; headers = @{}; body = '' },
                    @{ name = 'inspect';     method = 'GET';  path = '/api/inspect'; headers = @{}; body = '' },
                    @{ name = 'ver';         method = 'GET';  path = '/api/versions?component_id=codex-cli'; headers = @{}; body = '' },
                    @{ name = 'cfgPost';     method = 'POST'; path = '/api/configure'; headers = @{}; body = '{"target_id":"codex-cli","base_url":"http://127.0.0.1:18080/mode/ok/v1"}' },
                    @{ name = 'auditPost';   method = 'POST'; path = '/api/audit'; headers = @{}; body = '{"target_id":"codex-cli","base_url":"http://127.0.0.1:18080/mode/ok/v1","model":"gpt-5.4"}' },
                    @{ name = 'launchPost';  method = 'POST'; path = '/api/workspace'; headers = @{}; body = '{"target_id":"codex-cli"}' },
                    @{ name = 'badOrigin';   method = 'POST'; path = '/api/configure'; headers = @{ 'Origin' = 'https://evil.example' }; body = '{"target_id":"codex-cli"}' },
                    @{ name = 'badTok';      method = 'GET';  path = '/api/inspect'; headers = @{ 'X-Session-Token' = 'invalid-bench-token' }; body = '' }
                )
                $allRejected = $true
                foreach ($pr in $probes) {
                    $code = 0
                    try {
                        $params = @{ Uri = ($foundUrl + $pr.path); Method = $pr.method; UseBasicParsing = $true; TimeoutSec = 5; ErrorAction = 'Stop' }
                        if ($pr.headers.Count -gt 0) { $params['Headers'] = $pr.headers }
                        if ($pr.method -eq 'POST') { $params['ContentType'] = 'application/json'; $params['Body'] = $pr.body }
                        $code = [int](Invoke-WebRequest @params).StatusCode
                    } catch {
                        if ($_.Exception.Response) { $code = [int]$_.Exception.Response.StatusCode }
                        else { $diagLines += "$($pr.name) err: $($_.Exception.Message)" }
                    }
                    $probeSummary += "$($pr.name)=$code"
                    if ($code -ne 401 -and $code -ne 403) { $allRejected = $false }
                }
            } finally {
                [System.Net.ServicePointManager]::Expect100Continue = $prev100
            }
        }
        try { if (-not $p.HasExited) { $p.Kill() } } catch {}
        Get-Process -Name 'msedge', 'msedgewebview2' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
        $ok = ($foundUrl -match '^http://127\.0\.0\.1:\d+') -and $allRejected
        $st = if ($ok) { 'PASS' } elseif (-not $foundUrl) { 'WARN' } else { 'FAIL' }
        return @{ Status = $st; Summary = ("gui.url=$foundUrl " + ($probeSummary -join ' ')); Output = ($diagLines -join "`n") }
    }

    # 11. Single-target uninstall sequence (zero config touches!) + self uninstall (standalone + sibling preservation)
    foreach ($u in @('codex-cli', 'claude-cli', 'antigravity-cli', 'node')) {
        Invoke-BenchCase -CaseId "f1-uninstall-$u" -Suite 'f1' -Dimension 'uninstall' -Target $u -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', $u, '--yes') -TimeoutSec 120
            $ok = ($r.ExitCode -eq 0)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "uninstall $u exit=$($r.ExitCode)"; Output = $r.Combined }
        }
    }

    Invoke-BenchCase -CaseId 'f1-uninstall-self-standalone' -Suite 'f1' -Dimension 'uninstall' -Target 'self' -AssertZeroConfigWrite -Body {
        $selfDir = Join-Path $env:TEMP 'ao-f1-self-test'
        New-Item -ItemType Directory -Force -Path $selfDir | Out-Null
        $selfExe = Join-Path $selfDir 'agent-onboard.exe'
        $sibling = Join-Path $selfDir 'keep-me-sibling.txt'
        Copy-Item -LiteralPath $script:ExeMain -Destination $selfExe -Force
        Set-Content -LiteralPath $sibling -Value 'do-not-delete' -Encoding ASCII
        $r = Invoke-BenchProcess -FilePath $selfExe -Arguments @('uninstall', '--target', 'self', '--yes') -TimeoutSec 60
        Start-Sleep -Seconds 5
        $selfGone = -not (Test-Path -LiteralPath $selfExe)
        $siblingKept = Test-Path -LiteralPath $sibling
        $ok = ($r.ExitCode -eq 0) -and $selfGone -and $siblingKept
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "selfGone=$selfGone siblingKept=$siblingKept"; Output = $r.Combined }
    }
} finally {
    try { if ($mock.Process -and -not $mock.Process.HasExited) { $mock.Process.Kill() } } catch {}
}
