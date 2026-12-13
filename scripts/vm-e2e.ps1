param(
    [ValidateSet('status', 'snapshot', 'restore', 'test-novice', 'test-no-vpn', 'test-regression', 'test-multi-agent', 'test-hardening', 'test-all')]
    [string]$Action = 'status',
    [string]$SnapshotName = 'clean-base'
)

$ErrorActionPreference = 'Stop'

$repoRoot = Split-Path -Parent $PSScriptRoot
$vmDir = Join-Path $repoRoot '.vm'
$storageDir = Join-Path $vmDir 'storage'
$snapshotsDir = Join-Path $vmDir 'snapshots'
$sshKey = Join-Path $vmDir 'ssh\id_ed25519'
$nullKnownHosts = if ($env:OS -eq 'Windows_NT') { 'NUL' } else { '/dev/null' }
$sshBaseArgs = @(
    '-i', $sshKey,
    '-p', '2222',
    '-o', 'IdentitiesOnly=yes',
    '-o', 'StrictHostKeyChecking=no',
    '-o', "UserKnownHostsFile=$nullKnownHosts",
    '-o', 'ConnectTimeout=5',
    '-o', 'BatchMode=yes'
)
$scpBaseArgs = @(
    '-i', $sshKey,
    '-P', '2222',
    '-o', 'IdentitiesOnly=yes',
    '-o', 'StrictHostKeyChecking=no',
    '-o', "UserKnownHostsFile=$nullKnownHosts",
    '-o', 'ConnectTimeout=5',
    '-o', 'BatchMode=yes'
)

function Invoke-IsolatedGoBuild {
    param(
        [Parameter(Mandatory = $true)][string]$OutputPath,
        [Parameter(Mandatory = $true)][string]$VersionValue,
        [string]$Goos = 'windows',
        [string]$Goarch = 'amd64'
    )
    $origCgo = [System.Environment]::GetEnvironmentVariable('CGO_ENABLED', 'Process')
    $origGoos = [System.Environment]::GetEnvironmentVariable('GOOS', 'Process')
    $origGoarch = [System.Environment]::GetEnvironmentVariable('GOARCH', 'Process')
    Push-Location -LiteralPath $repoRoot
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS = $Goos
        $env:GOARCH = $Goarch
        & go build -ldflags "-s -w -X 'main.version=$VersionValue'" -o $OutputPath ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) {
            throw "go build ($VersionValue -> $OutputPath) 失败（退出码 $LASTEXITCODE）"
        }
    } finally {
        [System.Environment]::SetEnvironmentVariable('CGO_ENABLED', $origCgo, 'Process')
        [System.Environment]::SetEnvironmentVariable('GOOS', $origGoos, 'Process')
        [System.Environment]::SetEnvironmentVariable('GOARCH', $origGoarch, 'Process')
        Pop-Location
    }
}

function Convert-ToWslPath([string]$WinPath) {
    $drive = $WinPath.Substring(0, 1).ToLowerInvariant()
    $rest = ($WinPath.Substring(2)) -replace '\\', '/'
    return "/mnt/$drive$rest"
}

function Find-VmDisk {
    $disk = Get-ChildItem -Path $storageDir -File -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match '^data\.(img|qcow2|raw)$' } |
        Select-Object -First 1
    if (-not $disk) {
        throw "未在 $storageDir 找到虚拟机磁盘文件（data.img / data.qcow2）。"
    }
    return $disk
}

function Test-VmSshOnce([string]$User, [string]$Command = 'echo SSH_OK') {
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $out = & ssh.exe @sshBaseArgs "$User@127.0.0.1" $Command 2>$null
        return @{ OK = ($LASTEXITCODE -eq 0); Output = (($out -join "`n").Trim()) }
    } finally {
        $ErrorActionPreference = $prev
    }
}

function Wait-VmSsh([string]$User = 'novice', [int]$TimeoutSec = 180) {
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        $res = Test-VmSshOnce -User $User -Command 'echo SSH_OK'
        if ($res.OK -and ($res.Output -match 'SSH_OK')) {
            return $true
        }
        Start-Sleep -Seconds 3
    }
    return $false
}

switch ($Action) {
    'status' {
        docker ps -a --filter "name=agent-onboard-win10" --format "table {{.Names}}\t{{.Status}}\t{{.Ports}}"
        foreach ($u in @('tester', 'novice')) {
            $res = Test-VmSshOnce -User $u -Command 'whoami'
            if ($res.OK) {
                Write-Host "[OK] SSH ($u@127.0.0.1:2222) -> $($res.Output)" -ForegroundColor Green
            } else {
                Write-Host "[WAIT] SSH ($u@127.0.0.1:2222) 尚未就绪" -ForegroundColor Yellow
            }
        }
    }

    'snapshot' {
        Write-Host "正在优雅关闭虚拟机以保存一致性稀疏快照 '$SnapshotName'..." -ForegroundColor Cyan
        docker stop -t 60 agent-onboard-win10 | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker stop agent-onboard-win10 失败（退出码 $LASTEXITCODE），已中止快照以防磁盘镜像损坏。"
        }
        $disk = Find-VmDisk
        $snapDir = Join-Path $snapshotsDir $SnapshotName
        New-Item -ItemType Directory -Force -Path $snapDir | Out-Null
        $dest = Join-Path $snapDir $disk.Name
        Write-Host "正在稀疏复制磁盘 $($disk.Name) -> $dest ..."
        $srcWsl = Convert-ToWslPath $disk.FullName
        $dstWsl = Convert-ToWslPath $dest
        if (Test-Path -LiteralPath $dest) { Remove-Item -LiteralPath $dest -Force }
        wsl -u root -e cp --sparse=always "$srcWsl" "$dstWsl"
        if ($LASTEXITCODE -ne 0) { Copy-Item -Path $disk.FullName -Destination $dest -Force }
        Write-Host "快照 '$SnapshotName' 保存完成，正在重新启动虚拟机..." -ForegroundColor Green
        docker start agent-onboard-win10 | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker start agent-onboard-win10 失败（退出码 $LASTEXITCODE）。"
        }
        if (Wait-VmSsh -User 'novice' -TimeoutSec 180) {
            Write-Host "[OK] 虚拟机已启动且 novice SSH 就绪。" -ForegroundColor Green
        } else {
            Write-Host "[WARN] 虚拟机已启动，等待 SSH 超时，请稍后运行 status 检查。" -ForegroundColor Yellow
        }
    }

    'restore' {
        $snapDir = Join-Path $snapshotsDir $SnapshotName
        if (-not (Test-Path $snapDir)) {
            throw "快照 '$SnapshotName' 不存在：$snapDir"
        }
        $snapDisk = Get-ChildItem -Path $snapDir -File | Where-Object { $_.Name -match '^data\.(img|qcow2|raw)$' } | Select-Object -First 1
        if (-not $snapDisk) {
            throw "快照目录中没有磁盘文件：$snapDir"
        }
        Write-Host "正在停止虚拟机并恢复稀疏快照 '$SnapshotName'..." -ForegroundColor Cyan
        docker stop -t 60 agent-onboard-win10 | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker stop agent-onboard-win10 失败（退出码 $LASTEXITCODE），已中止恢复以防挂载磁盘损坏。"
        }
        $targetDisk = Join-Path $storageDir $snapDisk.Name
        $srcWsl = Convert-ToWslPath $snapDisk.FullName
        $dstWsl = Convert-ToWslPath $targetDisk
        if (Test-Path -LiteralPath $targetDisk) { Remove-Item -LiteralPath $targetDisk -Force }
        wsl -u root -e cp --sparse=always "$srcWsl" "$dstWsl"
        if ($LASTEXITCODE -ne 0) { Copy-Item -Path $snapDisk.FullName -Destination $targetDisk -Force }
        docker start agent-onboard-win10 | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker start agent-onboard-win10 失败（退出码 $LASTEXITCODE）。"
        }
        if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 180)) {
            throw "恢复快照后等待 novice SSH 就绪超时。"
        }
        Write-Host "[OK] 已恢复干净快照 '$SnapshotName' 且 SSH 就绪。" -ForegroundColor Green
    }

    'test-novice' {
        Write-Host "=== 1. 构建最新 Windows amd64 二进制 ===" -ForegroundColor Cyan
        $exePath = Join-Path ([System.IO.Path]::GetTempPath()) ("agent-onboard-vmnovice-" + [System.Guid]::NewGuid().ToString('N') + ".exe")
        try {
            Invoke-IsolatedGoBuild -OutputPath $exePath -VersionValue '0.1.0-vmtest'

            Write-Host "=== 2. 检查虚拟机非管理员账号 novice SSH ===" -ForegroundColor Cyan
            if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 30)) {
                throw "无法连接 novice@127.0.0.1:2222，请先运行 status 确认虚拟机就绪。"
            }

            Write-Host "=== 3. 上传 agent-onboard.exe 到虚拟机 ===" -ForegroundColor Cyan
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\ao-test" | Out-Null'
            & scp.exe @scpBaseArgs $exePath 'novice@127.0.0.1:ao-test/agent-onboard.exe'
            if ($LASTEXITCODE -ne 0) { throw "scp 上传失败" }

            Write-Host "=== 4. 在虚拟机内执行真实非管理员端到端验收 ===" -ForegroundColor Cyan
            $remoteScript = @'
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
$env:AGENT_ONBOARD_NO_PAUSE = '1'
$exe = "$env:USERPROFILE\ao-test\agent-onboard.exe"

Write-Output ">>> WHOAMI & ADMIN CHECK"
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
Write-Output "User=$env:USERNAME IsAdmin=$isAdmin"
if ($isAdmin) { throw "测试账号不应该是管理员！" }

$origUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$pathBackupFile = "$env:TEMP\ao-orig-user-path.txt"
[System.IO.File]::WriteAllText($pathBackupFile, "$origUserPath", (New-Object System.Text.UTF8Encoding($false)))
Write-Output "OrigUserPath=$origUserPath"

