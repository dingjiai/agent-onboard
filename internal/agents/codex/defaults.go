package codex

import (
	"github.com/dingjiai/agent-onboard/internal/config"
)

const (
	// AgentID is the canonical identifier for the Codex CLI adapter and writer.
	AgentID = "codex"
	// BinaryName is the CLI executable name for Codex CLI.
	BinaryName = "codex"
	// CodexProviderID is the custom model provider table ID written in config.toml.
	CodexProviderID = "custom"
	// NpmPackage is the npm package installed for Codex CLI.
	NpmPackage = "@openai/codex"
	// ManagedSubdir freezes Codex's v1 managed npm prefix (<AppHome>/npm-global) per UCI-6.
	ManagedSubdir = "npm-global"
	// MinNodeMajor is the minimum Node.js major version required by Codex CLI.
	MinNodeMajor = 18
	// FallbackModel is the conservative default Codex model when probing returns no match.
	FallbackModel = "gpt-5-codex"

	// WindowsSandboxDefaultKey is the canonical DefaultPreview.Key and WriteResult.AppliedDefaults
	// identifier for Codex's Windows Tier-2 non-admin sandbox out-of-box default.
	WindowsSandboxDefaultKey = "windows.sandbox"
	windowsSandboxDefaultVal = "unelevated"

	configFileName = "config.toml"
	authFileName   = "auth.json"
	codexEnvKey    = "OPENAI_API_KEY"

	windowsSandboxWrapUpHint = "已默认启用免管理员沙箱，首次打开即可直接中文对话（如需更强隔离，后续可用管理员权限重新初始化沙箱）"
)

// DefaultRules is the single declarative source of truth for Codex CLI's out-of-box
// Set-if-Absent defaults. Editing this table automatically updates PreviewDefaults,
// Write, WrapUpHints, and manifest-driven surgical Restore.
var DefaultRules = []config.DefaultRule{
	{
		Key:        WindowsSandboxDefaultKey,
		FileKey:    configFileName,
		Path:       []string{"windows", "sandbox"},
		Value:      windowsSandboxDefaultVal,
		Tier:       2,
		TargetOS:   "windows",
		ApplyLabel: "Windows 免管理员沙箱（unelevated，避免首次打开弹出英文选择界面；卸载时自动撤回）",
		KeptLabel:  "检测到你已配置过 Windows 沙箱模式，将保持原样不修改",
		WrapUpNote: windowsSandboxWrapUpHint,
	},
}

// CoreTOMLOps builds the core PolicyOverwrite TOML patch operations for Codex CLI.
func CoreTOMLOps(opts config.WriteOptions) []config.TOMLPatchOp {
	return []config.TOMLPatchOp{
		{
			Path:    []string{"model"},
			DotPath: "model",
			Policy:  config.PolicyOverwrite,
			Value:   opts.Model,
		},
		{
			Path:    []string{"model_provider"},
			DotPath: "model_provider",
			Policy:  config.PolicyOverwrite,
			Value:   CodexProviderID,
		},
		{
			Path:      []string{"model_providers", CodexProviderID},
			DotPath:   "model_providers." + CodexProviderID,
			Policy:    config.PolicyOverwrite,
			IsSection: true,
			SectionKV: []config.TOMLKV{
				{Key: "name", Value: CodexProviderID},
				{Key: "base_url", Value: opts.BaseURL},
				{Key: "wire_api", Value: "responses"},
				{Key: "requires_openai_auth", Value: true},
			},
		},
	}
}

// CodexAppManualGuide returns Chinese installation instructions for Codex App on Windows
// since agent-onboard detects and shares config with Codex App without auto-downloading it.
func CodexAppManualGuide() []string {
	return []string{
		"如果你更习惯图形界面，可随时安装 Windows 版 Codex / ChatGPT 桌面端：",
		"  • 方式一：打开系统自带的 Microsoft Store，搜索 ChatGPT / Codex（商店产品 ID：9PLM9XGG6VKS）并安装。",
		"  • 方式二：在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore，或访问 https://chatgpt.com/download。",
		"  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。",
	}
}
