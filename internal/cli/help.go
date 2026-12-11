package cli

import (
	"fmt"
	"io"
	"runtime"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func printVersion(w io.Writer, ver, commit, date string) {
	if w == nil {
		return
	}
	if ver == "" {
		ver = "0.1.0-dev"
	}
	extra := ""
	if commit != "" && commit != "none" {
		extra = " commit=" + commit
	}
	if date != "" && date != "unknown" {
		extra += " date=" + date
	}
	fmt.Fprintf(w, "agent-onboard %s (%s/%s)%s\n", ver, runtime.GOOS, runtime.GOARCH, extra)
}

func renderHelp(w io.Writer, topic CommandKind) {
	if w == nil {
		return
	}
	switch topic {
	case CommandDoctor:
		printDoctorHelp(w)
	case CommandInstall:
		printInstallHelp(w)
	case CommandConfigure:
		printConfigureHelp(w)
	case CommandVerify:
		printVerifyHelp(w)
	case CommandWorkspace:
		printWorkspaceHelp(w)
	case CommandUninstall:
		printUninstallHelp(w)
	case CommandUpdate:
		printUpdateHelp(w)
	case CommandNetwork:
		printNetworkHelp(w)
	case CommandLogin:
		printLoginHelp(w)
	case CommandGUI:
		printGUIHelp(w)
	default:
		printRootHelp(w)
	}
}

func printRootHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`agent-onboard — AI 编程助手一键安装与配置工具（开源 · 免管理员 · 智能优选高速源）

用法：
  agent-onboard                  在终端打开模块化主菜单；在 Windows 直接双击启动原生图形界面工作台
  agent-onboard gui              强制启动原生 WebView2 图形界面工作台（自动降级 Edge/浏览器独立窗口）
  agent-onboard --cli            强制使用命令行模式（即使双击启动）
  agent-onboard doctor           只读环境体检（支持 --json 与 --bundle 导出脱敏诊断包）
  agent-onboard install          安装便携版 Node.js/Git Bash（按需）、助手 CLI 并初始化免 Key 平台底座
  agent-onboard network          嗅探本机代理、检测官方锁区并为单个助手绑定代理或直连
  agent-onboard login            清理第三方 Key 冲突并启动官方 OAuth 账号登录
  agent-onboard configure        配置接口地址、API Key 或默认模型（支持 --restore 还原）
  agent-onboard verify           发一条极小消息实测对话是否通畅（会产生极少正常费用）
  agent-onboard workspace        在桌面 AI-Workspace 目录新开终端并启动已安装的 AI 助手
  agent-onboard uninstall        还原配置备份，并彻底卸载本工具安装的环境
  agent-onboard update           检查并更新 agent-onboard 到最新版本
  agent-onboard version          显示版本号

常用选项：
  --agent <名称>                 指定目标助手：codex（默认）或 claude
  --base-url <URL>               提前指定 API 接口地址
  --model <ID>                   手动指定默认模型（不填则自动挑选）
  -h, --help                     显示本帮助信息
  -v, --version                  显示版本号

提示：运行 "agent-onboard <子命令> --help" 可查看该子命令的详细选项。
安全：API Key 仅保存在本机对应助手配置目录，支持交互隐藏输入或环境变量 AGENT_ONBOARD_API_KEY。`, `agent-onboard — One-click installer & configurator for AI coding assistants (Open-source · No admin required · Fast mirrors)

Usage:
  agent-onboard                  Open the modular interactive menu in terminal; double-click on Windows to launch the native GUI workbench
  agent-onboard gui              Launch the native WebView2 GUI workbench (auto-fallback to standalone Edge/browser window)
  agent-onboard --cli            Force CLI mode (even when double-clicked)
  agent-onboard doctor           Read-only environment diagnostics (supports --json and --bundle to export a redacted diagnostic bundle)
  agent-onboard install          Install portable Node.js/Git Bash (as needed), target assistant CLI, and credential-free platform baseline
  agent-onboard network          Sniff local proxies, probe geo-blocking, and bind per-agent proxy or direct mode
  agent-onboard login            Clear conflicting third-party keys and launch official OAuth login
  agent-onboard configure        Configure API base URL, API Key, or default model (supports --restore)
  agent-onboard verify           Send a minimal test message to verify live chat connectivity (incurs a tiny normal API cost)
  agent-onboard workspace        Open a new terminal in Desktop/AI-Workspace and launch the installed AI assistant
  agent-onboard uninstall        Restore configuration backups and completely uninstall environments installed by this tool
  agent-onboard update           Check for and update agent-onboard to the latest version
  agent-onboard version          Show version information

Common Options:
  --agent <name>                 Target assistant: codex (default) or claude
  --base-url <URL>               Pre-specify the API base URL
  --model <ID>                   Manually specify the default model (auto-selected if omitted)
  -h, --help                     Show this help message
  -v, --version                  Show version information

Tip: Run "agent-onboard <subcommand> --help" for detailed options of a subcommand.
Security: API Keys are stored only in the local assistant config directory; use hidden interactive input or the AGENT_ONBOARD_API_KEY environment variable.`))
}

func printGUIHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard gui

启动轻量图形界面工作台（纯本地 127.0.0.1 回环服务 + 随机一次性会话密钥），
在 Windows 下默认打开无边框原生 WebView2 桌面工作台（不可用时自动降级为 Edge/系统浏览器独立窗口），关闭窗口后自动退出且零后台残留。`, `Usage: agent-onboard gui

Launch the lightweight GUI workbench (local-only 127.0.0.1 loopback server + random one-time session token).
On Windows, defaults to a frameless native WebView2 desktop workbench (automatically falling back to a standalone Edge/browser window), exiting with zero background residue when closed.`))
}

func printDoctorHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard doctor [选项]

只读检查系统版本、架构、系统代理、环境健康度、系统时间、磁盘空间、软件源连通性、Node.js 以及已支持 AI 助手（Codex CLI/App、Claude Code）状态，不修改任何文件。

选项：
  --agent <名称>          仅诊断指定助手（不填则诊断全部已支持助手）
  --json                  以机器可读的 JSON 格式输出诊断报告（不输出额外提示文本）
  --bundle                导出脱敏诊断包 ZIP 到桌面（不含 API Key 与敏感配置）
  --bundle-out <路径>     指定脱敏诊断包 ZIP 的输出文件或目录路径（自动启用 --bundle）`, `Usage: agent-onboard doctor [options]

Read-only check of OS version, architecture, system proxy, environment health, system clock, disk space, mirror connectivity, Node.js, and supported AI assistants (Codex CLI/App, Claude Code) without modifying any files.

Options:
  --agent <name>          Diagnose only the specified assistant (diagnoses all supported assistants if omitted)
  --json                  Output the diagnostic report in machine-readable JSON format (no extra prompt text)
  --bundle                Export a redacted diagnostic bundle ZIP to Desktop (excludes API Keys and sensitive configs)
  --bundle-out <path>     Specify output file or directory path for the diagnostic bundle ZIP (implies --bundle)`))
}

func printInstallHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard install [选项]

自动并发竞速优选高速源，按目标包 engines.node 要求部署或升级便携版 Node.js LTS、在 Windows 为 Claude 按需部署 PortableGit Bash，安装指定 AI 助手 CLI 并初始化免 Key 平台安全底座；仅修改当前用户级目录与 PATH。

选项：
  --agent <名称>       指定目标助手：codex（默认）或 claude`, `Usage: agent-onboard install [options]

Automatically race fast mirrors to provision or upgrade portable Node.js LTS per target package engines.node requirements, provision PortableGit Bash on Windows for Claude when needed, install the specified AI assistant CLI, and initialize the credential-free platform baseline — modifying only user-level directories and PATH.

Options:
  --agent <name>       Target assistant: codex (default) or claude`))
}

func printConfigureHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard configure [选项]

配置或还原指定 AI 助手的接入参数（写前自动备份原配置）。

选项：
  --agent <名称>         指定目标助手：codex（默认）或 claude
  --base-url <URL>       指定 API 接口地址
  --model <ID>           手动覆盖自动选择的默认模型
  --restore              还原首次写入前的配置备份
  --force                配合 --restore 使用，忽略手动修改校验强制还原
  --yes                  跳过交互确认（脚本无交互运行时必需）
  --allow-insecure-http  在 --yes 非交互模式下显式允许公网明文 http:// 接口地址`, `Usage: agent-onboard configure [options]

Configure or restore connection settings for the specified AI assistant (automatically backs up existing config before writing).

Options:
  --agent <name>         Target assistant: codex (default) or claude
  --base-url <URL>       Specify the API base URL
  --model <ID>           Manually override the auto-selected default model
  --restore              Restore the configuration backup from before the first write
  --force                Use with --restore to bypass manual-edit check and force restore
  --yes                  Skip interactive confirmation (required for non-interactive scripts)
  --allow-insecure-http  Explicitly allow public plaintext http:// API URLs in --yes non-interactive mode`))
}

func printVerifyHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard verify [选项]

执行纯内存两阶段连通性诊断（网关/鉴权/模型列表 + 极小额真实对话探针，不修改本地配置或备份）。
不传 --base-url 时自动读取当前助手已保存配置；传入 --base-url 时按临时配置做纯内存检测。

选项：
  --agent <名称>         指定目标助手：codex（默认）或 claude
  --base-url <URL>       指定临时待测接口地址（纯内存检测，不写入本地文件）
  --model <ID>           指定待测模型（留空自动挑选）
  --allow-insecure-http  允许公网明文 http:// 接口地址进行检测

安全：禁止通过命令行参数传入 API Key；临时检测请通过环境变量 AGENT_ONBOARD_API_KEY 或交互无回显输入提供密钥。`, `Usage: agent-onboard verify [options]

