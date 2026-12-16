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
)

// Compile-time interface assertions.
var (
	_ agent.Adapter     = (*AppAdapter)(nil)
	_ agent.ModelRanker = (*AppAdapter)(nil)
)

// AppAdapter is a thin first-class target adapter for Codex App (Desktop).
// It embeds Adapter to share CodexWriter, AuthScope ("codex"), model ranking,
// and live verification with Codex CLI, while binary/AppX probing and MSIX
// installation are driven centrally by Engine via GlobalCatalog (DriverMSStore).
type AppAdapter struct {
	Adapter
}

// NewApp constructs the first-class Codex App target adapter ("codex-app").
func NewApp() *AppAdapter {
	return &AppAdapter{}
}

// Meta returns static metadata and security boundaries for Codex App.
func (a *AppAdapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 AppTargetID,
		Kind:               catalog.TargetKindApp,
		AuthScope:          AuthScope,
		DisplayName:        "Codex App",
		ShortDesc:          i18n.T("OpenAI 官方图形界面桌面端，与 Codex CLI 共用 ~/.codex 配置", "Official OpenAI desktop GUI app sharing ~/.codex config with Codex CLI"),
		InstallSourceLabel: i18n.T("Microsoft Store / MSIX", "Microsoft Store / MSIX"),
		Protocol:           provider.ProtocolOpenAIResponses,
		SensitiveFileNames: []string{authFileName, configFileName},
		ExcludedDirNames:   []string{config.BackupDirName},
		SecretEnvVars:      []string{codexEnvKey, codexAPIKeyEnv},
		ConflictEnvVars:    []string{codexEnvKey, codexAPIKeyEnv, "OPENAI_BASE_URL"},
		SupportsLiveVerify: true,
	}
}

// Detect inspects the shared ~/.codex config/auth status.
// Installation status and AppX/PE version probing are provided centrally by Engine.ProbeComponent.
func (a *AppAdapter) Detect(_ context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := &agent.DetectResult{TargetID: AppTargetID}
	if !deps.SkipConfigRead {
		if w, err := a.Config(deps); err == nil && w != nil {
			if st, err := w.InspectAuth(); err == nil && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				res.Configured = true
			}
		}
	}
	return res, nil
}

// Config constructs the Codex App configuration Writer using AppDefaultRules().
func (a *AppAdapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	w := NewCodexAppWriter(home)
	if deps.LookupEnv != nil {
		w.LookupEnv = deps.LookupEnv
	}
	return w, nil
}

// Install is driven centrally by Engine's DriverMSStore pipeline (installStoreAppComponent).
func (a *AppAdapter) Install(context.Context, agent.RuntimeDeps, *agent.DetectResult, *state.State) error {
	return errors.New("codex-app installation is driven by engine DriverMSStore")
}

// WrapUpHints returns post-onboarding launch instructions for Codex App.
func (a *AppAdapter) WrapUpHints(_ *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	var applied []string
	if writeRes != nil {
		applied = writeRes.AppliedDefaults
	}
	return agent.WrapUpInfo{
		LaunchCommand:    "Codex App",
		SamplePrompt:     i18n.T("帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释", "Summarize the files in the current directory in plain English"),
		ExtraLaunchNotes: config.CollectWrapUpNotes(AppDefaultRules(), applied),
	}
}
