package codex

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	// TargetID is the canonical first-class target identifier for Codex CLI.
	TargetID = catalog.ComponentCodexCLI
	// AppTargetID is the canonical first-class target identifier for Codex App (Desktop).
	AppTargetID = catalog.ComponentCodexApp
	// AuthScope is the shared authentication/configuration scope for Codex CLI and Codex App.
	AuthScope = catalog.AuthScopeCodex
	// AgentID is retained as a package-internal alias for TargetID.
	AgentID = TargetID
	// BinaryName is the CLI executable name for Codex CLI.
	BinaryName = catalog.CodexCLIBinary
	// CodexProviderID is the custom model provider table ID written in config.toml.
	CodexProviderID = "custom"
	// NpmPackage is the npm package installed for Codex CLI.
	NpmPackage = catalog.CodexCLINpmPackage
	// ManagedSubdir is the isolated managed npm prefix relative to AppHome.
	ManagedSubdir = catalog.CodexCLIManagedSubdir
	// FallbackModel is the conservative default Codex model when probing returns no match.
	FallbackModel = "gpt-5-codex"

	// WindowsSandboxDefaultKey is the canonical DefaultPreview.Key and WriteResult.AppliedDefaults
	// identifier for Codex's Windows Tier-2 non-admin sandbox out-of-box default.
	WindowsSandboxDefaultKey = "windows.sandbox"
	windowsSandboxDefaultVal = "unelevated"

	configFileName = "config.toml"
	authFileName   = "auth.json"
	codexEnvKey    = "OPENAI_API_KEY"
	codexAPIKeyEnv = "CODEX_API_KEY"

	windowsSandboxWrapUpHint = "已默认启用免管理员沙箱，首次打开即可直接中文对话（如需更强隔离，后续可用管理员权限重新初始化沙箱）"
)

func windowsSandboxRule() config.DefaultRule {
	return config.DefaultRule{
		Key:        WindowsSandboxDefaultKey,
		DisplayKey: WindowsSandboxDefaultKey,
		Control:    config.PresetControlSelect,
		Options: []config.PresetOption{
			{
				Value:  "unelevated",
				DescZH: "免管理员权限运行沙箱，兼容所有 Win10/Win11，不会弹管理员提权窗口（推荐）。",
				DescEN: "Runs sandbox without admin rights; works on all Win10/11 and skips UAC prompts (recommended).",
			},
			{
				Value:  "elevated",
				DescZH: "管理员级强隔离沙箱，文件与网络隔离更严格，但首次初始化需要管理员授权。",
				DescEN: "Stronger admin-level sandbox isolation; requires administrator approval to initialize.",
			},
			{
				Value:  "mxc",
				DescZH: "Windows 11 新版原生容器沙箱，免管理员且隔离更强（仅支持 Win11 24H2/25H2 新版）。",
				DescEN: "Windows 11 native execution container sandbox (no admin, stronger isolation; Win11 24H2/25H2+ only).",
			},
		},
		FileKey:  configFileName,
		Path:     []string{"windows", "sandbox"},
		Value:    windowsSandboxDefaultVal,
		DescZH:   "选择 Windows 沙箱隔离方式；默认启用免管理员沙箱，跳过首启权限选择。",
		DescEN:   "Choose Windows sandbox mode; defaults to non-admin sandbox to skip the first-run prompt.",
		Tier:     2,
		TargetOS: "windows",
		ApplyLabel: i18n.T(
			"Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面）",
			"Windows non-admin sandbox (unelevated, avoids first-run elevation prompt)",
		),
		KeptLabel: i18n.T(
			"检测到你已配置过 Windows 沙箱模式，将保持原样不修改",
			"Existing Windows sandbox mode detected; keeping your setting unchanged",
		),
		WrapUpNote: i18n.T(
			windowsSandboxWrapUpHint,
			"Non-admin Windows sandbox is enabled by default so you can start right away (re-initialize with admin rights later if stronger isolation is needed).",
		),
	}
}

func projectDocFallbackRule() config.DefaultRule {
	return config.DefaultRule{
		Key:        "project_doc_fallback_filenames",
		DisplayKey: "project_doc_fallback_filenames",
		Control:    config.PresetControlText,
		FileKey:    configFileName,
		Path:       []string{"project_doc_fallback_filenames"},
		Value:      []string{"CLAUDE.md", "GEMINI.md"},
		DescZH:     "项目里没有 AGENTS.md 时，自动去读这里填的规则文件（多个用逗号隔开，如 CLAUDE.md, GEMINI.md）。",
		DescEN:     "Rule files read automatically when AGENTS.md is absent (comma-separated, e.g. CLAUDE.md, GEMINI.md).",
		Tier:       2,
	}
}

