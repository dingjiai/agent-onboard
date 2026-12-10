package claude

import (
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	AgentID       = "claude"
	BinaryName    = "claude"
	NpmPackage    = "@anthropic-ai/claude-code"
	ManagedSubdir = "agents/claude/npm"
	MinNodeMajor  = 18
	FallbackModel = "claude-sonnet-4-5"

	settingsFileName    = "settings.json"
	stateFileName       = ".claude.json"
	credentialsFileName = ".credentials.json"

	DefaultKeyOnboarding     = "hasCompletedOnboarding"
	customAPIKeyResponsesKey = "customApiKeyResponses"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"

	gitBashCheckID            = "git_bash"
	gitBashCheckName          = "Git Bash（Claude Code 依赖）"
	noteWindowsMissingGitBash = "windows-missing-git-bash"
)

func gitBashCheckDisplayName() string {
	return i18n.T(gitBashCheckName, "Git Bash (Claude Code Dependency)")
}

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
