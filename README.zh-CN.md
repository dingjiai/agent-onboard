<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**一条命令，零门槛配置 AI 编程助手。**

[English](README.md) | 简体中文 (当前)

无需翻墙 · 无需预装 Node.js · 无需管理员权限 · 零内置商业渠道 · 零意外扣费

[官网指引](https://get.dingjiai.com) · [快速开始](#快速开始) · [命令一览](#命令一览) · [常见问题](#常见问题与-windows-排障) · [架构与目录](#架构与目录结构) · [安全与信任原则](#安全与信任原则) · [安全与校验说明](#安全与校验说明) · [下载发布版](https://github.com/dingjiai/agent-onboard/releases) · [问题反馈](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#支持平台与一等公民目标)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` 是一个独立、开源的单文件初始化工作台，专为从未打开过终端的用户设计：**无需翻墙、无需预装 Node.js、无需管理员权限、无需懂英文**。

## 核心特性

| 特性 | 说明 |
| --- | --- |
| **原生 WebView2 图形工作台（Windows）& 跨平台 CLI** | Windows 下双击 `agent-onboard.exe` 自动打开无边框原生 WebView2 工作台（`490×560` 紧凑面板 / `1020×720` 审计工作台，自动兜底 Edge `--app`），顶部三助手全称平铺导航（`Codex` / `Claude Code` / `Antigravity`）+ 卡片内联双端切换，内置浮层日志抽屉；Windows 终端、macOS 与 Linux 服务器直接运行 `agent-onboard` 进入中英双语模块化 CLI 主菜单（Windows 下 `--cli` 强制终端模式）。 |
| **按需安装依赖** | 图形界面默认勾选缺失的主程序和必需依赖，可取消任意一项。只安装或更新勾选项；如果取消了安装所需的 Node.js 且本机没有兼容版本，助手会提示你先补齐。命令行默认安装仍按需补齐，复用符合要求的 Node.js，不另装第二份替代外部版本。Antigravity CLI（`agy`，SHA-512 校验）不需要 Node.js。Windows 上的 Git（`git`）、PowerShell 7（`pwsh`）和 Windows Terminal（`wt`）按需选装。 |
| **官方 OAuth 登录 & 双轨无损秒切** | Codex 第三方凭证物理隔离至 `config.toml`（零触碰 `auth.json`），将 API Key 快照存入本机私密保险箱（`profiles/<auth_scope>.json`）实现官方 OAuth 与 API Key 之间 `<10ms` 零网络无损互切；内置登录前 3.5s 连通性/锁区预检（非 Cloudflare 响应告警放行），支持 `--relogin`、`--device-auth`、`--prepare-only` 及只读注册表冲突告警。 |
| **安装免管理员权限** | 所有安装与托管运行时默认仅落在用户目录 `%LOCALAPPDATA%\agent-onboard`，仅修改当前用户级 `HKCU\Environment\Path`（托管目录自动前移置顶）；仅当用户在 Windows 明确确认卸载位于系统目录的电脑原有软件时，才按需弹出 UAC 管理员授权。 |
| **完全中立无内置渠道** | 自带任意兼容的 API BaseURL 与 API Key，不捆绑任何商业渠道预设或推广链接。 |
| **100% 离线原样保存 & 纯内存探活** | 安装与卸载全程**零触碰**用户配置文件；保存配置（GUI 保存按钮 / `agent-onboard configure`）为 **100% 离线原样写入**（零网络请求、不改写 URL，保留不可变 `.bak` 备份并同步本机 `0600` 保险箱）；主动探活（图形工作台「⚡ 检测」按钮 / CLI `verify`）严格**纯内存执行、零磁盘写入**，覆盖 URL/鉴权自动探测（含 Claude `x-api-key` / `Bearer` 双鉴权）、模型发现、极小额真实对话验活与 HTTP 402/额度诊断。 |
| **托管更新与逐项卸载** | 普通安装、组合安装和单项更新不会自动接管电脑原有的 CLI；外部 CLI 只能在 GUI 明确点击「另装并切换」或 CLI 交互确认后保留原版并切换到托管版。Node.js 不提供另装切换兜底。由于明确切换会改变 `PATH` 优先级，新开的终端可能优先使用托管版。若要移除原有版本，请在卸载窗口中单独选择并核对安装路径。 |

## 支持平台与一等公民目标

- **一等公民目标（扁平 `target_id`）**：
  - **`codex-cli`**（`@openai/codex`）：需要 Node.js（`>=18`）；支持 Windows / macOS / Linux。
  - **`codex-app`**（Codex App 桌面端）：Windows 4 级免管理员 Store/MSIX 自动安装，与 `codex-cli` 共享 `auth_scope = "codex"` 及 `~/.codex` 配置。
  - **`claude-cli`**（`@anthropic-ai/claude-code`）：需要 Node.js（`>=22`）；支持 Windows / macOS / Linux；写入 `~/.claude/settings.json` 与 `~/.claude.json`（`hasCompletedOnboarding=true`），Windows 启动终端时进程级动态注入 `CLAUDE_CODE_GIT_BASH_PATH`。
  - **`antigravity-cli`**（`agy`，Google Antigravity CLI）：原生单文件二进制（**零 Node.js 依赖**，SHA-512 校验）；支持 Windows / macOS / Linux；只读探测系统凭据库共享登录态（`gemini:antigravity`），API Key 模式写入 `~/.gemini/antigravity-cli/settings.json` 与纯本地 `0600` `.agent-onboard.env`（仅在启动时向子进程内存注入，绝不写入 `HKCU\Environment` 或 Unix Shell RC 围栏），内置 Gemini `/v1beta/models` + `generateContent` 探活与 `<10ms` 官方/API Key 无损互切。
- **推荐依赖（Windows 按需独立托管，不阻塞主程序安装与启动）**：
  - 便携版 **Git for Windows**（`git`）、便携版 **PowerShell 7**（`pwsh`）与 **Windows Terminal**（`wt`）。
- **运行平台**：
  - **Windows 10/11**（`amd64` / `arm64`）：原生 WebView2 图形工作台 + CLI。
  - **macOS 与 Linux 服务器**（`amd64` / `arm64`）：免 root 无头/终端 CLI，支持便携版 Node.js `.tar.gz` 与受管围栏块（`~/.zshrc`、`~/.bashrc`、`~/.profile`）PATH 持久化及逐项卸载。
- **零内置商业渠道**：完全中立，由用户自行输入 API BaseURL 与 API Key。

## 快速开始

### 方式一：macOS 与 Linux 一键安装（免 root CLI）

```sh
curl -fsSL https://get.dingjiai.com/install.sh | sh
```

适用于 macOS（Apple Silicon / Intel）与 Linux 服务器（`amd64` / `arm64`），全程无需 `sudo` / `root`。自动下载对应架构单文件并强校验 64 位 SHA-256，安装至 `~/Library/Application Support/agent-onboard/bin`（macOS）或 `~/.config/agent-onboard/bin`（Linux），幂等写入可完整卸载的 `# >>> agent-onboard >>>` PATH 围栏块后自动拉起交互主菜单（CI 静默安装可传 `--no-launch`）。

### 方式二：Windows PowerShell 一键安装（推荐）

```powershell
irm https://get.dingjiai.com | iex
```

在浏览器中打开 `https://get.dingjiai.com` 会展示中英双语安装指引页面，在 PowerShell 中通过 `irm ... | iex` 运行则会直接执行带校验的安装脚本。

**直接 `.ps1` 脚本入口兜底**：

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**传参 / 无交互运行**（通过环境变量传入 API Key）：

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent codex
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent codex --yes --base-url https://api.example.com/v1
# 如需无交互安装并离线配置 Claude Code，附加 --agent claude：
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent claude
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent claude --yes --base-url https://api.anthropic.example.com
```

**DNS-over-HTTPS（DoH）兜底方案**（Windows 11 / `curl 7.62+`）：

```powershell
curl.exe -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

### 方式三：直接下载单文件或 `.zip` 压缩包

1. 前往 [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) 下载对应平台文件：
   - **Windows**：`agent-onboard.exe` / `agent-onboard-x64.zip`（`amd64`）、`agent-onboard-arm64.exe` / `agent-onboard-arm64.zip`（`arm64`）
   - **macOS**：`agent-onboard-darwin-arm64`（Apple Silicon）、`agent-onboard-darwin-amd64`（Intel）
   - **Linux**：`agent-onboard-linux-amd64`、`agent-onboard-linux-arm64`
2. 解压到普通文件夹后直接双击 `agent-onboard.exe`（自动打开图形工作台），或在 PowerShell 中运行：

```powershell
.\agent-onboard.exe
```

> [!TIP]
> 如需在脚本中无交互运行，请通过环境变量 `AGENT_ONBOARD_API_KEY` 传入 API Key。程序会主动拒绝 `-k` / `--api-key` / `--token` 等明文命令行参数。

> [!NOTE]
> **Windows SmartScreen 与杀毒软件说明**：当前社区发布版暂未进行代码签名，首次运行可能触发 SmartScreen 提示（点击「更多信息」→「仍要运行」）。可对照 GitHub Releases 中的 `checksums.txt` 核验 SHA-256。

## 命令一览

| 命令 | 说明 |
| --- | --- |
| `agent-onboard` | 双击启动本地 Web GUI 工作台，终端运行打开中英双语模块化主菜单（`--cli` 强制终端模式） |
| `agent-onboard gui` | 显式启动本地回环 Web GUI 工作台 |
| `agent-onboard doctor [--target <id>]` | 只读环境诊断（系统版本、架构、代理、时钟偏差、磁盘、多源镜像、Node.js、`codex-cli`、`codex-app`、`claude-cli`、`antigravity-cli` 与 Windows 可选组件；支持简写 `codex\|claude\|agy`，兼容 `--agent`） |
| `agent-onboard doctor --json [--target <id>]` | 输出结构化、不含任何密钥的 JSON 诊断结果（`schema_version: 3`） |
| `agent-onboard install [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | 按目标配方安装必装依赖（如需便携版 Node.js LTS）与目标主程序，零触碰用户配置目录（支持简写 `codex\|claude\|agy`，兼容 `--agent`） |
| `agent-onboard login [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | 本地已有官方 OAuth 凭证时 `<10ms` 秒切回官方账号（原 API Key 自动存入本地保险箱）；否则经 3.5s 连通性/锁区预检（非 Cloudflare 响应告警放行）后启动官方登录（`--relogin`、`--device-auth`、`--prepare-only`） |
| `agent-onboard configure [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | 离线原样写入或恢复目标 API Key 设置（`--base-url`、`--model`、`--auth-mode <x_api_key\|bearer>`、`--yes`、`--restore`、`--force`） |
| `agent-onboard verify [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | 执行纯内存两阶段连通性诊断（可用模型探测 + 极小额真实对话验活；支持 `--base-url`、`--model`、`--auth-mode`、`--allow-insecure-http`） |
| `agent-onboard workspace [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | 启动工作区终端（Windows 优选 `wt.exe` + `pwsh.exe`），或直接拉起 `codex-app` 桌面端 |
| `agent-onboard uninstall --target <id>` | 一次卸载一个程序：`codex-cli`、`codex-app`、`claude-cli`、`antigravity-cli`、`node`、`git`、`pwsh`、`wt` 或 `self`。交互终端可省略目标，从菜单选择。脚本须显式指定 `--target` 或 `--agent`，并用 `--yes` 跳过确认。 |
| `agent-onboard update` | 基于严格 SemVer 2.0.0 防降级、逐跳 HTTPS 重定向校验与 SHA-256 校验检查并自我更新（`--check`、`--manifest <URL>`） |
| `agent-onboard version` | 打印版本号、提交哈希与构建时间 |

## 安全与信任原则

- **密钥绝不进入命令行参数、日志或终端历史**：显式拒绝明文密钥参数及内嵌 `user:pass@` 的 BaseURL；公网明文 `http://` 网关须经显式二次确认。
- **不可变写前 `.bak` 备份与原子提交**：首次修改前自动备份原配置文件，写入采用原子替换与失败自动回滚，并校验备份清单版本兼容性。
- **单一脱敏底座（`internal/redact`）**：运行日志（`logs/run-*.jsonl`）、终端报错与 `doctor --json` 输出统一清洗凭据、代理账密及本机路径隐私（`<APPHOME>`、`<HOME>`、`<TEMP>`）。
- **先校验后执行（SHA-256 + 严格 SemVer 2.0.0 + 逐跳 HTTPS 校验）**：运行时归档、`scripts/install.ps1` 与 `agent-onboard update` 均强制校验 SHA-256 与防降级门禁。
- **最小权限原则**：内嵌 `asInvoker` 清单，安装与托管运行时全程免管理员并受 `fsutil.EnsureStrictDescendant` 目录围栏保护；仅当用户显式确认卸载位于 Windows 系统目录的电脑原有软件时按需弹出 UAC 授权。

## 架构与目录结构

以下是当前 Go 包的职责分工。贡献者与 AI 协作开发请先读 [AGENTS.md](AGENTS.md)、[HANDOFF.md](HANDOFF.md)、[产品与工程共识](docs/product-decisions.md) 与 [工程路线图与五轮决策](docs/engineering-roadmap.md)。路线图记录分阶段工程进度与取舍，不是终端用户操作说明；历史审计证据归档在 `docs/audit/`，[早期架构提案](docs/architecture.md)已暂停。

```text
cmd/agent-onboard/         装配根、控制台/信号生命周期、双击 GUI 错误恢复与退出延迟自删钩子
internal/
  cli/                     单遍 CLI 参数解析 -> Invocation、明文密钥参数防护、子命令分发
  gui/                     本地回环鉴权原生 WebView2 图形工作台（顶部三助手平铺导航、卡片内联双端切换、浮层日志抽屉、Edge --app 兜底 + SSE 实时日志）
  catalog/                 全局组件总菜单 GlobalCatalog、目标配方 TargetRecipe 与必装/推荐双层依赖三态计算
  engine/                  装配业务操作，协调官方登录、回滚和单项卸载
  inspect/                 只读环境检测、版本/更新检查与 doctor 诊断
  setup/                   运行时与目标主程序安装/更新/卸载、state.json 与受管 PATH（零用户配置写入）
  cfgflow/                 100% 离线原样配置写入、.bak 备份还原、0600 本地保险箱与官方 OAuth/API Key 互切
  netprobe/                纯内存主动网络探活（URL/鉴权探测、模型列表发现、极小额对话与 402/额度诊断，不写盘）
  launch/                  主程序与依赖检查、工作目录、终端/应用拉起和子进程环境
  agent/                   Adapter 契约、声明式 Meta 与助手注册表 Registry
  agents/{codex,claude,antigravity}/ 扁平一等公民目标实现（codex-cli / codex-app / claude-cli / antigravity-cli）
  selfupdate/              严格 SemVer 2.0.0、逐跳 HTTPS 重定向策略与原子自更新
  config/                  标准库 encoding/json 与稳定版 go-toml/v2 合并、不可变 .bak 备份与原子提交
  profile/                 本机 0600 私密 API Key 保险箱（<AppHome>/profiles/<auth_scope>.json），支撑 <10ms 无损切换
  install/                 便携版 Node.js LTS、PortableGit、便携版 PowerShell 7（pwsh）、Antigravity CLI 原生安装器、通用 msstore 驱动（Codex App / Windows Terminal）、PATH 前移置顶与 .cmd 垫片重绑
  detect/                  助手无关的只读系统、代理、时钟、镜像连通性、Win32 PE 版本号直读与 AppX/MSIX 包探测
  provider/ & verify/      BaseURL 传输安全分级、OpenAI/Anthropic/Gemini 零扣费预检与模型发现、真实对话验活探针
  download/ & netutil/     支持断点续传与 SHA-256 校验的下载器、配额保护 ZIP 解压、多源并发镜像竞速、WinINET 死代理回退与 NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid 进程树执行器、v3 扁平 Targets + Runtimes 状态存储与磁盘重建
  i18n/                    无状态中英双语（zh-CN / en）自动检测与文案目录
  ui/, fsutil/, redact/    中英双语终端交互与 UserError、原子写/文件锁/目录围栏、全仓唯一脱敏底座
scripts/, web/, winres/    引导脚本 install.ps1 与 install.sh、发布/R2 脚本、Cloudflare Worker 边缘分流、test-delivery.ps1、PE 资源
```

## 本地开发、测试与贡献

需要 **Go 1.23+**（见 [go.mod](go.mod)；CI 锁定 Go 1.23，若本机安装了更高版本 Go，提交前可用 `GOTOOLCHAIN=go1.23.6 gofmt -l .` 核对格式）。所有 Go 单元测试均运行在严格隔离的临时目录（`t.TempDir()`、`httptest.NewServer`）中，绝不触碰宿主机 `~/.codex`、`~/.claude`、`~/.claude.json`、`~/.gemini/antigravity-cli`、`%LOCALAPPDATA%\agent-onboard` 或 `HKCU\Environment\Path`：

```powershell
# 1. 格式、静态检查与隔离竞态单测（CI 另覆盖 6 平台交叉 vet 与静态构建）
gofmt -l .
go vet ./...
go test -race -count=1 ./...

# 2. 交付与工作流脚本静态检查（宿主机安全；完整交付套件在 CI Windows runner 或可丢弃沙盒/VM 执行）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly

# 3. 本地候选构建（输出 6 平台二进制、checksums.txt 与 manifest.json 至 dist/）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/build-release.ps1 -Phase all -Version v0.0.0-dev
```

- **新增 AI 助手的最小改动清单**：在 `internal/catalog/` 注册组件与目标配方 → 在 `internal/agents/<name>/` 实现 `agent.Adapter` 与 100% 离线原样写入的 `config.Writer`（遵守 `internal/arch_boundary_test.go` 的 AST 导入边界）→ 在 `cmd/agent-onboard/` 注册装配 → 在对应子包补充隔离单测。
- **对外只发布正式版**：公开 tag 发布仅接受严格 `vX.Y.Z`（拒绝预发布与构建元数据），候选构建（如 `v0.0.0-dev`）仅用于内部验证，不进入公开分发通道。
- **AI 协作规范**：提交前请遵守 [AGENTS.md](AGENTS.md) 与 `.agents/rules/*.md`（模块正交边界、零残留测试纪律、`Engine` 反膨胀棘轮）。

## 安全与校验说明

- **GitHub Actions 开源构建与强制 SHA-256 校验**：每个正式发布版本（`vX.Y.Z`）均由公开的 [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) 从对应 Git Tag 源码编译生成并附带 `checksums.txt` 与 `manifest.json`。
- **隐私声明**：除非用户明确触发配置探测/验活，本程序不会向任何网络系统传输遥测信息。API Key 仅保存在本机配置（`~/.codex/config.toml`、`~/.claude/settings.json`、`~/.gemini/antigravity-cli/.agent-onboard.env`）与 `0600` 私密保险箱（`<AppHome>/profiles`），永不上传或写入日志。
- **安全漏洞反馈**：请通过 [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) 私密上报（切勿在公开 Issue 中粘贴真实密钥或利用载荷）。
- **点谁卸谁**：在卸载窗口核对安装位置后确认。即使卸掉最后一个助手，Node.js 和 Git 也会保留。只清理所选程序独占的 `PATH` 入口。

## 常见问题与 Windows 排障

**Windows 不装 WSL、没有管理员权限，如何安装 Codex CLI、Claude Code 与 Antigravity CLI？**
在 Windows PowerShell 中执行 `irm https://get.dingjiai.com | iex` 或直接双击 `agent-onboard.exe`。所有托管运行时与 CLI 仅安装在用户目录 `%LOCALAPPDATA%\agent-onboard` 下，仅更新当前用户级 `HKCU\Environment\Path`，全程无需 WSL 或 UAC 提权。

**Claude Code 在 Windows 报错缺少 Git Bash 怎么解决？**
`agent-onboard` 会自动检测系统已装的 Git Bash；若本机未安装，只需在图形工作台 Claude Code 页面的「推荐依赖」栏点击 `+ Git` 胶囊（无需管理员权限），即可一键下载并经 SHA-256 校验托管安装便携版 PortableGit。启动 Claude Code 终端（`workspace` 或 GUI 启动按钮）时，程序会动态探测磁盘上已有的 `bash.exe`，仅在子终端进程内存中动态注入 `CLAUDE_CODE_GIT_BASH_PATH`，绝不向 `~/.claude/settings.json` 写入该路径。

**如何安全配置并实测第三方 OpenAI / Anthropic / Gemini 兼容 BaseURL 与 API Key？**
保存配置（GUI 保存按钮或 `agent-onboard configure`）为 **100% 离线原样写入**，绝不发起网络请求或改写 URL，写入前自动保留不可变 `.bak` 备份；点击图形工作台「⚡ 检测」或运行 `agent-onboard verify` 则执行**纯内存主动探活**（URL/鉴权识别、模型列表发现、极小额真实对话验活与 HTTP 402/额度诊断），全程不修改任何磁盘配置文件。

**API Key 安全吗？是否内置商业中转或遥测？**
本项目采用 MIT 开源协议，完全中立、零内置商业中转预设、零遥测上报。API Key 仅保存在本机助手配置目录，绝不上传或写入日志；所有二进制与运行时包均强制校验 64 位 SHA-256。

**可以直接使用官方 ChatGPT / Claude / Google Antigravity 订阅账号登录吗？**
可以。Codex 第三方凭证物理隔离在 `config.toml` 中，绝不改写官方 `auth.json`。运行 `agent-onboard login` 或在图形工作台切换「官方账号登录」时，当前 API Key 会自动安全快照至本机保险箱，支持官方账号与 API Key `<10ms` 毫秒级一键无损互切，无需重复输入密钥或重新登录（附加 `--relogin` 可经 3.5s 连通性/锁区预检后重新登录）。

**能只卸载 agent-onboard，保留助手吗？**
可以。在卸载窗口选择 **agent-onboard**，或运行 `agent-onboard uninstall --target self`。这只移除已安装的工具本体和当前运行的独立副本，保留助手、运行依赖、配置、密钥、备份和工作文件。如需还原某个助手的初始配置，请在移除工具前单独使用设置页的「还原初始配置备份」，或运行相应命令，例如 `agent-onboard configure --agent codex --restore`。

## 开源协议

[MIT](LICENSE) © 2026 DingJiaAI
