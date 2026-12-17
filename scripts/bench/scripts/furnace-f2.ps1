# Furnace F2: Exhaustive Mirror & Source Matrix x Multi-Round
# Isolates EVERY single mirror via hosts blocklist (0.0.0.0 on sibling mirrors) with zero code changes.
param([string]$Profile = 'full')

$ErrorActionPreference = 'Stop'

$rounds = if ($Profile -eq 'smoke') { 1 } else { 4 }
$exe = $script:ExeMain

$nodeMirrors = @(
    @{ name = 'nodejs.org';                 host = 'nodejs.org' },
    @{ name = 'npmmirror-node';             host = 'npmmirror.com' },
    @{ name = 'tencent-node';               host = 'mirrors.cloud.tencent.com' },
    @{ name = 'tuna-node';                  host = 'mirrors.tuna.tsinghua.edu.cn' }
)
$allNodeHosts = @($nodeMirrors | ForEach-Object { $_.host })

$npmRegistries = @(
    @{ name = 'npmjs.org';                  host = 'registry.npmjs.org' },
    @{ name = 'npmmirror-npm';              host = 'registry.npmmirror.com' },
    @{ name = 'tencent-npm';                host = 'mirrors.cloud.tencent.com' }
)
$allNpmHosts = @($npmRegistries | ForEach-Object { $_.host })

$gitMirrors = @(
    @{ name = 'github-git';                 host = 'github.com' },
    @{ name = 'registry-npmmirror-git';     host = 'registry.npmmirror.com' },
    @{ name = 'npmmirror-git';              host = 'npmmirror.com' }
)
$allGitHosts = @($gitMirrors | ForEach-Object { $_.host })

$pwshMirrors = @(
    @{ name = 'github-pwsh';                host = 'github.com' },
    @{ name = 'gh-proxy-pwsh';              host = 'gh-proxy.com' },
    @{ name = 'gh-proxy-org-pwsh';          host = 'gh-proxy.org' }
)
$allPwshHosts = @($pwshMirrors | ForEach-Object { $_.host })