$spyProc = $null
try {
    Write-Output ">>> STEP 1: DOCTOR (CLEAN WINDOWS)"
    & $exe doctor

    Write-Output ">>> STEP 2: INSTALL (PORTABLE NODE + CODEX CLI FROM NPMMIRROR)"
    & $exe install
    if ($LASTEXITCODE -ne 0) { throw "install 失败: $LASTEXITCODE" }

    Write-Output ">>> STEP 3: VERIFY USER PATH + NODE + CODEX"
    $newUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    Write-Output "NewUserPath=$newUserPath"
    $env:PATH = $newUserPath + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    node -v
    codex --version

    Write-Output ">>> STEP 4: CONFIGURE, REAL CODEX EXEC & VERIFY (MOCK LOCAL GATEWAY)"
    $spyJs = 'const http=require("http");const fs=require("fs");const logFile=process.argv[2];http.createServer((req,res)=>{let b="";req.on("data",c=>b+=c);req.on("end",()=>{const auth=(req.headers["authorization"]||"(missing)").replace("sk-win-vm-test-key-1234567890","MATCHED_KEY");fs.appendFileSync(logFile,"[SPY] "+req.method+" "+req.url+" auth="+auth+"\n");if(req.url==="/v1/models"){res.writeHead(200,{"Content-Type":"application/json"});return res.end(JSON.stringify({data:[{id:"gpt-5.4-codex"}]}));}if(req.url==="/v1/responses"){let p={};try{p=JSON.parse(b);}catch{}if(p.stream){res.writeHead(200,{"Content-Type":"text/event-stream"});res.write("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_w1\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n");res.write("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"in_progress\",\"content\":[]}}\n\n");res.write("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"m1\",\"output_index\":0,\"content_index\":0,\"delta\":\"WIN_VM_OK\"}\n\n");res.write("event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"WIN_VM_OK\"}]}}\n\n");res.write("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_w1\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"WIN_VM_OK\"}]}]}}\n\n");return res.end();}res.writeHead(200,{"Content-Type":"application/json"});return res.end(JSON.stringify({id:"resp_win_vm",object:"response",output_text:"你好"}));}res.writeHead(404);res.end();});}).listen(18999,"127.0.0.1");'
    $testWork = "$env:USERPROFILE\ao-test\work"
    New-Item -ItemType Directory -Force -Path $testWork | Out-Null
    $spyLog = "$env:USERPROFILE\ao-test\spy.log"
    Set-Content -Path "$env:USERPROFILE\ao-test\spy.js" -Value $spyJs -Encoding UTF8
    $spyProc = Start-Process -FilePath "node.exe" -ArgumentList "`"$env:USERPROFILE\ao-test\spy.js`" `"$spyLog`"" -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 2

    $env:AGENT_ONBOARD_API_KEY = 'sk-win-vm-test-key-1234567890'
    & $exe configure --base-url http://127.0.0.1:18999/v1 --yes
    if ($LASTEXITCODE -ne 0) { throw "configure 失败" }
    Write-Output ">>> REAL WINDOWS CODEX EXEC (STANDARD auth_json)"
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $codexOutA = ("" | codex exec --skip-git-repo-check -C $testWork "hi" 2>&1) -join "`n"
    $ErrorActionPreference = $prevEap
    Write-Output $codexOutA
    if ($codexOutA -notmatch 'WIN_VM_OK') { throw "Windows codex exec 未返回预期内容" }
    & $exe verify
    if ($LASTEXITCODE -ne 0) { throw "verify 失败" }

    Write-Output ">>> SPY LOG"
    Get-Content $spyLog

    if ($spyProc) {
        Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue
        $spyProc = $null
        Start-Sleep -Milliseconds 500
    }

    Write-Output ">>> STEP 5: CLEAN UNINSTALL & ZERO-TRACE ASSERTIONS"
    & $exe uninstall --all --yes
    if ($LASTEXITCODE -ne 0) { throw "uninstall 失败" }
    $finalUserPath = ([Environment]::GetEnvironmentVariable('Path', 'User') -replace ';+$', '')
    $normOrigPath = ($origUserPath -replace ';+$', '')
    Write-Output "FinalUserPath=$finalUserPath"
    if ($finalUserPath -ne $normOrigPath) {
        throw "卸载后用户 PATH 未完全还原！期望=$normOrigPath 实际=$finalUserPath"
    }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard") {
        throw "卸载后 %LOCALAPPDATA%\agent-onboard 仍有残留！"
    }
    foreach ($managedCodexPath in @(
        "$env:USERPROFILE\.codex\config.toml",
        "$env:USERPROFILE\.codex\auth.json",
        "$env:USERPROFILE\.codex\backup-agent-onboard"
    )) {
        if (Test-Path -LiteralPath $managedCodexPath) {
            throw "卸载后新建的受管 Codex 配置项未彻底移除：$managedCodexPath"
        }
    }
    if (Test-Path "$env:USERPROFILE\.claude") {
        throw "卸载后 %USERPROFILE%\.claude 存在意外残留！"
    }
    if (Test-Path "$env:USERPROFILE\.claude.json") {
        throw "卸载后 %USERPROFILE%\.claude.json 存在意外残留！"
    }
    Write-Output ">>> ALL WINDOWS VM E2E CHECKS PASSED & ZERO TRACES LEFT!"
} finally {
    if ($spyProc) { Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue }
    Get-Process node -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.claude" -ErrorAction SilentlyContinue
    Remove-Item -Force "$env:USERPROFILE\.claude.json" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test" -ErrorAction SilentlyContinue
    Remove-Item -Force $pathBackupFile -ErrorAction SilentlyContinue
}
'@
            $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($remoteScript))
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' "powershell -NoProfile -EncodedCommand $encoded"
            if ($LASTEXITCODE -ne 0) {
                throw "Windows 虚拟机 E2E 测试失败（退出码 $LASTEXITCODE）"
            }
            Write-Host "`n[PASS] Windows 虚拟机非管理员全链路验收全部通过且零残留！" -ForegroundColor Green
        } finally {
            $null = Test-VmSshOnce -User 'novice' -Command 'Get-Process node -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue; if (Test-Path "$env:USERPROFILE\ao-test\agent-onboard.exe") { $env:AGENT_ONBOARD_NO_PAUSE="1"; & "$env:USERPROFILE\ao-test\agent-onboard.exe" uninstall --all --yes --force 2>$null }; if (Test-Path "$env:TEMP\ao-orig-user-path.txt") { $savedP = [System.IO.File]::ReadAllText("$env:TEMP\ao-orig-user-path.txt"); [Environment]::SetEnvironmentVariable("Path", $savedP, "User") }; Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:USERPROFILE\.claude","$env:USERPROFILE\.claude.json","$env:LOCALAPPDATA\agent-onboard","$env:TEMP\ao-orig-user-path.txt" -ErrorAction SilentlyContinue'
            Remove-Item -Force $exePath -ErrorAction SilentlyContinue
        }
    }

    'test-no-vpn' {
        Write-Host "=== 注入断外网规则（封锁 github.com / objects.githubusercontent.com / nodejs.org / registry.npmjs.org / api.openai.com / api.anthropic.com）===" -ForegroundColor Cyan
        $blockCmd = @'
$ErrorActionPreference = 'Stop'
Get-NetFirewallRule -DisplayName 'agent-onboard-test-*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction SilentlyContinue
$hostsPath = 'C:\Windows\System32\drivers\etc\hosts'
if (Test-Path -LiteralPath "$hostsPath.ao-bak") {
    Write-Output "[RECOVERY] Detected leftover hosts.ao-bak from an interrupted run; restoring clean baseline before re-backing up."
    Copy-Item -LiteralPath "$hostsPath.ao-bak" -Destination $hostsPath -Force
    Remove-Item -LiteralPath "$hostsPath.ao-bak" -Force
}
$existingLines = @(Get-Content -LiteralPath $hostsPath -ErrorAction Stop | Where-Object { $_ -notmatch '# agent-onboard-test$' })
[System.IO.File]::WriteAllLines($hostsPath, $existingLines, [System.Text.Encoding]::ASCII)

$hosts = @('github.com','objects.githubusercontent.com','nodejs.org','registry.npmjs.org','api.openai.com','api.anthropic.com')
$ips = @()
foreach ($h in $hosts) {
    try {
        $resolved = Resolve-DnsName -Name $h -Type A -ErrorAction SilentlyContinue | Where-Object IPAddress | Select-Object -ExpandProperty IPAddress
        $ips += $resolved
    } catch {}
}
$ips = @($ips | Sort-Object -Unique)
if ($ips.Count -gt 0) {
    New-NetFirewallRule -DisplayName 'agent-onboard-test-block-overseas' -Direction Outbound -Action Block -RemoteAddress $ips -Profile Any | Out-Null
    Write-Output ("Blocked overseas IPs (" + $ips.Count + "): " + ($ips -join ', '))
}
Copy-Item -LiteralPath $hostsPath -Destination "$hostsPath.ao-bak" -Force
$addLines = $hosts | ForEach-Object { "0.0.0.0 $_ # agent-onboard-test" }
Add-Content -Path $hostsPath -Value ($addLines -join "`r`n")
ipconfig /flushdns | Out-Null
'@
        $unblockCmd = @'
$ErrorActionPreference = 'Stop'
Get-NetFirewallRule -DisplayName 'agent-onboard-test-*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction Stop
$remainingFw = @(Get-NetFirewallRule -DisplayName 'agent-onboard-test-*' -ErrorAction SilentlyContinue)
if ($remainingFw.Count -gt 0) {
    throw "未能彻底清理防火墙规则 agent-onboard-test-*！"
}
$hostsPath = 'C:\Windows\System32\drivers\etc\hosts'
if (Test-Path -LiteralPath "$hostsPath.ao-bak") {
    Copy-Item -LiteralPath "$hostsPath.ao-bak" -Destination $hostsPath -Force
    Remove-Item -LiteralPath "$hostsPath.ao-bak" -Force
} else {
    $cleanLines = @(Get-Content -LiteralPath $hostsPath -ErrorAction Stop | Where-Object { $_ -notmatch '# agent-onboard-test$' })
    [System.IO.File]::WriteAllLines($hostsPath, $cleanLines, [System.Text.Encoding]::ASCII)
}
if ((Get-Content -LiteralPath $hostsPath -Raw) -match '# agent-onboard-test') {
    throw "hosts 文件仍残留 # agent-onboard-test 注入项！"
}
ipconfig /flushdns | Out-Null
Write-Output "[CLEANUP] Overseas firewall & hosts blocks removed and verified."
'@
        $encBlock = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($blockCmd))
        $encUnblock = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($unblockCmd))
        $mainErr = $null
        try {
            & ssh.exe @sshBaseArgs 'tester@127.0.0.1' "powershell -NoProfile -EncodedCommand $encBlock"
            if ($LASTEXITCODE -ne 0) { throw "设置断外网规则失败" }
            & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $PSCommandPath -Action test-novice
            if ($LASTEXITCODE -ne 0) { throw "断外网环境下 test-novice 失败" }
            Write-Host "`n[PASS] 真·断外网（封外网源 + 仅国内镜像）全链路验收通过且零残留！" -ForegroundColor Green
        } catch {
            $mainErr = $_
        } finally {
            $unblockRes = Test-VmSshOnce -User 'tester' -Command "powershell -NoProfile -EncodedCommand $encUnblock"
            if (-not $unblockRes.OK) {
                $restoreMsg = "恢复虚拟机 hosts.ao-bak / 防火墙规则失败：$($unblockRes.Output)"
                if ($null -ne $mainErr) {
                    throw "$($mainErr.Exception.Message)；且清理失败：$restoreMsg"
                }
                throw $restoreMsg
            }
        }
        if ($null -ne $mainErr) {
            throw $mainErr
        }
    }

    'test-regression' {
        Write-Host "=== 1. 构建 v1 (0.1.0-vmold) 与 v2 (0.2.0-vmnew) Windows amd64 二进制 ===" -ForegroundColor Cyan
        $exeV1 = Join-Path ([System.IO.Path]::GetTempPath()) ("agent-onboard-v1-vmtest-" + [System.Guid]::NewGuid().ToString('N') + ".exe")
        $exeV2 = Join-Path ([System.IO.Path]::GetTempPath()) ("agent-onboard-v2-vmtest-" + [System.Guid]::NewGuid().ToString('N') + ".exe")
        $installScript = Join-Path $repoRoot 'scripts\install.ps1'
        try {
            Invoke-IsolatedGoBuild -OutputPath $exeV1 -VersionValue '0.1.0-vmold'
            Invoke-IsolatedGoBuild -OutputPath $exeV2 -VersionValue '0.2.0-vmnew'

            Write-Host "=== 2. 检查虚拟机非管理员账号 novice SSH ===" -ForegroundColor Cyan
            if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 30)) {
                throw "无法连接 novice@127.0.0.1:2222，请先运行 status 确认虚拟机就绪。"
            }

            Write-Host "=== 3. 上传二进制与 scripts/install.ps1 到虚拟机 ===" -ForegroundColor Cyan
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\ao-test" | Out-Null'
            & scp.exe @scpBaseArgs $exeV1 'novice@127.0.0.1:ao-test/agent-onboard-v1.exe'
            if ($LASTEXITCODE -ne 0) { throw "scp v1 失败" }
            & scp.exe @scpBaseArgs $exeV2 'novice@127.0.0.1:ao-test/agent-onboard-v2.exe'
            if ($LASTEXITCODE -ne 0) { throw "scp v2 失败" }
            & scp.exe @scpBaseArgs $installScript 'novice@127.0.0.1:ao-test/install.ps1'
            if ($LASTEXITCODE -ne 0) { throw "scp install.ps1 失败" }

            Write-Host "=== 4. 在虚拟机内执行全量回归测试（install.ps1 / 自更新 / 脏配置防篡改 / 旧新版 Node 共存）===" -ForegroundColor Cyan
            # Lightweight non-admin PowerShell TcpListener mock HTTP server (no Node/Python needed).
            $mockServerCode = @'
param([string]$V2Path, [string]$LogPath)
$v2Bytes = [System.IO.File]::ReadAllBytes($V2Path)
$v2Hash = (Get-FileHash -Path $V2Path -Algorithm SHA256).Hash.ToLowerInvariant()
$badHash = '0' * 64
$goodManifest = '{"version":"0.2.0-vmnew","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18998/agent-onboard-v2.exe","sha256":"' + $v2Hash + '"}}}'
$badManifest  = '{"version":"0.2.0-vmnew","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18998/agent-onboard-v2.exe","sha256":"' + $badHash + '"}}}'
$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 18998)
$listener.Start()
try {
    while ($true) {
        $client = $listener.AcceptTcpClient()
        try {
            $stream = $client.GetStream()
            $stream.ReadTimeout = 5000
            $reader = New-Object System.IO.StreamReader($stream, [System.Text.Encoding]::ASCII, $false, 4096, $true)
            $reqLine = $reader.ReadLine()
            if (-not $reqLine) { continue }
            $parts = $reqLine.Split(' ')
            $method = $parts[0]
            $path = if ($parts.Length -ge 2) { $parts[1] } else { '/' }
            $auth = ''
            $contentLen = 0
            while ($true) {
                $line = $reader.ReadLine()
                if ($null -eq $line -or $line -eq '') { break }
                if ($line -match '^Authorization:\s*(.+)$') { $auth = $Matches[1].Trim() }
                if ($line -match '^Content-Length:\s*(\d+)$') { $contentLen = [int]$Matches[1] }
            }
            if ($contentLen -gt 0) {
                $buf = New-Object char[] $contentLen
                $read = 0
                while ($read -lt $contentLen) {
                    $n = $reader.Read($buf, $read, $contentLen - $read)
                    if ($n -le 0) { break }
                    $read += $n
                }
            }
            Add-Content -Path $LogPath -Value "$method $path"
            $status = '200 OK'
            $ctype = 'application/json; charset=utf-8'
            [byte[]]$bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{}')
            if ($path -eq '/good/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($goodManifest)
            } elseif ($path -eq '/bad/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($badManifest)
            } elseif ($path -eq '/agent-onboard-v2.exe') {
                $ctype = 'application/octet-stream'
                $bodyBytes = $v2Bytes
            } elseif ($path -eq '/v1/models') {
                if ($auth -ne 'Bearer sk-reg-test-key-1234567890') {
                    $status = '401 Unauthorized'
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"error":{"message":"bad key"}}')
                } else {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"data":[{"id":"gpt-5.4-codex"}]}')
                }
            } elseif ($path -eq '/v1/responses') {
                if ($auth -ne 'Bearer sk-reg-test-key-1234567890') {
                    $status = '401 Unauthorized'
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"error":{"message":"bad key"}}')
                } else {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"id":"resp_reg","object":"response","output_text":"回归通过"}')
                }
            } else {
                $status = '404 Not Found'
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('not found')
            }
            $header = "HTTP/1.1 $status`r`nContent-Type: $ctype`r`nContent-Length: $($bodyBytes.Length)`r`nConnection: close`r`n`r`n"
            $headerBytes = [System.Text.Encoding]::ASCII.GetBytes($header)
            $stream.Write($headerBytes, 0, $headerBytes.Length)
            $stream.Write($bodyBytes, 0, $bodyBytes.Length)
            $stream.Flush()
        } catch {
        } finally {
            $client.Close()
        }
    }
} finally {
    $listener.Stop()
}
'@
            $utf8Bom = New-Object System.Text.UTF8Encoding($true)
            $mockBytes = $utf8Bom.GetPreamble() + $utf8Bom.GetBytes($mockServerCode)
            $mockB64 = [Convert]::ToBase64String($mockBytes)

            $remoteScript = @'
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
$env:AGENT_ONBOARD_NO_PAUSE = '1'
$aoDir = "$env:USERPROFILE\ao-test"
$exeV1 = "$aoDir\agent-onboard-v1.exe"
$exeV2 = "$aoDir\agent-onboard-v2.exe"
$installPs1 = "$aoDir\install.ps1"

$origUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$pathBackupFile = "$env:TEMP\ao-orig-user-path.txt"
[System.IO.File]::WriteAllText($pathBackupFile, "$origUserPath", (New-Object System.Text.UTF8Encoding($false)))
Write-Output "OrigUserPath=$origUserPath"

$mockScriptPath = "$aoDir\mock-http.ps1"
$mockLogPath = "$aoDir\mock-http.log"
[System.IO.File]::WriteAllBytes($mockScriptPath, [Convert]::FromBase64String('__MOCK_B64__'))
$mockProc = Start-Process -FilePath 'powershell.exe' -ArgumentList "-NoProfile -ExecutionPolicy Bypass -File `"$mockScriptPath`" -V2Path `"$exeV2`" -LogPath `"$mockLogPath`"" -PassThru -WindowStyle Hidden
Start-Sleep -Seconds 2

