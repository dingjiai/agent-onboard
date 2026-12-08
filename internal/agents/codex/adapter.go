package codex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time interface assertion.
var _ agent.Adapter = (*Adapter)(nil)

// Adapter implements internal/agent.Adapter for Codex CLI (@openai/codex).
type Adapter struct{}

// New constructs the Codex CLI agent adapter.
func New() *Adapter {
	return &Adapter{}
}

// InstallDir returns the v1-compatible managed npm prefix (<appHome>/npm-global) for Codex CLI.
func InstallDir(appHome string) string {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return ""
	}
	return install.ManagedInstallDir(filepath.Clean(trimmed), ManagedSubdir)
}

// Meta returns static metadata and security boundaries for Codex CLI.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 AgentID,
		DisplayName:        "Codex CLI",
		ShortDesc:          "OpenAI 协议 · 代码生成与编辑",
		BinaryName:         BinaryName,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: "国内 npm 镜像",
		MinNodeMajor:       MinNodeMajor,
		Protocol:           provider.ProtocolOpenAIResponses,
		SensitiveFileNames: []string{authFileName, configFileName},
		ExcludedDirNames:   []string{config.BackupDirName},
		SecretEnvVars:      []string{codexEnvKey},
		SupportsLiveVerify: true,
	}
}

// ConfigHome resolves the Codex config directory, honoring deps.ConfigHomeOverride first.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	if override := strings.TrimSpace(deps.ConfigHomeOverride); override != "" {
		return filepath.Clean(override), nil
	}
	return CodexHome()
}

// Detect inspects Codex CLI installation, Codex Desktop App companion presence, and
// whether a valid Codex configuration is already present.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := &agent.DetectResult{
		AgentID: AgentID,
	}

	var extraDirs []string
	if installDir := InstallDir(deps.AppHome); installDir != "" {
		extraDirs = append(extraDirs,
			installDir,
			filepath.Join(installDir, "bin"),
		)
	}

	lookFn := deps.LookToolFn
	if lookFn == nil {
		lookFn = detect.LookTool
	}
	if binPath, ver, ok := lookFn(ctx, BinaryName, extraDirs, "--version"); ok {
		res.Installed = true
		res.BinaryPath = binPath
		res.Version = ver
		res.NeedsInstall = false
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Codex CLI",
			Status: detect.StatusPass,
			Detail: fmt.Sprintf("已安装 %s（%s）", ver, binPath),
		})
	} else {
		res.Installed = false
		res.NeedsInstall = true
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Codex CLI",
			Status: detect.StatusWarn,
			Detail: fmt.Sprintf("未检测到 Codex CLI，将自动从国内 npm 镜像安装 %s。", NpmPackage),
		})
	}

	appFn := deps.DetectAppFn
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

// Install installs @openai/codex into the v1-compatible <AppHome>/npm-global prefix
// using NpmPackageInstaller, or idempotently repairs shims/PATH when already installed
// inside the managed prefix.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	appHome := strings.TrimSpace(deps.AppHome)
	installDir := InstallDir(appHome)

	installer := &install.NpmPackageInstaller{
		AppHome:            appHome,
		InstallDir:         installDir,
		PackageName:        NpmPackage,
		BinaryName:         BinaryName,
		DisplayNameStr:     "Codex CLI",
		AgentID:            AgentID,
		LegacyCompatFields: true,
		State:              st,
		NpmRegistry:        deps.NpmRegistry,
		NpmRegistries:      deps.NpmRegistries,
		ProxyConfig:        deps.ProxyConfig,
		PathStore:          deps.PathStore,
		Runner:             deps.Runner,
		LookPath:           deps.LookPath,
	}

	if det != nil && det.Installed && !det.NeedsInstall {
		_, reconciled, err := installer.ReconcileManagedInstall(deps.TargetOS, det.BinaryPath, deps.UsingManagedNode)
		if err != nil {
			return err
		}
		if reconciled && st != nil {
			a.recordAgentState(deps, st)
			if appHome != "" {
				if err := state.Save(appHome, st); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if appHome == "" {
		return errors.New("未指定应用数据目录（AppHome），无法安装 Codex CLI")
	}
	if err := installer.Install(ctx); err != nil {
		return err
	}

	if st != nil {
		a.recordAgentState(deps, st)
		if err := state.Save(appHome, st); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) recordAgentState(deps agent.RuntimeDeps, st *state.State) {
	ag := st.EnsureAgent(AgentID)
	if ag.ConfigHome == "" {
		if cfgHome, err := a.ConfigHome(deps); err == nil && cfgHome != "" {
			ag.ConfigHome = cfgHome
		}
	}
	if !slices.Contains(ag.RequiredRuntimes, "node") {
		ag.RequiredRuntimes = append(ag.RequiredRuntimes, "node")
	}
	st.MarkAgentStep(AgentID, "install")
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
// Out-of-box default hints are populated directly from DefaultRules via CollectWrapUpNotes.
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
