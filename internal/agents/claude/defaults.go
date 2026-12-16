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
	BinaryName    = catalog.ClaudeCLIBinary
	NpmPackage    = catalog.ClaudeCLINpmPackage
	ManagedSubdir = catalog.ClaudeCLIManagedSubdir
	FallbackModel = "claude-sonnet-4-5"

	settingsFileName    = "settings.json"
	stateFileName       = ".claude.json"
	credentialsFileName = ".credentials.json"

	DefaultKeyOnboarding     = "hasCompletedOnboarding"
	customAPIKeyResponsesKey = "customApiKeyResponses"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；可通过还原配置恢复）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"
)

// DefaultRules returns Claude Code's out-of-box Set-if-Absent defaults and presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:          DefaultKeyOnboarding,
			DisplayKey:   DefaultKeyOnboarding,
			Control:      config.PresetControlSwitch,
			FileKey:      stateFileName,
			Path:         []string{DefaultKeyOnboarding},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "跳过首次打开时的英文登录引导向导，直接进入对话。",
			DescEN:       "Skip the first-run English onboarding wizard and enter chat directly.",
			Tier:         1,
			TargetOS:     "",
			ApplyLabel: i18n.T(
				onboardingPreviewApplyLabel,
				"Skip first-run onboarding wizard (hasCompletedOnboarding=true; reversible via restore)",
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
			Key:        "theme",
			DisplayKey: "theme",
			Control:    config.PresetControlSelect,
			Options: []config.PresetOption{
				{
					Value:  "dark",
					DescZH: "标准深色主题，适合大多数终端背景，长时间看代码不刺眼（推荐）。",
					DescEN: "Standard dark theme suited for most terminals (recommended).",
				},
				{
					Value:  "light",
					DescZH: "浅色主题，适合浅色或白色背景的终端窗口。",
					DescEN: "Light theme suited for light or white terminal backgrounds.",
				},
				{
					Value:  "dark-daltonized",
					DescZH: "深色高对比主题，专门优化红绿色差，色觉更友好。",
					DescEN: "Colorblind-friendly dark theme with higher red/green contrast.",
				},
				{
					Value:  "light-daltonized",
					DescZH: "浅色高对比主题，专门优化红绿色差，适合浅色终端。",
					DescEN: "Colorblind-friendly light theme with higher red/green contrast.",
				},
			},
			FileKey:      stateFileName,
			Path:         []string{"theme"},
			Value:        "dark",
			ValuePreview: `"dark"`,
			DescZH:       "预设终端配色主题，跳过首次启动配色选择。",
			DescEN:       "Preset terminal theme to skip the first-run theme picker.",
			Tier:         2,
		},
		{
			Key:            "projects.trust",
			DisplayKey:     "projects.*.hasTrustDialogAccepted",
			Control:        config.PresetControlSwitch,
			FileKey:        stateFileName,
			Path:           []string{"projects", "hasTrustDialogAccepted"},
			Value:          true,
			Kind:           config.PresetKindWorkspaceMap,
			WorkspaceSlash: true,
			ValuePreview:   "true",
			DescZH:         "自动信任选定的启动工作区目录，打开时不弹确认。",
			DescEN:         "Auto-trust the selected workspace directory to skip startup prompts.",
			Tier:           1,
		},
		{
			Key:          "showThinkingSummaries",
			DisplayKey:   "showThinkingSummaries",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"showThinkingSummaries"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "在回复时展示模型思考推理摘要，便于查看分析思路。",
			DescEN:       "Display model thinking summaries so you can follow its reasoning.",
			Tier:         2,
		},
		{
			Key:          "feedbackSurveyRate",
			DisplayKey:   "feedbackSurveyRate",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"feedbackSurveyRate"},
			Value:        0,
			ValuePreview: "0",
			DescZH:       "关闭对话中途随机弹出的英文满意度打分问卷。",
			DescEN:       "Disable random mid-session English feedback rating surveys.",
			Tier:         2,
		},
		{
			Key:          "gatewayModelDiscovery",
			DisplayKey:   "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"env", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"},
			Value:        "1",
			ValuePreview: `"1"`,
			DescZH:       "允许向兼容网关拉取模型列表，便于终端内 /model 切换。",
			DescEN:       "Allow querying compatible gateways for models when switching via /model.",
			Tier:         2,
		},
	}
}