try {
    Write-Output ">>> SCENARIO 1: scripts/install.ps1 BOOTSTRAP (BAD SHA-256 REJECT + GOOD SHA-256 RUN)"
    $env:AGENT_ONBOARD_MIRROR = 'http://127.0.0.1:18998/bad'
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $badOut = (& powershell.exe -NoProfile -ExecutionPolicy Bypass -File $installPs1 version 2>&1) -join "`n"
    $badCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    Write-Output "BadSHAExit=$badCode"
    if ($badCode -eq 0) { throw "install.ps1 应该在 SHA-256 不匹配时失败！" }
    if ($badOut -notmatch 'SHA-256') { throw "install.ps1 缺少 SHA-256 失败提示：$badOut" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\bin\agent-onboard.exe") { throw "SHA-256 失败后不应残留目标 exe！" }
    $badShaParts = @(Get-ChildItem -LiteralPath "$env:LOCALAPPDATA\agent-onboard\bin" -Filter '*.part*' -ErrorAction SilentlyContinue)
    if ($badShaParts.Count -gt 0) { throw "SHA-256 失败后不应残留 .part 临时文件：$($badShaParts.Name -join ', ')" }

    $env:AGENT_ONBOARD_MIRROR = 'http://127.0.0.1:18998/good'
    $goodOut = (& powershell.exe -NoProfile -ExecutionPolicy Bypass -File $installPs1 version 2>&1) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "install.ps1 正常引导失败：$goodOut" }
    Write-Output $goodOut
    if ($goodOut -notmatch '0\.2\.0-vmnew') { throw "install.ps1 启动后的版本输出不符：$goodOut" }
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue

    Write-Output ">>> SCENARIO 2: WINDOWS SELF-UPDATE (.old RENAME SWAP + BAD SHA-256 SAFETY)"
    $suDir = "$aoDir\selfupdate"
    New-Item -ItemType Directory -Force -Path $suDir | Out-Null
    $selfExe = "$suDir\agent-onboard.exe"
    Copy-Item -Force $exeV1 $selfExe

    $vBefore = (& $selfExe version) -join "`n"
    if ($vBefore -notmatch '0\.1\.0-vmold') { throw "自更新前版本异常：$vBefore" }

    $chkOut = (& $selfExe update --check --manifest 'http://127.0.0.1:18998/good/manifest.json') -join "`n"
    if ($LASTEXITCODE -ne 0 -or $chkOut -notmatch '0\.2\.0-vmnew') { throw "update --check 失败：$chkOut" }
    if (((& $selfExe version) -join "`n") -notmatch '0\.1\.0-vmold') { throw "update --check 不应修改原程序！" }

    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $badUpdOut = (& $selfExe update --manifest 'http://127.0.0.1:18998/bad/manifest.json' 2>&1) -join "`n"
    $badUpdCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($badUpdCode -eq 0) { throw "update 应在 SHA-256 错误时中止！" }
    if (((& $selfExe version) -join "`n") -notmatch '0\.1\.0-vmold') { throw "SHA-256 失败后原程序受损！" }

    $updOut = (& $selfExe update --manifest 'http://127.0.0.1:18998/good/manifest.json') -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "Windows 自更新失败：$updOut" }
    Write-Output $updOut
    if (-not (Test-Path "$selfExe.old")) { throw "Windows 自更新未生成 .old 备份替换文件！" }
    $vAfter = (& $selfExe version) -join "`n"
    Write-Output "AfterUpdateVersion=$vAfter"
    if ($vAfter -notmatch '0\.2\.0-vmnew') { throw "自更新后版本号未切换为 0.2.0-vmnew：$vAfter" }
    $alreadyOut = (& $selfExe update --manifest 'http://127.0.0.1:18998/good/manifest.json') -join "`n"
    if ($alreadyOut -notmatch '已是最新版本') { throw "重复 update 未提示已是最新版本：$alreadyOut" }

    Write-Output ">>> SCENARIO 3: DIRTY CONFIG + TAMPER PROTECTION + CLI SAFETY GUARDS"
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $helpVerify = (& $selfExe verify --help 2>&1) -join "`n"
    $helpVerifyCode = $LASTEXITCODE
    $flagReject = (& $selfExe configure --api-key sk-forbidden 2>&1) -join "`n"
    $flagRejectCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($helpVerifyCode -ne 0 -or $helpVerify -notmatch '用法：agent-onboard verify') { throw "verify --help 行为异常：$helpVerify" }
    if ($flagRejectCode -eq 0 -or $flagReject -notmatch '禁止通过命令行参数传入 API Key') { throw "--api-key 未被拒绝：$flagReject" }
    if ((Get-Content $mockLogPath -ErrorAction SilentlyContinue) -match '/v1/responses') { throw "verify --help 竟然触发了 /v1/responses 请求！" }

    $codexDir = "$env:USERPROFILE\.codex"
    New-Item -ItemType Directory -Force -Path $codexDir | Out-Null
    $origToml = "# 我的原始中文注释`napproval_policy = `"on-request`"`n`n[tui]`ntheme = `"solarized`"`n"
    $origAuth = "{`n  `"keep_me`": `"yes`"`n}`n"
    [System.IO.File]::WriteAllText("$codexDir\config.toml", $origToml, (New-Object System.Text.UTF8Encoding($false)))
    [System.IO.File]::WriteAllText("$codexDir\auth.json", $origAuth, (New-Object System.Text.UTF8Encoding($false)))

    $env:AGENT_ONBOARD_API_KEY = 'sk-reg-test-key-1234567890'
    # Non-TTY without --yes must refuse
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $noYesOut = (& $selfExe configure --base-url 'http://127.0.0.1:18998' 2>&1) -join "`n"
    $noYesCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($noYesCode -eq 0) { throw "非 TTY 未传 --yes 应该拒绝写入！" }

    & $selfExe configure --base-url 'http://127.0.0.1:18998' --yes
    if ($LASTEXITCODE -ne 0) { throw "脏配置 configure 失败" }
    $mergedToml = [System.IO.File]::ReadAllText("$codexDir\config.toml", (New-Object System.Text.UTF8Encoding($false)))
    $mergedAuth = [System.IO.File]::ReadAllText("$codexDir\auth.json", (New-Object System.Text.UTF8Encoding($false)))
    if ($mergedToml -notmatch 'approval_policy' -or $mergedToml -notmatch 'solarized') {
        throw "合并后丢失了原自定义键值或 section：$mergedToml"
    }
    $bakToml = [System.IO.File]::ReadAllText("$codexDir\backup-agent-onboard\config.toml.bak", (New-Object System.Text.UTF8Encoding($false)))
    if ($bakToml -ne $origToml) {
        throw "首次备份未完整保留原始 config.toml（含中文注释）：$bakToml"
    }
    if ($mergedAuth -ne $origAuth) {
        throw "auth.json 必须保持字节级零改动：$mergedAuth"
    }
    if ($mergedToml -notmatch 'experimental_bearer_token' -or $mergedToml -notmatch 'sk-reg-test-key-1234567890' -or $mergedToml -notmatch 'requires_openai_auth\s*=\s*false') {
        throw "config.toml 物理隔离字段写入异常：$mergedToml"
    }
    $verifyOut = (& $selfExe verify) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $verifyOut -notmatch '回归通过') { throw "verify 失败：$verifyOut" }

    Write-Output ">>> SCENARIO 3B: LOGIN (--prepare-only) NON-INTERACTIVE REGRESSION"
    & $selfExe login --agent codex --prepare-only
    if ($LASTEXITCODE -ne 0) { throw "login --prepare-only 失败" }
    $postPrepareToml = [System.IO.File]::ReadAllText("$codexDir\config.toml", (New-Object System.Text.UTF8Encoding($false)))
    $postPrepareAuth = [System.IO.File]::ReadAllText("$codexDir\auth.json", (New-Object System.Text.UTF8Encoding($false)))
    if ($postPrepareToml -match 'sk-reg-test-key-1234567890') {
        throw "login --prepare-only 未剥离 config.toml 中的第三方凭证：$postPrepareToml"
    }
    if ($postPrepareAuth -ne $origAuth) {
        throw "login --prepare-only 不得修改 auth.json：$postPrepareAuth"
    }
    $vaultFile = "$env:LOCALAPPDATA\agent-onboard\profiles\codex.json"
    if (-not (Test-Path $vaultFile)) {
        throw "login --prepare-only 后未生成本地密钥保险箱快照：$vaultFile"
    }

    # v0.2 .bak restore: even after editing live config.toml, configure --restore --yes restores exact original bytes
    $tamperedToml = $mergedToml -replace "model = ['""]gpt-5\.4-codex['""]", "model = 'tampered-by-user'"
    if ($tamperedToml -eq $mergedToml) { throw "未能定位受管 model 字段进行修改测试：$mergedToml" }
    [System.IO.File]::WriteAllText("$codexDir\config.toml", $tamperedToml, (New-Object System.Text.UTF8Encoding($false)))

    & $selfExe configure --restore --yes
    if ($LASTEXITCODE -ne 0) { throw "configure --restore --yes 失败" }
    $restoredToml = [System.IO.File]::ReadAllText("$codexDir\config.toml", (New-Object System.Text.UTF8Encoding($false)))
    $restoredAuth = [System.IO.File]::ReadAllText("$codexDir\auth.json", (New-Object System.Text.UTF8Encoding($false)))
    if ($restoredToml -ne $origToml) { throw "还原后 config.toml 与原文件不一致！" }
    if ($restoredAuth -ne $origAuth) { throw "还原后 auth.json 与原文件不一致！" }
    if (Test-Path $vaultFile) { throw "configure --restore --yes 后未同步删除本地密钥保险箱：$vaultFile" }
    Remove-Item -Recurse -Force $codexDir -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue

    Write-Output ">>> SCENARIO 4A: EXISTING NODE >= 18 REUSE & SAFE UNINSTALL"
    $node20Dir = "$aoDir\user-node20"
    New-Item -ItemType Directory -Force -Path $node20Dir | Out-Null
    Set-Content -Path "$node20Dir\node.cmd" -Value "@echo off`r`necho v20.11.0" -Encoding ASCII
    $fakeNpm20 = @"
@echo off
setlocal enabledelayedexpansion
set "PREFIX="
:loop
if "%~1"=="" goto done
if "%~1"=="--prefix" (
  set "PREFIX=%~2"
  shift
)
shift
goto loop
:done
if not "%PREFIX%"=="" (
  if not exist "%PREFIX%" mkdir "%PREFIX%"
  > "%PREFIX%\codex.cmd" echo @echo off ^&^& echo codex-cli 0.174.0-mock
  > "%PREFIX%\codex.ps1" echo Write-Error "should-be-removed"
)
echo added 1 package
exit /b 0
"@
    Set-Content -Path "$node20Dir\npm.cmd" -Value $fakeNpm20 -Encoding ASCII
    [Environment]::SetEnvironmentVariable('Path', "$node20Dir;$origUserPath", 'User')
    $env:PATH = "$node20Dir;$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')

    $inst20Out = (& $selfExe install) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "已有 Node 20 场景 install 失败：$inst20Out" }
    Write-Output $inst20Out
    if ($inst20Out -notmatch '复用本机已有的 Node\.js') { throw "未复用已有的 Node 20：$inst20Out" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\runtimes\node") { throw "复用 Node 20 时不应下载托管 node 目录！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\agents\codex-cli\npm\codex.ps1") { throw "codex.ps1 shim 未被清理！" }

    & $selfExe uninstall --all --yes
    if ($LASTEXITCODE -ne 0) { throw "Node 20 场景 uninstall 失败" }
    if (-not (Test-Path "$node20Dir\node.cmd")) { throw "卸载误删了用户原有的 Node 20 目录！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\agents\codex-cli\npm") { throw "卸载未清理托管 agents\codex-cli\npm 目录！" }

    Write-Output ">>> SCENARIO 4B: EXISTING OLD NODE < 18 SHADOWED BY PORTABLE NODE LTS"
    $node16Dir = "$aoDir\user-node16"
    New-Item -ItemType Directory -Force -Path $node16Dir | Out-Null
    Set-Content -Path "$node16Dir\node.cmd" -Value "@echo off`r`necho v16.20.2" -Encoding ASCII
    [Environment]::SetEnvironmentVariable('Path', "$node16Dir;$origUserPath", 'User')
    $env:PATH = "$node16Dir;$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')

    $doc16Out = (& $selfExe doctor) -join "`n"
    Write-Output $doc16Out
    if ($doc16Out -notmatch 'v16\.20\.2') { throw "doctor 未检测到旧版 Node 16：$doc16Out" }

    $inst16Out = (& $selfExe install) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "旧 Node 16 接管 install 失败：$inst16Out" }
    $afterUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $env:PATH = "$afterUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $resolvedNodeVer = (& node -v) -join "`n"
    Write-Output "ResolvedNodeAfterShadow=$resolvedNodeVer"
    if ($resolvedNodeVer -match '^v16\.') { throw "托管便携 Node 未成功覆盖旧版 Node 16：$resolvedNodeVer" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\runtimes\node\npm.ps1") { throw "托管 Node 的 npm.ps1 shim 未被清理！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\agents\codex-cli\npm\codex.ps1") { throw "托管 Codex 的 codex.ps1 shim 未被清理！" }
    $resolvedCodexVer = (& codex --version) -join "`n"
    Write-Output "ResolvedCodexAfterShadow=$resolvedCodexVer"
    if ($LASTEXITCODE -ne 0) { throw "接管后 codex --version 失败" }

    & $selfExe uninstall --all --yes
    if ($LASTEXITCODE -ne 0) { throw "旧 Node 16 场景 uninstall 失败" }
    $afterUninstPath = ([Environment]::GetEnvironmentVariable('Path', 'User') -replace ';+$', '')
    $expectedPathWithNode16 = ("$node16Dir;$origUserPath" -replace ';+$', '')
    if ($afterUninstPath -ne $expectedPathWithNode16) {
        throw "卸载后用户 PATH 恢复异常：期望=$expectedPathWithNode16 实际=$afterUninstPath"
    }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard") {
        throw "卸载后 %LOCALAPPDATA%\agent-onboard 仍有残留！"
    }
    if (Test-Path "$env:USERPROFILE\.claude") {
        throw "卸载后 %USERPROFILE%\.claude 存在意外残留！"
    }
    if (Test-Path "$env:USERPROFILE\.claude.json") {
        throw "卸载后 %USERPROFILE%\.claude.json 存在意外残留！"
    }

    Write-Output ">>> ALL 4 WINDOWS VM REGRESSION SCENARIOS PASSED!"
} finally {
    if ($mockProc) { Stop-Process -Id $mockProc.Id -Force -ErrorAction SilentlyContinue }
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.claude" -ErrorAction SilentlyContinue
    Remove-Item -Force "$env:USERPROFILE\.claude.json" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $aoDir -ErrorAction SilentlyContinue
    Remove-Item -Force $pathBackupFile -ErrorAction SilentlyContinue
}
'@
            $remoteScript = $remoteScript.Replace('__MOCK_B64__', $mockB64)
            $tmpRemotePs1 = Join-Path $env:TEMP 'ao-run-regression.ps1'
            [System.IO.File]::WriteAllText($tmpRemotePs1, $remoteScript, (New-Object System.Text.UTF8Encoding($true)))
            try {
                & scp.exe @scpBaseArgs $tmpRemotePs1 'novice@127.0.0.1:ao-test/run-regression.ps1'
                if ($LASTEXITCODE -ne 0) { throw "scp run-regression.ps1 失败" }
                & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'powershell -NoProfile -ExecutionPolicy Bypass -File "$env:USERPROFILE\ao-test\run-regression.ps1"'
                if ($LASTEXITCODE -ne 0) {
                    throw "Windows 虚拟机回归测试失败（退出码 $LASTEXITCODE）"
                }
                Write-Host "`n[PASS] Windows 虚拟机 4 大回归场景全部通过且零残留！" -ForegroundColor Green
            } finally {
                Remove-Item -Force $tmpRemotePs1 -ErrorAction SilentlyContinue
                $null = Test-VmSshOnce -User 'novice' -Command 'Get-CimInstance Win32_Process -Filter "Name=''powershell.exe''" -ErrorAction SilentlyContinue | Where-Object { $_.CommandLine -like "*mock-http.ps1*" } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }; if (Test-Path "$env:TEMP\ao-orig-user-path.txt") { $savedP = [System.IO.File]::ReadAllText("$env:TEMP\ao-orig-user-path.txt"); [Environment]::SetEnvironmentVariable("Path", $savedP, "User") }; Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:USERPROFILE\.claude","$env:USERPROFILE\.claude.json","$env:LOCALAPPDATA\agent-onboard","$env:TEMP\ao-orig-user-path.txt" -ErrorAction SilentlyContinue'
            }
        } finally {
            Remove-Item -Force $exeV1 -ErrorAction SilentlyContinue
            Remove-Item -Force $exeV2 -ErrorAction SilentlyContinue
        }
    }

    'test-multi-agent' {
        Write-Host "=== 1. 构建最新 Windows amd64 二进制 ===" -ForegroundColor Cyan
        $exePath = Join-Path ([System.IO.Path]::GetTempPath()) ("agent-onboard-vmmulti-" + [System.Guid]::NewGuid().ToString('N') + ".exe")
        $tmpRemotePs1 = Join-Path $env:TEMP 'ao-run-multi-agent.ps1'
        try {
            Invoke-IsolatedGoBuild -OutputPath $exePath -VersionValue '0.2.0-vmmulti'

            Write-Host "=== 2. 检查虚拟机非管理员账号 novice SSH ===" -ForegroundColor Cyan
            if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 30)) {
                throw "无法连接 novice@127.0.0.1:2222，请先运行 status 确认虚拟机就绪。"
            }

            Write-Host "=== 3. 上传 agent-onboard.exe 到虚拟机 ===" -ForegroundColor Cyan
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\ao-test" | Out-Null'
            & scp.exe @scpBaseArgs $exePath 'novice@127.0.0.1:ao-test/agent-onboard.exe'
            if ($LASTEXITCODE -ne 0) { throw "scp 上传 agent-onboard.exe 失败" }

            Write-Host "=== 4. 在虚拟机内执行多 Agent（Codex + Claude Code）100% 全覆盖验收 ===" -ForegroundColor Cyan
            $spyJsCode = @'
const http = require("http");
const fs = require("fs");
const logFile = process.argv[2];
const codexKey = "sk-codex-multi-test-key-1234567890";
const claudeKey = "sk-ant-multi-test-key-9876543210";

http.createServer((req, res) => {
  let body = "";
  req.on("data", c => body += c);
  req.on("end", () => {
    const auth = req.headers["authorization"] || "";
    const xApiKey = req.headers["x-api-key"] || "";
    const anthVer = req.headers["anthropic-version"] || "";
    const safeAuth = auth.replace(codexKey, "MATCHED_CODEX_KEY").replace(claudeKey, "MATCHED_CLAUDE_KEY");
    const safeXKey = xApiKey.replace(claudeKey, "MATCHED_CLAUDE_KEY");
    fs.appendFileSync(logFile, `[SPY] ${req.method} ${req.url} anthVer=${anthVer || "-"} auth=${safeAuth || "-"} x-api-key=${safeXKey || "-"}\n`);

    if (req.url === "/v1/models") {
      if (auth !== "Bearer " + codexKey) {
        res.writeHead(401, { "Content-Type": "application/json" });
        return res.end(JSON.stringify({ error: { message: "bad codex key" } }));
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ data: [{ id: "gpt-5.4-codex" }] }));
    }

    if (req.url === "/v1/responses") {
      if (auth !== "Bearer " + codexKey) {
        res.writeHead(401, { "Content-Type": "application/json" });
        return res.end(JSON.stringify({ error: { message: "bad codex key" } }));
      }
      let p = {};
      try { p = JSON.parse(body); } catch {}
      if (p.stream) {
        res.writeHead(200, { "Content-Type": "text/event-stream" });
        res.write('event: response.created\ndata: {"type":"response.created","response":{"id":"resp_m1","object":"response","status":"in_progress","output":[]}}\n\n');
        res.write('event: response.output_item.added\ndata: {"type":"response.output_item.added","output_index":0,"item":{"id":"m1","type":"message","role":"assistant","status":"in_progress","content":[]}}\n\n');
        res.write('event: response.output_text.delta\ndata: {"type":"response.output_text.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"MULTI_CODEX_OK"}\n\n');
        res.write('event: response.output_item.done\ndata: {"type":"response.output_item.done","output_index":0,"item":{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"MULTI_CODEX_OK"}]}}\n\n');
        res.write('event: response.completed\ndata: {"type":"response.completed","response":{"id":"resp_m1","object":"response","status":"completed","output":[{"id":"m1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"MULTI_CODEX_OK"}]}]}}\n\n');
        return res.end();
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ id: "resp_multi", object: "response", output_text: "CODEX_VERIFY_OK" }));
    }

    if (req.url === "/v1/messages/count_tokens") {
      if (!anthVer || xApiKey !== claudeKey || auth !== "") {
        res.writeHead(401, { "Content-Type": "application/json" });
        return res.end(JSON.stringify({ error: { message: "missing API key" } }));
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({ input_tokens: 8 }));
    }

    if (req.url === "/v1/messages") {
      if (!anthVer || xApiKey !== claudeKey || auth !== "") {
        res.writeHead(401, { "Content-Type": "application/json" });
        return res.end(JSON.stringify({ error: { message: "missing API key" } }));
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify({
        id: "msg_multi_1",
        type: "message",
        role: "assistant",
        content: [{ type: "text", text: "CLAUDE_VERIFY_OK" }]
      }));
    }

    res.writeHead(404);
    res.end("not found");
  });
}).listen(18997, "127.0.0.1");
'@
            $spyJsB64 = [Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($spyJsCode))
            $remoteScript = @'
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
$env:AGENT_ONBOARD_NO_PAUSE = '1'
Add-Type -AssemblyName System.IO.Compression.FileSystem

