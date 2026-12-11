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
	BinaryName = "codex"
	// CodexProviderID is the custom model provider table ID written in config.toml.
	CodexProviderID = "custom"
	// NpmPackage is the npm package installed for Codex CLI.
	NpmPackage = "@openai/codex"
	// ManagedSubdir is the isolated managed npm prefix relative to AppHome.
	ManagedSubdir = "agents/codex-cli/npm"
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

// DefaultRules returns Codex CLI's out-of-box Set-if-Absent defaults with locale-aware labels.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:      WindowsSandboxDefaultKey,
			FileKey:  configFileName,
			Path:     []string{"windows", "sandbox"},
			Value:    windowsSandboxDefaultVal,
			Tier:     2,
			TargetOS: "windows",
			ApplyLabel: i18n.T(
				"Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面；卸载时自动撤回）",
				"Windows non-admin sandbox (unelevated, avoids first-run elevation prompt; reverted on uninstall)",
			),
			KeptLabel: i18n.T(
				"检测到你已配置过 Windows 沙箱模式，将保持原样不修改",
				"Existing Windows sandbox mode detected; keeping your setting unchanged",
			),
			WrapUpNote: i18n.T(
				windowsSandboxWrapUpHint,
				"Non-admin Windows sandbox is enabled by default so you can start right away (re-initialize with admin rights later if stronger isolation is needed).",
			),
		},
	}
}

// CodexAppManualGuide returns localized installation instructions for Codex App on Windows.
func CodexAppManualGuide() []string {
	return []string{
		i18n.T("如果你更习惯图形界面，可随时安装 Windows 版 Codex / ChatGPT 桌面端：", "If you prefer a desktop GUI, you can install the Windows Codex / ChatGPT app anytime:"),
		i18n.T("  • 方式一：打开系统自带的 Microsoft Store，搜索 ChatGPT / Codex（商店产品 ID：9PLM9XGG6VKS）并安装。", "  • Option 1: Open Microsoft Store, search for ChatGPT / Codex (Product ID: 9PLM9XGG6VKS), and install."),
		i18n.T("  • 方式二：在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore，或访问 https://chatgpt.com/download。", "  • Option 2: Run `winget install --id 9PLM9XGG6VKS -s msstore` in an elevated PowerShell, or visit https://chatgpt.com/download."),
		i18n.T("  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。", "  • Once installed, it automatically shares your ~/.codex configuration—no need to re-enter your API key."),
	}
}
