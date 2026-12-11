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

// DefaultRules returns Claude Code's out-of-box Set-if-Absent defaults with locale-aware labels.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:      DefaultKeyOnboarding,
			FileKey:  stateFileName,
			Path:     []string{DefaultKeyOnboarding},
			Value:    true,
			Tier:     1,
			TargetOS: "",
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
	}
}