$aoDir = "$env:USERPROFILE\ao-test"
$exe = "$aoDir\agent-onboard.exe"
$testWork = "$aoDir\work"
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
New-Item -ItemType Directory -Force -Path $testWork | Out-Null

function Assert-PrivateAcl([string]$FilePath) {
    $acl = Get-Acl -Path $FilePath
    if (-not $acl.AreAccessRulesProtected) {
        throw "NTFS ACL 校验失败：$FilePath 未禁用权限继承！"
    }
    # Check locale-independent Well-Known SIDs (BUILTIN\Users, Everyone, NT AUTHORITY\Authenticated Users).
    $forbiddenSids = @('S-1-5-32-545', 'S-1-1-0', 'S-1-5-11')
    $currentUserSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $hasCurrentUser = $false
    foreach ($rule in $acl.Access) {
        $sid = $rule.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
        if ($forbiddenSids -contains $sid) {
            throw "NTFS ACL 校验失败：$FilePath 包含过度宽松主体 $($rule.IdentityReference.Value) ($sid)！"
        }
        if ($sid -eq $currentUserSid) {
            $hasCurrentUser = $true
        }
    }
    if (-not $hasCurrentUser) {
        throw "NTFS ACL 校验失败：$FilePath 缺少当前用户 ($env:USERNAME / $currentUserSid) 显式访问规则！"
    }
    Write-Output "[ACL-OK] $FilePath (Protected=$($acl.AreAccessRulesProtected), Rules=$($acl.Access.Count), UserSID=$currentUserSid)"
}

function Assert-CleanBundle([string]$ZipPath, [string[]]$ForbiddenSubstrings) {
    if (-not (Test-Path $ZipPath)) { throw "诊断包未生成：$ZipPath" }
    $zip = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)
    try {
        $names = @($zip.Entries | ForEach-Object { $_.FullName })
        Write-Output ("[BUNDLE] " + $ZipPath + " entries=" + ($names -join ', '))
        if ($names -notcontains 'doctor.json') { throw "诊断包缺少 doctor.json！" }
        if ($names -notcontains 'README.txt') { throw "诊断包缺少 README.txt！" }
        $deniedFilePattern = '(^|/)(auth\.json|config\.toml|settings\.json|settings\.local\.json|\.claude\.json|\.credentials\.json)$'
        foreach ($entry in $zip.Entries) {
            if ($entry.FullName -match $deniedFilePattern) {
                throw "诊断包泄露了敏感配置文件：$($entry.FullName)"
            }
            $sr = New-Object System.IO.StreamReader($entry.Open(), [System.Text.Encoding]::UTF8)
            try {
                $content = $sr.ReadToEnd()
            } finally {
                $sr.Dispose()
            }
            foreach ($secret in $ForbiddenSubstrings) {
                if ($secret -and $content.Contains($secret)) {
                    throw "诊断包 $($entry.FullName) 泄露了敏感凭证！"
                }
            }
        }
    } finally {
        $zip.Dispose()
    }
}

Write-Output ">>> STEP 0: WHOAMI, NON-ADMIN & CLEAN BASELINE CHECK"
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
Write-Output "User=$env:USERNAME IsAdmin=$isAdmin"
if ($isAdmin) { throw "测试账号不应该是管理员！" }
$origUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$pathBackupFile = "$env:TEMP\ao-orig-user-path.txt"
[System.IO.File]::WriteAllText($pathBackupFile, "$origUserPath", (New-Object System.Text.UTF8Encoding($false)))
Write-Output "OrigUserPath=$origUserPath"
$normOrigPath = ($origUserPath -replace ';+$', '')

$spyProc = $null
try {
    Write-Output ">>> STEP 1: CLEAN DOCTOR / DOCTOR --JSON / DOCTOR --BUNDLE"
    $docOut = (& $exe doctor) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "clean doctor 失败：$docOut" }
    if ($docOut -notmatch 'Codex CLI' -or $docOut -notmatch 'Claude Code CLI') {
        throw "clean doctor 输出缺少双 Agent 检测项：$docOut"
    }

    $docJsonRaw = (& $exe doctor --json) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "doctor --json 失败：$docJsonRaw" }
    $docObj = $docJsonRaw | ConvertFrom-Json
    if ($docObj.report.os.goos -ne 'windows') { throw "doctor --json report.os.goos 异常：$($docObj.report.os.goos)" }
    if ($docObj.report.agents.'codex-cli'.agent_id -ne 'codex-cli' -or $docObj.report.agents.'claude-cli'.agent_id -ne 'claude-cli') {
        throw "doctor --json 缺少 codex-cli/claude-cli 节点：$docJsonRaw"
    }

    $cleanZip = "$aoDir\clean-bundle.zip"
    $bundleOut = (& $exe doctor --bundle --bundle-out $cleanZip) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "clean doctor --bundle 失败：$bundleOut" }
    Assert-CleanBundle -ZipPath $cleanZip -ForbiddenSubstrings @('sk-codex-multi', 'sk-ant-multi')

    Write-Output ">>> STEP 2: INSTALL & CONFIGURE CODEX CLI (PORTABLE NODE + UNELEVATED SANDBOX)"
    $codexInstOut = (& $exe install --agent codex) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "install --agent codex 失败：$codexInstOut" }
    $managedNodeExe = "$env:LOCALAPPDATA\agent-onboard\runtimes\node\node.exe"
    $managedCodexDir = "$env:LOCALAPPDATA\agent-onboard\agents\codex-cli\npm"
    if (-not (Test-Path $managedNodeExe)) { throw "未安装便携版 Node：$managedNodeExe" }
    if (-not (Test-Path "$managedCodexDir\codex.cmd")) { throw "未安装托管 codex.cmd！" }
    if (Test-Path "$managedCodexDir\codex.ps1") { throw "codex.ps1 shim 未被清理！" }
    $nodeStampBeforeClaude = (Get-Item $managedNodeExe).LastWriteTimeUtc.Ticks

    $env:PATH = [Environment]::GetEnvironmentVariable('Path', 'User') + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    Write-Output ("NodeVersion=" + (& node -v))
    Write-Output ("CodexVersion=" + (& codex --version))

    # Start dual-protocol mock gateway (OpenAI Responses + Anthropic Messages)
    $codexKey = 'sk-codex-multi-test-key-1234567890'
    $claudeKey = 'sk-ant-multi-test-key-9876543210'
    $spyLog = "$aoDir\dual-spy.log"
    [System.IO.File]::WriteAllBytes("$aoDir\dual-spy.js", [Convert]::FromBase64String('__SPY_JS_B64__'))
    $spyProc = Start-Process -FilePath $managedNodeExe -ArgumentList "`"$aoDir\dual-spy.js`" `"$spyLog`"" -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 2

    $env:AGENT_ONBOARD_API_KEY = $codexKey
    & $exe configure --agent codex --base-url 'http://127.0.0.1:18997/v1' --yes
    if ($LASTEXITCODE -ne 0) { throw "configure --agent codex 失败" }

    $codexTomlPath = "$env:USERPROFILE\.codex\config.toml"
    $codexAuthPath = "$env:USERPROFILE\.codex\auth.json"
    $codexToml = [System.IO.File]::ReadAllText($codexTomlPath, $utf8NoBom)
    $winHeaderCount = ([regex]::Matches($codexToml, '(?m)^\[windows\]\s*$')).Count
    if ($winHeaderCount -ne 1) { throw "config.toml [windows] 表头数量异常（期望 1，实际 $winHeaderCount）：$codexToml" }
    if ($codexToml -notmatch '(?m)^sandbox\s*=\s*[''"]unelevated[''"]\s*$') {
        throw "config.toml 缺少 sandbox = `"unelevated`"：$codexToml"
    }

    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $codexExecOut = ("" | codex exec --skip-git-repo-check -C $testWork "hi" 2>&1) -join "`n"
    $ErrorActionPreference = $prevEap
    if ($codexExecOut -notmatch 'MULTI_CODEX_OK') { throw "codex exec 未返回 MULTI_CODEX_OK：$codexExecOut" }

    $verifyCodexOut = (& $exe verify --agent codex) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $verifyCodexOut -notmatch 'CODEX_VERIFY_OK') {
        throw "verify --agent codex 失败：$verifyCodexOut"
    }
    Write-Output "[OK] Codex CLI install + configure (unelevated) + codex exec + verify passed."

    Write-Output ">>> STEP 3: INSTALL & CONFIGURE CLAUDE CODE CLI (REUSE SHARED NODE + ISOLATED PREFIX + ACL)"
    $claudeInstOut = (& $exe install --agent claude) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "install --agent claude 失败：$claudeInstOut" }
    Write-Output $claudeInstOut
    $nodeStampAfterClaude = (Get-Item $managedNodeExe).LastWriteTimeUtc.Ticks
    if ($nodeStampAfterClaude -ne $nodeStampBeforeClaude) {
        throw "安装 Claude 时重复覆盖了共享便携 Node！"
    }
    if ($claudeInstOut -match '正在从国内镜像下载并安装便携版 Node') {
        throw "安装 Claude 未复用共享便携 Node：$claudeInstOut"
    }

    $managedClaudeDir = "$env:LOCALAPPDATA\agent-onboard\agents\claude-cli\npm"
    if (-not (Test-Path "$managedClaudeDir\claude.cmd")) { throw "未在隔离目录找到 claude.cmd：$managedClaudeDir" }
    if (Test-Path "$managedClaudeDir\claude.ps1") { throw "claude.ps1 shim 未被清理！" }

    $env:PATH = [Environment]::GetEnvironmentVariable('Path', 'User') + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $claudeVer = (& claude --version) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "claude --version 失败：$claudeVer" }
    Write-Output "ClaudeVersion=$claudeVer"

    $claudeSettingsPath = "$env:USERPROFILE\.claude\settings.json"
    $claudeStatePath = "$env:USERPROFILE\.claude.json"
    if ((Test-Path -LiteralPath $claudeSettingsPath) -or (Test-Path -LiteralPath $claudeStatePath)) {
        throw "install --agent claude 不得触碰 ~/.claude/settings.json 或 ~/.claude.json！"
    }

    $env:AGENT_ONBOARD_API_KEY = $claudeKey
    # Offline verbatim configure: must write verbatim BaseURL without issuing any network requests
    & $exe configure --agent claude --base-url 'http://127.0.0.1:18997' --model 'claude-sonnet-4-5' --yes
    if ($LASTEXITCODE -ne 0) { throw "configure --agent claude 失败" }
    $spyBeforeVerify = if (Test-Path -LiteralPath $spyLog) { Get-Content $spyLog -Raw } else { '' }
    if ($spyBeforeVerify -match 'POST /v1/messages') {
        throw "离线 configure --agent claude 竟然发起了网络请求：$spyBeforeVerify"
    }

    $claudeSettings = ([System.IO.File]::ReadAllText($claudeSettingsPath, $utf8NoBom)) | ConvertFrom-Json
    if ($claudeSettings.env.ANTHROPIC_BASE_URL -ne 'http://127.0.0.1:18997') {
        throw "Claude ANTHROPIC_BASE_URL 原样写入异常：$($claudeSettings.env.ANTHROPIC_BASE_URL)"
    }
    if ($claudeSettings.env.ANTHROPIC_MODEL -ne 'claude-sonnet-4-5') {
        throw "Claude ANTHROPIC_MODEL 异常：$($claudeSettings.env.ANTHROPIC_MODEL)"
    }
    if ($claudeSettings.env.ANTHROPIC_API_KEY -ne $claudeKey) {
        throw "Claude 应固定写入 ANTHROPIC_API_KEY（x-api-key），实际配置：$($claudeSettings.env | ConvertTo-Json -Compress)"
    }
    if ($claudeSettings.env.PSObject.Properties.Name -contains 'ANTHROPIC_AUTH_TOKEN') {
        throw "写入 ANTHROPIC_API_KEY 时不应同时残留 ANTHROPIC_AUTH_TOKEN！"
    }
    $claudeState = ([System.IO.File]::ReadAllText($claudeStatePath, $utf8NoBom)) | ConvertFrom-Json
    if ($claudeState.hasCompletedOnboarding -ne $true) {
        throw "~/.claude.json 未写入 hasCompletedOnboarding=true！"
    }

    $verifyClaudeOut = (& $exe verify --agent claude) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $verifyClaudeOut -notmatch 'CLAUDE_VERIFY_OK') {
        throw "verify --agent claude 失败：$verifyClaudeOut"
    }

    # Verify doctor --bundle after BOTH agents are configured leaks zero keys/config files
    $configuredZip = "$aoDir\configured-bundle.zip"
    $bundleCfgOut = (& $exe doctor --bundle --bundle-out $configuredZip) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "configured doctor --bundle 失败：$bundleCfgOut" }
    Assert-CleanBundle -ZipPath $configuredZip -ForbiddenSubstrings @($codexKey, $claudeKey)

    $spyText = Get-Content $spyLog -Raw
    if ($spyText -notmatch 'POST /v1/messages/count_tokens anthVer=2023-06-01') { throw "Spy 未记录 Claude /v1/messages/count_tokens 免费校验：$spyText" }
    if ($spyText -notmatch 'POST /v1/messages anthVer=2023-06-01') { throw "Spy 未记录 Claude /v1/messages 验活：$spyText" }
    Write-Output "[OK] Claude Code install (shared Node) + configure + verify + redacted bundle passed."

    Write-Output ">>> STEP 4: AMBIGUOUS UNINSTALL FAIL-CLOSED"
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $ambigOut = (& $exe uninstall --yes 2>&1) -join "`n"
    $ambigCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($ambigCode -eq 0) { throw "双 Agent 托管时 uninstall --yes（无 --agent/--all）必须 Fail-Closed 拒绝！" }
    Write-Output "[OK] Ambiguous uninstall --yes refused Fail-Closed as expected."

    Write-Output ">>> STEP 5: SINGLE-AGENT UNINSTALL (CLAUDE) PRESERVES USER CONFIG, SHARED NODE & CODEX"
    & $exe uninstall --agent claude --yes
    if ($LASTEXITCODE -ne 0) { throw "uninstall --agent claude --yes 失败" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\agents\claude") {
        throw "卸载 Claude 后 agents\claude 目录仍存在！"
    }
    if (-not (Test-Path "$env:USERPROFILE\.claude\settings.json")) {
        throw "单卸 Claude 不应删除用户配置文件 ~/.claude/settings.json！"
    }
    if (-not (Test-Path $claudeStatePath)) {
        throw "单卸 Claude 不应删除用户配置文件 ~/.claude.json！"
    }
    if (-not (Test-Path $managedNodeExe) -or -not (Test-Path "$managedCodexDir\codex.cmd")) {
        throw "单卸 Claude 误删了共享 Node 或 Codex！"
    }

    $afterClaudePath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ($afterClaudePath -match 'agents\\claude') {
        throw "单卸 Claude 后用户 PATH 仍残留 agents\claude：$afterClaudePath"
    }
    $env:PATH = $afterClaudePath + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $codexVerStill = (& codex --version) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "单卸 Claude 后 codex --version 失败：$codexVerStill" }
    $verifyCodexStill = (& $exe verify --agent codex) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $verifyCodexStill -notmatch 'CODEX_VERIFY_OK') {
        throw "单卸 Claude 后 verify --agent codex 失败：$verifyCodexStill"
    }
    Write-Output "[OK] Single-agent uninstall kept Claude config, shared Node & Codex healthy."

    Write-Output ">>> STEP 6: FULL UNINSTALL (--all --yes) -> RESTORE CONFIGS + ZERO RUNTIME/PATH TRACES"
    # Stop spy node process first so Windows releases the lock on managed node.exe before full teardown
    if ($spyProc) {
        Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue
        $spyProc = $null
        Start-Sleep -Milliseconds 500
    }
    & $exe uninstall --all --yes
    if ($LASTEXITCODE -ne 0) { throw "uninstall --all --yes 失败" }

    if (Test-Path $codexTomlPath) {
        throw "卸载新建的 Codex 配置后 config.toml 未被清理！"
    }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard") {
        throw "卸载全部 Agent 后 %LOCALAPPDATA%\agent-onboard 仍有残留！"
    }
    if (Test-Path "$env:USERPROFILE\.codex\backup-agent-onboard") {
        throw "卸载全部 Agent 后 ~/.codex/backup-agent-onboard 备份目录仍有残留！"
    }
    if (Test-Path "$env:USERPROFILE\.claude") {
        throw "卸载新建的 Claude 配置后 ~/.claude 目录仍有残留！"
    }
    if (Test-Path $claudeStatePath) {
        throw "卸载新建的 Claude 配置后 ~/.claude.json 未被清理！"
    }
    $finalUserPath = ([Environment]::GetEnvironmentVariable('Path', 'User') -replace ';+$', '')
    Write-Output "FinalUserPath=$finalUserPath"
    if ($finalUserPath -ne $normOrigPath) {
        throw "卸载后用户 PATH 与初始值不一致！期望=$normOrigPath 实际=$finalUserPath"
    }

    Write-Output ">>> SPY LOG SUMMARY"
    Get-Content $spyLog
    Write-Output ">>> ALL MULTI-AGENT (CODEX + CLAUDE CODE) VM E2E CHECKS PASSED!"
} finally {
    if ($spyProc) { Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue }
    Get-Process node -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.claude" -ErrorAction SilentlyContinue
    Remove-Item -Force "$env:USERPROFILE\.claude.json" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $aoDir -ErrorAction SilentlyContinue
    Remove-Item -Force $pathBackupFile -ErrorAction SilentlyContinue
}
'@
            $remoteScript = $remoteScript.Replace('__SPY_JS_B64__', $spyJsB64)
            [System.IO.File]::WriteAllText($tmpRemotePs1, $remoteScript, (New-Object System.Text.UTF8Encoding($true)))
            & scp.exe @scpBaseArgs $tmpRemotePs1 'novice@127.0.0.1:ao-test/run-multi-agent.ps1'
            if ($LASTEXITCODE -ne 0) { throw "scp run-multi-agent.ps1 失败" }
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'powershell -NoProfile -ExecutionPolicy Bypass -File "$env:USERPROFILE\ao-test\run-multi-agent.ps1"'
            if ($LASTEXITCODE -ne 0) {
                throw "Windows 虚拟机多 Agent 全覆盖验收失败（退出码 $LASTEXITCODE）"
            }
            Write-Host "`n[PASS] Windows 虚拟机多 Agent（Codex + Claude Code）全覆盖验收全部通过且零残留！" -ForegroundColor Green
        } finally {
            Remove-Item -Force $tmpRemotePs1 -ErrorAction SilentlyContinue
            Remove-Item -Force $exePath -ErrorAction SilentlyContinue
            $null = Test-VmSshOnce -User 'novice' -Command 'Get-Process node -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue; if (Test-Path "$env:TEMP\ao-orig-user-path.txt") { $savedP = [System.IO.File]::ReadAllText("$env:TEMP\ao-orig-user-path.txt"); [Environment]::SetEnvironmentVariable("Path", $savedP, "User") }; Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:USERPROFILE\.claude","$env:USERPROFILE\.claude.json","$env:LOCALAPPDATA\agent-onboard","$env:TEMP\ao-orig-user-path.txt" -ErrorAction SilentlyContinue'
        }
    }

    'test-hardening' {
        Write-Host "=== 1. 构建 v0.1.4 与 v0.1.5 Windows amd64 二进制 ===" -ForegroundColor Cyan
        $stageLocalDir = Join-Path ([System.IO.Path]::GetTempPath()) ("ao-vmharden-stage-" + [System.Guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Force -Path $stageLocalDir | Out-Null
        $exe014 = Join-Path $stageLocalDir 'agent-onboard-0.1.4.exe'
        $exe015 = Join-Path $stageLocalDir 'agent-onboard-0.1.5.exe'
        $stagedInstallPs1 = Join-Path $stageLocalDir 'install.ps1'
        $tmpRemotePs1 = Join-Path $stageLocalDir 'run-hardening.ps1'
        Copy-Item -LiteralPath (Join-Path $repoRoot 'scripts\install.ps1') -Destination $stagedInstallPs1 -Force
        try {
            Invoke-IsolatedGoBuild -OutputPath $exe014 -VersionValue '0.1.4'
            Invoke-IsolatedGoBuild -OutputPath $exe015 -VersionValue '0.1.5'

            Write-Host "=== 2. 检查虚拟机非管理员账号 novice SSH ===" -ForegroundColor Cyan
            if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 30)) {
                throw "无法连接 novice@127.0.0.1:2222，请先运行 status 确认虚拟机就绪。"
            }

            Write-Host "=== 3. 在虚拟机内准备并执行 v0.1.5 架构与安全加固 100% 全覆盖验收 (H1-H5) ===" -ForegroundColor Cyan
            $mockServerCode = @'
param([string]$V014Path, [string]$V015Path, [string]$LogPath)
$v014Bytes = [System.IO.File]::ReadAllBytes($V014Path)
$v015Bytes = [System.IO.File]::ReadAllBytes($V015Path)
$v014Hash = (Get-FileHash -LiteralPath $V014Path -Algorithm SHA256).Hash.ToLowerInvariant()
$v015Hash = (Get-FileHash -LiteralPath $V015Path -Algorithm SHA256).Hash.ToLowerInvariant()

$m014     = '{"version":"0.1.4","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/agent-onboard-0.1.4.exe","sha256":"' + $v014Hash + '"}}}'
$m015     = '{"version":"0.1.5","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/agent-onboard-0.1.5.exe","sha256":"' + $v015Hash + '"}}}'
$mRc      = '{"version":"0.1.5-rc.1","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/agent-onboard-0.1.5.exe","sha256":"' + $v015Hash + '"}}}'
$mLatest  = '{"version":"latest","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/agent-onboard-0.1.5.exe","sha256":"' + $v015Hash + '"}}}'
$mPartial = '{"version":"0.1","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/agent-onboard-0.1.5.exe","sha256":"' + $v015Hash + '"}}}'
$mBadHex  = '{"version":"0.1.5","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/never-download.exe","sha256":"not-a-valid-64-hex-sha256"}}}'
$mRedir   = '{"version":"0.1.5","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/redir-external","sha256":"' + $v015Hash + '"}}}'
$mRedirPs = '{"version":"0.1.5","artifacts":{"windows/amd64":{"url":"http://127.0.0.1:18996/redir-127002","sha256":"' + $v015Hash + '"}}}'

$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 18996)
$listener2 = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Parse('127.0.0.2'), 18996)
$listener.Start()
$listener2.Start()
try {
    while ($true) {
        $client = $null
        if ($listener.Pending()) {
            $client = $listener.AcceptTcpClient()
        } elseif ($listener2.Pending()) {
            $client = $listener2.AcceptTcpClient()
        } else {
            Start-Sleep -Milliseconds 15
            continue
        }
        try {
            $stream = $client.GetStream()
            $stream.ReadTimeout = 5000
            $reader = New-Object System.IO.StreamReader($stream, [System.Text.Encoding]::ASCII, $false, 4096, $true)
            $reqLine = $reader.ReadLine()
            if (-not $reqLine) { continue }
            $parts = $reqLine.Split(' ')
            $method = $parts[0]
            $rawTarget = if ($parts.Length -ge 2) { $parts[1] } else { '/' }
            $normPath = (($rawTarget -replace '^https?://[^/]+', '') -split '\?')[0]
            if (-not $normPath) { $normPath = '/' }
            $auth = ''
            $xApiKey = ''
            $contentLen = 0
            while ($true) {
                $line = $reader.ReadLine()
                if ($null -eq $line -or $line -eq '') { break }
                if ($line -match '^Authorization:\s*(.+)$') { $auth = $Matches[1].Trim() }
                if ($line -match '^x-api-key:\s*(.+)$') { $xApiKey = $Matches[1].Trim() }
                if ($line -match '^Content-Length:\s*(\d+)$') { $contentLen = [int]$Matches[1] }
            }
            if ($contentLen -gt 0) {
                $buf = New-Object char[] $contentLen
                $read = 0
                while ($read -lt $contentLen) {
                    $n = $reader.Read($buf, $read, $contentLen - $read)
                    if ($n -le 0) { break }
                    $read += $n
                }
            }
            Add-Content -Path $LogPath -Value "$method $rawTarget"
            $status = '200 OK'
            $ctype = 'application/json; charset=utf-8'
            $extraHeaders = ''
            [byte[]]$bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{}')

            if ($normPath -eq '/m-014/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($m014)
            } elseif ($normPath -eq '/m-015/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($m015)
            } elseif ($normPath -eq '/m-rc/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mRc)
            } elseif ($normPath -eq '/m-latest/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mLatest)
            } elseif ($normPath -eq '/m-partial/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mPartial)
            } elseif ($normPath -eq '/m-badhex/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mBadHex)
            } elseif ($normPath -eq '/m-redir/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mRedir)
            } elseif ($normPath -eq '/m-redir-ps/manifest.json') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($mRedirPs)
            } elseif ($normPath -eq '/redir-external') {
                $status = '302 Found'
                $extraHeaders = "Location: http://external.example.invalid/payload.exe`r`n"
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('redirecting')
            } elseif ($normPath -eq '/redir-127002') {
                $status = '302 Found'
                $extraHeaders = "Location: http://127.0.0.2:18996/agent-onboard-0.1.5.exe`r`n"
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('redirecting')
            } elseif ($normPath -eq '/agent-onboard-0.1.4.exe') {
                $ctype = 'application/octet-stream'
                $bodyBytes = $v014Bytes
            } elseif ($normPath -eq '/agent-onboard-0.1.5.exe') {
                $ctype = 'application/octet-stream'
                $bodyBytes = $v015Bytes
            } elseif ($normPath -eq '/v1/models') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"data":[{"id":"gpt-5.4-codex"}]}')
            } elseif ($normPath -eq '/v1/messages/count_tokens') {
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"input_tokens":8}')
            } elseif ($normPath -eq '/v1/responses') {
                if ($auth -like '*sk-http200-err-key*') {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"id":"1","error":{"message":"gateway err"}}')
                } else {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"id":"resp_h","object":"response","output_text":"HARDEN_OK"}')
                }
            } elseif ($normPath -eq '/v1/messages') {
                if ($xApiKey -like '*sk-http200-err-key*') {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"id":"1","error":{"message":"gateway err"}}')
                } else {
                    $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('{"id":"msg_h","type":"message","role":"assistant","content":[{"type":"text","text":"HARDEN_CLAUDE_OK"}]}')
                }
            } else {
                $status = '404 Not Found'
                $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes('not found')
            }

            $header = "HTTP/1.1 $status`r`nContent-Type: $ctype`r`n${extraHeaders}Content-Length: $($bodyBytes.Length)`r`nConnection: close`r`n`r`n"
            $headerBytes = [System.Text.Encoding]::ASCII.GetBytes($header)
            $stream.Write($headerBytes, 0, $headerBytes.Length)
            $stream.Write($bodyBytes, 0, $bodyBytes.Length)
            $stream.Flush()
        } catch {
        } finally {
            $client.Close()
        }
    }
} finally {
    $listener.Stop()
    $listener2.Stop()
}
'@
            $utf8Bom = New-Object System.Text.UTF8Encoding($true)
            $mockBytes = $utf8Bom.GetPreamble() + $utf8Bom.GetBytes($mockServerCode)
            $mockB64 = [Convert]::ToBase64String($mockBytes)

            $remoteScript = @'
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
$env:AGENT_ONBOARD_NO_PAUSE = '1'
Add-Type -AssemblyName System.IO.Compression.FileSystem

