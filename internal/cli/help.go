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
		ver = "0.2.0-dev"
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
  agent-onboard install          按目标配方安装必装依赖（Node.js LTS）与目标主程序（零触碰用户配置目录）
  agent-onboard login            清理第三方 Key 冲突并启动官方 OAuth 账号登录
  agent-onboard configure        离线原样保存接口地址、API Key 或默认模型（零联网，支持 --restore 还原）
  agent-onboard verify           发一条极小消息实测对话是否通畅（会产生极少正常费用）
  agent-onboard workspace        在桌面 AI-Workspace 目录新开终端并启动已安装的 AI 助手
  agent-onboard uninstall        逐项卸载已装主程序或依赖（保留用户配置；详见 uninstall --help）
  agent-onboard update           检查并更新 agent-onboard 到最新版本
  agent-onboard version          显示版本号

常用选项：
  --target / --agent <名称>      指定目标：codex-cli（默认）、codex-app、claude-cli 或 antigravity-cli（支持简写 codex / claude / agy）
  -h, --help                     显示本帮助信息
  -v, --version                  显示版本号

提示：运行 "agent-onboard <子命令> --help" 可查看该子命令的详细选项。
安全：API Key 仅保存在本机对应助手配置目录，支持交互隐藏输入或环境变量 AGENT_ONBOARD_API_KEY。`, `agent-onboard — One-click installer & configurator for AI coding assistants (Open-source · No admin required · Fast mirrors)

Usage:
  agent-onboard                  Open the modular interactive menu in terminal; double-click on Windows to launch the native GUI workbench
  agent-onboard gui              Launch the native WebView2 GUI workbench (auto-fallback to standalone Edge/browser window)
  agent-onboard --cli            Force CLI mode (even when double-clicked)
  agent-onboard doctor           Read-only environment diagnostics (supports --json and --bundle to export a redacted diagnostic bundle)
  agent-onboard install          Install required dependencies (portable Node.js LTS) and target app/CLI (zero user config writes)
  agent-onboard login            Clear conflicting third-party keys and launch official OAuth login
  agent-onboard configure        Save API base URL, API Key, or default model offline verbatim (no network requests; supports --restore)
  agent-onboard verify           Send a minimal test message to verify live chat connectivity (incurs a tiny normal API cost)
  agent-onboard workspace        Open a new terminal in Desktop/AI-Workspace and launch the installed AI assistant
  agent-onboard uninstall        Uninstall installed clients or dependencies (preserves user configs; see uninstall --help)
  agent-onboard update           Check for and update agent-onboard to the latest version
  agent-onboard version          Show version information

Common Options:
  --target / --agent <name>      Target: codex-cli (default), codex-app, claude-cli, or antigravity-cli (shorthand: codex / claude / agy)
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

只读检查系统版本、架构、系统代理、环境健康度、系统时间、磁盘空间、软件源连通性、Node.js 以及已支持 AI 助手（Codex CLI/App、Claude Code、Antigravity CLI）状态，不修改任何文件。

选项：
  --agent <名称>          仅诊断指定助手（不填则诊断全部已支持助手）
  --json                  以机器可读的 JSON 格式输出诊断报告（不输出额外提示文本）
  --bundle                导出脱敏诊断包 ZIP 到桌面（不含 API Key 与敏感配置）
  --bundle-out <路径>     指定脱敏诊断包 ZIP 的输出文件或目录路径（自动启用 --bundle）`, `Usage: agent-onboard doctor [options]

Read-only check of OS version, architecture, system proxy, environment health, system clock, disk space, mirror connectivity, Node.js, and supported AI assistants (Codex CLI/App, Claude Code, Antigravity CLI) without modifying any files.

