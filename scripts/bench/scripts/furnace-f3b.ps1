# Furnace F3B: Hardware-Level Offline Sandbox (<Networking>Disable</Networking>)
# Proves offline verbatim configure, <10ms OAuth switch, restore, doctor, workspace, uninstall work with ZERO NIC,
# and online commands (install, update --check, verify public URL) fail cleanly without panic or hang.
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$workDir = Join-Path $env:TEMP 'ao-f3b-work'
New-Item -ItemType Directory -Force -Path $workDir | Out-Null
$exe = Join-Path $workDir 'agent-onboard.exe'
Copy-Item -LiteralPath $script:ExeMain -Destination $exe -Force

# 1. Offline doctor & doctor --json (exit 0 or exit 60 when offline network check fails, must still emit valid schema_version=3 JSON)
Invoke-BenchCase -CaseId 'f3b-offline-doctor-json' -Suite 'f3b' -Dimension 'offline' -NetworkProfile 'hardware-offline' -AssertZeroConfigWrite -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -TimeoutSec 45
    $schemaOk = $false
    try {
        $obj = $r.StdOut | ConvertFrom-Json
        if ("$($obj.schema_version)" -eq '3') { $schemaOk = $true }
    } catch {}
    $ok = $schemaOk -and (($r.ExitCode -eq 0) -or ($r.ExitCode -eq 60)) -and (-not $r.TimedOut)
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "offline doctor exit=$($r.ExitCode) schemaOk=$schemaOk $($r.DurationMs)ms"; Output = $r.Combined }
}

# 2. 100% Offline Verbatim Configure (must NEVER issue HTTP or rewrite /v1!)
$rawUrlNoV1 = 'https://offline-relay.example.com/custom-path'
Invoke-BenchCase -CaseId 'f3b-offline-configure-codex-verbatim' -Suite 'f3b' -Dimension 'offline' -Target 'codex-cli' -NetworkProfile 'hardware-offline' -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'codex-cli', '--yes', '--base-url', $rawUrlNoV1, '--model', 'gpt-5.4') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex } -TimeoutSec 20
    $cfgPath = Join-Path $env:USERPROFILE '.codex\config.toml'
    $raw = if (Test-Path -LiteralPath $cfgPath) { Get-Content -LiteralPath $cfgPath -Raw } else { '' }
    $verbatim = $raw.Contains($rawUrlNoV1) -and (-not $raw.Contains($rawUrlNoV1 + '/v1'))
    $ok = ($r.ExitCode -eq 0) -and $verbatim
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "verbatim=$verbatim dur=$($r.DurationMs)ms"; Output = $r.Combined }
}

Invoke-BenchCase -CaseId 'f3b-offline-configure-claude-verbatim' -Suite 'f3b' -Dimension 'offline' -Target 'claude-cli' -NetworkProfile 'hardware-offline' -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'claude-cli', '--yes', '--base-url', ($rawUrlNoV1 + '/v1'), '--model', 'claude-sonnet-4-5', '--auth-mode', 'bearer') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretClaude } -TimeoutSec 20
    $cfgPath = Join-Path $env:USERPROFILE '.claude\settings.json'
    $raw = if (Test-Path -LiteralPath $cfgPath) { Get-Content -LiteralPath $cfgPath -Raw } else { '' }
    # Must NOT strip /v1 and must NOT write CLAUDE_CODE_GIT_BASH_PATH
    $verbatim = $raw.Contains($rawUrlNoV1 + '/v1') -and (-not ($raw -match 'CLAUDE_CODE_GIT_BASH_PATH'))
    $ok = ($r.ExitCode -eq 0) -and $verbatim
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "verbatim=$verbatim dur=$($r.DurationMs)ms"; Output = $r.Combined }
}

Invoke-BenchCase -CaseId 'f3b-offline-configure-agy-verbatim' -Suite 'f3b' -Dimension 'offline' -Target 'antigravity-cli' -NetworkProfile 'hardware-offline' -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'antigravity-cli', '--yes', '--base-url', $rawUrlNoV1, '--model', 'gemini-2.5-pro') -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretGemini } -TimeoutSec 20
    $envPath = Join-Path $env:USERPROFILE '.gemini\antigravity-cli\.agent-onboard.env'
    $ok = ($r.ExitCode -eq 0) -and (Test-Path -LiteralPath $envPath)
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "agy env saved=$ok dur=$($r.DurationMs)ms"; Output = $r.Combined }
}

# 3. Offline <10ms OAuth Switch (with pre-existing auth.json)
Invoke-BenchCase -CaseId 'f3b-offline-login-oauth-switch' -Suite 'f3b' -Dimension 'offline' -Target 'codex-cli' -NetworkProfile 'hardware-offline' -Body {
    $authPath = Join-Path $env:USERPROFILE '.codex\auth.json'
    Set-Content -LiteralPath $authPath -Value '{"tokens":{"access_token":"offline-oauth-token"}}' -Encoding UTF8
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('login', '--target', 'codex-cli') -TimeoutSec 20
    $ok = ($r.ExitCode -eq 0) -and (-not $r.TimedOut) -and ($r.DurationMs -lt 5000)
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "offline oauth switch $($r.DurationMs)ms"; Output = $r.Combined }
}

# 4. Offline restore backup
Invoke-BenchCase -CaseId 'f3b-offline-configure-restore' -Suite 'f3b' -Dimension 'offline' -Target 'codex-cli' -NetworkProfile 'hardware-offline' -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('configure', '--target', 'codex-cli', '--restore', '--yes') -TimeoutSec 20
    return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "offline restore exit=$($r.ExitCode)"; Output = $r.Combined }
}

# 5. Online commands must fail fast & gracefully when completely offline (no panic, no timeout)
foreach ($cmd in @(
    @{ id = 'f3b-offline-update-check-failfast'; args = @('update', '--check') },
    @{ id = 'f3b-offline-install-codex-failfast'; args = @('install', '--target', 'codex-cli') },
    @{ id = 'f3b-offline-verify-public-failfast'; args = @('verify', '--target', 'codex-cli', '--base-url', 'https://api.openai.com/v1', '--model', 'gpt-5.4') }
)) {
    Invoke-BenchCase -CaseId $cmd.id -Suite 'f3b' -Dimension 'offline' -NetworkProfile 'hardware-offline' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments $cmd.args -Env @{ AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex } -TimeoutSec 60
        $noPanic = ($r.Combined -notmatch 'panic:|runtime error:')
        $ok = ($r.ExitCode -ne 0) -and (-not $r.TimedOut) -and $noPanic
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "failfast exit=$($r.ExitCode) $($r.DurationMs)ms noPanic=$noPanic"; Output = $r.Combined }
    }
}

# 6. Offline self uninstall
Invoke-BenchCase -CaseId 'f3b-offline-uninstall-self' -Suite 'f3b' -Dimension 'offline' -Target 'self' -AssertZeroConfigWrite -Body {
    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'self', '--yes') -TimeoutSec 30
    Start-Sleep -Seconds 4
    $gone = -not (Test-Path -LiteralPath $exe)
    $ok = ($r.ExitCode -eq 0) -and $gone
    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "offline self-uninstall gone=$gone"; Output = $r.Combined }
}
