package gemini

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

var (
	_ agent.Adapter     = (*Adapter)(nil)
	_ agent.ModelRanker = (*Adapter)(nil)
)

// Adapter implements agent.Adapter for Google Gemini CLI (@google/gemini-cli).
type Adapter struct{}

// NewCLI constructs the first-class Gemini CLI target adapter ("gemini-cli").
func NewCLI() *Adapter { return &Adapter{} }

// New is an alias for NewCLI.
func New() *Adapter { return NewCLI() }

func (a *Adapter) npmSpec() agent.NpmAgentSpec {
	return agent.NpmAgentSpec{
		TargetID:      TargetID,
		AuthScope:     AuthScope,
		DisplayName:   "Gemini CLI",
		CLILabel:      "Gemini CLI",
		BinaryName:    BinaryName,
		NpmPackage:    NpmPackage,
		ManagedSubdir: ManagedSubdir,
		ConfigHome:    a.ConfigHome,
	}
}

// Meta returns static capabilities and security metadata for Gemini CLI.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 TargetID,
		Kind:               catalog.TargetKindCLI,
		AuthScope:          AuthScope,
		DisplayName:        "Gemini CLI",
		ShortDesc:          i18n.T("Google Gemini 协议 · 开源终端 AI 编程助手", "Google Gemini protocol · Open-source terminal AI coding assistant"),
		BinaryName:         BinaryName,
		NpmPackage:         NpmPackage,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: i18n.T("npm 软件源", "npm registry"),
		Protocol:           provider.ProtocolGeminiGenerateContent,
		SensitiveFileNames: []string{
			settingsFileName,
			envFileName,
			oauthCredsFileName,
			accountsFileName,
		},
		ExcludedDirNames: []string{
			config.BackupDirName,
			"backups",
		},
		SecretEnvVars: []string{
			"GEMINI_API_KEY",
			"GOOGLE_API_KEY",
		},
		ConflictEnvVars: []string{
			"GEMINI_API_KEY",
			"GOOGLE_API_KEY",
			"GOOGLE_GEMINI_BASE_URL",
			"GOOGLE_GENAI_USE_VERTEXAI",
		},
		SupportsLiveVerify: true,
	}
}

// ConfigHome returns the active Gemini CLI config directory (~/.gemini).
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, GeminiConfigDir)
}

// Detect performs read-only checks for Gemini CLI and existing configuration.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := a.npmSpec().DetectCLI(ctx, deps)
	if w, err := a.Config(deps); err == nil && w != nil {
		if insp, ok := w.(config.AuthInspector); ok {
			if st, err := insp.InspectAuth(); err == nil && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				res.Configured = true
			}
		} else if cfg, err := w.ReadCurrent(); err == nil && cfg != nil && cfg.BaseURL != "" && cfg.APIKey != "" {
			res.Configured = true
		}
	}
	return res, nil
}

// Install installs @google/gemini-cli into <AppHome>/agents/gemini-cli/npm.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	return a.npmSpec().InstallCLI(ctx, deps, det, st)
}

// Config returns the config.Writer for Gemini CLI.
func (a *Adapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	w := NewGeminiWriter(home)
	if deps.LookupEnv != nil {
		w.LookupEnv = deps.LookupEnv
	}
	return w, nil
}

// SelectModel picks the best available Gemini model from models, falling back to FallbackModel.
func (a *Adapter) SelectModel(models []string) (string, bool) {
	if selected := SelectDefaultGeminiModel(models); selected != "" {
		return selected, false
	}
	return FallbackModel, true
}

// RankModels sorts candidate provider models from most to least recommended for Gemini CLI.
func (a *Adapter) RankModels(models []string) []string {
	return RankGeminiModels(models)
}

// Verify runs a minimal live Gemini generateContent probe.
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New(i18n.T("Gemini CLI 配置为空，无法执行验活", "Gemini CLI configuration is empty; cannot verify"))
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeGeminiGenerateContent(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, *deps.ProxyConfig)
	}
	return verify.ProbeGeminiGenerateContent(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
}

// WrapUpHints returns post-onboarding launch instructions for Gemini CLI.
func (a *Adapter) WrapUpHints(_ *agent.DetectResult, _ *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{
		LaunchCommand: BinaryName,
		SamplePrompt:  i18n.T("帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释", "Summarize the files in the current directory in plain English"),
	}
}
