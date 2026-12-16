package codex

import (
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
				DescZH: "免管理员权限运行沙箱，日常够用且不会弹管理员提权窗口（推荐）。",
				DescEN: "Runs sandbox without admin rights; skips UAC elevation prompts (recommended).",
			},
			{
				Value:  "elevated",
				DescZH: "管理员级强隔离沙箱，安全隔离更严格，但初始化时需要管理员授权。",
				DescEN: "Stronger admin-level sandbox isolation; requires administrator approval to initialize.",
			},
		},
		FileKey:      configFileName,
		Path:         []string{"windows", "sandbox"},
		Value:        windowsSandboxDefaultVal,
		ValuePreview: `"unelevated"`,
		DescZH:       "默认启用 Windows 免管理员沙箱，跳过首启权限选择。",
		DescEN:       "Enable non-admin Windows sandbox to skip the first-run elevation prompt.",
		Tier:         2,
		TargetOS:     "windows",
		ApplyLabel: i18n.T(
			"Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面；可通过还原配置恢复）",
			"Windows non-admin sandbox (unelevated, avoids first-run elevation prompt; reversible via restore)",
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
		Key:          "project_doc_fallback_filenames",
		DisplayKey:   "project_doc_fallback_filenames",
		Control:      config.PresetControlText,
		FileKey:      configFileName,
		Path:         []string{"project_doc_fallback_filenames"},
		Value:        []string{"CLAUDE.md", "GEMINI.md"},
		ValuePreview: `["CLAUDE.md", "GEMINI.md"]`,
		DescZH:       "项目里没有 AGENTS.md 时，自动去读这里填的规则文件（多个用逗号隔开，如 CLAUDE.md, GEMINI.md）。",
		DescEN:       "Rule files read automatically when AGENTS.md is absent (comma-separated, e.g. CLAUDE.md, GEMINI.md).",
		Tier:         2,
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
			ValuePreview:      `"trusted"`,
			DescZH:            "将选定的启动工作区标记为受信任项目，打开时不弹确认。",
			DescEN:            "Mark the selected workspace directory as trusted to skip startup prompts.",
			Tier:              1,
		},
		{
			Key:          "notice.hide_world_writable_warning",
			DisplayKey:   "notice.hide_world_writable_warning",
			Control:      config.PresetControlSwitch,
			FileKey:      configFileName,
			Path:         []string{"notice", "hide_world_writable_warning"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "隐藏 Windows 上重复弹出的「目录权限过宽」黄色警告提示，不影响正常使用。",
			DescEN:       "Hide repetitive Windows world-writable directory warning banners without affecting normal use.",
			Tier:         2,
			TargetOS:     "windows",
		},
		projectDocFallbackRule(),
	}
}

// AppDefaultRules returns Codex App's independent preset manifest (separate from CLI-only rules).
func AppDefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		windowsSandboxRule(),
		projectDocFallbackRule(),
	}
}

// CodexAppManualGuide returns localized installation instructions for Codex App on Windows.
func CodexAppManualGuide() []string {
	return []string{
		i18n.T("如果你更习惯图形界面，可随时手动安装 Windows 版 Codex / ChatGPT 桌面端：", "If you prefer a desktop GUI, you can manually install the Windows Codex / ChatGPT app anytime:"),
		i18n.T("  • 方式一（推荐，免商店直链）：下载官方离线安装包 https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix，双击安装或在管理员 PowerShell 中运行 Add-AppxPackage -Path .\\ChatGPT-x64.msix -ForceApplicationShutdown。", "  • Option 1 (Recommended, direct MSIX): Download https://persistent.oaistatic.com/codex-app-prod/ChatGPT-x64.msix, then double-click or run `Add-AppxPackage -Path .\\ChatGPT-x64.msix -ForceApplicationShutdown` in an elevated PowerShell."),
		i18n.T("  • 方式二：访问 https://chatgpt.com/download，或在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore。", "  • Option 2: Visit https://chatgpt.com/download, or run `winget install --id 9PLM9XGG6VKS -s msstore` in an elevated PowerShell."),
		i18n.T("  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。", "  • Once installed, it automatically shares your ~/.codex configuration—no need to re-enter your API key."),
	}
}
