param(
    [ValidateSet('status', 'snapshot', 'restore', 'test-novice', 'test-no-vpn', 'test-regression', 'test-multi-agent')]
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
        wsl -e cp --sparse=always "$srcWsl" "$dstWsl"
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
        wsl -e cp --sparse=always "$srcWsl" "$dstWsl"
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
    & $exe configure --base-url http://127.0.0.1:18999 --yes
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
    & $exe uninstall --yes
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
    if (Test-Path "$env:USERPROFILE\.codex") {
        throw "卸载后新建的 %USERPROFILE%\.codex 未彻底移除！"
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
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\bin\agent-onboard.exe.part") { throw "SHA-256 失败后不应残留 .part 临时文件！" }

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
    if ($mergedToml -notmatch '我的原始中文注释' -or $mergedToml -notmatch 'theme = "solarized"') {
        throw "合并后丢失了原中文注释或自定义 section：$mergedToml"
    }
    if ($mergedAuth -notmatch '"keep_me"' -or $mergedAuth -notmatch 'sk-reg-test-key-1234567890') {
        throw "auth.json 合并异常：$mergedAuth"
    }
    $verifyOut = (& $selfExe verify) -join "`n"
    if ($LASTEXITCODE -ne 0 -or $verifyOut -notmatch '回归通过') { throw "verify 失败：$verifyOut" }

    # Tamper managed key in config.toml -> restore without --force must refuse, with --force must restore exact original bytes
    $tamperedToml = $mergedToml -replace 'model = "gpt-5\.4-codex"', 'model = "tampered-by-user"'
    if ($tamperedToml -eq $mergedToml) { throw "未能定位受管 model 字段进行篡改测试：$mergedToml" }
    [System.IO.File]::WriteAllText("$codexDir\config.toml", $tamperedToml, (New-Object System.Text.UTF8Encoding($false)))
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $tamperOut = (& $selfExe configure --restore --yes 2>&1) -join "`n"
    $tamperCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($tamperCode -eq 0) { throw "防篡改校验未拦截手改受管键后的 restore！" }

    & $selfExe configure --restore --yes --force
    if ($LASTEXITCODE -ne 0) { throw "configure --restore --yes --force 失败" }
    $restoredToml = [System.IO.File]::ReadAllText("$codexDir\config.toml", (New-Object System.Text.UTF8Encoding($false)))
    $restoredAuth = [System.IO.File]::ReadAllText("$codexDir\auth.json", (New-Object System.Text.UTF8Encoding($false)))
    if ($restoredToml -ne $origToml) { throw "强制还原后 config.toml 与原文件不一致！" }
    if ($restoredAuth -ne $origAuth) { throw "强制还原后 auth.json 与原文件不一致！" }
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
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\node") { throw "复用 Node 20 时不应下载托管 node 目录！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\npm-global\codex.ps1") { throw "codex.ps1 shim 未被清理！" }

    & $selfExe uninstall --yes
    if ($LASTEXITCODE -ne 0) { throw "Node 20 场景 uninstall 失败" }
    if (-not (Test-Path "$node20Dir\node.cmd")) { throw "卸载误删了用户原有的 Node 20 目录！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\npm-global") { throw "卸载未清理托管 npm-global 目录！" }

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
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\node\npm.ps1") { throw "托管 Node 的 npm.ps1 shim 未被清理！" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\npm-global\codex.ps1") { throw "托管 Codex 的 codex.ps1 shim 未被清理！" }
    $resolvedCodexVer = (& codex --version) -join "`n"
    Write-Output "ResolvedCodexAfterShadow=$resolvedCodexVer"
    if ($LASTEXITCODE -ne 0) { throw "接管后 codex --version 失败" }

    & $selfExe uninstall --yes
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
    if ($docObj.report.agents.codex.agent_id -ne 'codex' -or $docObj.report.agents.claude.agent_id -ne 'claude') {
        throw "doctor --json 缺少 codex/claude 节点：$docJsonRaw"
    }

    $cleanZip = "$aoDir\clean-bundle.zip"
    $bundleOut = (& $exe doctor --bundle --bundle-out $cleanZip) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "clean doctor --bundle 失败：$bundleOut" }
    Assert-CleanBundle -ZipPath $cleanZip -ForbiddenSubstrings @('sk-codex-multi', 'sk-ant-multi')

    Write-Output ">>> STEP 2: INSTALL & CONFIGURE CODEX CLI (PORTABLE NODE + UNELEVATED SANDBOX)"
    $codexInstOut = (& $exe install --agent codex) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "install --agent codex 失败：$codexInstOut" }
    $managedNodeExe = "$env:LOCALAPPDATA\agent-onboard\node\node.exe"
    $managedCodexDir = "$env:LOCALAPPDATA\agent-onboard\npm-global"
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
    & $exe configure --agent codex --base-url 'http://127.0.0.1:18997' --yes
    if ($LASTEXITCODE -ne 0) { throw "configure --agent codex 失败" }

    $codexTomlPath = "$env:USERPROFILE\.codex\config.toml"
    $codexAuthPath = "$env:USERPROFILE\.codex\auth.json"
    $codexToml = [System.IO.File]::ReadAllText($codexTomlPath, $utf8NoBom)
    $winHeaderCount = ([regex]::Matches($codexToml, '(?m)^\[windows\]\s*$')).Count
    if ($winHeaderCount -ne 1) { throw "config.toml [windows] 表头数量异常（期望 1，实际 $winHeaderCount）：$codexToml" }
    if ($codexToml -notmatch '(?m)^sandbox\s*=\s*"unelevated"\s*$') {
        throw "config.toml 缺少 sandbox = `"unelevated`"：$codexToml"
    }
    Assert-PrivateAcl -FilePath $codexAuthPath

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

    $managedClaudeDir = "$env:LOCALAPPDATA\agent-onboard\agents\claude\npm"
    if (-not (Test-Path "$managedClaudeDir\claude.cmd")) { throw "未在隔离目录找到 claude.cmd：$managedClaudeDir" }
    if (Test-Path "$managedClaudeDir\claude.ps1") { throw "claude.ps1 shim 未被清理！" }

    $env:PATH = [Environment]::GetEnvironmentVariable('Path', 'User') + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $claudeVer = (& claude --version) -join "`n"
    if ($LASTEXITCODE -ne 0) { throw "claude --version 失败：$claudeVer" }
    Write-Output "ClaudeVersion=$claudeVer"

    $env:AGENT_ONBOARD_API_KEY = $claudeKey
    # Pass trailing /v1 intentionally to verify NormalizeAnthropicBaseURL strips /v1
    & $exe configure --agent claude --base-url 'http://127.0.0.1:18997/v1' --yes
    if ($LASTEXITCODE -ne 0) { throw "configure --agent claude 失败" }

    $claudeSettingsPath = "$env:USERPROFILE\.claude\settings.json"
    $claudeStatePath = "$env:USERPROFILE\.claude.json"
    $claudeSettings = ([System.IO.File]::ReadAllText($claudeSettingsPath, $utf8NoBom)) | ConvertFrom-Json
    if ($claudeSettings.env.ANTHROPIC_BASE_URL -ne 'http://127.0.0.1:18997') {
        throw "Claude ANTHROPIC_BASE_URL 未剥离 /v1：$($claudeSettings.env.ANTHROPIC_BASE_URL)"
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
    Assert-PrivateAcl -FilePath $claudeSettingsPath
    Assert-PrivateAcl -FilePath $claudeStatePath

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
    if ($spyText -match 'GET /v1/models anthVer=2023-06-01') { throw "Claude 不应再访问 /v1/models：$spyText" }
    if ($spyText -notmatch 'POST /v1/messages anthVer=2023-06-01') { throw "Spy 未记录 Claude /v1/messages 验活：$spyText" }
    Write-Output "[OK] Claude Code install (shared Node) + configure + ACL + verify + redacted bundle passed."

    Write-Output ">>> STEP 4: CLI SELF-EDIT TOLERANCE & CROSS-AGENT TWO-PHASE UNINSTALL FAIL-CLOSED"
    # Simulate real CLI self-edits
    [System.IO.File]::AppendAllText($codexTomlPath, "`n[projects.`"C:\\test`"]`ntrust_level = `"trusted`"`n", $utf8NoBom)
    $claudeStateHash = ([System.IO.File]::ReadAllText($claudeStatePath, $utf8NoBom)) | ConvertFrom-Json
    $claudeStateHash | Add-Member -NotePropertyName 'numStartups' -NotePropertyValue 1 -Force
    [System.IO.File]::WriteAllText($claudeStatePath, ($claudeStateHash | ConvertTo-Json -Depth 10), $utf8NoBom)

    # Intentionally tamper Claude managed key env.ANTHROPIC_MODEL
    $tamperedSettings = ([System.IO.File]::ReadAllText($claudeSettingsPath, $utf8NoBom)) | ConvertFrom-Json
    $tamperedSettings.env.ANTHROPIC_MODEL = 'tampered-claude-model'
    [System.IO.File]::WriteAllText($claudeSettingsPath, ($tamperedSettings | ConvertTo-Json -Depth 10), $utf8NoBom)

    # Snapshot Codex config & backup before attempting uninstall --all --yes
    $codexTomlHashBefore = (Get-FileHash -Path $codexTomlPath -Algorithm SHA256).Hash
    $codexAuthHashBefore = (Get-FileHash -Path $codexAuthPath -Algorithm SHA256).Hash
    $codexBackupDir = "$env:USERPROFILE\.codex\backup-agent-onboard"
    if (-not (Test-Path $codexBackupDir)) { throw "Codex 备份目录不存在：$codexBackupDir" }

    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $failAllOut = (& $exe uninstall --all --yes 2>&1) -join "`n"
    $failAllCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($failAllCode -eq 0) { throw "Claude 被篡改时 uninstall --all --yes 必须报错中止！" }
    if ((Get-FileHash -Path $codexTomlPath -Algorithm SHA256).Hash -ne $codexTomlHashBefore) {
        throw "两阶段 Fail-Closed 失败：Codex config.toml 被误改！"
    }
    if ((Get-FileHash -Path $codexAuthPath -Algorithm SHA256).Hash -ne $codexAuthHashBefore) {
        throw "两阶段 Fail-Closed 失败：Codex auth.json 被误改！"
    }
    if (-not (Test-Path $codexBackupDir)) {
        throw "两阶段 Fail-Closed 失败：Codex backup-agent-onboard 被误删！"
    }
    if (-not (Test-Path $managedNodeExe) -or -not (Test-Path "$managedClaudeDir\claude.cmd")) {
        throw "两阶段 Fail-Closed 失败：共享 Node 或 Claude 安装目录被部分删除！"
    }
    Write-Output "[OK] Cross-agent two-phase uninstall Fail-Closed preserved Codex & backup intact."

    # Revert Claude tamper -> now test ambiguous uninstall --yes without --agent/--all
    $restoredSettings = ([System.IO.File]::ReadAllText($claudeSettingsPath, $utf8NoBom)) | ConvertFrom-Json
    $restoredSettings.env.ANTHROPIC_MODEL = 'claude-sonnet-4-5'
    [System.IO.File]::WriteAllText($claudeSettingsPath, ($restoredSettings | ConvertTo-Json -Depth 10), $utf8NoBom)

    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $ambigOut = (& $exe uninstall --yes 2>&1) -join "`n"
    $ambigCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($ambigCode -eq 0) { throw "双 Agent 托管时 uninstall --yes（无 --agent/--all）必须 Fail-Closed 拒绝！" }
    Write-Output "[OK] Ambiguous uninstall --yes refused Fail-Closed as expected."

    Write-Output ">>> STEP 5: SINGLE-AGENT UNINSTALL (CLAUDE) PRESERVES SHARED NODE & CODEX"
    & $exe uninstall --agent claude --yes
    if ($LASTEXITCODE -ne 0) { throw "uninstall --agent claude --yes 失败" }
    if (Test-Path "$env:LOCALAPPDATA\agent-onboard\agents\claude") {
        throw "卸载 Claude 后 agents\claude 目录仍存在！"
    }
    if (-not (Test-Path $claudeStatePath)) {
        throw "卸载 Claude 后含 CLI 自改写 numStartups 的 ~/.claude.json 被误删！"
    }
    $claudeStateAfter = ([System.IO.File]::ReadAllText($claudeStatePath, $utf8NoBom)) | ConvertFrom-Json
    if ($claudeStateAfter.numStartups -ne 1) {
        throw "~/.claude.json 未保留 numStartups=1！"
    }
    if ($claudeStateAfter.PSObject.Properties.Name -contains 'hasCompletedOnboarding') {
        throw "~/.claude.json 未撤回 hasCompletedOnboarding！"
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
    Write-Output "[OK] Single-agent uninstall kept shared Node & Codex healthy; .claude.json preserved numStartups & reverted onboarding."

    Write-Output ">>> STEP 6: UNINSTALL REMAINING CODEX -> PRESERVE CLI SELF-EDIT + ZERO RUNTIME/PATH TRACES"
    # Stop spy node process first so Windows releases the lock on managed node.exe before full teardown
    if ($spyProc) {
        Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue
        $spyProc = $null
        Start-Sleep -Milliseconds 500
    }
    & $exe uninstall --agent codex --yes
    if ($LASTEXITCODE -ne 0) { throw "uninstall --agent codex --yes 失败" }

    if (-not (Test-Path $codexTomlPath)) {
        throw "含 [projects.`"C:\\test`"] 自改写的 config.toml 不应被整文件删除！"
    }
    $codexTomlAfter = [System.IO.File]::ReadAllText($codexTomlPath, $utf8NoBom)
    if ($codexTomlAfter -notmatch 'trust_level = "trusted"') {
        throw "单卸 Codex 丢失了 CLI 自改写 [projects.`"C:\\test`"]：$codexTomlAfter"
    }
    if ($codexTomlAfter -match 'model_provider = "custom"' -or $codexTomlAfter -match 'sandbox = "unelevated"') {
        throw "单卸 Codex 未撤回受管配置项：$codexTomlAfter"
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
    if (-not (Test-Path $claudeStatePath)) {
        throw "卸载全部 Agent 后含用户 numStartups 自改写的 ~/.claude.json 被误删！"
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
}
