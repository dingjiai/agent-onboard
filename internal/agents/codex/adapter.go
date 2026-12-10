package codex

import (
	"context"
	"errors"
	"fmt"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time interface assertions.
var (
	_ agent.Adapter           = (*Adapter)(nil)
	_ agent.CompanionDetector = (*Adapter)(nil)
	_ agent.ModelRanker       = (*Adapter)(nil)
)

// Adapter implements internal/agent.Adapter for Codex CLI (@openai/codex).
type Adapter struct {
	DetectAppFn func(ctx context.Context) (bool, string)
}

// New constructs the Codex CLI agent adapter.
func New() *Adapter {
	return &Adapter{}
}

// InstallDir returns the isolated managed npm prefix (<appHome>/agents/codex/npm) for Codex CLI.
func InstallDir(appHome string) string {
	return agent.ManagedInstallDir(appHome, ManagedSubdir)
}

func (a *Adapter) npmSpec() agent.NpmAgentSpec {
	return agent.NpmAgentSpec{
		AgentID:       AgentID,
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
		ID:                 AgentID,
		DisplayName:        "Codex CLI",
		ShortDesc:          "OpenAI 协议 · 代码生成与编辑",
		BinaryName:         BinaryName,
		NpmPackage:         NpmPackage,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: "国内 npm 镜像",
		MinNodeMajor:       MinNodeMajor,
		Protocol:           provider.ProtocolOpenAIResponses,
		SensitiveFileNames: []string{authFileName, configFileName},
		ExcludedDirNames:   []string{config.BackupDirName},
		SecretEnvVars:      []string{codexEnvKey},
		ConflictEnvVars:    []string{codexEnvKey, "OPENAI_BASE_URL"},
		SupportsLiveVerify: true,
		Companion: &agent.CompanionMeta{
			ID:               CompanionAppID,
			Name:             "Codex App",
			DisplayName:      "Codex App（桌面端）",
			Description:      "OpenAI 官方图形界面桌面端，与 Codex CLI 共用 ~/.codex 配置",
			SharedConfigNote: "CLI 与 App 共用 ~/.codex 配置，此处修改两边同时生效",
			Platforms:        []string{"windows"},
			ManualGuide:      CodexAppManualGuide(),
		},
	}
}

// DetectCompanion checks whether the Codex / ChatGPT Desktop companion app is installed.
func (a *Adapter) DetectCompanion(ctx context.Context) (bool, string) {
	if a != nil && a.DetectAppFn != nil {
		return a.DetectAppFn(ctx)
	}
	return DetectCodexApp(ctx)
}

// ConfigHome resolves the Codex config directory, honoring deps.ConfigHomeOverride first.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, CodexHome)
}

// Detect inspects Codex CLI installation, Codex Desktop App companion presence, and
// whether a valid Codex configuration is already present.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := a.npmSpec().DetectCLI(ctx, deps)

	appFn := a.DetectAppFn
	if appFn == nil {
		appFn = deps.DetectAppFn
	}
	if appFn == nil {
		appFn = DetectCodexApp
	}
	if found, loc := appFn(ctx); found {
		res.CompanionFound = true
		res.CompanionPath = loc
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Codex App（桌面端）",
			Status: detect.StatusPass,
			Detail: fmt.Sprintf("已检测到桌面端（%s），将共享同一份配置。", loc),
		})
		res.InstallNotice = &detect.CheckItem{
			Name:   "Codex App（桌面端）",
			Status: detect.StatusPass,
			Detail: "已检测到 Codex App 桌面端，接下来写入的配置将同时对其生效。",
		}
	} else {
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Codex App（桌面端）",
			Status: detect.StatusWarn,
			Detail: "未检测到桌面端（不自动下载桌面端，配完后将提供手动安装指引；装好即可共享配置）。",
		})
		res.InstallNotice = &detect.CheckItem{
			Name:   "Codex App（桌面端）",
			Status: detect.StatusWarn,
			Detail: "未检测到 Codex App 桌面端（不自动下载桌面端，配完后会给出手动安装指引）。",
		}
	}

	if w, err := a.Config(deps); err == nil && w != nil {
		if _, err := w.ReadCurrent(); err == nil {
			res.Configured = true
		}
	}

	return res, nil
}

// Install installs @openai/codex into <AppHome>/agents/codex/npm using NpmPackageInstaller,
// or idempotently repairs shims/PATH when already installed inside the managed prefix.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	return a.npmSpec().InstallCLI(ctx, deps, det, st)
}

// Config constructs the Codex configuration Writer (honoring deps.ConfigWriterOverride).
func (a *Adapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	return NewCodexWriter(home), nil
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
		return nil, errors.New("Codex 配置为空，无法执行验活")
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, *deps.ProxyConfig)
	}
	return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
}

// WrapUpHints returns post-onboarding launch instructions and companion guidance for Codex.
func (a *Adapter) WrapUpHints(det *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	var applied []string
	if writeRes != nil {
		applied = writeRes.AppliedDefaults
	}
	info := agent.WrapUpInfo{
		LaunchCommand:    BinaryName,
		SamplePrompt:     "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释",
		ExtraLaunchNotes: config.CollectWrapUpNotes(DefaultRules, applied),
		CompanionTitle:   "如需图形界面（Codex App）",
	}

	if det != nil && det.CompanionFound {
		info.CompanionLines = []string{
			"或直接打开已安装的 Codex / ChatGPT 桌面端（若之前已打开请先彻底退出再重开以加载新配置）。",
		}
	} else {
		info.CompanionLines = CodexAppManualGuide()
	}

	return info
}
