package cli

import (
	"fmt"
	"io"
	"runtime"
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
	case CommandGUI:
		printGUIHelp(w)
	default:
		printRootHelp(w)
	}
}

func printRootHelp(w io.Writer) {
	fmt.Fprintln(w, `agent-onboard — AI 编程助手一键安装与配置工具（开源 · 免管理员 · 国内镜像直连）

用法：
  agent-onboard                  在终端打开模块化主菜单；在 Windows 直接双击启动轻量图形界面
  agent-onboard gui              强制启动轻量图形界面工作台（Edge 独立窗口 / 浏览器）
  agent-onboard --cli            强制使用命令行模式（即使双击启动）
  agent-onboard doctor           只读环境体检（支持 --json 与 --bundle 导出脱敏诊断包）
  agent-onboard install          仅安装便携版 Node.js 与指定 AI 助手 CLI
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
安全：API Key 仅保存在本机对应助手配置目录，支持交互隐藏输入或环境变量 AGENT_ONBOARD_API_KEY。`)
}

func printGUIHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard gui

启动轻量图形界面工作台（纯本地 127.0.0.1 回环服务 + 随机一次性会话密钥），
优先使用系统自带 Microsoft Edge 独立应用窗口打开，关闭窗口后自动退出且零后台残留。`)
}

func printDoctorHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard doctor [选项]

只读检查系统版本、架构、系统代理、环境健康度、系统时间、磁盘空间、国内镜像连通性、Node.js 以及已支持 AI 助手（Codex CLI/App、Claude Code）状态，不修改任何文件。

选项：
  --agent <名称>          仅诊断指定助手（不填则诊断全部已支持助手）
  --json                  以机器可读的 JSON 格式输出诊断报告（不输出额外提示文本）
  --bundle                导出脱敏诊断包 ZIP 到桌面（不含 API Key 与敏感配置）
  --bundle-out <路径>     指定脱敏诊断包 ZIP 的输出文件或目录路径（自动启用 --bundle）`)
}

func printInstallHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard install [选项]

自动从国内镜像安装便携版 Node.js LTS（如缺失或 <18）与指定 AI 助手 CLI，仅修改当前用户级目录与 PATH。

选项：
  --agent <名称>       指定目标助手：codex（默认）或 claude`)
}

func printConfigureHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard configure [选项]

配置或还原指定 AI 助手的接入参数（写前自动备份原配置）。

选项：
  --agent <名称>         指定目标助手：codex（默认）或 claude
  --base-url <URL>       指定 API 接口地址
  --model <ID>           手动覆盖自动选择的默认模型
  --restore              还原首次写入前的配置备份
  --force                配合 --restore 使用，忽略手动修改校验强制还原
  --yes                  跳过交互确认（脚本无交互运行时必需）
  --allow-insecure-http  在 --yes 非交互模式下显式允许公网明文 http:// 接口地址`)
}

func printVerifyHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard verify [选项]

执行纯内存两阶段连通性诊断（网关/鉴权/模型列表 + 极小额真实对话探针，不修改本地配置或备份）。
不传 --base-url 时自动读取当前助手已保存配置；传入 --base-url 时按临时配置做纯内存检测。

选项：
  --agent <名称>         指定目标助手：codex（默认）或 claude
  --base-url <URL>       指定临时待测接口地址（纯内存检测，不写入本地文件）
  --model <ID>           指定待测模型（留空自动挑选）
  --allow-insecure-http  允许公网明文 http:// 接口地址进行检测

安全：禁止通过命令行参数传入 API Key；临时检测请通过环境变量 AGENT_ONBOARD_API_KEY 或交互无回显输入提供密钥。`)
}

func printWorkspaceHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard workspace [选项]

在桌面创建/打开 AI-Workspace 工作文件夹，并新开带最新托管 PATH 与环境变量的终端窗口启动指定 AI 助手（或直接拉起配套桌面应用）。

选项：
  --agent <名称>       指定目标助手：codex 或 claude（仅安装一个助手时可省略自动选用）
  --client <形态>      可选，指定具体客户端形态（如 codex-app 直接启动桌面端）`)
}

func printUninstallHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard uninstall [选项]

还原首次写入前的配置备份，并清理 agent-onboard 托管的运行环境、助手 CLI 与用户级 PATH。

选项：
  --target <组件>      仅卸载单个受管组件（codex / codex-app / claude / node / git-bash；不自删工具本体）
  --agent <名称>       仅卸载指定助手（codex / claude；共享 Node 仍有引用时自动保留）
  --all                还原并彻底卸载本机所有已托管助手、运行环境与工具本体
  --yes                跳过交互确认
  --force              忽略防篡改检查，强制还原备份配置`)
}

func printUpdateHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard update [选项]

检查并更新 agent-onboard 本体（下载前强制验证 SHA-256）。

选项：
  --check             仅检查是否有新版本，不下载替换
  --manifest <URL>    指定自定义更新清单地址`)
}
