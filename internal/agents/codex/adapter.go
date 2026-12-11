package codex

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

// Compile-time interface assertions.
var (
	_ agent.Adapter     = (*Adapter)(nil)
	_ agent.ModelRanker = (*Adapter)(nil)
)

// Adapter implements internal/agent.Adapter for Codex CLI (@openai/codex).
type Adapter struct{}

// NewCLI constructs the first-class Codex CLI target adapter ("codex-cli").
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
		DisplayName:   "Codex CLI",
		CLILabel:      "Codex CLI",
		BinaryName:    BinaryName,
		NpmPackage:    NpmPackage,
		ManagedSubdir: ManagedSubdir,
		ConfigHome:    a.ConfigHome,
	}
}

// Meta returns static metadata and security boundaries for Codex CLI.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 TargetID,
		Kind:               catalog.TargetKindCLI,
		AuthScope:          AuthScope,
		DisplayName:        "Codex CLI",
		ShortDesc:          i18n.T("OpenAI 协议 · 终端代码生成与编辑", "OpenAI protocol · Terminal code generation & editing"),
		BinaryName:         BinaryName,
		NpmPackage:         NpmPackage,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: i18n.T("npm 软件源", "npm registry"),
		Protocol:           provider.ProtocolOpenAIResponses,
		SensitiveFileNames: []string{authFileName, configFileName},
		ExcludedDirNames:   []string{config.BackupDirName},
		SecretEnvVars:      []string{codexEnvKey, codexAPIKeyEnv},
		ConflictEnvVars:    []string{codexEnvKey, codexAPIKeyEnv, "OPENAI_BASE_URL"},
		SupportsLiveVerify: true,
	}
}

// ConfigHome resolves the Codex config directory, honoring deps.ConfigHomeOverride first.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, CodexHome)
}

// Detect inspects Codex CLI installation and whether a valid Codex configuration is present.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := a.npmSpec().DetectCLI(ctx, deps)

	if w, err := a.Config(deps); err == nil && w != nil {
		if insp, ok := w.(config.AuthInspector); ok {
			if st, err := insp.InspectAuth(); err == nil && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				res.Configured = true
			}
		} else if _, err := w.ReadCurrent(); err == nil {
			res.Configured = true
		}
	}

	return res, nil
}

// Install installs @openai/codex into <AppHome>/agents/codex-cli/npm using NpmPackageInstaller,
// or idempotently repairs shims/PATH when already installed inside the managed prefix.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	return a.npmSpec().InstallCLI(ctx, deps, det, st)
}

// Config constructs the shared Codex configuration Writer (honoring deps.ConfigWriterOverride).
func (a *Adapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	w := NewCodexWriter(home)
	if deps.LookupEnv != nil {
		w.LookupEnv = deps.LookupEnv
	}
	return w, nil
}

// SelectModel picks the best Codex model from the provider's model list, or falls back to
// FallbackModel when no suitable model is available.
func (a *Adapter) SelectModel(models []string) (selected string, isFallback bool) {
	if picked := SelectDefaultCodexModel(models); picked != "" {
		return picked, false
	}
	return FallbackModel, true
}

// RankModels sorts candidate provider models from most to least recommended for Codex.
func (a *Adapter) RankModels(models []string) []string {
	return RankCodexModels(models)
}

// Verify performs a minimal live OpenAI Responses API probe against the saved Codex config.
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New(i18n.T("Codex 配置为空，无法执行验活", "Codex configuration is empty; cannot verify"))
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, *deps.ProxyConfig)
	}
	return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
}

// WrapUpHints returns post-onboarding launch instructions for Codex CLI.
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
