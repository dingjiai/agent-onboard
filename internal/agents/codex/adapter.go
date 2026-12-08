package codex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

const (
	AgentID = "codex"

	windowsSandboxWrapUpHint = "已默认启用免管理员沙箱，首次打开即可直接中文对话（如需更强隔离，后续可用管理员权限重新初始化沙箱）"
)

// Compile-time interface assertion.
var _ agent.Adapter = (*Adapter)(nil)

// Adapter implements internal/agent.Adapter for Codex CLI (@openai/codex).
type Adapter struct{}

// New constructs the Codex CLI agent adapter.
func New() *Adapter {
	return &Adapter{}
}

// Meta returns static metadata and security boundaries for Codex CLI.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 AgentID,
		DisplayName:        "Codex CLI",
		ShortDesc:          "OpenAI 协议 · 代码生成与编辑",
		BinaryName:         "codex",
		MinNodeMajor:       detect.MinNodeMajor,
		Protocol:           provider.ProtocolOpenAIResponses,
		SensitiveFileNames: []string{"auth.json", "config.toml"},
		ExcludedDirNames:   []string{config.BackupDirName},
		SupportsLiveVerify: true,
	}
}

// ConfigHome resolves the Codex config directory, honoring deps.ConfigHomeOverride first.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	if override := strings.TrimSpace(deps.ConfigHomeOverride); override != "" {
		return filepath.Clean(override), nil
	}
	return config.CodexHome()
}

// Detect inspects Codex CLI installation, Codex Desktop App companion presence, and
// whether a valid Codex configuration is already present.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	res := &agent.DetectResult{
		AgentID: AgentID,
	}

	var extraDirs []string
	if appHome := strings.TrimSpace(deps.AppHome); appHome != "" {
		installDir := install.DefaultNpmInstallDir(appHome, a.Meta().ID)
		extraDirs = append(extraDirs,
			installDir,
			filepath.Join(installDir, "bin"),
		)
	}

	lookFn := deps.LookToolFn
	if lookFn == nil {
		lookFn = detect.LookTool
	}
	if binPath, ver, ok := lookFn(ctx, "codex", extraDirs, "--version"); ok {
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
			Detail: "未检测到 Codex CLI，将自动从国内 npm 镜像安装 @openai/codex。",
		})
	}

	appFn := deps.DetectAppFn
	if appFn == nil {
		appFn = detect.DetectCodexApp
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
// using NpmPackageInstaller unless Codex CLI is already installed.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	if det != nil && det.Installed && !det.NeedsInstall {
		return nil
	}
	if strings.TrimSpace(deps.AppHome) == "" {
		return errors.New("未指定应用数据目录（AppHome），无法安装 Codex CLI")
	}

	installDir := install.DefaultNpmInstallDir(deps.AppHome, a.Meta().ID)
	installer := &install.NpmPackageInstaller{
		AppHome:        deps.AppHome,
		InstallDir:     installDir,
		PackageName:    install.CodexNpmPackage,
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        AgentID,
		State:          st,
		NpmRegistry:    deps.NpmRegistry,
		NpmRegistries:  deps.NpmRegistries,
		ProxyConfig:    deps.ProxyConfig,
		PathStore:      deps.PathStore,
		Runner:         deps.Runner,
		LookPath:       deps.LookPath,
	}
	if err := installer.Install(ctx); err != nil {
		return err
	}

	if st != nil {
		ag := st.EnsureAgent(AgentID)
		if ag.ConfigHome == "" {
			if cfgHome, err := a.ConfigHome(deps); err == nil {
				ag.ConfigHome = cfgHome
			}
		}
		if !containsStr(ag.RequiredRuntimes, "node") {
			ag.RequiredRuntimes = append(ag.RequiredRuntimes, "node")
		}
		st.MarkAgentStep(AgentID, "install")
	}
	return nil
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
	return config.NewCodexWriter(home), nil
}

// SelectModel picks the best Codex model from the provider's model list, or falls back to
// provider.FallbackCodexModel when no suitable model is available.
func (a *Adapter) SelectModel(models []string) (selected string, isFallback bool) {
	if picked := provider.SelectDefaultCodexModel(models); picked != "" {
		return picked, false
	}
	return provider.FallbackCodexModel, true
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
// The Windows sandbox hint is included ONLY when writeRes.AppliedDefaults actually applied
// the windows.sandbox Set-if-Absent default during this run.
func (a *Adapter) WrapUpHints(det *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	info := agent.WrapUpInfo{
		LaunchCommand:  "codex",
		SamplePrompt:   "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释",
		CompanionTitle: "如需图形界面（Codex App）",
	}

	if writeRes != nil && containsStr(writeRes.AppliedDefaults, config.CodexWindowsSandboxDefaultKey) {
		info.ExtraLaunchNote = windowsSandboxWrapUpHint
	}

	if det != nil && det.CompanionFound {
		info.CompanionLines = []string{
			"或直接打开已安装的 Codex / ChatGPT 桌面端（若之前已打开请先彻底退出再重开以加载新配置）。",
		}
	} else {
		info.CompanionLines = install.CodexAppManualGuide()
	}

	return info
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
