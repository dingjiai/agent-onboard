param(
    [ValidateSet('status', 'snapshot', 'restore', 'test-novice', 'test-no-vpn')]
    [string]$Action = 'status',
    [string]$SnapshotName = 'clean-base'
)

$ErrorActionPreference = 'Stop'

$repoRoot = Split-Path -Parent $PSScriptRoot
$vmDir = Join-Path $repoRoot '.vm'
$composeFile = Join-Path $vmDir 'docker-compose.yml'
$storageDir = Join-Path $vmDir 'storage'
$snapshotsDir = Join-Path $vmDir 'snapshots'
$sshKey = Join-Path $vmDir 'ssh\id_ed25519'
$sshBaseArgs = @(
    '-i', $sshKey,
    '-p', '2222',
    '-o', 'StrictHostKeyChecking=no',
    '-o', 'UserKnownHostsFile=/dev/null',
    '-o', 'ConnectTimeout=5',
    '-o', 'BatchMode=yes'
)
$scpBaseArgs = @(
    '-i', $sshKey,
    '-P', '2222',
    '-o', 'StrictHostKeyChecking=no',
    '-o', 'UserKnownHostsFile=/dev/null',
    '-o', 'ConnectTimeout=5',
    '-o', 'BatchMode=yes'
)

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
        $targetDisk = Join-Path $storageDir $snapDisk.Name
        $srcWsl = Convert-ToWslPath $snapDisk.FullName
        $dstWsl = Convert-ToWslPath $targetDisk
        wsl -e cp --sparse=always "$srcWsl" "$dstWsl"
        if ($LASTEXITCODE -ne 0) { Copy-Item -Path $snapDisk.FullName -Destination $targetDisk -Force }
        docker start agent-onboard-win10 | Out-Null
        if (-not (Wait-VmSsh -User 'novice' -TimeoutSec 180)) {
            throw "恢复快照后等待 novice SSH 就绪超时。"
        }
        Write-Host "[OK] 已恢复干净快照 '$SnapshotName' 且 SSH 就绪。" -ForegroundColor Green
    }

    'test-novice' {
        Write-Host "=== 1. 构建最新 Windows amd64 二进制 ===" -ForegroundColor Cyan
        $exePath = Join-Path $repoRoot 'agent-onboard.exe'
        $env:CGO_ENABLED = '0'
        $env:GOOS = 'windows'
        $env:GOARCH = 'amd64'
        go build -ldflags "-s -w -X main.version=0.1.0-vmtest" -o $exePath ./cmd/agent-onboard
        if ($LASTEXITCODE -ne 0) { throw "go build 失败" }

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
Write-Output "OrigUserPath=$origUserPath"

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
try {
    $env:AGENT_ONBOARD_API_KEY = 'sk-win-vm-test-key-1234567890'
    & $exe configure --base-url http://127.0.0.1:18999 --auth-mode=auth_json --yes
    if ($LASTEXITCODE -ne 0) { throw "configure auth_json 失败" }
    Write-Output ">>> REAL WINDOWS CODEX EXEC (auth_json)"
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $codexOutA = ("" | codex exec --skip-git-repo-check -C $testWork "hi" 2>&1) -join "`n"
    $ErrorActionPreference = $prevEap
    Write-Output $codexOutA
    if ($codexOutA -notmatch 'WIN_VM_OK') { throw "Windows codex exec (auth_json) 未返回预期内容" }
    & $exe verify
    if ($LASTEXITCODE -ne 0) { throw "verify auth_json 失败" }

    & $exe configure --restore --yes
    & $exe configure --base-url http://127.0.0.1:18999 --auth-mode=bearer_token --yes
    if ($LASTEXITCODE -ne 0) { throw "configure bearer_token 失败" }
    Write-Output ">>> REAL WINDOWS CODEX EXEC (bearer_token)"
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $codexOutB = ("" | codex exec --skip-git-repo-check -C $testWork "hi" 2>&1) -join "`n"
    $ErrorActionPreference = $prevEap
    Write-Output $codexOutB
    if ($codexOutB -notmatch 'WIN_VM_OK') { throw "Windows codex exec (bearer_token) 未返回预期内容" }
    & $exe verify
    if ($LASTEXITCODE -ne 0) { throw "verify bearer_token 失败" }

    Write-Output ">>> SPY LOG"
    Get-Content $spyLog
} finally {
    Stop-Process -Id $spyProc.Id -Force -ErrorAction SilentlyContinue
}

Write-Output ">>> STEP 5: CLEAN UNINSTALL & ZERO-TRACE CLEANUP"
& $exe uninstall --yes
if ($LASTEXITCODE -ne 0) { throw "uninstall 失败" }
$finalUserPath = ([Environment]::GetEnvironmentVariable('Path', 'User') -replace ';+$', '')
$normOrigPath = ($origUserPath -replace ';+$', '')
Write-Output "FinalUserPath=$finalUserPath"
if ($finalUserPath -ne $normOrigPath) {
    throw "卸载后用户 PATH 未完全还原！期望=$normOrigPath 实际=$finalUserPath"
}
if (Test-Path "$env:LOCALAPPDATA\agent-onboard\node") {
    throw "卸载后托管 Node 目录仍存在！"
}
if (Test-Path "$env:LOCALAPPDATA\agent-onboard\npm-global") {
    throw "卸载后托管 npm-global 目录仍存在！"
}
Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test" -ErrorAction SilentlyContinue
Write-Output ">>> ALL WINDOWS VM E2E CHECKS PASSED & ZERO TRACES LEFT!"
'@
        $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($remoteScript))
        try {
            & ssh.exe @sshBaseArgs 'novice@127.0.0.1' "powershell -NoProfile -EncodedCommand $encoded"
            if ($LASTEXITCODE -ne 0) {
                throw "Windows 虚拟机 E2E 测试失败（退出码 $LASTEXITCODE）"
            }
            Write-Host "`n[PASS] Windows 虚拟机非管理员全链路验收全部通过且零残留！" -ForegroundColor Green
        } finally {
            $null = Test-VmSshOnce -User 'novice' -Command 'Get-Process node -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue; if (Test-Path "$env:USERPROFILE\ao-test\agent-onboard.exe") { $env:AGENT_ONBOARD_NO_PAUSE="1"; & "$env:USERPROFILE\ao-test\agent-onboard.exe" uninstall --yes --force 2>$null }; Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue'
        }
    }

    'test-no-vpn' {
        Write-Host "=== 注入断外网规则（封锁 github.com / nodejs.org / registry.npmjs.org / api.openai.com）===" -ForegroundColor Cyan
        $blockCmd = @'
$ErrorActionPreference = 'Stop'
$hosts = @('github.com','nodejs.org','registry.npmjs.org','api.openai.com')
$ips = @()
foreach ($h in $hosts) {
    try {
        $resolved = Resolve-DnsName -Name $h -Type A -ErrorAction SilentlyContinue | Where-Object IPAddress | Select-Object -ExpandProperty IPAddress
        $ips += $resolved
    } catch {}
}
$ips = $ips | Sort-Object -Unique
if ($ips.Count -gt 0) {
    New-NetFirewallRule -DisplayName 'agent-onboard-test-block-overseas' -Direction Outbound -Action Block -RemoteAddress $ips -Profile Any | Out-Null
    Write-Output ("Blocked overseas IPs (" + $ips.Count + "): " + ($ips -join ', '))
}
$hostsPath = 'C:\Windows\System32\drivers\etc\hosts'
Copy-Item $hostsPath "$hostsPath.ao-bak" -Force
$addLines = $hosts | ForEach-Object { "0.0.0.0 $_ # agent-onboard-test" }
Add-Content -Path $hostsPath -Value ($addLines -join "`r`n")
ipconfig /flushdns | Out-Null
'@
        $unblockCmd = @'
Get-NetFirewallRule -DisplayName 'agent-onboard-test-*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction SilentlyContinue
$hostsPath = 'C:\Windows\System32\drivers\etc\hosts'
if (Test-Path "$hostsPath.ao-bak") {
    Move-Item "$hostsPath.ao-bak" $hostsPath -Force
}
ipconfig /flushdns | Out-Null
Write-Output "[CLEANUP] Overseas firewall & hosts blocks removed."
'@
        $encBlock = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($blockCmd))
        $encUnblock = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($unblockCmd))
        try {
            & ssh.exe @sshBaseArgs 'tester@127.0.0.1' "powershell -NoProfile -EncodedCommand $encBlock"
            if ($LASTEXITCODE -ne 0) { throw "设置断外网规则失败" }
            & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $PSCommandPath -Action test-novice
            if ($LASTEXITCODE -ne 0) { throw "断外网环境下 test-novice 失败" }
            Write-Host "`n[PASS] 真·断外网（封外网源 + 仅国内镜像）全链路验收通过且零残留！" -ForegroundColor Green
        } finally {
            $null = Test-VmSshOnce -User 'tester' -Command "powershell -NoProfile -EncodedCommand $encUnblock"
        }
    }
}