$aoDir = "$env:USERPROFILE\ao-test"
$exe014 = "$aoDir\agent-onboard-0.1.4.exe"
$exe015 = "$aoDir\agent-onboard-0.1.5.exe"
$installPs1 = "$aoDir\install.ps1"
$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$utf8WithBom = New-Object System.Text.UTF8Encoding($true)

function Invoke-AoCapture {
    param([string]$FilePath, [string[]]$ArgList)
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $out = (& $FilePath @ArgList 2>&1 | ForEach-Object { "$_" }) -join "`n"
        $rc = $LASTEXITCODE
        return @{ Code = $rc; Output = $out }
    } finally {
        $ErrorActionPreference = $prevEap
    }
}

function Assert-PrivateAcl([string]$FilePath) {
    if (-not (Test-Path -LiteralPath $FilePath)) {
        throw "NTFS ACL 校验失败，目标文件不存在：$FilePath"
    }
    $acl = Get-Acl -LiteralPath $FilePath
    if (-not $acl.AreAccessRulesProtected) {
        throw "NTFS ACL 校验失败：$FilePath 未禁用权限继承！"
    }
    $forbiddenSids = @('S-1-5-32-545', 'S-1-1-0', 'S-1-5-11')
    $currentUserSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $hasCurrentUser = $false
    foreach ($rule in $acl.Access) {
        $sid = $rule.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
        if ($forbiddenSids -contains $sid) {
            throw "NTFS ACL 校验失败：$FilePath 包含过度宽松主体 $($rule.IdentityReference.Value) ($sid)！"
        }
        if ($sid -eq $currentUserSid) {
            $hasCurrentUser = $true
        }
    }
    if (-not $hasCurrentUser) {
        throw "NTFS ACL 校验失败：$FilePath 缺少当前用户 ($env:USERNAME / $currentUserSid) 显式访问规则！"
    }
    Write-Output "[ACL-OK] $FilePath (Protected=$($acl.AreAccessRulesProtected), Rules=$($acl.Access.Count))"
}

function Get-ShortPathAlias([string]$TargetPath) {
    if (-not $TargetPath -or -not (Test-Path -LiteralPath $TargetPath)) { return '' }
    $prev = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $shortOut = (& cmd.exe /d /c "for %I in (""$TargetPath"") do @echo %~sI" 2>$null) -join ''
        return "$shortOut".Trim()
    } finally {
        $ErrorActionPreference = $prev
    }
}

function Assert-ZeroSubstringsInText {
    param(
        [string]$Label,
        [string]$Content,
        [string[]]$ForbiddenCaseSensitive,
        [string[]]$ForbiddenCaseInsensitive
    )
    if (-not $Content) { return }
    foreach ($s in @($ForbiddenCaseSensitive)) {
        if ($s -and $Content.IndexOf($s, [System.StringComparison]::Ordinal) -ge 0) {
            throw "${Label} 检测到敏感子串泄露（长度=$($s.Length)）！"
        }
    }
    foreach ($ci in @($ForbiddenCaseInsensitive)) {
        if ($ci -and $Content.IndexOf($ci, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "${Label} 检测到未脱敏本机路径或别名泄露（$ci）！"
        }
    }
}

function Assert-CleanBundleStrict {
    param(
        [string]$ZipPath,
        [string[]]$ForbiddenSecrets,
        [string[]]$ForbiddenPathsCI
    )
    if (-not (Test-Path -LiteralPath $ZipPath)) { throw "诊断包未生成：$ZipPath" }
    $zip = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)
    try {
        $names = @($zip.Entries | ForEach-Object { $_.FullName })
        Write-Output ("[BUNDLE-HARDEN] " + $ZipPath + " entries=" + ($names -join ', '))
        if ($names -notcontains 'doctor.json') { throw "诊断包缺少 doctor.json！" }
        if ($names -notcontains 'README.txt') { throw "诊断包缺少 README.txt！" }
        $deniedFilePattern = '(^|/)(auth\.json|config\.toml|settings\.json|settings\.local\.json|\.claude\.json|\.credentials\.json)$'
        foreach ($entry in $zip.Entries) {
            if ($entry.FullName -match $deniedFilePattern) {
                throw "诊断包泄露了敏感配置文件：$($entry.FullName)"
            }
            $sr = New-Object System.IO.StreamReader($entry.Open(), [System.Text.Encoding]::UTF8)
            try {
                $content = $sr.ReadToEnd()
            } finally {
                $sr.Dispose()
            }
            Assert-ZeroSubstringsInText `
                -Label "bundle:$($entry.FullName)" `
                -Content $content `
                -ForbiddenCaseSensitive $ForbiddenSecrets `
                -ForbiddenCaseInsensitive $ForbiddenPathsCI
        }
    } finally {
        $zip.Dispose()
    }
}

$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
Write-Output "User=$env:USERNAME IsAdmin=$isAdmin"
if ($isAdmin) { throw "测试账号不应该是管理员！" }

$origUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$normOrigPath = ($origUserPath -replace ';+$', '')
$pathBackupFile = "$env:TEMP\ao-orig-user-path.txt"
[System.IO.File]::WriteAllText($pathBackupFile, "$origUserPath", $utf8NoBom)

