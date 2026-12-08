<div align="center">

# agent-onboard

**一条命令，零门槛配置 AI 编程助手。**

[English](README.md) | 简体中文 (当前)

无需翻墙 · 无需预装 Node.js · 无需管理员权限 · 零内置商业渠道 · 零意外扣费

[快速开始](#快速开始) · [命令一览](#命令一览) · [安全与信任原则](#安全与信任原则) · [安全与校验说明](#安全与校验说明) · [下载发布版](https://github.com/dingjiai/agent-onboard/releases) · [问题反馈](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?include_prereleases&label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#v1-支持范围windows)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` 是一个独立、开源的单文件初始化工具，专为从未打开过终端的用户设计：**无需翻墙、无需预装 Node.js、无需管理员权限、无需懂英文**。

## 核心特性

| 特性 | 说明 |
| --- | --- |
| **一键全中文向导** | 自动串联环境诊断（`doctor`）、依赖安装（`install`）与配置写入（`configure`），交互式支持 **Codex CLI** 与 **Claude Code**，全程中文提示。 |
| **免翻墙极速安装** | 当本机缺少或 Node.js `< 18` 时，通过国内镜像自动故障切换（`npmmirror.com` 等）安装便携版 Node.js LTS（多助手共享自动复用）以及 `@openai/codex` / `@anthropic-ai/claude-code`，支持智能识别 WinINET 系统代理与失效代理自动直连回退。 |
| **无需管理员权限** | 所有托管文件仅落在 `%LOCALAPPDATA%\agent-onboard`，仅修改当前用户级 `HKCU\Environment\Path`。 |
| **完全中立无内置渠道** | 自带任意兼容的 API BaseURL 与 API Key，不捆绑任何商业渠道预设或推广链接。 |
| **默认零扣费校验** | 向导默认仅通过免费的 `GET /models` 接口验证 Key 并自动选择模型；真实对话扣费探针仅在手动运行 `agent-onboard verify` 时触发。 |
| **写前备份 & 精准卸载** | 首次修改前自动备份对应助手配置（`~/.codex/config.toml`、`auth.json` 或 `~/.claude/settings.json`、`~/.claude.json`，保留原有注释与无关配置），支持 `--agent` 单助手精准卸载（共享 Node 按引用计数自动保留）与 `--all` 全量无痕卸载。 |

## v1 支持范围（Windows）

- **目标工具**：
  - **Codex CLI**（`@openai/codex`）+ **Codex App**（自动检测桌面端并共享 `~/.codex` 配置；未安装桌面端时提供清晰中文指引；Windows 下自动按缺省策略配置免管理员 `unelevated` 沙箱）。
  - **Claude Code**（`@anthropic-ai/claude-code`）：写入 `~/.claude/settings.json` 与 `~/.claude.json`（自动跳过首次英文引导，兼容 Bearer / `x-api-key` 鉴权，Windows 下自动检查 Git Bash 依赖并给出清晰指引）。
- **运行平台**：Windows 10/11 64 位（`amd64` / `arm64`）；底层架构接口与 CI 编译检查保持跨平台兼容（`windows` / `macos` / `linux`）。
- **零内置商业渠道**：完全中立，由用户自行输入 API BaseURL 与 API Key。

## 快速开始

### 方式一：PowerShell 一键安装（推荐）

打开 PowerShell 执行以下命令：

```powershell
irm https://get.dingjiai.com | iex
```

在浏览器中打开 `https://get.dingjiai.com` 会展示清晰的中文安装指引页面，在 PowerShell 中通过 `irm ... | iex` 运行则会直接执行带校验的安装脚本。

**直接 `.ps1` 脚本入口兜底**（适合代理或偏好纯脚本 URL 的环境）：

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**传参 / 无交互运行**（通过环境变量传入 API Key，并将参数直接透传给 `agent-onboard`）：

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --yes --base-url https://api.example.com/v1
# 如需无交互配置 Claude Code，附加 --agent claude：
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --agent claude --yes --base-url https://api.anthropic.example.com
```

*（使用 `https://get.dingjiai.com/install.ps1` 同样完全等效。）*

**DNS-over-HTTPS（DoH）兜底方案**（需 Windows 11 / `curl 7.62+`，当本地 DNS 无法正常解析 `get.dingjiai.com` 时）：

```powershell
curl.exe -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

*（说明：较旧的 Windows 10 内置 `curl 7.55.1` 不支持 `--doh-url`，请直接使用下方「方式二」从 GitHub Releases 下载 `.zip` 压缩包。）*

### 方式二：直接下载 `.zip` 压缩包或 `.exe` 可执行文件

1. 前往 [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) 下载对应架构的 Windows 发布压缩包（`agent-onboard_<版本>_windows_<架构>.zip`，内含 `agent-onboard.exe`、`LICENSE` 与 `README*`）或独立 `.exe` 可执行文件（`amd64` 或 `arm64`）。
2. 如选择 `.zip` 压缩包，请先解压到普通文件夹，再双击运行 `agent-onboard.exe`，或在 PowerShell 中执行：

```powershell
.\agent-onboard.exe
```

3. 按照中文交互提示选择要配置的 AI 助手（**Codex CLI** 或 **Claude Code**），完成环境检查、便携版 Node.js LTS + 助手 CLI 安装及本地配置。

> [!TIP]
> 如需在脚本中无交互运行，请通过环境变量 `AGENT_ONBOARD_API_KEY` 传入 API Key。出于安全红线，程序会主动拒绝 `-k` / `--api-key` 等明文命令行参数，防止密钥泄露到历史记录或进程列表。

> [!NOTE]
> **Windows SmartScreen 与杀毒软件说明**：当前社区发布版暂未进行代码签名（签名申请推进中），运行 `.exe` 时可能触发 Windows SmartScreen 提示（点击「更多信息」→「仍要运行」）或第三方杀毒软件误报。您也可以在 GitHub Releases 下载 `.zip` 压缩包并对照 `checksums.txt` 核对 SHA-256；如被杀毒软件隔离，可将 `%LOCALAPPDATA%\agent-onboard\bin` 加入白名单。

## 命令一览

| 命令 | 说明 |
| --- | --- |
| `agent-onboard` | 默认一键初始化向导（交互式选择 Codex CLI / Claude Code，串行 `doctor` → `install` → `configure`；支持 `--agent codex\|claude` 或 `AGENT_ONBOARD_AGENT`） |
| `agent-onboard doctor` | 只读环境诊断（系统版本、架构、磁盘、国内镜像、Node.js、Codex CLI/App 与 Claude Code） |
| `agent-onboard doctor --json` | 输出结构化、不含任何密钥的 JSON 诊断结果，便于自动化排障与问题反馈 |
| `agent-onboard doctor --bundle` | 导出脱敏、不含任何密钥的诊断 `.zip` 打包文件（默认保存至桌面，可用 `--bundle-out <路径>` 指定输出位置） |
| `agent-onboard install [--agent codex\|claude]` | 通过国内镜像（支持自动故障切换）在用户目录安装便携版 Node.js LTS 与目标助手 CLI |
| `agent-onboard configure [--agent codex\|claude]` | 配置或恢复目标助手设置（支持 `--restore`、`--model`、`--yes`） |
| `agent-onboard verify [--agent codex\|claude]` | 显式发送极小额真实对话探针（OpenAI `/responses` 或 Anthropic `/v1/messages`）以验证连通性（会产生极少正常调用费） |
| `agent-onboard uninstall [--agent <名称> \| --all]` | 恢复备份并清理托管运行环境与用户级 `PATH`；多助手共存时支持 `--agent` 单卸（自动保留共享 Node）或 `--all` 全量无痕卸载（支持 `--yes`、`--force`） |
| `agent-onboard update` | 检查并执行带 SHA-256 校验的自我更新（支持 `--check`、`--manifest <URL>`） |
| `agent-onboard version` | 打印版本号、提交哈希与构建时间 |

## 安全与信任原则

- **密钥绝不进入命令行参数、日志或终端历史**：API Key 通过关闭回显的隐藏输入或 `AGENT_ONBOARD_API_KEY` 读取。
- **写前自动备份**：首次修改前自动备份 `~/.codex/config.toml`、`auth.json` 或 `~/.claude/settings.json`、`~/.claude.json`，保留原有注释与无关配置段，恢复时进行字段级 SHA-256 防篡改校验（清单零明文密钥）。
- **先校验后执行**：下载的安装包与更新二进制在解压或执行前强制验证 SHA-256 校验和。
- **最小权限原则**：不请求 UAC 提权，仅操作当前用户目录与 `HKCU\Environment`。
- **透明公开构建**：所有发布版均由公开的 GitHub Actions 工作流直接编译并附带 `checksums.txt` 与 `manifest.json` 校验和（待代码签名证书就绪后将自动开启 Windows Authenticode 签名）。

如需报告安全漏洞或查看完整安全声明，请参阅 [SECURITY.md](SECURITY.md)。

## 本地开发与测试

所有本地测试均运行在隔离临时目录（`t.TempDir()`）中，配合 mock HTTP 服务与 mock PATH 存储，绝不触碰宿主机 `~/.codex`、`~/.claude`、`~/.claude.json`、Node/助手安装或注册表：

```powershell
go vet ./...
go test -v ./...
go build -o agent-onboard.exe ./cmd/agent-onboard
```

欢迎参与贡献，请查阅 [CONTRIBUTING.md](CONTRIBUTING.md) 与 [行为准则](CODE_OF_CONDUCT.md)。

## 安全与校验说明

- **GitHub Actions 开源构建与强制 SHA-256 校验**：每个发布版本的二进制文件均直接由公开的 [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) 从对应 Git Tag 源码编译生成。PowerShell 引导脚本与 `agent-onboard update` 均会强制对照 `manifest.json` 校验 SHA-256，您也可以在 GitHub Releases 中对照 `checksums.txt` 手动核验。
- **代码签名状态与 Windows SmartScreen 提示**：在代码签名正式就绪前，当前社区发布版为**未签名**二进制文件。首次运行 `agent-onboard.exe` 时，Windows Defender SmartScreen 可能会提示「未知发布者」——点击「更多信息」→「仍要运行」即可，或选择下载 GitHub Releases 中的 `.zip` 压缩包解压并在运行前核对 SHA-256 校验和。
- **隐私声明**：除非用户或安装/操作者明确请求，本程序不会向任何网络系统传输任何信息。API Key 仅保存在本机对应助手配置目录（`~/.codex` / `~/.claude`），绝不上传或写入日志。
- **完全卸载**：随时运行 `agent-onboard uninstall --agent <名称>` 单助手卸载或 `agent-onboard uninstall --all` 全量卸载，即可恢复备份配置并移除所有托管程序及用户级 `PATH` 条目。

## 开源协议

[MIT](LICENSE) © 2026 DingJiaAI