Options:
  --agent <name>          Diagnose only the specified assistant (diagnoses all supported assistants if omitted)
  --json                  Output the diagnostic report in machine-readable JSON format (no extra prompt text)
  --bundle                Export a redacted diagnostic bundle ZIP to Desktop (excludes API Keys and sensitive configs)
  --bundle-out <path>     Specify output file or directory path for the diagnostic bundle ZIP (implies --bundle)`))
}

func printInstallHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard install [选项]

自动并发竞速优选高速源，按目标配方安装或升级必装依赖（便携版 Node.js LTS）与目标主程序；仅修改当前用户级目录与 PATH，绝不读写 ~/.codex 或 ~/.claude（推荐依赖 git / pwsh / wt 可在工作台按需单独安装）。

选项：
  --target / --agent <名称>   指定目标：codex-cli（默认）、codex-app、claude-cli 或 antigravity-cli（支持简写 codex / claude / agy）`, `Usage: agent-onboard install [options]

Automatically race fast mirrors to install or upgrade required dependencies (portable Node.js LTS) and the selected target — modifying only user-level directories and PATH without touching ~/.codex or ~/.claude (recommended dependencies git / pwsh / wt can be installed on demand via the GUI workbench).

Options:
  --target / --agent <name>   Target: codex-cli (default), codex-app, claude-cli, or antigravity-cli (shorthand: codex / claude / agy)`))
}

func printConfigureHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard configure [选项]

离线原样写入或还原指定 AI 助手的接入参数（零网络请求、不改写 URL，写前自动备份原配置）。

选项：
  --agent <名称>         指定目标助手：codex（默认）、claude 或 antigravity（简写 agy）
  --base-url <URL>       指定 API 接口地址（原样写入）
  --model <ID>           指定默认模型（可留空）
  --auth-mode <模式>     Claude 鉴权头模式：x_api_key（默认）或 bearer
  --restore              还原首次写入前的配置备份
  --force                配合 --restore 使用，忽略手动修改校验强制还原
  --yes                  跳过交互确认（脚本无交互运行时必需）`, `Usage: agent-onboard configure [options]

Write or restore connection settings offline verbatim for the specified AI assistant (zero network requests, no URL rewriting, automatic backup before writing).

Options:
  --agent <name>         Target assistant: codex (default), claude, or antigravity (shorthand: agy)
  --base-url <URL>       Specify the API base URL (written verbatim)
  --model <ID>           Specify the default model (optional)
  --auth-mode <mode>     Claude auth header mode: x_api_key (default) or bearer
  --restore              Restore the configuration backup from before the first write
  --force                Use with --restore to bypass manual-edit check and force restore
  --yes                  Skip interactive confirmation (required for non-interactive scripts)`))
}

func printVerifyHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard verify [选项]

执行纯内存两阶段连通性诊断（网关/鉴权/模型列表 + 极小额真实对话探针，不修改本地配置或备份）。
不传 --base-url 时自动读取当前助手已保存配置；传入 --base-url 时按临时配置做纯内存检测。

选项：
  --agent <名称>         指定目标助手：codex（默认）、claude 或 antigravity（简写 agy）
  --base-url <URL>       指定临时待测接口地址（纯内存检测，不写入本地文件）
  --model <ID>           指定待测模型（留空自动挑选）
  --auth-mode <模式>     Claude 鉴权头偏好：x_api_key（默认）或 bearer
  --allow-insecure-http  允许公网明文 http:// 接口地址进行检测

安全：禁止通过命令行参数传入 API Key；临时检测请通过环境变量 AGENT_ONBOARD_API_KEY 或交互无回显输入提供密钥。`, `Usage: agent-onboard verify [options]

Run an in-memory two-stage connectivity check (gateway/auth/model list + minimal live chat probe; does not modify local configs or backups).
Without --base-url, reads the current assistant's saved config; with --base-url, tests the temporary config in memory.

Options:
  --agent <name>         Target assistant: codex (default), claude, or antigravity (shorthand: agy)
  --base-url <URL>       Specify a temporary API URL to test (in-memory only; does not write local files)
  --model <ID>           Specify the model to test (auto-selected if omitted)
  --auth-mode <mode>     Claude auth header hint: x_api_key (default) or bearer
  --allow-insecure-http  Allow testing public plaintext http:// API URLs

Security: Passing API Keys via CLI flags is forbidden; for temporary checks, provide the key via AGENT_ONBOARD_API_KEY or hidden interactive input.`))
}

func printWorkspaceHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard workspace [选项]

在桌面创建/打开 AI-Workspace 工作文件夹，并优先使用 wt.exe + pwsh.exe 新开带最新托管 PATH 与环境变量的终端窗口启动指定目标（或直接拉起 codex-app 桌面端）。

选项：
  --target / --agent <名称>   指定目标：codex-cli / codex-app / claude-cli / antigravity-cli（支持简写 codex / claude / agy；仅安装一个时可省略）`, `Usage: agent-onboard workspace [options]

Create/open the Desktop AI-Workspace folder and launch the specified target in a new terminal (preferring wt.exe + pwsh.exe with managed PATH and env vars), or launch codex-app directly.

Options:
  --target / --agent <name>   Target: codex-cli / codex-app / claude-cli / antigravity-cli (shorthand: codex / claude / agy; auto-selected if only one is installed)`))
}

func printUninstallHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard uninstall [选项]

逐项卸载本机已装主程序、运行依赖（零触碰用户配置文件与密钥）；使用 --all 或 --target self 时还原配置备份并彻底清理用户级 PATH 与程序目录。

选项：
  --target <组件>      逐项卸载单个已装主程序或运行依赖（codex-cli / codex-app / claude-cli / antigravity-cli / node / git / pwsh / wt，仅删程序并保留用户配置；含电脑原有安装，Windows 系统目录按需请求 UAC 管理员授权）或 self（仅在无受管组件残留时还原配置并卸载工具本体）
  --agent <名称>       仅卸载指定主程序并保留用户配置（支持简写 codex / claude / agy）
  --all                全量清理：还原配置备份并卸载全部受管目标、运行依赖与工具本体
  --yes                跳过交互确认
  --force              配合 --all 或 --target self 使用，忽略防篡改检查强制还原备份配置`, `Usage: agent-onboard uninstall [options]

Uninstall individual installed clients or runtime dependencies (zero touches to user config files or keys); pass --all or --target self to restore configuration backups and remove user-level PATH and program directories.

Options:
  --target <component> Uninstall a single installed client or dependency (codex-cli / codex-app / claude-cli / antigravity-cli / node / git / pwsh / wt, removing binaries only while preserving user configs; including existing PC installs—requests UAC elevation on Windows system directories as needed) or self (restores backups and removes this tool only when no managed components remain)
  --agent <name>       Uninstall only the specified client while preserving user configs (shorthand: codex / claude / agy)
  --all                Full cleanup: restore config backups and remove all managed targets, dependencies, and agent-onboard itself
  --yes                Skip interactive confirmation
  --force              Use with --all or --target self to bypass tamper check and force restore of configuration backups`))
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

func printLoginHelp(w io.Writer) {
	fmt.Fprintln(w, i18n.T(`用法：agent-onboard login [选项]
若本机已存在官方 OAuth 凭证则 <10ms 秒切回官方账号（原 API Key 自动快照进保险箱）；否则经 3.5s 连通性/地区检测后启动官方 OAuth 登录：
  --agent <名称>     目标助手：codex / codex-app / claude / antigravity（简写 agy）
  --relogin          忽略本地已有官方凭证，强制重新登录或切换官方账号
  --device-auth      Codex 设备码登录（codex login --device-auth）
  --prepare-only     仅备份并清理第三方路由配置，不拉起登录进程`, `Usage: agent-onboard login [options]
Switches back to an existing local official OAuth session in <10ms (saving any active API Key to the local vault), or checks reachability/region (3.5s) and launches official OAuth login:
  --agent <name>     Target assistant: codex / codex-app / claude / antigravity (shorthand: agy)
  --relogin          Ignore existing local OAuth session and force a fresh official login
  --device-auth      Use device-code auth for Codex (codex login --device-auth)
  --prepare-only     Only back up and clear third-party routing without launching login`))
}