try {
    for ($round = 1; $round -le $rounds; $round++) {
        Write-Host "--- Mirror Matrix Round $round / $rounds ---"

        # A. All-open racing baseline (full codex + claude + agy)
        Set-HostsBlocklist -HostsToBlock @()
        Reset-SandboxAppState
        Invoke-BenchCase -CaseId "f2-r$round-race-all-codex" -Suite 'f2' -Round $round -Dimension 'mirror-race' -Target 'codex-cli' -Mirror 'all-open-race' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
            $cacheMB = Get-DirectorySizeMB (Join-Path $env:LOCALAPPDATA 'agent-onboard\cache\npm-cache')
            $ok = ($r.ExitCode -eq 0) -and ($cacheMB -lt 1.0)
            return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "race install exit=$($r.ExitCode) npmCacheMB=$cacheMB"; Output = $r.Combined }
        }

        # B. Isolate each of the 4 Node mirrors individually (via installing codex-cli with clean appHome)
        foreach ($nm in $nodeMirrors) {
            Reset-SandboxAppState
            $block = @($allNodeHosts | Where-Object { $_ -ne $nm.host })
            Set-HostsBlocklist -HostsToBlock $block
            Invoke-BenchCase -CaseId "f2-r$round-node-$($nm.name)" -Suite 'f2' -Round $round -Dimension 'mirror-node' -Target 'node+codex-cli' -Mirror $nm.name -NetworkProfile 'single-mirror' -AssertZeroConfigWrite -Body {
                $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'codex-cli') -TimeoutSec 420
                $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }
                return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "node mirror=$($nm.name) exit=$($r.ExitCode)"; Output = $r.Combined }
            }
        }

        # C. Keep Node installed, isolate each of the 3 npm registries for BOTH codex-cli and claude-cli
        Set-HostsBlocklist -HostsToBlock @()
        foreach ($nr in $npmRegistries) {
            $block = @($allNpmHosts | Where-Object { $_ -ne $nr.host })
            foreach ($agent in @('codex-cli', 'claude-cli')) {
                # Uninstall only the target agent so Node stays warm and we purely measure npm registry speed & reliability
                Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', $agent, '--yes') -TimeoutSec 60 | Out-Null
                Set-HostsBlocklist -HostsToBlock $block
                Invoke-BenchCase -CaseId "f2-r$round-npm-$($nr.name)-$agent" -Suite 'f2' -Round $round -Dimension 'mirror-npm' -Target $agent -Mirror $nr.name -NetworkProfile 'single-mirror' -AssertZeroConfigWrite -Body {
                    $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', $agent) -TimeoutSec 420
                    $cacheMB = Get-DirectorySizeMB (Join-Path $env:LOCALAPPDATA 'agent-onboard\cache\npm-cache')
                    $ok = ($r.ExitCode -eq 0) -and ($cacheMB -lt 1.0)
                    return @{ Status = $(if ($ok) { 'PASS' } else { 'FAIL' }); ExitCode = $r.ExitCode; Summary = "npm=$($nr.name) exit=$($r.ExitCode) cacheMB=$cacheMB"; Output = $r.Combined }
                }
            }
        }

        # D. Antigravity CLI native source (SHA-512 verified, zero Node)
        Set-HostsBlocklist -HostsToBlock @()
        Invoke-BenchProcess -FilePath $exe -Arguments @('uninstall', '--target', 'antigravity-cli', '--yes') -TimeoutSec 60 | Out-Null
        Invoke-BenchCase -CaseId "f2-r$round-antigravity-native" -Suite 'f2' -Round $round -Dimension 'mirror-agy' -Target 'antigravity-cli' -Mirror 'google-cloudrun' -AssertZeroConfigWrite -Body {
            $r = Invoke-BenchProcess -FilePath $exe -Arguments @('install', '--target', 'antigravity-cli') -TimeoutSec 300
            $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'FAIL' }
            return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "agy native SHA-512 exit=$($r.ExitCode)"; Output = $r.Combined }
        }

        # E. Direct HTTP reachability & latency probe for Git (3 mirrors) and Pwsh (3 mirrors) pinned artifacts
        Set-HostsBlocklist -HostsToBlock @()
        foreach ($gm in $gitMirrors) {
            Invoke-BenchCase -CaseId "f2-r$round-git-probe-$($gm.name)" -Suite 'f2' -Round $round -Dimension 'mirror-git' -Target 'git' -Mirror $gm.name -Body {
                $url = switch ($gm.name) {
                    'github-git'             { 'https://github.com/git-for-windows/git/releases/download/v2.56.1.windows.2/PortableGit-2.56.1.2-64-bit.7z.exe' }
                    'registry-npmmirror-git' { 'https://registry.npmmirror.com/-/binary/git-for-windows/v2.56.1.windows.2/PortableGit-2.56.1.2-64-bit.7z.exe' }
                    'npmmirror-git'          { 'https://npmmirror.com/mirrors/git-for-windows/v2.56.1.windows.2/PortableGit-2.56.1.2-64-bit.7z.exe' }
                }
                $r = Invoke-BenchProcess -FilePath 'curl.exe' -Arguments @('-fsSLI', '--connect-timeout', '12', '--max-time', '25', $url) -TimeoutSec 30
                $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'WARN' }
                return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "HEAD $url exit=$($r.ExitCode)"; Output = $r.Combined }
            }
        }
        foreach ($pm in $pwshMirrors) {
            Invoke-BenchCase -CaseId "f2-r$round-pwsh-probe-$($pm.name)" -Suite 'f2' -Round $round -Dimension 'mirror-pwsh' -Target 'pwsh' -Mirror $pm.name -Body {
                $url = switch ($pm.name) {
                    'github-pwsh'       { 'https://github.com/PowerShell/PowerShell/releases/download/v7.7.1/PowerShell-7.7.1-win-x64.zip' }
                    'gh-proxy-pwsh'     { 'https://gh-proxy.com/https://github.com/PowerShell/PowerShell/releases/download/v7.7.1/PowerShell-7.7.1-win-x64.zip' }
                    'gh-proxy-org-pwsh' { 'https://gh-proxy.org/https://github.com/PowerShell/PowerShell/releases/download/v7.7.1/PowerShell-7.7.1-win-x64.zip' }
                }
                $r = Invoke-BenchProcess -FilePath 'curl.exe' -Arguments @('-fsSLI', '--connect-timeout', '12', '--max-time', '25', $url) -TimeoutSec 30
                $st = if ($r.ExitCode -eq 0) { 'PASS' } else { 'WARN' }
                return @{ Status = $st; ExitCode = $r.ExitCode; Summary = "HEAD $url exit=$($r.ExitCode)"; Output = $r.Combined }
            }
        }
    }
} finally {
    Set-HostsBlocklist -HostsToBlock @()
}
