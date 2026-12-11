package claude

import (
	"context"
	"errors"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time check that Adapter satisfies agent.Adapter.
var (
	_ agent.Adapter     = (*Adapter)(nil)
	_ agent.ModelRanker = (*Adapter)(nil)
)

// Adapter implements agent.Adapter for Claude Code (@anthropic-ai/claude-code).
type Adapter struct{}

// NewCLI constructs the first-class Claude Code CLI target adapter ("claude-cli").
func NewCLI() *Adapter {
	return &Adapter{}
}

// New is an alias for NewCLI.
func New() *Adapter {
	return NewCLI()
}

func (a *Adapter) npmSpec() agent.NpmAgentSpec {
	return agent.NpmAgentSpec{
		TargetID:      TargetID,
		AuthScope:     AuthScope,
		DisplayName:   "Claude Code",
		CLILabel:      "Claude Code CLI",
		BinaryName:    BinaryName,
		NpmPackage:    NpmPackage,
		ManagedSubdir: ManagedSubdir,
		ConfigHome:    a.ConfigHome,
	}
}

// Meta returns static capabilities and security metadata for Claude Code.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 TargetID,
		Kind:               catalog.TargetKindCLI,
		AuthScope:          AuthScope,
		DisplayName:        "Claude Code",
		ShortDesc:          i18n.T("Anthropic 协议 · 长上下文终端编程助手", "Anthropic protocol · Long-context terminal coding assistant"),
		BinaryName:         BinaryName,
		NpmPackage:         NpmPackage,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: i18n.T("npm 软件源", "npm registry"),
		Protocol:           provider.ProtocolAnthropicMessages,
		SensitiveFileNames: []string{
			"settings.json",
			"settings.local.json",
			".claude.json",
			".credentials.json",
		},
		ExcludedDirNames: []string{
			config.BackupDirName,
			"backups",
		},
		SecretEnvVars: []string{
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_AUTH_TOKEN",
			"CLAUDE_CODE_OAUTH_TOKEN",
		},
		ConflictEnvVars: []string{
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_BASE_URL",
		},
		SupportsLiveVerify: true,
	}
}

// ConfigHome returns the active Claude Code config directory.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, ClaudeConfigDir)
}

// Detect performs read-only checks for Claude Code CLI and existing configuration.
// Recommended tools (such as Git / Git Bash) are probed independently via Engine.ProbeComponent.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := a.npmSpec().DetectCLI(ctx, deps)

	if w, err := a.Config(deps); err == nil && w != nil {
		if insp, ok := w.(config.AuthInspector); ok {
			if st, err := insp.InspectAuth(); err == nil && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				res.Configured = true
			}
		} else if cfg, err := w.ReadCurrent(); err == nil && cfg != nil &&
			cfg.BaseURL != "" && cfg.APIKey != "" {
			res.Configured = true
		}
	}

	return res, nil
}

// Install installs @anthropic-ai/claude-code into <AppHome>/agents/claude-cli/npm
// using the shared NpmPackageInstaller, or idempotently repairs shims/PATH when
// already installed inside the managed prefix.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	return a.npmSpec().InstallCLI(ctx, deps, det, st)
}

// Config returns the config.Writer for Claude Code.
func (a *Adapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	w := NewClaudeWriter(home)
	if deps.LookupEnv != nil {
		w.LookupEnv = deps.LookupEnv
	}
	return w, nil
}

// SelectModel picks the best available Claude or domestic coding model from models,
// falling back to FallbackModel when none match.
func (a *Adapter) SelectModel(models []string) (string, bool) {
	if selected := SelectDefaultClaudeModel(models); selected != "" {
		return selected, false
	}
	return FallbackModel, true
}

// RankModels sorts candidate provider models from most to least recommended for Claude Code.
func (a *Adapter) RankModels(models []string) []string {
	return RankClaudeModels(models)
}

// Verify runs a minimal live Anthropic Messages probe honoring cfg.AuthMode (x-api-key or Bearer).
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New(i18n.T("Claude Code 配置为空，无法执行验活", "Claude Code configuration is empty; cannot verify"))
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeAnthropicMessagesWithAuth(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.AuthMode, *deps.ProxyConfig)
	}
	return verify.ProbeAnthropicMessagesWithAuth(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.AuthMode)
}

// WrapUpHints returns post-onboarding launch instructions for Claude Code.
func (a *Adapter) WrapUpHints(_ *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	var applied []string
	if writeRes != nil {
		applied = writeRes.AppliedDefaults
	}
	return agent.WrapUpInfo{
		LaunchCommand:    BinaryName,
		SamplePrompt:     i18n.T("帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释", "Summarize the files in the current directory in plain English"),
		ExtraLaunchNotes: config.CollectWrapUpNotes(DefaultRules(), applied),
	}
}
