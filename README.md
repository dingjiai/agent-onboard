<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**把 AI 编程助手从 0 到 1 装顺、配通、验真，用完即走。**

简体中文 (当前) | [English](README.en.md)

免 WSL · 免管理员 · 免预装 Node.js · 一行命令即开 · 多源镜像竞速 · 零常驻 · 零内置商业中转

[官网指引](https://get.dingjiai.com) · [解决什么痛点](#我们确确实实解决了什么痛点) · [与 CC Switch 的区别](#与-cc-switch-及手动折腾有什么不同) · [快速开始](#快速开始) · [命令一览](#命令一览) · [常见问题](#常见问题) · [致敬与致谢](#致敬与致谢) · [从源码构建](#从源码构建)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#支持的助手与平台)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` 是一个开源、单文件、**按需打开、用完即走**的 AI 编程助手部署与环境治理工作台。

它专注于帮你把 **OpenAI Codex（CLI / 桌面端）**、**Anthropic Claude Code** 和 **Google Antigravity CLI** 从零装顺、配通、验明中转接口真伪、管好升级并干净卸载——哪怕你从未打开过终端，也**不需要 WSL、不需要管理员权限、不需要预装 Node.js**，运行时依赖内置多源镜像竞速。

> **小工具的体量，工业级的可靠性，消费级的易用性。**
> **Windows 双击打开图形工作台，终端 / macOS / Linux 一行命令即开交互菜单**（免手动下载解压，后台自动校验 SHA-256 后运行）。无后台常驻进程、无本地代理劫持、无内置商业渠道或推广链接、零遥测。装好之后你几个月不再打开它——甚至只把它自己卸载掉、留下干净的助手环境——同样算它完成了使命。

<table align="center">
  <tr>
    <td align="center" width="44%">
      <img src=".github/assets/gui-codex.png" alt="agent-onboard Windows 图形工作台预览" width="320"><br>
      <sub><b>Windows 图形工作台</b>（桌面 App 与 CLI 并列切换 · 官方与 API Key 双轨）</sub>
    </td>
    <td align="center" width="56%">
      <img src=".github/assets/cli-menu.png" alt="agent-onboard 跨平台终端交互菜单预览" width="440"><br>
      <sub><b>跨平台命令行菜单</b>（Windows / macOS / Linux · 一行命令即开）</sub>
    </td>
  </tr>
</table>
<p align="center"><sub>预览图基于脱敏演示数据渲染，不含真实路径、域名或密钥。</sub></p>

---

## 我们确确实实解决了什么痛点

### 1. 装不上、环境脏：告别 Node 版本打架、PATH 失效、缺 Git Bash 与管理员提权
- **免 WSL、免管理员、免预装 Node.js**：所有托管运行时与助手仅装在当前用户目录（Windows `%LOCALAPPDATA%\agent-onboard`，macOS `~/Library/Application Support/agent-onboard`，Linux `~/.config/agent-onboard`），只维护用户级 `PATH`。
- **尊重已有环境，绝不偷偷覆盖**：检测到本机已有符合版本要求的 Node.js（Codex `>=18` / Claude `>=22`）直接复用，不重复装第二份；本机已有外部安装的 CLI 绝不静默接管，仅在用户显式点击「另装并切换」后才保留原版并切换入口。
- **专治 Windows / macOS 安装顽疾**：
  - **Claude Code 缺 Git Bash**：自动探测系统 Git Bash；缺失时在界面点一下 `+ Git` 即可免权装好便携版 PortableGit，启动 Claude Code 终端时**仅在子进程内存动态注入 `CLAUDE_CODE_GIT_BASH_PATH`**，绝不往 `~/.claude/settings.json` 写死易失效的路径。
  - **Codex Desktop App 难装**：Windows 下支持 4 级免管理员自动安装（微软 CDN / winget / OpenAI CDN / Store），绕开商店打不开或 LTSC 报错；**macOS Apple Silicon** 支持免 root 从官方 Sparkle 源装到 `~/Applications/Codex.app`，强制校验 Apple Developer ID 签名、`TeamIdentifier` 与 `com.openai.codex`（绝不误伤普通 `ChatGPT.app`）。
  - **Antigravity CLI（`agy`）**：原生单文件安装（SHA-512 校验），**零 Node.js 依赖**。
  - **按需升级终端体验**：Windows 下可一键选装便携版 PowerShell 7（`pwsh`）与 Windows Terminal（`wt`），启动 CLI 时自动优先现代终端。

### 2. 下载慢、弱网超时、残留死代理卡死终端
- **多源并发镜像竞速与故障回退**：内置 Node.js、npm、PortableGit、PowerShell 7 国内外多镜像池，自动择优与切换，运行时下载通常无需 VPN，也无需手动折腾换源。（Antigravity CLI、官方登录与锁区接口仍需合规网络。）
- **自动识别坏死系统代理**：关掉代理软件后残留无效端口导致命令行卡死？程序会自动识别并切回直连，不卡终端。
- **弱网断点续传 + 自动清缓存**：下载支持断点续传并按平台强制校验（SHA-256 / SHA-512 / Apple Developer ID `codesign`），安装后自动清理临时安装包与 `npm-cache`，长期使用不膨胀磁盘。

### 3. 手改 JSON / TOML 步步踩坑：官方登录不打架、首启无英文/提权劝退弹窗
- **官方账号与第三方 API Key `<10ms` 无损秒切**：Codex 第三方密钥物理隔离在 `~/.codex/config.toml` 中，**零触碰官方 `~/.codex/auth.json`**；切换时自动把当前 API Key 快照进本地私密保险箱（当前用户专属目录，macOS/Linux 设 `0600` 权限），官方 OAuth 与第三方 API Key 毫秒级互切，无需反复重登或重抄密钥。
- **登录前预检与冲突预警**：官方登录前内置 3.5 秒连通性/锁区预检；只读扫描 Windows 注册表及环境变量冲突（例如旧的 `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` 覆盖了配置文件），一眼看出问题并附带清理命令。
- **开箱免踩坑预设（绝不覆盖你的自定义）**：按“未配置才写入”原则提供高频首启优化——例如给 Codex 配好 Windows 免管理员沙箱（`unelevated`）、工作区写入边界（`workspace-write`）与 `CLAUDE.md` / `GEMINI.md` 跨助手规则兜底；给 Claude Code 自动跳过首次英文登录向导、信任工作区、可选预设中文回复语言、推理强度及 Opus / Sonnet / Haiku 分档模型映射；遇到语法损坏的旧配置文件自动保留 `.corrupt` 抢救后再重建。

### 4. 第三方中转站水太深：先纯内存验明正身，绝不把好配置写坏
- **保存与检测严格分离**：
  - **保存配置（Save / `configure`）= 100% 离线原样落盘**：零网络请求、绝不偷偷改写你的 BaseURL，原子提交并在多文件出错时自动回滚。
  - **主动探活（`⚡ 检测` / `verify`）= 100% 纯内存只读**：绝不修改任何磁盘配置文件。自动试探 URL `/v1` 补全与 `x-api-key` / `x-goog-api-key` / `Bearer` 双鉴权，拉取模型列表，发一次极小额真实对话并精准诊断 HTTP 402 / 余额 / 模型不匹配。
- **7 项协议深度体检 + 动态骑行鹈鹕 SVG 沙箱画布（Windows 图形工作台「检测更多细节」）**：专治中转站“表面能回你好，一写代码就崩”的隐蔽暗坑——全程只读，一次性查清：
  1. **网络建连握手**：DNS / TCP / TLS 冷建连耗时与抖动
  2. **5 路微并发能力**：排查单号排队、隐性限流与 429
  3. **输入计费与隐式提示**：检查极短对话是否被静默注入长前缀或虚报输入 Token
  4. **System + 原生工具调用**：验证系统提示词透传与原生 Tool Call 协议是否完整
  5. **原生多模态看图**：发送内联 PNG 验证图片输入链路是否真通
  6. **原生 SSE 流式输出**：抓出伪流式缓冲与中途长卡顿
  7. **真首字延迟、速度与输出计费**：实测 TTFT 与吐字速度，让模型现场在零脚本隔离画布里画一只**骑车鹈鹕 SVG**，一眼看出中转站是否偷换弱模型或假流式，并支持**一键复制脱敏体检报告给 AI 解读**

<p align="center">
  <img src=".github/assets/gui-audit.png" alt="agent-onboard 7 项协议深度体检与鹈鹕 SVG 沙箱画布示意" width="760"><br>
  <sub>7 项协议深度体检界面预览（左侧鹈鹕为示意画布，实际运行时由目标模型现场生成）</sub>
</p>

### 5. 请神容易送神难：零常驻、零代理、点谁卸谁、支持只卸自己
- **按需打开，不留尾巴**：没有系统托盘常驻进程，不劫持本地代理端口，客户端直接连接你配置的目标地址。
- **点谁卸谁，绝不连坐**：卸载前强制核对精确副本路径、版本与影响范围，只删除选中的单个程序及其独占 `PATH`；卸掉最后一个助手也不会擅自删掉你的 Node.js、Git 或任何配置文件与 API Key。
- **可随时卸载工具本体并保留全部成果**：执行 `agent-onboard uninstall --target self`（或在设置里选卸载 **agent-onboard**），只移除工具本身，你装好的助手、依赖、配置与密钥全部原封不动继续使用。

---

## 与 CC Switch 及手动折腾有什么不同

社区常见的 **`CC Switch`** 是非常优秀的**日常多供应商配置与路由中控台**，而 `agent-onboard` 解决的是**不同阶段、不同维度的问题**——两者定位互补，互不冲突：

| 对比维度 | 传统手动折腾 | CC Switch 等日常多供应商中控台 | **agent-onboard** |
| --- | --- | --- | --- |
| **核心定位** | 查教程、装环境、手改配置 | **装好之后每天用**：多中转商高频热切、跨协议本地代理转发、MCP / Skills / Prompts 统一管理 | **从 0 到 1 装顺、配通、验真、管升级与干净卸载**；按需打开、用完即走 |
| **安装助手与运行依赖** | 手动装 WSL / Node / Git Bash / 配 PATH，极易踩坑 | 不负责安装 Node / Git / 终端或助手客户端本体（默认已装好） | **核心强项**：免 WSL 免权一键托管便携 Node / Git / `pwsh` / `wt` 与三大助手（含 Win / Mac Codex App） |
| **镜像与死代理治理** | npm / GitHub 频繁超时，坏代理卡死难排查 | 偏重 API 请求路由与测速 | **运行时多源镜像竞速 + Windows 死代理回退直连 + 断点续传 + 登录锁区预检** |
| **后台形态与侵入性** | 无后台，但残留难清理 | 常驻系统托盘 + 本地代理端口转发 + SQLite 配置库 | **单文件、零常驻后台、零本地代理劫持**；助手直连目标接口 |
| **商业中立性** | 取决于所看教程 | 内置数十家厂商/中转预设与快捷导入生态，适合多供应商切换 | **零内置商业渠道、零推广/返佣、零遥测**；只允许自带 BaseURL 与 Key，官方与第三方平等展示 |
| **中转站协议验真** | 靠手动写代码踩雷 | 侧重连通性与测速 | **快检 + 7 项协议深度体检**（并发、虚报输入 Token、System/Tool Call、看图、真/假 SSE、TTFT + 动态鹈鹕 SVG 沙箱） |
| **卸载与退出成本** | 全局 npm 与系统 PATH 难清干净 | 卸载工具本体与配置库 | **逐项核对精确副本卸载**；支持只卸 `agent-onboard` 本体，完整保留所有助手、依赖与配置 |

> **怎么选？**
> - 刚上手、不想折腾环境、被 Node / Git Bash / PATH / 微软商店 / 死代理卡住，或想要一个**极简零常驻、纯中立、能深度验货中转站**的工具 → 用 **`agent-onboard`**。
> - 客户端都已装好，日常需要在**十几家中转商之间高频切换、跑跨协议本地代理、统一管 MCP / Skills / Prompts** → 继续配合 **`CC Switch`**。你完全可以先用 `agent-onboard` 把底层环境干净装好，再自由搭配任何工具。

---

## 支持的助手与平台

| 目标 (`target_id`) | 客户端 | 必需依赖 | 支持平台 | 配置与认证说明 |
| --- | --- | --- | --- | --- |
| `codex-cli` | OpenAI Codex CLI (`@openai/codex`) | Node.js `>=18` | Windows / macOS / Linux | 第三方 Key 物理隔离在 `~/.codex/config.toml`（不碰 `auth.json`），支持官方 OAuth / 设备码登录与 `<10ms` 秒切 |
| `codex-app` | OpenAI Codex Desktop App | 无额外依赖 | Windows 10/11 · macOS Apple Silicon (`arm64`, macOS 13+) | Windows 4 级免权 Store/MSIX 安装；macOS 免 root 落盘 `~/Applications/Codex.app` 并强制 Apple Developer ID `codesign` 验签；与 `codex-cli` 共用 `~/.codex` |
| `claude-cli` | Anthropic Claude Code (`@anthropic-ai/claude-code`) | Node.js `>=22` | Windows / macOS / Linux | 写入 `~/.claude/settings.json` 与 `~/.claude.json`，支持 `x-api-key` / `Bearer` 双鉴权与 Opus/Sonnet/Haiku 分档映射；Windows 启动时内存动态注入 `CLAUDE_CODE_GIT_BASH_PATH` |
| `antigravity-cli` | Google Antigravity CLI (`agy`) | **无（零 Node.js）** | Windows / macOS / Linux | 原生单文件（SHA-512 校验）；原生写入 `~/.gemini/config/config.json`（macOS/Linux `0600`，与桌面端/IDE 共用，不污染环境变量/Shell RC），支持 Gemini 双鉴权探活与官方/Key 秒切 |

- **Windows 推荐依赖（按需独立托管，不阻塞主程序安装与启动）**：便携版 **Git for Windows**（`git`）、便携版 **PowerShell 7**（`pwsh`）、**Windows Terminal**（`wt`）。
- **交互形态**：
  - **Windows 10/11（`amd64` / `arm64`）**：双击 `agent-onboard.exe` 打开原生 WebView2 图形工作台（自动兜底 Edge `--app`），终端运行或传 `--cli` 进入中英双语模块化 CLI 主菜单。
  - **macOS & Linux（`amd64` / `arm64`）**：免 `sudo`/`root` 终端交互 CLI，自动托管便携版 Node.js `.tar.gz` 与可完整移除的 `# >>> agent-onboard >>>` Shell PATH 围栏块。

---

## 快速开始

### 方式一：Windows PowerShell 一键运行（推荐）

```powershell
irm https://get.dingjiai.com | iex
```

在浏览器访问 `https://get.dingjiai.com` 会看到双语指引页；如果想先审阅完整脚本，请直接打开 [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1) / [`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh) 或本仓库 [`scripts/install.ps1`](scripts/install.ps1)、[`scripts/install.sh`](scripts/install.sh)。

<details>
<summary>Windows 兜底入口与无交互自动化示例</summary>

**直接脚本入口**：

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**DNS 受阻时使用 DoH 兜底（Windows 11 / `curl 7.62+`）**：

```powershell
curl.exe --proto =https --proto-redir =https -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

**无交互安装与离线配置（密钥仅通过环境变量传入）**：

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent codex
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent codex --yes --base-url https://api.example.com/v1
# Claude Code 示例：
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent claude
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent claude --yes --base-url https://api.anthropic.example.com
```

</details>

### 方式二：macOS 与 Linux 一键安装（免 root）

```sh
curl --proto =https --proto-redir =https -fsSL https://get.dingjiai.com/install.sh | sh
```

适用于 macOS（Apple Silicon / Intel）与 Linux（`amd64` / `arm64`），全程无需 `sudo`。自动校验 64 位 SHA-256，安装至用户目录并写入可安全移除的 Shell PATH 围栏块，随后启动交互主菜单（CI 静默安装可传 `--no-launch`）。

### 方式三：直接下载单文件 / `.zip`

前往 [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) 下载对应平台文件：
- **Windows**：`agent-onboard.exe` / `agent-onboard-x64.zip`（`amd64`）、`agent-onboard-arm64.exe` / `agent-onboard-arm64.zip`（`arm64`）
- **macOS**：`agent-onboard-darwin-arm64`（Apple Silicon）、`agent-onboard-darwin-amd64`（Intel）
- **Linux**：`agent-onboard-linux-amd64`、`agent-onboard-linux-arm64`

Windows 下直接双击 `agent-onboard.exe` 即可打开图形工作台，或在 PowerShell 运行 `.\agent-onboard.exe`。

> [!TIP]
> 无交互脚本请通过环境变量 `AGENT_ONBOARD_API_KEY` 传入密钥；程序会主动拒绝 `-k`、`--api-key`、`--token` 等明文命令行参数，避免泄露到终端历史与进程列表。

> [!NOTE]
> **Windows SmartScreen 提示**：社区发布版暂未购买代码签名证书，首次运行可能弹出 SmartScreen 提示（点击「更多信息」→「仍要运行」）。可随时对照 GitHub Releases 中的 `checksums.txt` 核验 SHA-256。

---

## 命令一览

| 命令 | 说明 |
| --- | --- |
| `agent-onboard` | Windows 双击打开原生 Web GUI 工作台；终端运行打开中英双语模块化 CLI 主菜单（`--cli` 强制终端模式） |
| `agent-onboard gui` | 显式启动本地回环 Web GUI 工作台（Windows） |
| `agent-onboard doctor [--target <id>]` | 只读环境诊断（系统、代理、时钟、镜像、Node.js、各助手与 Windows 推荐工具；支持 `codex\|claude\|agy` 简写与 `--agent`） |
| `agent-onboard doctor --json [--target <id>]` | 输出结构化、不含任何密钥的 JSON 诊断结果（`schema_version: 3`） |
| `agent-onboard install [--target <id>]` | 安装必需依赖与指定目标（`codex-cli\|codex-app\|claude-cli\|antigravity-cli`），**零触碰**用户配置文件 |
| `agent-onboard login [--target <id>]` | 本地已有官方 OAuth 会话时 `<10ms` 秒切回官方账号（当前 API Key 自动快照入库）；否则经 3.5s 预检后启动官方登录（支持 `--relogin`、`--device-auth`、`--prepare-only`） |
| `agent-onboard configure [--target <id>]` | **100% 离线原样写入**目标 API Key 配置（`--base-url`、`--model`、`--auth-mode <x_api_key\|bearer>`、`--yes`） |
| `agent-onboard verify [--target <id>]` | **纯内存只读**两阶段探活（URL/鉴权自动探测 + 模型列表 + 极小额真实对话与 402/额度诊断；支持 `--base-url`、`--model`、`--auth-mode`、`--allow-insecure-http`） |
| `agent-onboard uninstall --target <id>` | 逐项精准卸载单个程序：`codex-cli`、`codex-app`、`claude-cli`、`antigravity-cli`、`node`、`git`、`pwsh`、`wt` 或 `self`（终端可省略目标从菜单选择，脚本需配 `--yes`） |
| `agent-onboard update` | 严格 SemVer 2.0.0 防降级、逐跳 HTTPS 重定向校验与 SHA-256 验签的自更新（`--check`、`--manifest <URL>`） |
| `agent-onboard version` | 输出版本号、提交哈希与构建时间 |

<p align="center">
  <img src=".github/assets/cli-doctor.png" alt="agent-onboard doctor 只读环境诊断输出预览" width="600"><br>
  <sub><code>agent-onboard doctor</code> 只读环境诊断示意输出（支持 <code>--json</code> 输出脱敏结构化报告）</sub>
</p>

---

## 安全、隐私与信任原则

- **零遥测、零内置商业中转、MIT 开源**：除非你主动点击查新、下载或探活，程序不向外发送任何数据；所有正式发布版均由公开 [GitHub Actions 构建记录](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) 从 Git Tag 直接构建并发布 `checksums.txt`。
- **普通权限运行，密钥只留本地并自动打码**：正常使用不弹窗提权；明文密钥参数与内嵌 `user:pass@` 的 URL 会被直接拒绝，公网明文 `http://` 网关须二次确认。API Key 仅保存在本机标准配置文件与当前用户专属目录的本地保险箱（`<AppHome>/profiles`，macOS/Linux 设 `0600` 权限），日志、报错与 `doctor --json` 自动打码脱敏。
- **按平台先校验后执行**：主程序、运行时包、安装脚本与自更新强制校验 64 位 SHA-256（Antigravity CLI 校验 SHA-512，macOS `Codex.app` 离线校验 Apple Developer ID `codesign --verify --deep --strict` + `TeamIdentifier` + `com.openai.codex`），同时执行严格 SemVer 2.0.0 防降级与防 `https://` → `http://` 重定向降级。
- **不改坏原配置，不越权**：安装/卸载永不触碰用户配置；配置写入采用无损合并（保留未知字段、Hooks 与插件）、原子替换与失败回滚，损坏文件先留 `.corrupt`（不另建初始配置备份/还原库）。仅在你明确确认卸载 Windows 系统目录原有软件时按需弹出 UAC。
- **安全漏洞上报**：请通过 [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) 私密反馈，切勿在公开 Issue 粘贴真实密钥。

---

## 常见问题

<details>
<summary><strong>1. 用 agent-onboard 会导致 Claude / ChatGPT / Google 封号吗？</strong></summary>

**工具本身不引入第三方代理封号风险，但不承诺「绝不封号」。** 它只帮你安装官方原版客户端、写入本地标准配置文件，不提取或转发你的 OAuth 登录态，不拦截或转发助手与官方服务之间的对话流量，也不提供共享号池或本地反代。账号安全仍取决于你自己的网络 IP、支付方式及是否遵守官方条款。

</details>

<details>
<summary><strong>2. 会偷偷上传我的 API Key、收集遥测或内置商业中转吗？</strong></summary>

不会。代码 MIT 开源、零遥测、零内置商业中转；除非你主动点击查新、下载或检测，程序不向外发任何请求。API Key 仅保存在本机标准配置文件与当前用户专属目录的本地保险箱（macOS/Linux 设 `0600` 权限）中，日志与诊断 JSON 自动打码脱敏。

</details>

<details>
<summary><strong>3. 不放心直接运行 <code>irm | iex</code> 或 <code>curl | sh</code> 怎么办？</strong></summary>

请先在浏览器打开完整脚本 [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1) 或 [`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh)（直接打开根域名 `get.dingjiai.com` 显示的是网页指引），或在 GitHub 查看 [`scripts/install.ps1`](scripts/install.ps1) 与 [`scripts/install.sh`](scripts/install.sh)。你也可以直接去 [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) 下载单文件并对照 `checksums.txt` 核验 SHA-256，对照公开 GitHub Actions 构建记录，或自行用 Go 1.23+ 从源码编译。

</details>

<details>
<summary><strong>4. Windows 弹 SmartScreen「未知发布者」或杀软报警是木马吗？</strong></summary>

社区发布版目前暂未购买代码签名证书，新版本在积累下载信誉前可能触发 Windows SmartScreen 提醒。请确认下载来源仅为 `github.com/dingjiai/agent-onboard/releases` 或 `get.dingjiai.com`，并核对 `checksums.txt` 中的 SHA-256 校验值。

</details>

<details>
<summary><strong>5. 会不会覆盖我现有的配置、Hooks、插件或全局环境变量？</strong></summary>

不会。安装与卸载不碰配置文件；保存 API Key 采用无损合并，保留你原有的未知字段、Hooks 和插件，损坏文件先留 `.corrupt`。Codex 第三方 Key 物理隔离在 `config.toml`（不碰 `auth.json`），切换到官方登录时原 API Key 会自动快照进本地保险箱，支持 `<10ms` 互切；Windows 仅修改当前用户 `PATH`，`CLAUDE_CODE_GIT_BASH_PATH` 仅在启动时内存注入。

</details>

<details>
<summary><strong>6. 官方登录与第三方 API Key 怎么选？需要开 VPN 或装 WSL 吗？</strong></summary>

两者并列独立，本工具不内置额度也不售卖 Key。Windows 安装无需 WSL 和管理员权限（均位于 `%LOCALAPPDATA%\agent-onboard`）。下载 Node/Git/pwsh 等运行时内置国内外多镜像竞速，一般无需 VPN；但<strong>下载 Antigravity CLI、使用官方账号登录或访问锁区接口</strong>仍需你自己具备合规网络环境。

</details>

<details>
<summary><strong>7. 已经用了 CC Switch 还需要吗？能只卸载 agent-onboard 保留助手吗？</strong></summary>

两者互补。`CC Switch` 擅长装好后的日常多供应商切换、跨协议代理和 MCP/Prompt 管理；`agent-onboard` 负责从 0 到 1 免坑安装依赖与客户端（含 Win/Mac Codex App）、死代理回退和 7 项纯内存协议体检。两者可并存，也可运行 `agent-onboard uninstall --target self`（或在卸载窗口选 **agent-onboard**）只卸本体，完整保留助手、依赖、配置与密钥。

</details>

<details>
<summary><strong>8. Claude Code 在 Windows 报错缺少 Git Bash 怎么解决？</strong></summary>

`agent-onboard` 会自动检测系统已有的 Git Bash；如果缺失，在图形工作台 Claude Code 页面的「推荐依赖」里点一下 `+ Git` 即可免权装好便携版 PortableGit。通过工作台启动终端时，仅在子进程内存中动态注入 `CLAUDE_CODE_GIT_BASH_PATH`，绝不向 `~/.claude/settings.json` 写死路径。

</details>

<details>
<summary><strong>9. 为什么第三方中转站能回「你好」，一写代码就崩或卡死？</strong></summary>

很多低质量中转存在假流式缓冲、吞掉 System Prompt、破坏原生 Tool Call、不支持多模态图片、单号排队或静默注入长前缀虚报输入 Token。在图形工作台点「⚡ 检测」后再点「检测更多细节」，可零写盘跑完 7 项协议体检（含骑车鹈鹕 SVG 画布），一眼辨真伪并复制脱敏报告给 AI 解读。

</details>

---

## 从源码构建

需要 **Go 1.23+**（[go.mod](go.mod) 仅 4 个直接依赖）：

```powershell
go vet ./...
go test -race -count=1 ./...
```

包目录结构、贡献规范、验证门禁与发版清单见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 致敬与致谢

- **致敬 [LINUX DO](https://linux.do/) 社区**：感谢社区伙伴长期以来在 AI 编程工具安装排障、网络环境治理与中转实测上的真诚分享与反馈。欢迎大家在社区交流使用体验、提交 Bug 或挑刺改进。
- **致敬 [CC Switch](https://github.com/farion1231/cc-switch)**：感谢 `farion1231/cc-switch` 在日常多供应商管理、跨协议路由与配置切换上的优秀开源实践；社区关于凭证安全与配置覆盖的讨论也为本项目明确边界提供了宝贵参考。
- **开源依赖与灵感**：感谢 [`go-webview2`](https://github.com/wailsapp/go-webview2)、[`go-toml/v2`](https://github.com/pelletier/go-toml)、[`basecoat`](https://basecoatui.com/) 等开源项目；7 项体检中的「骑自行车鹈鹕 SVG」测试灵感源自 [Simon Willison](https://simonwillison.net/) 推广的经典 LLM SVG 基准。
- **上游项目声明**：OpenAI Codex、Anthropic Claude Code、Google Antigravity 以及 Node.js、Git for Windows、PowerShell 7、Windows Terminal 均归各自官方项目所有。本项目仅提供本地安装与环境治理工具，不修改、不内置也不转售任何上游服务。

## 开源协议

[MIT](LICENSE) © 2026 DingJiaAI
