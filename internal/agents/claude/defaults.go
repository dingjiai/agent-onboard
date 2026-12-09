package claude

import "github.com/dingjiai/agent-onboard/internal/config"

const (
	AgentID       = "claude"
	BinaryName    = "claude"
	NpmPackage    = "@anthropic-ai/claude-code"
	ManagedSubdir = "agents/claude/npm"
	MinNodeMajor  = 18
	FallbackModel = "claude-sonnet-4-5"

	settingsFileName = "settings.json"
	stateFileName    = ".claude.json"

	DefaultKeyOnboarding     = "hasCompletedOnboarding"
	customAPIKeyResponsesKey = "customApiKeyResponses"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"

	gitBashCheckName          = "Git Bash（Claude Code 依赖）"
	noteWindowsMissingGitBash = "windows-missing-git-bash"
)

// DefaultRules is the single declarative source of truth for Claude Code's out-of-box Set-if-Absent defaults.
var DefaultRules = []config.DefaultRule{
	{
		Key:        DefaultKeyOnboarding,
		FileKey:    stateFileName,
		Path:       []string{DefaultKeyOnboarding},
		Value:      true,
		Tier:       1,
		TargetOS:   "",
		ApplyLabel: onboardingPreviewApplyLabel,
		KeptLabel:  onboardingPreviewKeptLabel,
		WrapUpNote: "已为你跳过首次英文登录引导，打开后可直接开始中文对话",
	},
}

// ClaudeDefaultRules aliases DefaultRules for package test compatibility.
var ClaudeDefaultRules = DefaultRules