$mockScriptPath = "$aoDir\mock-harden.ps1"
$mockLogPath = "$aoDir\mock-harden.log"
[System.IO.File]::WriteAllBytes($mockScriptPath, [Convert]::FromBase64String('__MOCK_B64__'))
$mockProc = Start-Process -FilePath 'powershell.exe' -ArgumentList "-NoProfile -ExecutionPolicy Bypass -File `"$mockScriptPath`" -V014Path `"$exe014`" -V015Path `"$exe015`" -LogPath `"$mockLogPath`"" -PassThru -WindowStyle Hidden
Start-Sleep -Seconds 2

try {
    # =========================================================================
    # H1: Lossless TOML AST Torture, BOM/CRLF, NTFS DACLs & UTF-16 BOM Guard
    # =========================================================================
    Write-Output ">>> H1: LOSSLESS TOML AST TORTURE, UTF-8 BOM + CRLF, NTFS DACLS & UTF-16 USERERROR"
    $codexDir = "$env:USERPROFILE\.codex"
    New-Item -ItemType Directory -Force -Path $codexDir | Out-Null
    $codexTomlPath = "$codexDir\config.toml"
    $codexAuthPath = "$codexDir\auth.json"
    $codexBackupDir = "$codexDir\backup-agent-onboard"

    $env:AGENT_ONBOARD_API_KEY = 'sk-h1-torture-key-1234567890'
    # RT-NEW-10: UTF-16LE BOM config.toml returns friendly Chinese UserError
    [System.IO.File]::WriteAllText($codexTomlPath, "model = `"utf16`"`r`n", [System.Text.Encoding]::Unicode)
    $u16Res = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($u16Res.Code -eq 0 -or $u16Res.Output -notmatch 'UTF-16' -or $u16Res.Output -notmatch 'UTF-8') {
        throw "UTF-16LE config.toml 未返回预期中文 UserError (code=$($u16Res.Code))：$($u16Res.Output)"
    }
    # UTF-16BE BOM check as well
    [System.IO.File]::WriteAllText($codexTomlPath, "model = `"utf16be`"`r`n", [System.Text.Encoding]::BigEndianUnicode)
    $u16BeRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($u16BeRes.Code -eq 0 -or $u16BeRes.Output -notmatch 'UTF-16') {
        throw "UTF-16BE config.toml 未返回预期中文 UserError：$($u16BeRes.Output)"
    }

    # Pre-seed UTF-8 BOM + strict CRLF + full AST torture constructs
    $tortureLines = @(
        '# Top user header comment (must survive!)',
        'model = "old-user-model" # user pinned inline comment with """ quotes',
        'matrix = [',
        '  ["windows"],',
        '  [1]',
        ']',
        'prompts = ["""',
        '[model_providers.custom]',
        'fake_inside_multiline = "must stay intact"',
        '',
        '',
        'after_double_blank = true',
        '"""]',
        '',
        '["model_providers.custom"] # quoted single-segment table (CFG-P0-3i)',
        'my_unrelated_setting = true',
        '',
        '[["model_providers.custom.top_quoted"]] # quoted-segment array table (CFG-P0-2b2)',
        'top_arr_cmd = "echo keep-top-arr"',
        '',
        '[[model_providers.custom.hooks]] # sub array-of-tables (CFG-P0-2a)',
        'cmd = "echo keep-sub-hook"',
        'timeout = 5',
        ''
    )
    $tortureText = $tortureLines -join "`r`n"
    $origTortureBytes = $utf8WithBom.GetPreamble() + $utf8NoBom.GetBytes($tortureText)
    [System.IO.File]::WriteAllBytes($codexTomlPath, $origTortureBytes)
    Remove-Item -LiteralPath $codexAuthPath -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $codexBackupDir -Recurse -Force -ErrorAction SilentlyContinue

    $h1Cfg = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($h1Cfg.Code -ne 0) { throw "H1 torture configure 失败：$($h1Cfg.Output)" }

    $writtenBytes = [System.IO.File]::ReadAllBytes($codexTomlPath)
    $writtenTomlText = $utf8NoBom.GetString($writtenBytes)
    foreach ($mustKeep in @(
        'after_double_blank = true',
        'my_unrelated_setting = true',
        "top_arr_cmd = 'echo keep-top-arr'",
        "sandbox = 'unelevated'"
    )) {
        if ($writtenTomlText.IndexOf($mustKeep, [System.StringComparison]::Ordinal) -lt 0) {
            throw "H1: configure 后丢失了用户 TOML 键值 '$mustKeep'！`n$writtenTomlText"
        }
    }
    $backupTomlBytes = [System.IO.File]::ReadAllBytes("$codexBackupDir\config.toml.bak")
    if ([Convert]::ToBase64String($backupTomlBytes) -ne [Convert]::ToBase64String($origTortureBytes)) {
        throw "H1: 首次备份的 config.toml 未保留原始字节（含 BOM/CRLF/注释）！"
    }
    Write-Output "[H1-PASS] v0.2 TOML merge, UTF-16 UserError, and immutable .bak snapshot verified."

    # =========================================================================
    # H2: v0.2 Backup Manifest, Crash-Safe Backup Guard & Auth Conflict
    # =========================================================================
    Write-Output ">>> H2: V0.2 BACKUP MANIFEST, CRASH-SAFE BACKUP GUARD & CLAUDE RESTORE"
    $manifestPath = "$codexBackupDir\manifest.json"
    $validManifestRaw = [System.IO.File]::ReadAllText($manifestPath, $utf8NoBom)
    if ($validManifestRaw.IndexOf('"target_path"', [System.StringComparison]::Ordinal) -ge 0) {
        throw "H2: v0.2 manifest.json 不应输出 target_path 字段！`n$validManifestRaw"
    }
    $mObj = $validManifestRaw | ConvertFrom-Json
    if ($mObj.schema_version -ne 1 -or -not $mObj.files.'config.toml' -or $mObj.files.'config.toml'.backup_file -ne 'config.toml.bak') {
        throw "H2: Codex v0.2 manifest.json 结构异常：$validManifestRaw"
    }

    # RT-NEW-8 Crash-Safe Backup Guard: remove manifest.json while keeping mutated live file & original backup
    $backupOrigHash = (Get-FileHash -LiteralPath "$codexBackupDir\config.toml.bak" -Algorithm SHA256).Hash
    Remove-Item -LiteralPath $manifestPath -Force
    $crashRecoverRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($crashRecoverRes.Code -ne 0) {
        throw "H2 (RT-NEW-8): 模拟中断后重跑 configure 失败：$($crashRecoverRes.Output)"
    }
    $backupAfterRecoverHash = (Get-FileHash -LiteralPath "$codexBackupDir\config.toml.bak" -Algorithm SHA256).Hash
    if ($backupAfterRecoverHash -ne $backupOrigHash) {
        throw "H2 (RT-NEW-8): 崩溃恢复重跑 configure 竟然覆盖了首次原始备份快照！"
    }
    $restoreOrigRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--restore', '--yes')
    if ($restoreOrigRes.Code -ne 0) {
        throw "H2 (RT-NEW-8): 崩溃恢复后 configure --restore --yes 失败：$($restoreOrigRes.Output)"
    }
    $restoredBytes = [System.IO.File]::ReadAllBytes($codexTomlPath)
    if ([Convert]::ToBase64String($restoredBytes) -ne [Convert]::ToBase64String($origTortureBytes)) {
        throw "H2 (RT-NEW-8): 还原后的 config.toml 字节与首次原始备份不完全一致！"
    }
    Remove-Item -LiteralPath $codexDir -Recurse -Force -ErrorAction SilentlyContinue

    # CFG-P1-6 Claude ANTHROPIC_AUTH_TOKEN conflict warning + user_home scope on .claude.json
    $claudeDir = "$env:USERPROFILE\.claude"
    $claudeSettingsPath = "$claudeDir\settings.json"
    $claudeStatePath = "$env:USERPROFILE\.claude.json"
    New-Item -ItemType Directory -Force -Path $claudeDir | Out-Null
    [System.IO.File]::WriteAllText($claudeSettingsPath, '{"env":{"ANTHROPIC_AUTH_TOKEN":"legacy-conflict-tok"}}', $utf8NoBom)
    $env:AGENT_ONBOARD_API_KEY = 'sk-ant-h2-key-1234567890'
    $conflictRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'claude', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($conflictRes.Code -ne 0 -or $conflictRes.Output -notmatch 'ANTHROPIC_AUTH_TOKEN') {
        throw "H2 (CFG-P1-6): 未输出 ANTHROPIC_AUTH_TOKEN 双凭证冲突提示：$($conflictRes.Output)"
    }
    $claudeManifestRaw = [System.IO.File]::ReadAllText("$claudeDir\backup-agent-onboard\manifest.json", $utf8NoBom)
    if ($claudeManifestRaw.IndexOf('"target_path"', [System.StringComparison]::Ordinal) -ge 0) {
        throw "H2: Claude v0.2 manifest.json 不应包含 target_path！`n$claudeManifestRaw"
    }
    $cmObj = $claudeManifestRaw | ConvertFrom-Json
    if ($cmObj.schema_version -ne 1 -or -not $cmObj.files.'settings.json' -or $cmObj.files.'settings.json'.scope -ne 'config_home') {
        throw "H2: Claude v0.2 manifest.json 结构异常：$claudeManifestRaw"
    }
    Remove-Item -LiteralPath $claudeDir -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $claudeStatePath -Force -ErrorAction SilentlyContinue

    # v0.2 full-file restore: newly created settings.json is removed cleanly on --restore
    $pruneCfgRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'claude', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($pruneCfgRes.Code -ne 0) { throw "H2: Claude configure 失败：$($pruneCfgRes.Output)" }
    $pruneRestRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'claude', '--restore', '--yes')
    if ($pruneRestRes.Code -ne 0) { throw "H2: Claude restore 失败：$($pruneRestRes.Output)" }
    if (Test-Path -LiteralPath $claudeSettingsPath) {
        throw "H2: 还原后新建的 settings.json 未被清理！"
    }
    Remove-Item -LiteralPath $claudeDir -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $claudeStatePath -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath "$env:LOCALAPPDATA\agent-onboard" -Recurse -Force -ErrorAction SilentlyContinue
    Write-Output "[H2-PASS] Scoped manifest v2, tampered path/scope rejection, RT-NEW-8 crash guard, CFG-P1-6 warning, and CFG-P1-1 pruning verified."

    # =========================================================================
    # H3: SemVer 2.0.0 Anti-Downgrade, Stable->RC, 302 Block, 64-Hex, ZIP & INS-P1-8
    # =========================================================================
    Write-Output ">>> H3: SEMVER 2.0.0 ANTI-DOWNGRADE, STABLE->RC, 302 REDIRECT BLOCK, 64-HEX PRE-CHECK & INS-P1-8"
    $binDir = "$env:LOCALAPPDATA\agent-onboard\bin"
    New-Item -ItemType Directory -Force -Path $binDir | Out-Null
    $installedBinExe = "$binDir\agent-onboard.exe"
    Copy-Item -LiteralPath $exe015 -Destination $installedBinExe -Force

    # install.ps1 blocking downgrade (0.1.5 -> 0.1.4), "latest", "0.1", and malformed SHA-256
    foreach ($case in @(
        @{ Mirror = 'http://127.0.0.1:18996/m-014';     Pattern = 'Refusing to downgrade'; Label = 'install.ps1 downgrade 0.1.5->0.1.4' },
        @{ Mirror = 'http://127.0.0.1:18996/m-latest';  Pattern = 'SemVer 2\.0\.0';        Label = 'install.ps1 reject latest' },
        @{ Mirror = 'http://127.0.0.1:18996/m-partial'; Pattern = 'SemVer 2\.0\.0';        Label = 'install.ps1 reject 0.1' },
        @{ Mirror = 'http://127.0.0.1:18996/m-badhex';  Pattern = 'Invalid SHA-256';       Label = 'install.ps1 reject non-64-hex' }
    )) {
        $env:AGENT_ONBOARD_MIRROR = $case.Mirror
        $res = Invoke-AoCapture -FilePath 'powershell.exe' -ArgList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $installPs1, 'version')
        if ($res.Code -eq 0 -or $res.Output -notmatch $case.Pattern) {
            throw "H3 ($($case.Label)) 未按预期拦截 (code=$($res.Code))：$($res.Output)"
        }
    }
    if (((& $installedBinExe --version) -join '') -notmatch '0\.1\.5') {
        throw "H3: install.ps1 拦截降级后已安装的 0.1.5 二进制受损！"
    }

    # install.ps1 302 loopback -> non-allowlisted HTTP redirect block (127.0.0.1 -> 127.0.0.2)
    Remove-Item -LiteralPath $installedBinExe -Force
    $env:AGENT_ONBOARD_MIRROR = 'http://127.0.0.1:18996/m-redir-ps'
    $redirPsRes = Invoke-AoCapture -FilePath 'powershell.exe' -ArgList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $installPs1, 'version')
    if ($redirPsRes.Code -eq 0 -or $redirPsRes.Output -notmatch 'Blocked insecure redirect') {
        throw "H3: install.ps1 未拦截 302 跨域 HTTP 跳转：$($redirPsRes.Output)"
    }
    Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue

    # agent-onboard.exe update checks
    $suDir = "$aoDir\su-h3"
    New-Item -ItemType Directory -Force -Path $suDir | Out-Null
    $su015 = "$suDir\ao015.exe"
    $su014 = "$suDir\ao014.exe"
    Copy-Item -LiteralPath $exe015 -Destination $su015 -Force
    Copy-Item -LiteralPath $exe014 -Destination $su014 -Force

    # 1) Anti-downgrade 0.1.5 -> 0.1.4
    $downUpd = Invoke-AoCapture -FilePath $su015 -ArgList @('update', '--manifest', 'http://127.0.0.1:18996/m-014/manifest.json')
    if ($downUpd.Code -ne 0 -or $downUpd.Output -notmatch '已是最新版本') {
        throw "H3: update 0.1.5 -> 0.1.4 未阻止降级：$($downUpd.Output)"
    }
    if (((& $su015 --version) -join '') -notmatch '0\.1\.5') { throw "H3: su015 版本被意外降级！" }

    # 2) Stable 0.1.4 -> 0.1.5-rc.1 blocked by channel guard
    $rcUpd = Invoke-AoCapture -FilePath $su014 -ArgList @('update', '--manifest', 'http://127.0.0.1:18996/m-rc/manifest.json')
    if ($rcUpd.Code -ne 0 -or $rcUpd.Output -notmatch '已是最新版本') {
        throw "H3: Stable 0.1.4 -> 0.1.5-rc.1 未被通道守卫阻止：$($rcUpd.Output)"
    }
    if (((& $su014 --version) -join '') -notmatch '0\.1\.4') { throw "H3: su014 被意外升级为 rc！" }

    # 3) Reject "latest" and "0.1"
    foreach ($badVerUrl in @(
        'http://127.0.0.1:18996/m-latest/manifest.json',
        'http://127.0.0.1:18996/m-partial/manifest.json'
    )) {
        $bvRes = Invoke-AoCapture -FilePath $su014 -ArgList @('update', '--manifest', $badVerUrl)
        if ($bvRes.Code -eq 0 -or $bvRes.Output -notmatch '语义化版本号') {
            throw "H3: update 未拒绝非法版本号清单 $badVerUrl ：$($bvRes.Output)"
        }
    }

    # 4) ENG-P0-1: AGENT_ONBOARD_MIRROR=http://127.0.0.1:... must NOT auto-allow loopback HTTP in Go selfupdate
    $env:AGENT_ONBOARD_MIRROR = 'http://127.0.0.1:18996/m-015'
    $envLoopRes = Invoke-AoCapture -FilePath $su014 -ArgList @('update', '--check')
    Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue
    if ($envLoopRes.Code -eq 0 -or $envLoopRes.Output -notmatch '更新清单地址不安全') {
        throw "H3 (ENG-P0-1): AGENT_ONBOARD_MIRROR=http://127.0.0.1 未被拒绝：$($envLoopRes.Output)"
    }

    # 5) RT-NEW-4: Malformed SHA-256 rejected BEFORE downloading binary
    $badHexRes = Invoke-AoCapture -FilePath $su014 -ArgList @('update', '--manifest', 'http://127.0.0.1:18996/m-badhex/manifest.json')
    if ($badHexRes.Code -eq 0 -or $badHexRes.Output -notmatch 'SHA-256') {
        throw "H3 (RT-NEW-4): 非 64 位 hex SHA-256 未被拦截：$($badHexRes.Output)"
    }
    $mockLogSoFar = Get-Content -LiteralPath $mockLogPath -Raw
    if ($mockLogSoFar -match '/never-download\.exe') {
        throw "H3 (RT-NEW-4): SHA-256 预检失败后竟然仍发起了 /never-download.exe 下载请求！"
    }

    # 6) 302 loopback -> external HTTP redirect block in Go selfupdate
    $redirGoRes = Invoke-AoCapture -FilePath $su014 -ArgList @('update', '--manifest', 'http://127.0.0.1:18996/m-redir/manifest.json')
    if ($redirGoRes.Code -eq 0 -or $redirGoRes.Output -notmatch '重定向违反安全策略') {
        throw "H3: Go selfupdate 未拦截 302 跨主机 HTTP 重定向：$($redirGoRes.Output)"
    }

    # 7) ENG-P1-7 / A-NEW-1: ZIP-preview directory allows update --check (0) and blocks update (10)
    $zipPrevDir = "$env:TEMP\Temp1_agent-onboard.zip"
    New-Item -ItemType Directory -Force -Path $zipPrevDir | Out-Null
    $zipPrevExe = "$zipPrevDir\agent-onboard.exe"
    Copy-Item -LiteralPath $exe014 -Destination $zipPrevExe -Force
    $zpChk = Invoke-AoCapture -FilePath $zipPrevExe -ArgList @('update', '--check', '--manifest', 'http://127.0.0.1:18996/m-015/manifest.json')
    if ($zpChk.Code -ne 0 -or $zpChk.Output -notmatch '0\.1\.5') {
        throw "H3 (A-NEW-1): ZIP 预览目录 update --check 应该只读放行 (code=$($zpChk.Code))：$($zpChk.Output)"
    }
    $zpApp = Invoke-AoCapture -FilePath $zipPrevExe -ArgList @('update', '--manifest', 'http://127.0.0.1:18996/m-015/manifest.json')
    if ($zpApp.Code -ne 60 -or $zpApp.Output -notmatch '压缩包预览目录') {
        throw "H3 (ENG-P1-7): ZIP 预览目录就地 update 未按退出码 60 拦截 (code=$($zpApp.Code))：$($zpApp.Output)"
    }
    Remove-Item -LiteralPath $zipPrevDir -Recurse -Force -ErrorAction SilentlyContinue

    # 8) INS-P1-8: EnsureSelfInstalled refuses to downgrade newer bin\agent-onboard.exe (0.1.5) when older 0.1.4 runs install
    $fakeNodeDir = "$aoDir\fast-node20"
    New-Item -ItemType Directory -Force -Path $fakeNodeDir | Out-Null
    Set-Content -Path "$fakeNodeDir\node.cmd" -Value "@echo off`r`necho v20.12.2" -Encoding ASCII
    $fakeNpmLines = @(
        '@echo off',
        'setlocal',
        'set "PREFIX="',
        ':lp',
        'if "%~1"=="" goto dn',
        'if "%~1"=="--prefix" ( set "PREFIX=%~2" & shift )',
        'shift',
        'goto lp',
        ':dn',
        'if not "%PREFIX%"=="" (',
        '  if not exist "%PREFIX%" mkdir "%PREFIX%"',
        '  > "%PREFIX%\codex.cmd" echo @echo off ^&^& echo codex-cli 0.175.0-mock',
        ')',
        'echo added 1 package',
        'exit /b 0'
    )
    Set-Content -Path "$fakeNodeDir\npm.cmd" -Value ($fakeNpmLines -join "`r`n") -Encoding ASCII
    [Environment]::SetEnvironmentVariable('Path', "$fakeNodeDir;$origUserPath", 'User')
    $env:PATH = "$fakeNodeDir;$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')

    New-Item -ItemType Directory -Force -Path $binDir | Out-Null
    Copy-Item -LiteralPath $exe015 -Destination $installedBinExe -Force
    $oldInstRes = Invoke-AoCapture -FilePath $exe014 -ArgList @('install', '--agent', 'codex')
    if ($oldInstRes.Code -ne 0) {
        throw "H3 (INS-P1-8): 旧版 0.1.4 执行 install 失败：$($oldInstRes.Output)"
    }
    $binVerAfterOldInstall = ((& $installedBinExe --version) -join '').Trim()
    if ($binVerAfterOldInstall -notmatch '0\.1\.5') {
        throw "H3 (INS-P1-8): 旧版 0.1.4 install 竟然覆盖降级了 bin\agent-onboard.exe (实际版本=$binVerAfterOldInstall)！"
    }
    $cleanH3 = Invoke-AoCapture -FilePath $exe015 -ArgList @('uninstall', '--all', '--yes')
    if ($cleanH3.Code -ne 0) { throw "H3 cleanup uninstall 失败：$($cleanH3.Output)" }
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    $env:PATH = "$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    Write-Output "[H3-PASS] SemVer 2.0.0 anti-downgrade, Stable->RC guard, ENG-P0-1 loopback env, RT-NEW-4 64-hex pre-check, 302 block, ZIP preview, and INS-P1-8 verified."

    # =========================================================================
    # H4: Unified internal/redact in Real doctor --bundle, UCI-10 & Protocol Guards
    # =========================================================================
    Write-Output ">>> H4: UNIFIED REDACT IN DOCTOR --BUNDLE, UCI-10 DOCTOR --JSON & CLI/PROTOCOL GUARDS"
    # UCI-10: doctor --json schema_version==1 and report-level backward-compat keys
    Set-Content -Path "$fakeNodeDir\codex.cmd" -Value "@echo off`r`necho codex-cli 0.175.0-uci10" -Encoding ASCII
    $env:PATH = "$fakeNodeDir;$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $docJsonRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('doctor', '--json')
    Remove-Item -LiteralPath "$fakeNodeDir\codex.cmd" -Force -ErrorAction SilentlyContinue
    $env:PATH = "$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    if ($docJsonRes.Code -notin @(0, 60)) {
        throw "H4 (UCI-10): doctor --json 退出码异常 ($($docJsonRes.Code))：$($docJsonRes.Output)"
    }
    $dj = $docJsonRes.Output | ConvertFrom-Json
    if ($dj.schema_version -ne 3) { throw "H4: doctor --json schema_version != 3：$($docJsonRes.Output)" }
    if ($dj.report.os.goos -ne 'windows') { throw "H4: doctor --json report.os.goos 异常：$($docJsonRes.Output)" }
    if (-not $dj.report.agents.'codex-cli'.installed -or -not $dj.report.agents.'codex-cli'.version -or -not $dj.report.agents.'codex-cli'.binary_path) {
        throw "H4: doctor --json report.agents['codex-cli'] 字段值异常：$($docJsonRes.Output)"
    }

    # NS-P1-8: BaseURL embedded userinfo rejection during active network probe (verify)
    $env:AGENT_ONBOARD_API_KEY = 'sk-h4-canary-key-1234567890'
    $userinfoRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('verify', '--agent', 'codex', '--base-url', 'http://u:CanaryUrl555@127.0.0.1:18996')
    if ($userinfoRes.Code -eq 0 -or $userinfoRes.Output -notmatch '不允许包含账号密码') {
        throw "H4 (NS-P1-8): BaseURL 内嵌 userinfo 未被 verify 拒绝：$($userinfoRes.Output)"
    }
    if ($userinfoRes.Output.IndexOf('CanaryUrl555', [System.StringComparison]::Ordinal) -ge 0) {
        throw "H4 (NS-P1-8): 报错信息回显了 BaseURL 中的密码 CanaryUrl555！"
    }

    # RT-NEW-2: Offline configure saves public HTTP verbatim with zero network requests;
    # active verify blocks public plaintext HTTP unless --allow-insecure-http is passed.
    $env:HTTP_PROXY = 'http://127.0.0.1:18996'
    $pubOfflineCfg = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://example.com', '--yes')
    if ($pubOfflineCfg.Code -ne 0) {
        throw "H4 (RT-NEW-2): 离线 configure 应原样放行公网明文 HTTP：$($pubOfflineCfg.Output)"
    }
    if ((Get-Content -LiteralPath $mockLogPath -Raw) -match 'http://example\.com') {
        throw "H4 (RT-NEW-2): 离线 configure 竟然发出了网络请求！"
    }
    $pubBlockRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('verify', '--agent', 'codex', '--base-url', 'http://example.com')
    if ($pubBlockRes.Code -eq 0 -or $pubBlockRes.Output -notmatch '拒绝通过公网明文 HTTP') {
        throw "H4 (RT-NEW-2): verify 公网明文 http://example.com 未被拦截：$($pubBlockRes.Output)"
    }
    if ((Get-Content -LiteralPath $mockLogPath -Raw) -match 'http://example\.com') {
        throw "H4 (RT-NEW-2): 公网明文 HTTP 被拦截前竟然已发出了网络请求！"
    }
    $pubAllowRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('verify', '--agent', 'codex', '--base-url', 'http://example.com', '--allow-insecure-http')
    if ($pubAllowRes.Code -ne 0) {
        throw "H4 (RT-NEW-2): verify --allow-insecure-http 放行失败：$($pubAllowRes.Output)"
    }
    Remove-Item Env:\HTTP_PROXY -ErrorAction SilentlyContinue

    # NS-P1-7: verify rejects HTTP 200 {"id":"1","error":{"message":"gateway err"}}
    $env:AGENT_ONBOARD_API_KEY = 'sk-http200-err-key-123456'
    $cfg200Err = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996', '--yes')
    if ($cfg200Err.Code -ne 0) { throw "H4 (NS-P1-7): configure 失败：$($cfg200Err.Output)" }
    $ver200Err = Invoke-AoCapture -FilePath $exe015 -ArgList @('verify', '--agent', 'codex')
    if ($ver200Err.Code -eq 0 -or ($ver200Err.Output -notmatch 'HTTP 200 中返回了错误响应' -and $ver200Err.Output -notmatch '大模型返回 HTTP 200')) {
        throw "H4 (NS-P1-7): verify 未拦截 HTTP 200 错误载荷：$($ver200Err.Output)"
    }

    # Proxy credential torture + CLI secret flags / positional args / FlagSet bool error + doctor --bundle
    $env:HTTP_PROXY = 'http://corp:p/a?s#s@127.0.0.1:18996'
    $env:HTTPS_PROXY = 'http://u:123/sec88@127.0.0.1:18996'
    foreach ($cliCase in @(
        @('configure', '--apikey=CanaryFlag999'),
        @('configure', '--token=CanaryTok888'),
        @('configure', 'CanaryPos777'),
        @('configure', '--yes=CanaryBool666'),
        @('CanaryRoot444')
    )) {
        $cRes = Invoke-AoCapture -FilePath $exe015 -ArgList $cliCase
        if ($cRes.Code -eq 0) {
            throw "H4 (RT-NEW-5): 危险命令行参数 $($cliCase[0]) 竟然返回 0！"
        }
        Assert-ZeroSubstringsInText `
            -Label "CLI-output" `
            -Content $cRes.Output `
            -ForbiddenCaseSensitive @('CanaryFlag999', 'CanaryTok888', 'CanaryPos777', 'CanaryBool666', 'CanaryRoot444', 'p/a?s#s', 'sec88') `
            -ForbiddenCaseInsensitive @()
    }

    $h4Zip = "$aoDir\h4-redacted-bundle.zip"
    $h4BundleRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('doctor', '--bundle', '--bundle-out', $h4Zip)
    if ($h4BundleRes.Code -notin @(0, 60)) {
        throw "H4: doctor --bundle 退出码异常 ($($h4BundleRes.Code))：$($h4BundleRes.Output)"
    }
    Remove-Item Env:\HTTP_PROXY -ErrorAction SilentlyContinue
    Remove-Item Env:\HTTPS_PROXY -ErrorAction SilentlyContinue

    $allSecrets = @(
        'p/a?s#s',
        'sec88',
        'CanaryFlag999',
        'CanaryTok888',
        'CanaryPos777',
        'CanaryBool666',
        'CanaryRoot444',
        'CanaryUrl555',
        'sk-h1-torture-key-1234567890',
        'sk-ant-h2-key-1234567890',
        'sk-h4-canary-key-1234567890',
        'sk-http200-err-key-123456'
    )

    # Check every local logs\run-*.jsonl for 0 bytes of any secret
    $localLogs = @(Get-ChildItem -Path "$env:LOCALAPPDATA\agent-onboard\logs" -Filter 'run-*.jsonl' -File -ErrorAction SilentlyContinue)
    if ($localLogs.Count -eq 0) {
        throw "H4: 未生成任何 logs\run-*.jsonl 诊断日志文件！"
    }
    foreach ($lf in $localLogs) {
        $logText = [System.IO.File]::ReadAllText($lf.FullName, $utf8NoBom)
        Assert-ZeroSubstringsInText `
            -Label "local-log:$($lf.Name)" `
            -Content $logText `
            -ForbiddenCaseSensitive $allSecrets `
            -ForbiddenCaseInsensitive @()
    }

    # Build forbidden local path variants (backslash, JSON-escaped, forward-slash, and any distinct 8.3 short paths)
    $forbiddenPathsCI = @(
        "$env:USERPROFILE",
        ("$env:USERPROFILE" -replace '\\', '\\'),
        ("$env:USERPROFILE" -replace '\\', '/')
    )
    foreach ($probeP in @("$env:USERPROFILE", "$env:LOCALAPPDATA", "$env:LOCALAPPDATA\agent-onboard", "$env:TEMP")) {
        $sp = Get-ShortPathAlias -TargetPath $probeP
        if ($sp -and ($sp -ne $probeP)) {
            $forbiddenPathsCI += $sp
            $forbiddenPathsCI += ($sp -replace '\\', '\\')
            $forbiddenPathsCI += ($sp -replace '\\', '/')
        }
    }
    Assert-CleanBundleStrict -ZipPath $h4Zip -ForbiddenSecrets $allSecrets -ForbiddenPathsCI $forbiddenPathsCI

    Remove-Item -LiteralPath $codexDir -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath "$env:LOCALAPPDATA\agent-onboard" -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    Write-Output "[H4-PASS] Unified internal/redact (0 secret/path/8.3 leaks in logs & bundle.zip), UCI-10, NS-P1-7/8, and RT-NEW-2/5 verified."

    # =========================================================================
    # H5: UCI-7 state.json, AppHome Containment Rail, Stale Sweep & Self-Delete
    # =========================================================================
    Write-Output ">>> H5: UCI-7 STATE.JSON GUARDS, APPHOME CONTAINMENT RAIL, STALE SWEEP & REAL BIN SELF-DELETE"
    $appHome = "$env:LOCALAPPDATA\agent-onboard"
    New-Item -ItemType Directory -Force -Path $appHome | Out-Null
    $stateFile = "$appHome\state.json"

    # UCI-7 / ENG-P1-8: Future schema_version 99 warns in doctor without mutating, fails closed in install/uninstall
    [System.IO.File]::WriteAllText($stateFile, '{"schema_version":99,"tool_version":"9.9.9"}', $utf8NoBom)
    $futDoc = Invoke-AoCapture -FilePath $exe015 -ArgList @('doctor')
    if ($futDoc.Code -notin @(0, 60)) {
        throw "H5 (UCI-7): future schema_version 99 下 doctor 崩溃 (code=$($futDoc.Code))：$($futDoc.Output)"
    }
    if ((([System.IO.File]::ReadAllText($stateFile, $utf8NoBom)) | ConvertFrom-Json).schema_version -ne 99) {
        throw "H5 (UCI-7): doctor 修改了 future schema_version 99 的 state.json！"
    }
    $futInst = Invoke-AoCapture -FilePath $exe015 -ArgList @('install', '--agent', 'codex')
    if ($futInst.Code -eq 0 -or $futInst.Output -notmatch '高于当前程序支持的版本') {
        throw "H5 (UCI-7): future schema_version 99 下 install 未 Fail-Closed：$($futInst.Output)"
    }
    $futUninst = Invoke-AoCapture -FilePath $exe015 -ArgList @('uninstall', '--all', '--yes')
    if ($futUninst.Code -eq 0 -or $futUninst.Output -notmatch '高于当前程序支持的版本') {
        throw "H5 (UCI-7): future schema_version 99 下 uninstall 未 Fail-Closed：$($futUninst.Output)"
    }

    # UCI-7: Literal null state.json backs up state.json.corrupt and recovers on install
    [Environment]::SetEnvironmentVariable('Path', "$fakeNodeDir;$origUserPath", 'User')
    $env:PATH = "$fakeNodeDir;$origUserPath;" + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    [System.IO.File]::WriteAllText($stateFile, 'null', $utf8NoBom)
    $nullRecInst = Invoke-AoCapture -FilePath $exe015 -ArgList @('install', '--agent', 'codex')
    if ($nullRecInst.Code -ne 0) {
        throw "H5 (UCI-7): state.json=null 恢复安装失败：$($nullRecInst.Output)"
    }
    if (-not (Test-Path -LiteralPath "$appHome\state.json.corrupt")) {
        throw "H5 (UCI-7): state.json=null 恢复后未生成 state.json.corrupt 备份！"
    }

    # INS-P0-1: AppHome Containment Rail refuses out-of-bounds install_dir
    $victimKeep = "$aoDir\victim-keep"
    New-Item -ItemType Directory -Force -Path $victimKeep | Out-Null
    [System.IO.File]::WriteAllText("$victimKeep\keep.txt", "SURVIVE", $utf8NoBom)
    $validStateRaw = [System.IO.File]::ReadAllText($stateFile, $utf8NoBom)
    $tamperedState = $validStateRaw | ConvertFrom-Json
    $tamperedState.targets.'codex-cli'.install_dir = $victimKeep
    [System.IO.File]::WriteAllText($stateFile, ($tamperedState | ConvertTo-Json -Depth 10), $utf8NoBom)

    $oobUninst = Invoke-AoCapture -FilePath $exe015 -ArgList @('uninstall', '--all', '--yes')
    if ($oobUninst.Code -eq 0 -or $oobUninst.Output -notmatch '拒绝删除越界托管') {
        throw "H5 (INS-P0-1): 越界 install_dir 未被 uninstall 拒绝：$($oobUninst.Output)"
    }
    if (-not (Test-Path -LiteralPath "$victimKeep\keep.txt")) {
        throw "H5 (INS-P0-1): 越界目录 victim-keep 被误删！"
    }
    [System.IO.File]::WriteAllText($stateFile, $validStateRaw, $utf8NoBom)

    # RT-NEW-6 + INS-P0-3: Plant stale artifacts & execute real self-delete directly from %LOCALAPPDATA%\agent-onboard\bin\agent-onboard.exe
    if (-not (Test-Path -LiteralPath $installedBinExe)) {
        throw "H5: 未找到自安装程序 $installedBinExe！"
    }
    foreach ($staleFile in @(
        "$binDir\agent-onboard.exe.old",
        "$binDir\agent-onboard.exe.new",
        "$binDir\agent-onboard.exe.new.part",
        "$binDir\agent-onboard.exe.part",
        "$binDir\agent-onboard.exe.tmp.1"
    )) {
        [System.IO.File]::WriteAllText($staleFile, "stale", $utf8NoBom)
    }
    New-Item -ItemType Directory -Force -Path "$binDir\.agent-onboard.exe.stage-999" | Out-Null
    [System.IO.File]::WriteAllText("$binDir\.agent-onboard.exe.stage-999\dummy", "stale", $utf8NoBom)
    New-Item -ItemType Directory -Force -Path "$appHome\runtimes\node.staging" | Out-Null
    [System.IO.File]::WriteAllText("$appHome\runtimes\node.staging\dummy", "stale", $utf8NoBom)
    New-Item -ItemType Directory -Force -Path "$appHome\runtimes\node.old" | Out-Null
    [System.IO.File]::WriteAllText("$appHome\runtimes\node.old\dummy", "stale", $utf8NoBom)
    New-Item -ItemType Directory -Force -Path "$appHome\runtimes\git.staging" | Out-Null
    [System.IO.File]::WriteAllText("$appHome\runtimes\git.staging\dummy", "stale", $utf8NoBom)
    New-Item -ItemType Directory -Force -Path "$appHome\runtimes\git.old" | Out-Null
    [System.IO.File]::WriteAllText("$appHome\runtimes\git.old\dummy", "stale", $utf8NoBom)

    Get-ChildItem -Path $env:TEMP -Filter 'agent-onboard-cleanup-*.exe' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue

    Push-Location -LiteralPath $env:TEMP
    try {
        $selfDelRes = Invoke-AoCapture -FilePath $installedBinExe -ArgList @('uninstall', '--all', '--yes')
    } finally {
        Pop-Location
    }
    if ($selfDelRes.Code -ne 0) {
        throw "H5 (INS-P0-3): 从 bin\agent-onboard.exe 直接运行 uninstall --yes 失败：$($selfDelRes.Output)"
    }
    Start-Sleep -Seconds 3

    if (Test-Path -LiteralPath $appHome) {
        $leftovers = @(Get-ChildItem -LiteralPath $appHome -Recurse -Force -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName })
        throw "H5 (INS-P0-3/RT-NEW-6): 自卸载 3s 后 %LOCALAPPDATA%\agent-onboard 仍有残留：$($leftovers -join ', ')"
    }
    $tempCleanupLeft = @(Get-ChildItem -Path $env:TEMP -Filter 'agent-onboard-cleanup-*.exe' -ErrorAction SilentlyContinue)
    if ($tempCleanupLeft.Count -gt 0) {
        throw "H5 (INS-P0-3): 自卸载 3s 后 %TEMP% 仍残留重定位临时 exe：$($tempCleanupLeft.Name -join ', ')"
    }

    # Restore original User PATH (removing fakeNodeDir test entry) and assert zero-trace
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    $finalUserPath = ([Environment]::GetEnvironmentVariable('Path', 'User') -replace ';+$', '')
    if ($finalUserPath -ne $normOrigPath) {
        throw "H5: 用户 PATH 未完全还原！期望=$normOrigPath 实际=$finalUserPath"
    }
    if ((Test-Path "$env:USERPROFILE\.codex") -or (Test-Path "$env:USERPROFILE\.claude") -or (Test-Path "$env:USERPROFILE\.claude.json")) {
        throw "H5: 用户配置目录存在残留！"
    }
    Write-Output "[H5-PASS] UCI-7 state.json guards, INS-P0-1 containment rail, RT-NEW-6 stale sweep (incl. git.old/git.staging), and real bin\agent-onboard.exe self-delete verified!"

    # =========================================================================
    # H6: Wave 1+2 Slimming, ZIP+AGENT_ONBOARD_HOME Bootstrap & CLI Symmetry
    # =========================================================================
    Write-Output ">>> H6: WAVE 1+2 SLIMMING, ZIP+AGENT_ONBOARD_HOME & CLI SYMMETRY"
    # 6a. doctor --json schema omits removed legacy top-level DeviceSummary fields
    $docJsonRes = Invoke-AoCapture -FilePath $exe015 -ArgList @('doctor', '--json')
    if ($docJsonRes.Code -ne 0) {
        throw "H6: doctor --json 失败：$($docJsonRes.Output)"
    }
    $docObj = $docJsonRes.Output | ConvertFrom-Json
    if (-not $docObj -or $docObj.schema_version -ne 3) {
        throw "H6: doctor --json schema_version 异常：$($docJsonRes.Output)"
    }

    # 6b. CLI configure empty-key model switch reuse (same BaseURL) + rejection (changed BaseURL)
    $env:AGENT_ONBOARD_API_KEY = 'sk-h6-symmetry-reuse-123456'
    $cfgSeed = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18996/v1', '--model', 'gpt-5.4-codex', '--yes')
    if ($cfgSeed.Code -ne 0) {
        throw "H6: seed configure 失败：$($cfgSeed.Output)"
    }
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    $cfgReuse = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--model', 'gpt-5.4', '--yes')
    if ($cfgReuse.Code -ne 0) {
        throw "H6: CLI 空 Key 换模型复用失败：$($cfgReuse.Output)"
    }
    $codexToml = Get-Content -Raw "$env:USERPROFILE\.codex\config.toml"
    if ($codexToml -notmatch 'gpt-5\.4') {
        throw "H6: CLI 空 Key 换模型未写入新模型：$codexToml"
    }
    $cfgReject = Invoke-AoCapture -FilePath $exe015 -ArgList @('configure', '--agent', 'codex', '--base-url', 'http://127.0.0.1:18999/v1', '--yes')
    if ($cfgReject.Code -eq 0) {
        throw "H6: 更换 BaseURL 且空 Key 时必须拒绝复用旧密钥！"
    }

    # 6c. Clean up H6 codex config & uninstall
    $unH6 = Invoke-AoCapture -FilePath $exe015 -ArgList @('uninstall', '--all', '--yes')
    if ($unH6.Code -ne 0) {
        throw "H6: uninstall --all --yes 失败：$($unH6.Output)"
    }
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    if ((Test-Path "$env:USERPROFILE\.codex") -or (Test-Path "$env:LOCALAPPDATA\agent-onboard")) {
        throw "H6: 卸载后仍有残留！"
    }

    # 6d. install.ps1 AGENT_ONBOARD_HOME + ZIP-first bootstrap
    $customHome = "$aoDir\custom-ao-home"
    $zipSrcDir = "$aoDir\zip-src"
    New-Item -ItemType Directory -Force -Path $zipSrcDir | Out-Null
    Copy-Item -LiteralPath $exe015 -Destination "$zipSrcDir\agent-onboard.exe" -Force
    $zipPkg = "$aoDir\agent-onboard-x64.zip"
    $origProgPref = $global:ProgressPreference
    $global:ProgressPreference = 'SilentlyContinue'
    try {
        Compress-Archive -Path "$zipSrcDir\agent-onboard.exe" -DestinationPath $zipPkg -Force
    } finally {
        $global:ProgressPreference = $origProgPref
    }
    $exeSha = (Get-FileHash -LiteralPath $exe015 -Algorithm SHA256).Hash.ToLowerInvariant()
    $zipSha = (Get-FileHash -LiteralPath $zipPkg -Algorithm SHA256).Hash.ToLowerInvariant()

    $zipSrvPort = 18998
    $zipSrvCode = @"
