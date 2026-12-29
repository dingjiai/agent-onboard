<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="76" height="76">

# agent-onboard

**开源、单文件、用完即走的 AI 编程助手安装、配置与接口验真工具**

简体中文 | [English](README.en.md) · [官网指引](https://get.dingjiai.com) · [快速开始](#快速开始) · [支持范围](#支持的助手与平台) · [命令参考](#命令参考) · [常见问题](#常见问题)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#支持的助手与平台)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

`agent-onboard` 用于在 **Windows、macOS 与 Linux（`amd64` / `arm64`）** 上把 **OpenAI Codex（CLI 与桌面端）**、**Anthropic Claude Code** 和 **Google Antigravity CLI** 从零装好、配通、验明第三方中转协议并安全升级或卸载。

全程**免 WSL、免管理员权限、免预装 Node.js**，运行时内置国内外多源镜像竞速；Windows 双击即开图形工作台，终端一行命令即开交互菜单。**无后台常驻、无本地代理劫持、零遥测、零内置商业中转**——装配完成后即可退出，甚至只卸载它自己并完整保留所有助手环境。

<table align="center">
  <tr>
    <td align="center" width="44%">
      <img src=".github/assets/gui-codex.png" alt="agent-onboard Windows 图形工作台预览" width="310"><br>
      <sub><b>Windows 图形工作台</b>（桌面 App / CLI 切换 · 官方与 API Key 双轨）</sub>
    </td>
    <td align="center" width="56%">
      <img src=".github/assets/cli-menu.png" alt="agent-onboard 跨平台终端交互菜单预览" width="430"><br>
      <sub><b>跨平台终端菜单</b>（Windows / macOS / Linux · 免 root 一行启动）</sub>
    </td>
  </tr>
</table>
<p align="center"><sub>预览界面基于合成脱敏演示数据渲染，不含真实路径、域名或密钥。</sub></p>

---

## 快速开始

**Windows（PowerShell 一键运行，自动校验 SHA-256 后打开图形工作台）**：

```powershell
irm https://get.dingjiai.com | iex
```

**macOS / Linux（免 `sudo`，校验 SHA-256 后安装至用户目录并打开交互菜单）**：

```sh
curl --proto =https --proto-redir =https -fsSL https://get.dingjiai.com/install.sh | sh
```

**离线单文件下载**：前往 [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) 下载对应架构的 `agent-onboard.exe` / `.zip`（Windows `x64` / `arm64`）、`agent-onboard-darwin-*`（macOS Apple Silicon / Intel）或 `agent-onboard-linux-*`，可对照 `checksums.txt` 核验 SHA-256。

<details>
<summary>脚本审阅、DNS 受阻（DoH）兜底与无交互自动化示例</summary>

- **先审阅后执行**：可直接查看 [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1)、[`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh) 或仓库内 [`scripts/install.ps1`](scripts/install.ps1)、[`scripts/install.sh`](scripts/install.sh)。
- **Windows DNS 受阻时使用 DoH 兜底（Windows 11 / `curl 7.62+`）**：
  ```powershell
  curl.exe --proto =https --proto-redir =https -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
  ```
- **无交互安装与离线配置**（密钥仅通过环境变量 `AGENT_ONBOARD_API_KEY` 传入，命令行明文 `-k` / `--api-key` 参数会被主动拒绝；macOS / Linux 静默安装不弹菜单可加 `sh -s -- --no-launch` 或设 `AGENT_ONBOARD_NO_LAUNCH=1`）：
  ```powershell
  $env:AGENT_ONBOARD_API_KEY = "sk-..."
  & ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --target codex
  & ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --target codex --yes --base-url https://api.example.com/v1
  ```

</details>

---

## 支持的助手与平台

| 目标 (`target_id`) | 客户端 | 必需依赖 | 支持平台 | 配置与认证机制 |
| --- | --- | --- | --- | --- |
| `codex-cli` | OpenAI Codex CLI (`@openai/codex`) | Node.js `>=18` | Windows / macOS / Linux | 第三方 Key 隔离写入 `~/.codex/config.toml`（不碰 `auth.json`），支持官方 OAuth / `--device-auth` 与 `<10ms` 互切 |
| `codex-app` | OpenAI Codex Desktop App | 无 | Windows 10/11 · macOS Apple Silicon (`arm64`, 13+) | Windows 4 级免权 Store/MSIX 安装；macOS 免 root 装入 `~/Applications/Codex.app` 并强制 Apple Developer ID `codesign` 验签；与 CLI 共用 `~/.codex` |
| `claude-cli` | Anthropic Claude Code (`@anthropic-ai/claude-code`) | Node.js `>=22` | Windows / macOS / Linux | 无损写入 `~/.claude/settings.json` 与 `~/.claude.json`，支持 `x-api-key` / `Bearer` 双鉴权及 Opus / Sonnet / Haiku 分档映射 |
| `antigravity-cli` | Google Antigravity CLI (`agy`) | **无（零 Node.js）** | Windows / macOS / Linux | 原生单文件（SHA-512 校验）；写入 `~/.gemini/config/config.json`（macOS/Linux `0600`，与桌面端共用，不污染 Shell RC），支持 Gemini 双鉴权探活 |

Windows 下另支持按需独立托管便携版 **Git for Windows / Git Bash**（`git`）、**PowerShell 7**（`pwsh`）与 **Windows Terminal**（`wt`）。

---

## 核心特性

- **用户态纯净环境托管**：所有托管依赖仅装在当前用户目录（Windows `%LOCALAPPDATA%\agent-onboard`、macOS `~/Library/Application Support/agent-onboard`、Linux `~/.config/agent-onboard`）并只维护用户级 `PATH`（Unix 写入可完整移除的 `# >>> agent-onboard >>>` 围栏块）；自动复用本机合格 Node.js，不静默覆盖外部已装 CLI。针对高频安装痛点内置专项处理：Windows 启动 Claude Code 时**仅在子进程内存动态注入 `CLAUDE_CODE_GIT_BASH_PATH`**（不向 `settings.json` 写死易失效路径）；自动识破关闭 VPN 后残留的无效 WinINET 系统代理并回退直连；下载支持断点续传与完成后自动清缓存。
- **官方登录与第三方 API Key 毫秒级无损切换**：切换回官方账号时自动将当前 API Key 快照至上述用户目录下的 `profiles/` 本地私密档案库（macOS/Linux 设 `0600` 权限），支持 `<10ms` 互切而无需重登或重填。官方登录前执行 3.5 秒连通性/锁区预检，只读提示注册表与环境变量覆盖冲突；按“未配置才写入”原则提供首启免打扰预设，保留原有未知字段、Hooks 与插件，遇到语法损坏配置先留存 `.corrupt`。
- **离线保存与 7 项中转协议体检严格分离**：保存配置（Save / `configure`）**100% 离线原样原子落盘**，零网络请求、不篡改 URL；主动探活（`⚡ 检测` / `verify`）与图形界面 **7 项协议深度体检**全程**纯内存只读**，一次查清中转站冷建连握手、5 路并发限流、隐式前缀与输入 Token 虚报、System + 原生 Tool Call、PNG 多模态看图、真/假 SSE 流式缓冲，以及真实 TTFT + 零脚本隔离画布现场生成**骑车鹈鹕 SVG**（支持一键复制脱敏诊断报告）。
- **先验签后执行，按需退出不留痕**：安装包、脚本与自更新强制执行 SHA-256 / SHA-512 / Apple `codesign` 校验、严格 SemVer 2.0.0 防降级与防 HTTPS 降级重定向；日志与 `doctor --json` 自动打码脱敏。卸载前强制核对精确副本路径与影响范围，点谁卸谁；执行 `agent-onboard uninstall --target self` 可仅移除工具本体。

<details>
<summary>查看 7 项协议深度体检与鹈鹕 SVG 沙箱界面预览</summary>

<p align="center">
  <img src=".github/assets/gui-audit.png" alt="agent-onboard 7 项协议深度体检与鹈鹕 SVG 沙箱画布预览" width="720"><br>
  <sub>7 项协议深度体检界面（左侧鹈鹕为示意画布，实际检测时由目标模型现场生成）</sub>
</p>

</details>

---

## 命令参考

| 命令 | 说明 |
| --- | --- |
| `agent-onboard` | Windows 双击打开原生 WebView2 图形工作台（自动兜底 Edge `--app`）；终端运行或加 `--cli` 打开中英双语 CLI 菜单 |
| `agent-onboard gui` | 显式启动本地回环 Web GUI 工作台（Windows） |
| `agent-onboard doctor [--json] [--target <id>]` | 纯只读环境诊断（系统、代理、时钟、镜像、Node.js 与各助手状态；`--json` 输出脱敏结构化报告；`doctor` / `install` / `login` / `configure` / `verify` 的 `--target` 均兼容 `--agent` 别名及 `codex\|claude\|agy` 简写） |
| `agent-onboard install [--target <id>]` | 安装指定目标及必需依赖（`--version <ver>` 支持托管 npm CLI 安装指定历史版本），零触碰用户配置文件 |
| `agent-onboard login [--target <id>]` | `<10ms` 切回已有官方 OAuth 会话（自动快照当前 API Key），或经 3.5s 预检后发起官方登录（`--relogin`、`--device-auth`、`--prepare-only`） |
| `agent-onboard configure [--target <id>]` | 100% 离线原样写入 API Key 配置（`--base-url`、`--model`、`--auth-mode <x_api_key\|bearer>`、`--yes`） |
| `agent-onboard verify [--target <id>]` | 纯内存只读探活：URL/双鉴权探测、模型列表拉取、极小额真实对话及 HTTP 402/额度诊断（`--base-url`、`--model`、`--auth-mode`；`--allow-insecure-http` 仅限受控测试环境显式放行明文 HTTP） |
| `agent-onboard uninstall --target <id> [--yes]` | 逐项精准卸载单个程序（专用 `--target` 范围：`codex-cli`、`codex-app`、`claude-cli`、`antigravity-cli`、`node`、`git`、`pwsh`、`wt` 或 `self`；或改用互斥的 `--agent` 仅卸载助手） |
| `agent-onboard update [--check] [--manifest <URL>]` | SemVer 2.0.0 防降级与 SHA-256 校验的工具本体自更新 |
| `agent-onboard version` | 输出版本号、Git 提交哈希与构建时间 |

---

## 常见问题

<details>
<summary><strong>1. 与 CC Switch 有什么区别？两者冲突吗？</strong></summary>

定位互补，互不冲突。[`CC Switch`](https://github.com/farion1231/cc-switch) 是优秀的**日常多供应商中控台**（常驻托盘、本地跨协议代理路由、数十家预设渠道高频热切及 MCP / Skills / Prompts 统一管理），前提是本机环境和客户端已装好；`agent-onboard` 专注**从 0 到 1 的环境安装与验真层**（免权安装 Node / Git Bash / Win & Mac Codex App、镜像竞速与死代理恢复、7 项纯内存协议体检），单文件零常驻、零代理、零内置渠道。你可以先用 `agent-onboard` 把底层装干净后搭配 `CC Switch` 日常使用，甚至随时执行 `agent-onboard uninstall --target self` 只卸本体。

</details>

<details>
<summary><strong>2. 会导致 Claude / ChatGPT / Google 封号，或上传我的 API Key 吗？</strong></summary>

工具本身不引入第三方反代封号风险（不提取或转发 OAuth 凭证、不拦截代理对话流量、无共享号池），但任何本地安装器都无法替你的网络 IP、支付方式或官方条款合规性兜底。代码 MIT 开源、零遥测、零内置商业中转，仅在你主动查新、下载或探活时发起对应请求；API Key 只保存在本机标准配置文件与用户私密档案库中，日志自动脱敏。

</details>

<details>
<summary><strong>3. Windows 提示 SmartScreen「未知发布者」怎么办？</strong></summary>

社区发布版暂未购买商业代码签名证书，新版本积累下载信誉前可能触发 SmartScreen 提示（点击「更多信息」→「仍要运行」）。所有正式版均由公开 [GitHub Actions 工作流](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) 从 Git Tag 直接构建，请认准 `github.com/dingjiai/agent-onboard/releases` 或 `get.dingjiai.com`，并对照 `checksums.txt` 校验 SHA-256，或直接用 Go 1.23+ 从源码编译。

</details>

<details>
<summary><strong>4. 需要装 WSL 或开 VPN 吗？Claude Code 在 Windows 提示缺少 Git Bash 怎么解决？</strong></summary>

无需 WSL，也无需管理员权限。Node.js、npm、PortableGit、PowerShell 7 下载走内置国内外多源镜像竞速，通常无需 VPN；但**下载 Antigravity CLI、使用官方 OAuth 登录或请求海外锁区接口**仍需合规网络。若缺少 Git Bash，在图形工作台 Claude Code 页面点击推荐依赖 `+ Git` 即可免权托管 PortableGit，启动终端时会自动在内存中注入 `CLAUDE_CODE_GIT_BASH_PATH`。

</details>

<details>
<summary><strong>5. 为什么第三方中转站能回「你好」，实际写代码却卡死或报错？</strong></summary>

部分低质量中转存在伪流式缓冲、吞 System Prompt、破坏原生 Tool Call、不支持多模态图片、并发排队或静默注入长前缀虚报输入 Token。在图形工作台点击「⚡ 检测」后展开「检测更多细节」，即可零写盘跑完 7 项协议深度体检并生成脱敏报告。

</details>

---

## 构建、安全与致谢

- **从源码构建**：需 **Go 1.23+**（[`go.mod`](go.mod) 仅 4 个直接依赖），执行 `go vet ./...` 与 `go test -race -count=1 ./...`；架构边界、贡献规范与发版流程见 [CONTRIBUTING.md](CONTRIBUTING.md)。
- **安全上报**：如发现安全隐患，请通过 [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) 私密提交，切勿在公开 Issue 粘贴真实密钥。
- **致谢与声明**：感谢 [LINUX DO](https://linux.do/) 社区伙伴的实测反馈、[CC Switch](https://github.com/farion1231/cc-switch) 的多供应商管理开源实践、[`go-webview2`](https://github.com/wailsapp/go-webview2) / [`go-toml/v2`](https://github.com/pelletier/go-toml) / [`basecoat`](https://basecoatui.com/)，以及 [Simon Willison](https://simonwillison.net/) 推广的鹈鹕骑车 SVG 基准。OpenAI Codex、Anthropic Claude Code、Google Antigravity 及各运行时归各自官方所有；本项目以 [MIT 协议](LICENSE) 开源（© 2026 DingJiaAI）。