Run an in-memory two-stage connectivity check (gateway/auth/model list + minimal live chat probe; does not modify local configs or backups).
Without --base-url, reads the current assistant's saved config; with --base-url, tests the temporary config in memory.

Options:
  --agent <name>         Target assistant: codex (default) or claude
  --base-url <URL>       Specify a temporary API URL to test (in-memory only; does not write local files)
  --model <ID>           Specify the model to test (auto-selected if omitted)
  --allow-insecure-http  Allow testing public plaintext http:// API URLs

Security: Passing API Keys via CLI flags is forbidden; for temporary checks, provide the key via AGENT_ONBOARD_API_KEY or hidden interactive input.`))
}

func printWorkspaceHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard workspace [选项]

在桌面创建/打开 AI-Workspace 工作文件夹，并新开带最新托管 PATH 与环境变量的终端窗口启动指定 AI 助手（或直接拉起配套桌面应用）。

选项：
  --agent <名称>       指定目标助手：codex 或 claude（仅安装一个助手时可省略自动选用）
  --client <形态>      可选，指定具体客户端形态（如 codex-app 直接启动桌面端）`, `Usage: agent-onboard workspace [options]

Create/open the Desktop AI-Workspace folder and launch the specified AI assistant in a new terminal with managed PATH and environment variables (or launch the companion desktop app directly).

Options:
  --agent <name>       Target assistant: codex or claude (auto-selected if only one assistant is installed)
  --client <client>    Optional: specify a client form (e.g., codex-app to launch the desktop app directly)`))
}

func printUninstallHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard uninstall [选项]

还原首次写入前的配置备份，并清理 agent-onboard 托管的运行环境、助手 CLI 与用户级 PATH。

选项：
  --target <组件>      仅卸载单个受管组件（codex / codex-app / claude / node / git-bash；不自删工具本体）
  --agent <名称>       仅卸载指定助手（codex / claude；共享 Node 仍有引用时自动保留）
  --all                还原并彻底卸载本机所有已托管助手、运行环境与工具本体
  --yes                跳过交互确认
  --force              忽略防篡改检查，强制还原备份配置`, `Usage: agent-onboard uninstall [options]

Restore configuration backups from before the first write and clean up agent-onboard managed runtimes, assistant CLIs, and user-level PATH.

Options:
  --target <component> Uninstall a single managed component only (codex / codex-app / claude / node / git-bash; keeps agent-onboard itself)
  --agent <name>       Uninstall only the specified assistant (codex / claude; keeps shared Node.js if still referenced)
  --all                Restore and completely uninstall all managed assistants, runtimes, and agent-onboard itself
  --yes                Skip interactive confirmation
  --force              Bypass tamper check and force restore of configuration backups`))
}

func printUpdateHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard update [选项]

检查并更新 agent-onboard 本体（下载前强制验证 SHA-256）。

选项：
  --check             仅检查是否有新版本，不下载替换
  --manifest <URL>    指定自定义更新清单地址`, `Usage: agent-onboard update [options]

Check for and update the agent-onboard binary (enforces SHA-256 verification before replacing).

Options:
  --check             Check whether a newer version is available without downloading or replacing
  --manifest <URL>    Specify a custom update manifest URL`))
}

func printNetworkHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard network [选项]
诊断单个助手的出口锁区与本机代理，或绑定独立代理/直连策略：
  --agent <名称>     目标助手：codex / codex-app / claude
  --proxy <URL>      绑定 HTTP/HTTPS 代理（不支持 SOCKS5）
  --no-proxy <列表>  配合 --proxy 指定绕过列表
  --direct           显式直连模式（可配 --offline-tuning 启用国内直连调优）
  --inherit          恢复跟随系统默认代理
  --json             纯 JSON 输出只读网络诊断报告`, `Usage: agent-onboard network [options]
Diagnose per-agent exit/geo-blocking and local proxies, or bind proxy/direct mode:
  --agent <name>     Target assistant: codex / codex-app / claude
  --proxy <URL>      Bind HTTP/HTTPS proxy (SOCKS5 unsupported)
  --no-proxy <list>  Optional NO_PROXY bypass list (with --proxy)
  --direct           Force direct mode (optional --offline-tuning for domestic gateways)
  --inherit          Restore system/terminal proxy inheritance
  --json             Output read-only network diagnosis as pure JSON`))
}

func printLoginHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard login [选项]
补齐底座、备份并清理冲突第三方 Key 后启动官方 OAuth 登录：
  --agent <名称>     目标助手：codex / codex-app / claude
  --device-auth      Codex 设备码登录（codex login --device-auth）
  --prepare-only     仅清理冲突配置并预检，不拉起登录进程`, `Usage: agent-onboard login [options]
Ensure baseline, clear conflicting third-party keys, and launch official OAuth login:
  --agent <name>     Target assistant: codex / codex-app / claude
  --device-auth      Use device-code auth for Codex (codex login --device-auth)
  --prepare-only     Only clear conflicts and run preflight without launching login`))
}
