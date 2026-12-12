package claude

import (
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	// TargetID is the canonical first-class target identifier for Claude Code CLI.
	TargetID = catalog.ComponentClaudeCLI
	// AuthScope is the authentication/configuration scope for Claude Code CLI.
	AuthScope = catalog.AuthScopeClaudeCLI
	// AgentID is retained as a package-internal alias for TargetID.
	AgentID       = TargetID
	BinaryName    = "claude"
	NpmPackage    = "@anthropic-ai/claude-code"
	ManagedSubdir = "agents/claude-cli/npm"
	FallbackModel = "claude-sonnet-4-5"

	settingsFileName    = "settings.json"
	stateFileName       = ".claude.json"
	credentialsFileName = ".credentials.json"

	DefaultKeyOnboarding     = "hasCompletedOnboarding"
	customAPIKeyResponsesKey = "customApiKeyResponses"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"
)

// DefaultRules returns Claude Code's out-of-box Set-if-Absent defaults and toggleable presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:          DefaultKeyOnboarding,
			DisplayKey:   DefaultKeyOnboarding,
			FileKey:      stateFileName,
			Path:         []string{DefaultKeyOnboarding},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "跳过首次打开时的英文登录引导向导，直接进入对话界面。",
			DescEN:       "Skip the first-run English onboarding wizard and enter chat directly.",
			Tier:         1,
			TargetOS:     "",
			ApplyLabel: i18n.T(
				onboardingPreviewApplyLabel,
				"Skip first-run onboarding wizard (hasCompletedOnboarding=true; reverted on uninstall)",
			),
			KeptLabel: i18n.T(
				onboardingPreviewKeptLabel,
				"Existing onboarding state detected; keeping your setting unchanged",
			),
			WrapUpNote: i18n.T(
				"已为你跳过首次英文登录引导，打开后可直接开始中文对话",
				"First-run onboarding wizard has been skipped so you can start chatting right away.",
			),
		},
		{
			Key:          "theme",
			DisplayKey:   "theme",
			FileKey:      stateFileName,
			Path:         []string{"theme"},
			Value:        "dark",
			ValuePreview: `"dark"`,
			DescZH:       "默认预设深色终端配色，跳过首启配色选择（如你已选过配色则保留原样）。",
			DescEN:       "Preset dark terminal theme to skip the theme picker (keeps your existing choice).",
			Tier:         2,
		},
		{
			Key:            "projects.trust",
			DisplayKey:     "projects.*.hasTrustDialogAccepted",
			FileKey:        stateFileName,
			Path:           []string{"projects", "hasTrustDialogAccepted"},
			Value:          true,
			Kind:           config.PresetKindWorkspaceMap,
			WorkspaceSlash: true,
			ValuePreview:   "true",
			DescZH:         "自动信任当前选定的启动工作区目录，打开 Claude Code 时不弹目录信任确认。",
			DescEN:         "Auto-trust the selected workspace directory so startup skips the trust dialog.",
			Tier:           1,
		},
		{
			Key:          "autoCompactWindow",
			DisplayKey:   "autoCompactWindow",
			FileKey:      settingsFileName,
			Path:         []string{"autoCompactWindow"},
			Value:        1000000,
			ValuePreview: "1000000",
			DescZH:       "解锁满血 1M 上下文自动压缩阈值，长对话不会过早丢失前文记忆。",
			DescEN:       "Unlock full 1M context auto-compact threshold so long sessions keep more context.",
			Tier:         2,
		},
		{
			Key:          "showThinkingSummaries",
			DisplayKey:   "showThinkingSummaries",
			FileKey:      settingsFileName,
			Path:         []string{"showThinkingSummaries"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "在回复时展示模型的思考推理摘要，方便了解 AI 的分析思路。",
			DescEN:       "Display model thinking summaries so you can follow its reasoning process.",
			Tier:         2,
		},
		{
			Key:          "feedbackSurveyRate",
			DisplayKey:   "feedbackSurveyRate",
			FileKey:      settingsFileName,
			Path:         []string{"feedbackSurveyRate"},
			Value:        0,
			ValuePreview: "0",
			DescZH:       "关闭对话中途随机弹出的英文满意度打分问卷，避免打断思路。",
			DescEN:       "Disable random mid-session English feedback rating surveys.",
			Tier:         2,
		},
		{
			Key:          "language",
			DisplayKey:   "language",
			FileKey:      settingsFileName,
			Path:         []string{"language"},
			Value:        "chinese",
			DefaultOffEn: true,
			ValuePreview: `"chinese"`,
			DescZH:       "让 Claude Code 默认用简体中文回复（若你已自定义 language 则保持原样）。",
			DescEN:       "Default Claude Code responses to Chinese (off by default in English UI; keeps existing setting).",
			Tier:         2,
		},
		{
			Key:          "gatewayModelDiscovery",
			DisplayKey:   "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY",
			FileKey:      settingsFileName,
			Path:         []string{"env", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"},
			Value:        "1",
			ValuePreview: `"1"`,
			DescZH:       "允许 Claude Code 向兼容网关自动拉取可用模型列表，方便在终端内 /model 切换第三方模型。",
			DescEN:       "Allow Claude Code to query compatible gateways for available models when switching via /model.",
			Tier:         2,
		},
	}
}