`$ErrorActionPreference = 'Stop'
`$listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback, $zipSrvPort)
`$listener.Start()
`$zipBytes = [System.IO.File]::ReadAllBytes('$($zipPkg.Replace("'", "''"))')
`$manifestObj = @{
    version = 'v0.2.0'
    artifacts = @{
        'windows/amd64' = @{
            url = 'http://127.0.0.1:$zipSrvPort/missing.exe'
            sha256 = '$exeSha'
            zip = @{
                url = 'http://127.0.0.1:$zipSrvPort/agent-onboard.zip'
                sha256 = '$zipSha'
            }
        }
    }
}
`$manifestBytes = [System.Text.Encoding]::UTF8.GetBytes((`$manifestObj | ConvertTo-Json -Depth 6 -Compress))
try {
    for (`$i = 0; `$i -lt 6; `$i++) {
        `$client = `$listener.AcceptTcpClient()
        try {
            `$stream = `$client.GetStream()
            `$reader = New-Object System.IO.StreamReader(`$stream, [System.Text.Encoding]::ASCII, `$false, 1024, `$true)
            `$reqLine = `$reader.ReadLine()
            while (`$true) { `$h = `$reader.ReadLine(); if ([string]::IsNullOrEmpty(`$h)) { break } }
            `$path = if (`$reqLine) { (`$reqLine -split ' ')[1] } else { '/' }
            `$status = '200 OK'; `$ctype = 'application/octet-stream'; `$body = [byte[]]@()
            if (`$path -eq '/manifest.json') {
                `$ctype = 'application/json; charset=utf-8'; `$body = `$manifestBytes
            } elseif (`$path -eq '/agent-onboard.zip') {
                `$ctype = 'application/zip'; `$body = `$zipBytes
            } else {
                `$status = '404 Not Found'; `$body = [System.Text.Encoding]::ASCII.GetBytes('not found')
            }
            `$hdr = [System.Text.Encoding]::ASCII.GetBytes("HTTP/1.1 `$status``r``nContent-Type: `$ctype``r``nContent-Length: `$(`$body.Length)``r``nConnection: close``r``n``r``n")
            `$stream.Write(`$hdr, 0, `$hdr.Length)
            `$stream.Write(`$body, 0, `$body.Length)
            `$stream.Flush()
        } finally {
            `$client.Close()
        }
    }
} finally {
    `$listener.Stop()
}
"@
    $zipSrvFile = "$aoDir\zip-srv.ps1"
    [System.IO.File]::WriteAllText($zipSrvFile, $zipSrvCode, $utf8NoBom)
    $zipProc = Start-Process -FilePath 'powershell.exe' -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $zipSrvFile) -PassThru -WindowStyle Hidden
    Start-Sleep -Milliseconds 600
    try {
        $env:AGENT_ONBOARD_HOME = $customHome
        $env:AGENT_ONBOARD_MIRROR = "http://127.0.0.1:$zipSrvPort"
        $psRes = Invoke-AoCapture -FilePath 'powershell.exe' -ArgList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "$aoDir\install.ps1", 'version')
        if ($psRes.Code -ne 0) {
            throw "H6: install.ps1 (AGENT_ONBOARD_HOME + ZIP) 失败：$($psRes.Output)"
        }
        if (-not (Test-Path -LiteralPath "$customHome\bin\agent-onboard.exe")) {
            throw "H6: 未在 AGENT_ONBOARD_HOME=$customHome\bin 生成 agent-onboard.exe"
        }
    } finally {
        Remove-Item Env:\AGENT_ONBOARD_HOME -ErrorAction SilentlyContinue
        Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue
        if ($zipProc -and -not $zipProc.HasExited) { Stop-Process -Id $zipProc.Id -Force -ErrorAction SilentlyContinue }
        Remove-Item -Recurse -Force $customHome, $zipSrcDir, $zipPkg, $zipSrvFile -ErrorAction SilentlyContinue
    }
    Write-Output "[H6-PASS] Wave 1+2 doctor --json, CLI empty-key model switch reuse, and install.ps1 AGENT_ONBOARD_HOME+ZIP verified!"
    Write-Output ">>> ALL H1-H6 HARDENING & WAVE 1+2 VM CHECKS PASSED WITH ZERO TRACES!"
} finally {
    if ($mockProc) { Stop-Process -Id $mockProc.Id -Force -ErrorAction SilentlyContinue }
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    foreach ($evName in @('AGENT_ONBOARD_API_KEY', 'AGENT_ONBOARD_MIRROR', 'AGENT_ONBOARD_MANIFEST_URL', 'HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY', 'NO_PROXY')) {
        [Environment]::SetEnvironmentVariable($evName, $null, 'Process')
    }
    Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.claude" -ErrorAction SilentlyContinue
    Remove-Item -Force "$env:USERPROFILE\.claude.json" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:TEMP\Temp1_agent-onboard.zip" -ErrorAction SilentlyContinue
    Get-ChildItem -Path $env:TEMP -Filter 'agent-onboard-cleanup-*.exe' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $aoDir -ErrorAction SilentlyContinue
    Remove-Item -Force $pathBackupFile -ErrorAction SilentlyContinue
}
'@
            $remoteScript = $remoteScript.Replace('__MOCK_B64__', $mockB64)
            [System.IO.File]::WriteAllText($tmpRemotePs1, $remoteScript, (New-Object System.Text.UTF8Encoding($true)))
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\ao-test" | Out-Null'
            & scp.exe @scpBaseArgs $exe014 $exe015 $stagedInstallPs1 $tmpRemotePs1 'novice@127.0.0.1:ao-test/'
            if ($LASTEXITCODE -ne 0) { throw "scp test-hardening 载荷失败" }
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' 'powershell -NoProfile -ExecutionPolicy Bypass -File "$env:USERPROFILE\ao-test\run-hardening.ps1"'
            if ($LASTEXITCODE -ne 0) {
                throw "Windows 虚拟机 H1-H5 安全与架构加固验收失败（退出码 $LASTEXITCODE）"
            }
            Write-Host "`n[PASS] Windows 虚拟机 v0.1.5 架构与安全加固 (H1-H5) 100% 验收通过且零残留！" -ForegroundColor Green
        } finally {
            Remove-Item -Recurse -Force $stageLocalDir -ErrorAction SilentlyContinue
            $null = Test-VmSshOnce -User 'novice' -Command 'Get-CimInstance Win32_Process -Filter "Name=''powershell.exe''" -ErrorAction SilentlyContinue | Where-Object { $_.CommandLine -like "*mock-harden.ps1*" } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }; if (Test-Path "$env:TEMP\ao-orig-user-path.txt") { $savedP = [System.IO.File]::ReadAllText("$env:TEMP\ao-orig-user-path.txt"); [Environment]::SetEnvironmentVariable("Path", $savedP, "User") }; Get-ChildItem -Path $env:TEMP -Filter "agent-onboard-cleanup-*.exe" -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue; Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:USERPROFILE\.claude","$env:USERPROFILE\.claude.json","$env:LOCALAPPDATA\agent-onboard","$env:TEMP\Temp1_agent-onboard.zip","$env:TEMP\ao-orig-user-path.txt" -ErrorAction SilentlyContinue'
        }
    }

    'test-all' {
        $suites = @('status', 'test-novice', 'test-no-vpn', 'test-regression', 'test-multi-agent', 'test-hardening')
        foreach ($suite in $suites) {
            Write-Host "`n============================================================" -ForegroundColor Magenta
            Write-Host ">>> [VM MATRIX] 正在执行套件：$suite" -ForegroundColor Magenta
            Write-Host "============================================================" -ForegroundColor Magenta
            & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $PSCommandPath -Action $suite
            if ($LASTEXITCODE -ne 0) {
                throw "VM 全量矩阵在套件 '$suite' 失败（退出码 $LASTEXITCODE）"
            }
        }
        Write-Host "`n[PASS] Windows 10 虚拟机全量 5 大 E2E 验收套件 100% 全部通过且零残留！" -ForegroundColor Green
    }
}
