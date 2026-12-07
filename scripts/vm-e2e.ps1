param(
    [ValidateSet('status', 'snapshot', 'restore', 'test-novice', 'test-no-vpn', 'test-regression')]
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

    'test-regression' {
        Write-Host "=== 1. 构建 v1 (0.1.0-vmold) 与 v2 (0.2.0-vmnew) Windows amd64 二进制 ===" -ForegroundColor Cyan
        $exeV1 = Join-Path $repoRoot 'agent-onboard.exe'
        $exeV2 = Join-Path $env:TEMP 'agent-onboard-v2-vmtest.exe'
        $installScript = Join-Path $repoRoot 'scripts\install.ps1'
        try {
            $env:CGO_ENABLED = '0'
            $env:GOOS = 'windows'
            $env:GOARCH = 'amd64'
            go build -ldflags "-s -w -X main.version=0.1.0-vmold" -o $exeV1 ./cmd/agent-onboard
            if ($LASTEXITCODE -ne 0) { throw "go build v1 失败" }
            go build -ldflags "-s -w -X main.version=0.2.0-vmnew" -o $exeV2 ./cmd/agent-onboard
            if ($LASTEXITCODE -ne 0) { throw "go build v2 失败" }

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

    # Tamper config.toml -> restore without --force must refuse, with --force must restore exact original bytes
    [System.IO.File]::AppendAllText("$codexDir\config.toml", "# manual tamper`n", (New-Object System.Text.UTF8Encoding($false)))
    $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
    $tamperOut = (& $selfExe configure --restore --yes 2>&1) -join "`n"
    $tamperCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($tamperCode -eq 0) { throw "防篡改校验未拦截手改后的 restore！" }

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

    Write-Output ">>> ALL 4 WINDOWS VM REGRESSION SCENARIOS PASSED!"
} finally {
    Stop-Process -Id $mockProc.Id -Force -ErrorAction SilentlyContinue
    [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User')
    Remove-Item Env:\AGENT_ONBOARD_API_KEY -ErrorAction SilentlyContinue
    Remove-Item Env:\AGENT_ONBOARD_MIRROR -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:USERPROFILE\.codex" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force "$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $aoDir -ErrorAction SilentlyContinue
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
                $null = Test-VmSshOnce -User 'novice' -Command 'Remove-Item -Recurse -Force "$env:USERPROFILE\ao-test","$env:USERPROFILE\.codex","$env:LOCALAPPDATA\agent-onboard" -ErrorAction SilentlyContinue'
            }
        } finally {
            Remove-Item -Force $exeV2 -ErrorAction SilentlyContinue
        }
    }
}
