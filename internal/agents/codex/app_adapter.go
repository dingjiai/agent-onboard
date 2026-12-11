package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time interface assertions.
var (
	_ agent.Adapter     = (*AppAdapter)(nil)
	_ agent.ModelRanker = (*AppAdapter)(nil)
)

// AppAdapter implements internal/agent.Adapter for the first-class Codex App (Desktop) target.
// It shares CodexWriter and AuthScope ("codex") with Codex CLI while keeping detection,
// MSIX/Store installation, and desktop launch fully independent.
type AppAdapter struct {
	// DetectAppxFn optionally overrides read-only AppX detection for isolated unit tests.
	DetectAppxFn func(ctx context.Context) (detect.AppxPackageInfo, bool)
	// FileCandidatesFn optionally overrides desktop .exe fallback paths for tests.
	FileCandidatesFn func() []string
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
		SecretEnvVars:      []string{codexEnvKey},
		ConflictEnvVars:    []string{codexEnvKey, "OPENAI_BASE_URL"},
		SupportsLiveVerify: true,
	}
}

// ConfigHome resolves the shared Codex config directory (~/.codex).
func (a *AppAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, CodexHome)
}

// Detect performs read-only detection for Codex App on Windows via AppModel/Appx
// (falling back to well-known Codex.exe paths) and inspects the shared ~/.codex config.
func (a *AppAdapter) Detect(ctx context.Context, deps agent.RuntimeDeps, host *detect.Report) (*agent.DetectResult, error) {
	res := &agent.DetectResult{
		TargetID: AppTargetID,
	}

	targetOS := strings.TrimSpace(deps.TargetOS)
	if targetOS == "" && host != nil {
		targetOS = strings.TrimSpace(host.OS.GOOS)
	}
	if targetOS == "" {
		targetOS = runtime.GOOS
	}

	checkID := "target_app:" + AppTargetID
	label := "Codex App"
	if strings.EqualFold(targetOS, "windows") {
		if info, ok := a.detectInstalledApp(ctx); ok {
			res.Installed = true
			res.Version = info.Version
			res.Location = info.Location
			res.NeedsInstall = false
			res.CheckItems = append(res.CheckItems, detect.CheckItem{
				ID:     checkID,
				Name:   label,
				Status: detect.StatusPass,
				Detail: i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", info.Version, info.Location),
			})
		} else {
			res.Installed = false
			res.NeedsInstall = true
			res.CheckItems = append(res.CheckItems, detect.CheckItem{
				ID:     checkID,
				Name:   label,
				Status: detect.StatusWarn,
				Detail: i18n.T("未检测到 Codex App 桌面端。", "Codex App desktop not detected."),
			})
		}
	}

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

type detectedApp struct {
	Version  string
	Location string
	PkgName  string
}

func (a *AppAdapter) detectInstalledApp(ctx context.Context) (detectedApp, bool) {
	// 1. Standalone desktop .exe candidates
	var candidates []string
	if a != nil && a.FileCandidatesFn != nil {
		candidates = a.FileCandidatesFn()
	} else {
		candidates = codexAppFileCandidates(os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles"))
	}
	for _, p := range candidates {
		if !filepath.IsAbs(p) {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			ver, _ := detect.ReadPEProductVersion(p)
			return detectedApp{Version: ver, Location: p}, true
		}
	}

	// 2. Microsoft Store / MSIX AppModel package lookup
	var (
		pkg detect.AppxPackageInfo
		ok  bool
	)
	if a != nil && a.DetectAppxFn != nil {
		pkg, ok = a.DetectAppxFn(ctx)
	} else {
		pkg, ok = detect.DetectAppxPackage(ctx, detect.AppxMatchOptions{
			ExactName:         catalog.AppxNameCodexApp,
			NameContains:      []string{"codex"},
			ExcludeSubstrings: []string{"runtime"},
		})
	}
	if ok {
		loc := "Microsoft Store (" + pkg.PackageFullName + ")"
		ver := strings.TrimSpace(pkg.ArchVersion)
		if ver == "" {
			ver = strings.TrimSpace(pkg.BundleVersion)
		}
		return detectedApp{
			Version:  ver,
			Location: loc,
			PkgName:  pkg.PackageName,
		}, true
	}
	return detectedApp{}, false
}

func codexAppFileCandidates(localAppData, progFiles string) []string {
	var candidates []string
	if base := strings.TrimSpace(localAppData); base != "" && filepath.IsAbs(base) {
		candidates = append(candidates,
			filepath.Join(base, "Programs", "Codex", "Codex.exe"),
			filepath.Join(base, "OpenAI", "Codex", "Codex.exe"),
		)
	}
	if base := strings.TrimSpace(progFiles); base != "" && filepath.IsAbs(base) {
		candidates = append(candidates,
			filepath.Join(base, "Codex", "Codex.exe"),
		)
	}
	return candidates
}

// Install installs Codex App on Windows via the 4-tier per-user Microsoft Store / MSIX driver.
func (a *AppAdapter) Install(ctx context.Context, deps agent.RuntimeDeps, _ *agent.DetectResult, st *state.State) error {
	targetOS := strings.TrimSpace(deps.TargetOS)
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if !strings.EqualFold(targetOS, "windows") {
		return &ui.UserError{
			Title: i18n.T("当前平台不支持自动安装 Codex App", "Automatic Codex App installation is not supported on this OS"),
			Cause: i18n.Tf("Codex App 桌面端目前仅支持 Windows（当前平台：%s）。", "Codex App desktop is only supported on Windows (current OS: %s).", targetOS),
			Fix:   []string{i18n.T("请在 macOS / Linux 上使用 Codex CLI（agent-onboard install --target codex-cli）。", "Use Codex CLI on macOS/Linux (`agent-onboard install --target codex-cli`).")},
		}
	}
	inst := msstore.NewCodexAppInstaller(msstore.StoreAppInstaller{
		AppHome:       deps.AppHome,
		TargetOS:      targetOS,
		TargetArch:    deps.TargetArch,
		CustomMSIXURL: strings.TrimSpace(os.Getenv("AGENT_ONBOARD_CODEX_APP_URL")),
		HTTPClient:    deps.HTTPClient,
		Runner:        deps.Runner,
		LookPath:      deps.LookPath,
	})
	res, err := inst.Install(ctx)
	if err != nil {
		return &ui.UserError{
			Title: i18n.T("安装 Codex App 桌面端未完成", "Codex App installation did not complete"),
			Cause: err.Error(),
			Fix:   CodexAppManualGuide(),
			Err:   err,
		}
	}
	if st != nil && !res.StoreOpened {
		tg := st.EnsureTarget(AppTargetID)
		tg.AuthScope = AuthScope
		tg.InstallKind = state.InstallKindMSStore
		tg.ManagedInstall = true
		tg.PackageName = catalog.AppxNameCodexApp
		tg.Channel = string(res.Channel)
		if tg.InstalledAt.IsZero() {
			tg.InstalledAt = time.Now().UTC()
		}
		if cfgHome, hErr := a.ConfigHome(deps); hErr == nil && cfgHome != "" && tg.ConfigHome == "" {
			tg.ConfigHome = cfgHome
		}
		st.MarkTargetStep(AppTargetID, "install")
		if strings.TrimSpace(deps.AppHome) != "" {
			if err := state.Save(deps.AppHome, st); err != nil {
				return err
			}
		}
	}
	return nil
}

// Config constructs the shared Codex configuration Writer.
func (a *AppAdapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	return NewCodexWriter(home), nil
}

// SelectModel picks the best Codex model from the provider's model list.
func (a *AppAdapter) SelectModel(models []string) (selected string, isFallback bool) {
	if picked := SelectDefaultCodexModel(models); picked != "" {
		return picked, false
	}
	return FallbackModel, true
}

// RankModels sorts candidate provider models from most to least recommended for Codex.
func (a *AppAdapter) RankModels(models []string) []string {
	return RankCodexModels(models)
}

// Verify performs a minimal live OpenAI Responses API probe against the shared Codex config.
func (a *AppAdapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New(i18n.T("Codex 配置为空，无法执行验活", "Codex configuration is empty; cannot verify"))
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, *deps.ProxyConfig)
	}
	return verify.ProbeResponses(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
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
		ExtraLaunchNotes: config.CollectWrapUpNotes(DefaultRules(), applied),
	}
}