func sandboxModeRule() config.DefaultRule {
	return config.DefaultRule{
		Key:        "sandbox_mode",
		DisplayKey: "sandbox_mode",
		Control:    config.PresetControlSelect,
		Options: []config.PresetOption{
			{
				Value:  "workspace-write",
				DescZH: "只允许修改当前项目目录内的文件，兼顾实用与安全（默认推荐）。",
				DescEN: "Allows editing files only inside the current project workspace (recommended).",
			},
			{
				Value:  "read-only",
				DescZH: "只读模式：只能看代码和提建议，绝不会改你的文件或执行写入命令。",
				DescEN: "Read-only mode: inspects code and suggests changes without modifying files.",
			},
			{
				Value:  "danger-full-access",
				DescZH: "关闭沙箱限制，允许访问本机任意文件和网络（高风险，仅建议虚拟机内使用）。",
				DescEN: "Disables sandbox restrictions with full disk and network access (high risk; VMs only).",
			},
		},
		FileKey: configFileName,
		Path:    []string{"sandbox_mode"},
		Value:   "workspace-write",
		DescZH:  "控制 Codex 能动你电脑上的哪些文件，默认只允许修改当前项目目录，防止误改系统文件。",
		DescEN:  "Controls filesystem access scope; defaults to current workspace only for safety.",
		Tier:    2,
	}
}

func approvalPolicyRule() config.DefaultRule {
	return config.DefaultRule{
		Key:        "approval_policy",
		DisplayKey: "approval_policy",
		Control:    config.PresetControlSelect,
		Options: []config.PresetOption{
			{
				Value:  "on-request",
				DescZH: "安全范围内的操作自动执行，遇到跨目录、联网或敏感操作时再弹窗问你确认（默认推荐）。",
				DescEN: "Runs safe workspace actions automatically and asks approval for elevated or external actions (recommended).",
			},
			{
				Value:  "never",
				DescZH: "全程不弹窗询问；超出沙箱权限的操作会被直接拦截（适合自动化场景）。",
				DescEN: "Never prompts for approval; actions outside sandbox permissions are blocked directly.",
			},
		},
		FileKey: configFileName,
		Path:    []string{"approval_policy"},
		Value:   "on-request",
		DescZH:  "控制 Codex 执行命令前什么时候停下来向你确认，默认仅在涉及高风险操作时询问。",
		DescEN:  "Controls when Codex pauses to ask before running commands.",
		Tier:    2,
	}
}

func webSearchRule() config.DefaultRule {
	return config.DefaultRule{
		Key:        "web_search",
		DisplayKey: "web_search",
		Control:    config.PresetControlSelect,
		Options: []config.PresetOption{
			{
				Value:  "cached",
				DescZH: "通过官方搜索缓存查资料，速度快且降低网页注入风险（默认推荐）。",
				DescEN: "Searches via official cached web index; fast with lower prompt-injection risk (recommended).",
			},
			{
				Value:  "live",
				DescZH: "实时联网搜索最新网页与文档，查新框架报错最准（等同于命令行加 --search）。",
				DescEN: "Live web search for up-to-date docs and errors (equivalent to --search).",
			},
			{
				Value:  "indexed",
				DescZH: "仅在搜索索引允许的范围内访问外部网页，兼顾时效与边界控制。",
				DescEN: "Limits web access to indexed pages for balanced freshness and safety.",
			},
			{
				Value:  "disabled",
				DescZH: "完全关闭联网搜索功能（适合内网或强隐私要求场景）。",
				DescEN: "Completely disables web search (ideal for private or offline-first workflows).",
			},
		},
		FileKey: configFileName,
		Path:    []string{"web_search"},
		Value:   "cached",
		DescZH:  "控制 Codex 查资料时的联网搜索方式，默认使用安全的缓存搜索，也可切为实时联网或关闭。",
		DescEN:  "Controls how Codex searches the web when looking up docs or answers.",
		Tier:    2,
	}
}

