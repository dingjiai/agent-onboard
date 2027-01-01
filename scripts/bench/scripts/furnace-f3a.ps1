# Furnace F3A: Network Chaos Matrix (No-VPN, Dead Proxy, Blackhole Proxy, WinINET Proxy, Throttled/Drop Resume, Auth Proxy)
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$exe = $script:ExeMain
$noVpnRounds = if ($Profile -eq 'smoke') { 1 } else { 2 }

$overseasHosts = @(
    'github.com',
    'api.github.com',
    'objects.githubusercontent.com',
    'release-assets.githubusercontent.com',
    'raw.githubusercontent.com',
    'nodejs.org',
    'registry.npmjs.org',
    'api.openai.com',
    'auth.openai.com',
    'chatgpt.com',
    'api.anthropic.com',
    'claude.ai',
    'generativelanguage.googleapis.com'
)

function Set-WinInetProxy {
    param([bool]$Enable, [string]$Server = '')
    $regPath = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
    Set-ItemProperty -Path $regPath -Name ProxyEnable -Value $(if ($Enable) { 1 } else { 0 }) -Type DWord
    if ($Server) {
        Set-ItemProperty -Path $regPath -Name ProxyServer -Value $Server -Type String
    } else {
        Remove-ItemProperty -Path $regPath -Name ProxyServer -ErrorAction SilentlyContinue
    }
}

