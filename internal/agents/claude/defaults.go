package claude

import (
	"github.com/dingjiai/agent-onboard/internal/config"
)

const (
	// AgentID is the canonical identifier for the Claude Code adapter and writer.
	AgentID = "claude"
	// BinaryName is the CLI executable name for Claude Code.
	BinaryName = "claude"
	// NpmPackage is the npm package installed for Claude Code.
	NpmPackage = "@anthropic-ai/claude-code"
	// ManagedSubdir is the isolated managed npm prefix relative to AppHome.
	ManagedSubdir = "agents/claude/npm"
	// MinNodeMajor is the minimum Node.js major version required by Claude Code.
	MinNodeMajor = 18
	// FallbackModel is the conservative default Claude model when probing returns no match.
	FallbackModel = "claude-sonnet-4-5"

	settingsFileName = "settings.json"
	stateFileName    = ".claude.json"

	pathEnvBaseURL   = "env.ANTHROPIC_BASE_URL"
	pathEnvAPIKey    = "env.ANTHROPIC_API_KEY"
	pathEnvAuthToken = "env.ANTHROPIC_AUTH_TOKEN"
	pathEnvModel     = "env.ANTHROPIC_MODEL"
	pathTopModel     = "model"

	// DefaultKeyOnboarding is the Tier 1 Set-if-Absent key applied to .claude.json.
	DefaultKeyOnboarding = "hasCompletedOnboarding"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"

	authTokenConflictWarning = "检测到 settings.json 的 env 中已存在 ANTHROPIC_AUTH_TOKEN，可能与本次写入的 ANTHROPIC_API_KEY 产生双凭证冲突；如连接异常请移除旧的 ANTHROPIC_AUTH_TOKEN"

	gitBashCheckName          = "Git Bash（Claude Code 依赖）"
	noteWindowsMissingGitBash = "windows-missing-git-bash"
)

// DefaultRules is the single declarative source of truth for Claude Code's out-of-box
// Set-if-Absent defaults. Editing this table automatically updates PreviewDefaults,
// Write, WrapUpHints, and manifest-driven surgical Restore.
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

// ClaudeDefaultRules aliases DefaultRules for backward compatibility within package tests.
var ClaudeDefaultRules = DefaultRules
