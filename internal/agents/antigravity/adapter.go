package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

type cliAdapter struct{}

var (
	_ agent.Adapter     = (*cliAdapter)(nil)
	_ agent.ModelRanker = (*cliAdapter)(nil)
)

// NewCLI returns the first-class Antigravity CLI (agy) target adapter.
func NewCLI() agent.Adapter { return &cliAdapter{} }

func (a *cliAdapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 TargetID,
		Kind:               catalog.TargetKindCLI,
		AuthScope:          AuthScope,
		DisplayName:        "Antigravity CLI",
		ShortDesc:          i18n.T("Google Antigravity · 官方新一代终端 AI 编程助手", "Google Antigravity · Official terminal AI coding agent"),
		BinaryName:         BinaryName,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: "Antigravity CLI (agy)",
		Protocol:           provider.ProtocolGeminiGenerateContent,
		SensitiveFileNames: []string{settingsFileName, envFileName, baselineFileName, oauthTokenFileName},
		SecretEnvVars:      []string{envKeyAPIKey},
		SupportsLiveVerify: true,
	}
}

func (a *cliAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	if override := strings.TrimSpace(deps.ConfigHomeOverride); override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New(i18n.T("无法定位用户主目录", "failed to locate user home directory"))
	}
	return filepath.Join(home, ".gemini", "antigravity-cli"), nil
}

func (a *cliAdapter) Detect(ctx context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	targetOS := strings.TrimSpace(deps.TargetOS)
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	managedDir := install.ManagedInstallDir(deps.AppHome, ManagedSubdir)
	var extraDirs []string
	if managedDir != "" {
		extraDirs = append(extraDirs, managedDir)
	}
	extraDirs = append(extraDirs, install.AntigravityDefaultDirs(targetOS)...)

	lookFn := detect.LookTool
	if deps.LookToolFn != nil {
		lookFn = deps.LookToolFn
	}

	res := &agent.DetectResult{TargetID: TargetID}
	if bin, ver, ok := lookFn(ctx, BinaryName, extraDirs, "--version"); ok {
		res.Installed = true
		res.Location = bin
		res.Version = catalog.NormalizeVersion(ver)
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
	} else {
		res.NeedsInstall = true
	}

	w, err := a.Config(deps)
	if err == nil && w != nil {
		cfgDir, _ := a.ConfigHome(deps)
		_, manifestErr := os.Stat(filepath.Join(w.BackupDir(), "manifest.json"))
		cs := &agent.ConfigSnapshot{
			ConfigDir:   cfgDir,
			ConfigPaths: w.TargetPaths(),
			HasBackup:   manifestErr == nil,
		}
		for _, p := range w.TargetPaths() {
			if _, sErr := os.Stat(p); sErr == nil {
				cs.ConfigExists = true
				break
			}
		}
		if insp, ok := w.(config.AuthInspector); ok {
			if authSt, aErr := insp.InspectAuth(); aErr == nil {
				cs.CredentialState = authSt.State
				cs.OAuthConfigured = authSt.OAuthPresent
				cs.KeyConfigured = authSt.KeyConfigured
				cs.BaseURL = authSt.BaseURL
				cs.Model = authSt.Model
				cs.AuthMode = authSt.AuthMode
				cs.ConflictReason = authSt.ConflictReason
				cs.Configured = authSt.State == config.CredAPIKey
				res.Configured = cs.Configured
			}
		}
		res.ConfigSnapshot = cs
	}
	return res, nil
}

func (a *cliAdapter) Install(ctx context.Context, deps agent.RuntimeDeps, _ *agent.DetectResult, st *state.State) error {
	_, err := install.InstallAntigravityCLI(ctx, st, install.AntigravityInstallOptions{
		AppHome:    deps.AppHome,
		TargetOS:   deps.TargetOS,
		TargetArch: deps.TargetArch,
		HTTPClient: deps.HTTPClient,
		PathStore:  deps.PathStore,
	})
	return err
}

func (a *cliAdapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	dir, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	return NewWriter(dir), nil
}

func (a *cliAdapter) SelectModel(models []string) (string, bool) {
	return SelectModel(models)
}

func (a *cliAdapter) RankModels(models []string) []string {
	return RankModels(models)
}

func (a *cliAdapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultModel
	}
	var proxyArgs []netutil.ProxyConfig
	if deps.ProxyConfig != nil {
		proxyArgs = []netutil.ProxyConfig{*deps.ProxyConfig}
	}
	return verify.ProbeGeminiGenerateContent(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, model, proxyArgs...)
}

func (a *cliAdapter) WrapUpHints(_ *agent.DetectResult, _ *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{
		LaunchCommand: BinaryName,
		SamplePrompt:  "Explain the structure of this repository",
		ExtraLaunchNotes: []string{
			i18n.T(
				"若使用 Google 官方账号登录，与本机 Antigravity 桌面端共享登录态；API Key 模式通过 settings.json 与受管环境变量生效。",
				"Official Google login shares credentials with the local Antigravity desktop app; API Key mode activates via settings.json and managed environment variables.",
			),
		},
	}
}