try {
    # 1. No-VPN Mainland China Simulation (repeated rounds)
    for ($round = 1; $round -le $noVpnRounds; $round++) {
        Reset-SandboxAppState
        Set-HostsBlocklist -HostsToBlock $overseasHosts

        Invoke-BenchCase -CaseId "f3a-r$round-novpn-doctor" -Suite 'f3a' -Round $round -Dimension 'network-novpn' -NetworkProfile 'no-vpn' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -TimeoutSec 60
            return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "no-vpn doctor exit=$($r.ExitCode)"; Output = $r.Combined }
        }

        Invoke-BenchCase -CaseId "f3a-r$round-novpn-install-codex" -Suite 'f3a' -Round $round -Dimension 'network-novpn' -Target 'codex-cli' -NetworkProfile 'no-vpn' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
            return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "no-vpn codex domestic failover exit=$($r.ExitCode)"; Output = $r.Combined }
        }

        Invoke-BenchCase -CaseId "f3a-r$round-novpn-install-claude" -Suite 'f3a' -Round $round -Dimension 'network-novpn' -Target 'claude-cli' -NetworkProfile 'no-vpn' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'claude-cli') -TimeoutSec 420
            return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "no-vpn claude domestic failover exit=$($r.ExitCode)"; Output = $r.Combined }
        }

        Invoke-BenchCase -CaseId "f3a-r$round-novpn-login-geoblock" -Suite 'f3a' -Round $round -Dimension 'network-novpn' -Target 'codex-cli' -NetworkProfile 'no-vpn' -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('login', '--target', 'codex-cli', '--prepare-only') -TimeoutSec 30
            # Under no-vpn, auth.openai.com is unreachable -> fast preflight warning/guidance expected, must NOT hang or panic
            $noPanic = ($r.Combined -notmatch 'panic:|runtime error:')
            $hasOutput = ($r.Combined.Trim().Length -gt 0)
            $ok = (-not $r.TimedOut) -and ($r.DurationMs -lt 20000) -and $noPanic -and $hasOutput
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "geoblock preflight $($r.DurationMs)ms exit=$($r.ExitCode) noPanic=$noPanic"; Output = $r.Combined }
        }
    }

    Set-HostsBlocklist -HostsToBlock @()

    # 2. Dead Local Proxy (Connection Refused) - regression guard for update --check speed!
    $deadEnv = @{
        HTTP_PROXY  = 'http://127.0.0.1:17890'
        HTTPS_PROXY = 'http://127.0.0.1:17890'
    }
    Invoke-BenchCase -CaseId 'f3a-deadproxy-update-check-fast' -Suite 'f3a' -Dimension 'network-proxy' -NetworkProfile 'dead-proxy-refused' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('update', '--check') -Env $deadEnv -TimeoutSec 30
        $fast = (-not $r.TimedOut) -and ($r.DurationMs -lt 8000)
        return @{ Status = $(if ($fast) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "dead-proxy update --check took $($r.DurationMs)ms"; Output = $r.Combined }
    }

    Invoke-BenchCase -CaseId 'f3a-deadproxy-doctor' -Suite 'f3a' -Dimension 'network-proxy' -NetworkProfile 'dead-proxy-refused' -AssertZeroConfigWrite -Body {
        $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -Env $deadEnv -TimeoutSec 45
        $ok = ($r.ExitCode -eq 0) -and (-not $r.TimedOut)
        return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "dead-proxy doctor exit=$($r.ExitCode) $($r.DurationMs)ms"; Output = $r.Combined }
    }

    # 3. Blackhole Proxy (accepts TCP, hangs forever -> must obey timeout and not hang!)
    $bh = Start-BenchFaultProxy -Port 18891 -Blackhole
    try {
        $bhEnv = @{ HTTP_PROXY = $bh.ProxyURL; HTTPS_PROXY = $bh.ProxyURL }
        Invoke-BenchCase -CaseId 'f3a-blackhole-proxy-update-check' -Suite 'f3a' -Dimension 'network-proxy' -NetworkProfile 'blackhole-proxy' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('update', '--check') -Env $bhEnv -TimeoutSec 75
            $ok = (-not $r.TimedOut)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "blackhole bounded exit=$($r.ExitCode) $($r.DurationMs)ms"; Output = $r.Combined }
        }
    } finally {
        try { $bh.Process.Kill() } catch {}
    }

    # 4. WinINET System Proxy + NO_PROXY loopback bypass
    $mock = Start-BenchMockAPI -HttpPort 18082 -HttpsPort 18445
    try {
        Set-WinInetProxy -Enable $true -Server '127.0.0.1:17890'
        Invoke-BenchCase -CaseId 'f3a-wininet-noproxy-loopback-verify' -Suite 'f3a' -Dimension 'network-proxy' -Target 'codex-cli' -NetworkProfile 'wininet-dead-with-noproxy' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('verify', '--target', 'codex-cli', '--base-url', "$($mock.HttpBase)/mode/ok/v1", '--model', 'gpt-5.4') -Env @{
                AGENT_ONBOARD_API_KEY = $script:BenchSecretCodex
                NO_PROXY              = '127.0.0.1,localhost'
            } -TimeoutSec 30
            return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "loopback verify bypasses dead WinINET proxy exit=$($r.ExitCode)"; Output = $r.Combined }
        }
    } finally {
        Set-WinInetProxy -Enable $false
        try { $mock.Process.Kill() } catch {}
    }

    # 5. Slow + Throttled + Mid-Stream TCP Drop Proxy (tests resumable download & retry!)
    # Installing codex-cli pulls Portable Node.js zip (~40 MB) + @openai/codex native package (~170 MB) from domestic mirrors, exercising throttling + 2 TCP drops + Range resume without VPN dependency.
    $flaky = Start-BenchFaultProxy -Port 18892 -LatencyMs 600 -ThrottleKB 600 -DropFirstKB 512 -DropCount 2
    try {
        Reset-SandboxAppState
        $flakyEnv = @{ HTTP_PROXY = $flaky.ProxyURL; HTTPS_PROXY = $flaky.ProxyURL }
        Invoke-BenchCase -CaseId 'f3a-flaky-throttle-drop-install-codex' -Suite 'f3a' -Dimension 'network-flaky' -Target 'codex-cli' -NetworkProfile 'latency600ms-600kbps-drop2' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -Env $flakyEnv -TimeoutSec 600
            return @{ Status = $(if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "flaky+drop codex install exit=$($r.ExitCode) $($r.DurationMs)ms"; Output = $r.Combined }
        }
    } finally {
        try { $flaky.Process.Kill() } catch {}
    }

    # 6. Authenticated Proxy Secret Redaction Check
    $authProxy = Start-BenchFaultProxy -Port 18893 -RequireAuth ("benchuser:" + $script:BenchSecretProxy)
    try {
        $authUrl = "http://benchuser:$($script:BenchSecretProxy)@127.0.0.1:18893"
        Invoke-BenchCase -CaseId 'f3a-auth-proxy-redaction' -Suite 'f3a' -Dimension 'security' -NetworkProfile 'auth-proxy' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('doctor', '--json') -Env @{ HTTP_PROXY = $authUrl; HTTPS_PROXY = $authUrl } -TimeoutSec 45
            $leaked = Test-StringHasSecretLeak $r.Combined
            $ok = ($r.ExitCode -eq 0) -and (-not $leaked)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "proxy secret redacted=$(-not $leaked)"; Output = $r.Combined }
        }
    } finally {
        try { $authProxy.Process.Kill() } catch {}
    }
} finally {
    Set-HostsBlocklist -HostsToBlock @()
    Set-WinInetProxy -Enable $false
}
