<div align="center">

# agent-onboard

**一条命令，零门槛配置 AI 编程助手。**

[English](README.md) | 简体中文 (当前)

无需翻墙 · 无需预装 Node.js · 无需管理员权限 · 零内置商业渠道 · 零意外扣费

[快速开始](#快速开始) · [命令一览](#命令一览) · [架构与目录](#架构与目录结构) · [安全与信任原则](#安全与信任原则) · [安全与校验说明](#安全与校验说明) · [下载发布版](https://github.com/dingjiai/agent-onboard/releases) · [问题反馈](https://github.com/dingjiai/agent-onboard/issues)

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
| **默认零扣费校验** | 向导默认通过协议原生免费接口验证 Key：**Codex CLI** 调用免费 `GET /models`（`Bearer`）并自动挑选模型，**Claude Code** 调用免费 `POST /v1/messages/count_tokens`（`x-api-key`）零生成扣费校验；真实对话探针仅在手动运行 `agent-onboard verify` 时触发。 |
| **写前备份 & 无痕精准卸载** | 首次修改前自动备份对应助手配置（`~/.codex/config.toml`、`auth.json` 或 `~/.claude/settings.json`、`~/.claude.json`），基于无损 TOML AST 字节区间与精准 JSON 补丁完整保留原有注释、BOM/CRLF 及无关配置，配合 Windows NTFS 受保护 DACL 权限隔离与作用域化 Manifest v2 SHA-256 防篡改校验，支持 `--agent codex\|claude` 单助手卸载（共享 Node 按引用计数保留）与 `--all` 全量无痕卸载。 |

## v1 支持范围（Windows）

- **目标工具**：
  - **Codex CLI**（`@openai/codex`）+ **Codex App**（自动检测桌面端并共享 `~/.codex` 配置；未安装桌面端时提供清晰中文指引；Windows 下自动按缺省策略配置免管理员 `unelevated` 沙箱）。
  - **Claude Code**（`@anthropic-ai/claude-code`）：在 `~/.claude/settings.json`（或 `$CLAUDE_CONFIG_DIR/settings.json`）写入 `ANTHROPIC_BASE_URL`、`ANTHROPIC_API_KEY`（`x-api-key` 鉴权）与 `ANTHROPIC_MODEL` / `model`，自动检测并提示残留 `ANTHROPIC_AUTH_TOKEN` 双凭证冲突，按缺省策略在 `~/.claude.json` 写入 `hasCompletedOnboarding=true` 跳过首次英文引导，并在 Windows 下检查 Git Bash 依赖且给出清晰安装指引。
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
| `agent-onboard [--agent codex\|claude]` | 默认一键初始化向导（交互式选择 Codex CLI / Claude Code，串行 `doctor` → `install` → `configure`；同时支持 `--base-url`、`--model`、`--yes`、`--restore`、`--force` 或环境变量 `AGENT_ONBOARD_AGENT`） |
| `agent-onboard doctor [--agent codex\|claude]` | 只读环境诊断（系统版本、架构、系统代理、时钟偏差、磁盘、国内镜像、Node.js、Codex CLI/App 与 Claude Code；可加 `--agent` 仅诊断指定助手） |
| `agent-onboard doctor --json [--agent codex\|claude]` | 输出结构化、不含任何密钥的 JSON 诊断结果（`schema_version: 1`），便于自动化排障与问题反馈 |
| `agent-onboard doctor --bundle [--bundle-out <路径>]` | 通过 `internal/redact` 导出统一脱敏、不含任何密钥与路径隐私的诊断 `.zip` 压缩包（默认保存至桌面，可用 `--bundle-out <路径>` 指定输出位置） |
| `agent-onboard install [--agent codex\|claude]` | 通过国内镜像（支持自动故障切换与幂等 `.cmd`/`.ps1` shim 及 `PATH` 修复）在用户目录安装便携版 Node.js LTS 与目标助手 CLI |
| `agent-onboard configure [--agent codex\|claude]` | 配置或恢复目标助手设置（支持 `--base-url <URL>`、`--model <ID>`、`--yes`、`--restore`、`--force`） |
| `agent-onboard verify [--agent codex\|claude]` | 显式发送极小额真实对话探针（OpenAI `/responses` 或 Anthropic `/v1/messages`）以验证连通性（会产生极少正常调用费） |
| `agent-onboard uninstall [--agent codex\|claude \| --all]` | 恢复备份并清理托管运行环境与用户级 `PATH`；多助手共存时支持 `--agent codex\|claude` 单卸（自动保留仍在引用的共享 Node）或 `--all` 全量无痕卸载（支持 `--yes`、`--force`） |
| `agent-onboard update` | 基于严格 SemVer 2.0.0 防降级、逐跳 HTTPS 重定向校验与 SHA-256 校验检查并自我更新（支持 `--check`、`--manifest <URL>`） |
| `agent-onboard version` | 打印版本号、提交哈希与构建时间 |

## 安全与信任原则

- **密钥绝不进入命令行参数、日志或终端历史**：显式拒绝 `-k`、`--api-key`、`--apikey`、`--token` 等明文密钥参数及内嵌 `user:pass@` 的 BaseURL；API Key 仅通过关闭回显的隐藏输入或 `AGENT_ONBOARD_API_KEY` 读取，并对公网明文 `http://` 网关提供防裸奔确认保护。
- **作用域化 Manifest v2 备份 & NTFS 受保护 DACL 隔离**：首次修改前自动备份 `~/.codex/config.toml`、`auth.json` 或 `~/.claude/settings.json`、`~/.claude.json`（含中断防覆盖保护与 Windows NTFS Protected DACL 权限隔离），通过无损 TOML AST 字节区间与精准 JSON 补丁保留原有注释与无关配置段，恢复时进行作用域化 SHA-256 防篡改校验（清单零明文密钥、不持久化脆弱的绝对路径）。
- **单一脱敏底座（`internal/redact`）**：运行日志（`logs/run-*.jsonl`）、终端报错与 `doctor --bundle` 诊断 `.zip` 统一经由零外部依赖脱敏引擎清洗各类凭据、代理账密及本机路径隐私（`<APPHOME>`、`<HOME>`、`<TEMP>` 及 8.3 短路径）。
- **先校验后执行（SHA-256 + 严格 SemVer 2.0.0 + 逐跳 HTTPS 校验）**：Node.js 归档包、`scripts/install.ps1` 与 `agent-onboard update` 在解压或执行前强制预检并核验 SHA-256，执行严格 SemVer 2.0.0 防降级门禁，并逐跳拦截 `https://` → `http://` 重定向降级。
- **最小权限原则**：内嵌 `asInvoker` 清单不请求 UAC 提权，所有托管文件受 `EnsureStrictDescendant` 符号链接/Junction 围栏保护，仅落在 `%LOCALAPPDATA%\agent-onboard` 与当前用户级 `HKCU\Environment\Path`。
- **透明公开构建**：所有发布版均由公开的 GitHub Actions 工作流直接编译并附带 `checksums.txt` 与 `manifest.json` 校验和，同时内置 Win32 `WinVerifyTrust` 可选 Authenticode 签名者主题强校验能力（待代码签名证书就绪后自动启用）。

如需报告安全漏洞或查看完整安全架构声明，请参阅 [SECURITY.md](SECURITY.md)。

## 架构与目录结构

`agent-onboard` 采用严格无环的分层 Go 包结构（`go.mod` 锁定仅 3 个极简直接依赖）：

```text
cmd/agent-onboard/         装配根（Composition Root）、控制台/信号生命周期、回车退出后延迟自删钩子、Registry 装配
internal/
  cli/                     单遍 CLI 参数解析 -> Invocation、明文密钥参数与位置回显防护、子命令分发
  engine/                  多助手核心工作流编排（doctor/install/configure/verify/uninstall/update/交互快捷菜单）
  agent/                   8 方法窄契约 Adapter、声明式 Meta 与助手注册表 Registry
  agents/{codex,claude}/   对称助手实现块（defaults 默认规则表、config 写入器、model 选择器、桌面端/Git Bash 检测）
  selfupdate/              零依赖严格 SemVer 2.0.0、逐跳 HTTPS 重定向策略、可选 WinVerifyTrust 数字签名校验
  config/                  标准库 encoding/json 与稳定版 go-toml/v2 结构化合并、不可变 .bak 备份与原子提交
  install/                 便携版 Node.js LTS、国内 npm 镜像故障切换、shim/PATH 管理与零残留卸载器
  detect/                  100% 助手无关的只读系统、代理、时钟、镜像连通性与压缩包内双击预览检测
  provider/ & verify/      BaseURL 传输安全分级、免费 GET /models 与 count_tokens 校验、真实对话验活探针
  diagbundle/              带符号链接围栏及凭据/路径统一脱敏的诊断 .zip 导出器
  download/ & netutil/     支持断点续传与 SHA-256 校验的下载器、带配额保护的 ZIP 解压、WinINET 与 net/netip NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid 进程树执行器、带双向引用计数迁移的 v2 状态存储
  ui/, fsutil/, redact/    中文终端交互与 UserError、原子写/NTFS DACL/文件锁/目录围栏、全仓唯一脱敏底座
scripts/, web/, winres/    引导脚本 install.ps1、构建/网页与脚本分离/R2 发布脚本、Cloudflare Worker 边缘分流、交付测试 test-delivery.ps1、VM 验收与 PE 资源
```

## 本地开发与测试

所有本地 Go 单元测试与 PowerShell 交付测试均运行在严格隔离的临时目录（`t.TempDir()`、`httptest.NewServer` 与沙箱临时目录）中，绝不触碰宿主机 `~/.codex`、`~/.claude`、`~/.claude.json`、`%LOCALAPPDATA%\agent-onboard`、Node/助手安装或注册表 `HKCU\Environment\Path`：

```powershell
gofmt -l .
go vet ./...
go test -count=1 ./...

# 运行包含 10 大套件的隔离交付验证（覆盖 install.ps1 FullLanguage/ConstrainedLanguage、
# R2 密钥原子性门禁、build-release.ps1 打包校验与 Worker User-Agent 分流与纯洁脚本 AST 验证）：
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1
# 可选：在 PowerShell 7+ (pwsh) 下同步验证
pwsh -NoProfile -File scripts/test-delivery.ps1
```

欢迎参与贡献，请查阅 [CONTRIBUTING.md](CONTRIBUTING.md) 与 [行为准则](CODE_OF_CONDUCT.md)。

## 安全与校验说明

- **GitHub Actions 开源构建与强制 SHA-256 校验**：每个发布版本的二进制文件均直接由公开的 [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) 从对应 Git Tag 源码编译生成。PowerShell 引导脚本与 `agent-onboard update` 均会强制执行严格 SemVer 2.0.0 防降级、逐跳 HTTPS 重定向校验与 `manifest.json` SHA-256 校验，您也可以在 GitHub Releases 中对照 `checksums.txt` 手动核验。
- **代码签名状态与 Windows SmartScreen 提示**：官方正式签名构建支持在编译期注入 `ExpectedSignerSubject`，在自更新时通过 Win32 `WinVerifyTrust` 校验 Authenticode 证书签名。在代码签名证书正式就绪前，当前社区发布版为**未签名**二进制文件；首次运行 `agent-onboard.exe` 时，Windows Defender SmartScreen 可能会提示「未知发布者」——点击「更多信息」→「仍要运行」即可，或选择下载 GitHub Releases 中的 `.zip` 压缩包解压并在运行前核对 SHA-256 校验和。
- **隐私声明**：除非用户或操作者明确触发配置探测/验活，本程序不会向任何网络系统传输任何遥测信息。API Key 仅保存在本机对应助手配置目录（`~/.codex` / `~/.claude`），绝不上传或写入日志。
- **零残留卸载**：随时运行 `agent-onboard uninstall --agent codex` / `--agent claude` 单助手卸载（其他助手仍在引用共享 Node.js 时自动保留）或 `agent-onboard uninstall --all` 全量无痕卸载，即可恢复备份配置、清理用户级 `PATH` 条目并彻底移除托管程序（支持资源管理器双击卸载在按回车退出后自动完成本体自删）。

## 开源协议

[MIT](LICENSE) © 2026 DingJiaAI
