# agent-onboard Windows 薄引导脚本（只负责：认平台 -> 国内直连下载 -> 验 SHA-256 -> 启动）
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$isFileInvoke = -not [string]::IsNullOrEmpty($PSCommandPath)

Write-Host ""
Write-Host "你好！即将下载并启动 agent-onboard（Codex 一键上手工具）。" -ForegroundColor Cyan
Write-Host "全程不需要管理员权限、不修改系统设置、不需要翻墙。" -ForegroundColor Gray

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$baseUrl = if ($env:AGENT_ONBOARD_MIRROR) { $env:AGENT_ONBOARD_MIRROR.TrimEnd('/') } else { 'https://get.dingjiai.com' }
$manifestUrl = "$baseUrl/manifest.json"
$exePath = $null

try {
    $manifest = Invoke-RestMethod -Uri $manifestUrl -TimeoutSec 15
    $art = $manifest.artifacts."windows/$arch"
    if (-not $art -or -not $art.url -or -not $art.sha256) {
        throw "清单中未找到 windows/$arch 的发布记录。"
    }
    $destDir = Join-Path $env:LOCALAPPDATA 'agent-onboard\bin'
    New-Item -ItemType Directory -Force -Path $destDir | Out-Null
    $exePath = Join-Path $destDir 'agent-onboard.exe'
    $tmpPath = "$exePath.part"

    Write-Host "正在下载 agent-onboard $($manifest.version) (windows/$arch)..."
    Invoke-WebRequest -Uri $art.url -OutFile $tmpPath -UseBasicParsing

    $actual = (Get-FileHash -Path $tmpPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $art.sha256.ToLowerInvariant()) {
        Remove-Item -Force $tmpPath -ErrorAction SilentlyContinue
        throw "SHA-256 校验未通过（期望 $($art.sha256)，实际 $actual），已删除可疑文件并中止。"
    }
    Move-Item -Force $tmpPath $exePath
} catch {
    Write-Host "`n[下载失败] $($_.Exception.Message)" -ForegroundColor Red
    Write-Host "你可以检查网络后重试，或前往 https://github.com/dingjiai/agent-onboard/releases 手动下载。" -ForegroundColor Yellow
    if ($isFileInvoke) { exit 1 }
    return
}

& $exePath @args
if ($isFileInvoke) { exit $LASTEXITCODE }