// DefaultRules returns Codex CLI's out-of-box Set-if-Absent defaults and presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		windowsSandboxRule(),
		{
			Key:               "projects.trust",
			DisplayKey:        "projects.*.trust_level",
			Control:           config.PresetControlSwitch,
			FileKey:           configFileName,
			Path:              []string{"projects", "trust_level"},
			Value:             "trusted",
			Kind:              config.PresetKindWorkspaceMap,
			WorkspaceLowerWin: true,
			DescZH:            "将选定的启动工作区标记为受信任项目，打开时不弹确认。",
			DescEN:            "Mark the selected workspace directory as trusted to skip startup prompts.",
			Tier:              1,
		},
		{
			Key:        "notice.hide_world_writable_warning",
			DisplayKey: "notice.hide_world_writable_warning",
			Control:    config.PresetControlSwitch,
			FileKey:    configFileName,
			Path:       []string{"notice", "hide_world_writable_warning"},
			Value:      true,
			DescZH:     "隐藏 Windows 上重复弹出的「目录权限过宽」黄色警告提示，不影响正常使用。",
			DescEN:     "Hide repetitive Windows world-writable directory warning banners without affecting normal use.",
			Tier:       2,
			TargetOS:   "windows",
		},
		projectDocFallbackRule(),
		sandboxModeRule(),
		approvalPolicyRule(),
		webSearchRule(),
		{
			Key:        "file_opener",
			DisplayKey: "file_opener",
			Control:    config.PresetControlSelect,
			Options: []config.PresetOption{
				{
					Value:  "vscode",
					DescZH: "点击终端里的文件路径直接用 VS Code 打开对应行号（默认推荐）。",
					DescEN: "Open clickable file links in VS Code (recommended).",
				},
				{
					Value:  "cursor",
					DescZH: "点击终端里的文件路径直接用 Cursor 打开。",
					DescEN: "Open clickable file links in Cursor.",
				},
				{
					Value:  "windsurf",
					DescZH: "点击终端里的文件路径直接用 Windsurf 打开。",
					DescEN: "Open clickable file links in Windsurf.",
				},
				{
					Value:  "vscode-insiders",
					DescZH: "点击终端里的文件路径直接用 VS Code Insiders 打开。",
					DescEN: "Open clickable file links in VS Code Insiders.",
				},
				{
					Value:  "none",
					DescZH: "不生成编辑器跳转链接，按纯文本显示路径。",
					DescEN: "Disable editor URI links and show plain paths.",
				},
			},
			FileKey: configFileName,
			Path:    []string{"file_opener"},
			Value:   "vscode",
			DescZH:  "设置在终端里点击 Codex 提到的文件名时，用哪款代码编辑器直接跳转打开。",
			DescEN:  "Choose which editor opens clickable file links in Codex CLI output.",
			Tier:    2,
		},
	}
}

// AppDefaultRules returns Codex App's independent preset manifest (separate from CLI-only rules).
func AppDefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		windowsSandboxRule(),
		projectDocFallbackRule(),
		sandboxModeRule(),
		approvalPolicyRule(),
		webSearchRule(),
	}
}

// CodexAppManualGuide returns localized installation instructions for Codex App on Windows.
func CodexAppManualGuide() []string {
	return CodexAppManualGuideForOS("windows")
}

// CodexAppManualGuideForOS returns OS-specific manual installation instructions for Codex App.
func CodexAppManualGuideForOS(goos string) []string {
	if strings.EqualFold(strings.TrimSpace(goos), "darwin") {
		return []string{
			i18n.T("如需手动安装 macOS 版 Codex App（仅支持 Apple Silicon，macOS 13.0 及以上）：", "To install Codex App manually on macOS (Apple Silicon only, macOS 13.0+):"),
			i18n.T("  • 方式一（官方直链）：下载 https://persistent.oaistatic.com/codex-app-prod/Codex.dmg，双击挂载后拖入「应用程序」（~/Applications 或 /Applications）。", "  • Option 1 (Direct DMG): Download https://persistent.oaistatic.com/codex-app-prod/Codex.dmg, mount it, and drag the app into Applications (~/Applications or /Applications)."),
			i18n.T("  • 方式二：访问 https://chatgpt.com/download 获取最新官方桌面安装包。", "  • Option 2: Visit https://chatgpt.com/download to download the latest official desktop installer."),
			i18n.T("  • 安装并启动后，它将自动共用 ~/.codex 配置，无需重复填写 Key。", "  • Once installed, it automatically shares your ~/.codex configuration—no need to re-enter your API key."),
		}
	}
	return []string{
		i18n.T("如果你更习惯图形界面，可随时手动安装 Windows 版 Codex / ChatGPT 桌面端：", "If you prefer a desktop GUI, you can manually install the Windows Codex / ChatGPT app anytime:"),
		i18n.T("  • 方式一（推荐，免商店直链）：下载官方离线安装包 https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix，双击安装或在管理员 PowerShell 中运行 Add-AppxPackage -Path .\\ChatGPT-x64.msix -ForceApplicationShutdown。", "  • Option 1 (Recommended, direct MSIX): Download https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix, then double-click or run `Add-AppxPackage -Path .\\ChatGPT-x64.msix -ForceApplicationShutdown` in an elevated PowerShell."),
		i18n.T("  • 方式二：访问 https://chatgpt.com/download，或在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore。", "  • Option 2: Visit https://chatgpt.com/download, or run `winget install --id 9PLM9XGG6VKS -s msstore` in an elevated PowerShell."),
		i18n.T("  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。", "  • Once installed, it automatically shares your ~/.codex configuration—no need to re-enter your API key."),
	}
}
