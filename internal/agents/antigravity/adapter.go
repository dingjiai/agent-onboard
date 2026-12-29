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

const (
	TargetID                         = catalog.ComponentAntigravityCLI
	AuthScope                        = catalog.AuthScopeAntigravityCLI
	BinaryName                       = "agy"
	DefaultBaseURL                   = "https://generativelanguage.googleapis.com"
	DefaultModel                     = catalog.DefaultAntigravityModel
	ManagedSubdir                    = "agents/antigravity-cli/bin"
	gatewayConfigFileName            = "config.json"
	settingsFileName                 = "settings.json"
	onboardingFileName               = "onboarding.json"
	envFileName                      = ".agent-onboard.env"
	oauthTokenFileName               = "antigravity-oauth-token"
	envKeyAPIKey                     = "GEMINI_API_KEY"
	envKeyBaseURL                    = "GOOGLE_GEMINI_BASE_URL"
	envKeyGatewayAPIKey              = "AGY_LLM_GATEWAY_API_KEY"
	providerValueGemini              = "gemini"
	wireProtocolGenAI                = "genai"
	headerGoogAPIKey                 = "x-goog-api-key"
	defaultNonBuiltinMaxTokens       = 131072
	defaultNonBuiltinMaxOutputTokens = 16384
)

type cliAdapter struct{}

var (
	_ agent.Adapter           = (*cliAdapter)(nil)
	_ agent.ModelRanker       = (*cliAdapter)(nil)
	_ agent.LaunchEnvProvider = (*cliAdapter)(nil)
)

// NewCLI returns the first-class Antigravity CLI (agy) target adapter.
func NewCLI() agent.Adapter { return &cliAdapter{} }

var userHomeDirFn = os.UserHomeDir

func defaultConfigHome() (string, error) {
	home, err := userHomeDirFn()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New(i18n.T("无法定位用户主目录", "failed to locate user home directory"))
	}
	return filepath.Join(home, ".gemini", "antigravity-cli"), nil
}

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
		SensitiveFileNames: []string{gatewayConfigFileName, settingsFileName, envFileName, oauthTokenFileName},
		SecretEnvVars:      []string{envKeyAPIKey, envKeyGatewayAPIKey},
		ConflictEnvVars:    append([]string{envKeyAPIKey, envKeyBaseURL}, agyGatewayEnvVars...),
		SupportsLiveVerify: true,
	}
}

func (a *cliAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, defaultConfigHome)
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
	displayName := a.Meta().DisplayName
	if bin, ver, ok := lookFn(ctx, BinaryName, extraDirs, "--version"); ok {
		res.Installed, res.Location, res.Version = true, bin, catalog.NormalizeVersion(ver)
		res.Managed = managedDir != "" && fsutil.IsSameOrDescendant(managedDir, bin)
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			ID:     "target_cli:" + TargetID,
			Name:   displayName,
			Status: detect.StatusPass,
			Detail: i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", res.Version, bin),
		})
	} else {
		res.NeedsInstall = true
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			ID:     "target_cli:" + TargetID,
			Name:   displayName,
			Status: detect.StatusWarn,
			Detail: i18n.T("未检测到 Antigravity CLI，将自动下载安装原生客户端 agy。", "Antigravity CLI not detected; native binary agy will be installed automatically."),
		})
	}

	if !deps.SkipConfigRead {
		if w, err := a.Config(deps); err == nil && w != nil {
			cfgDir, _ := a.ConfigHome(deps)
			cs := &agent.ConfigSnapshot{ConfigDir: cfgDir, ConfigPaths: w.TargetPaths()}
			for _, p := range w.TargetPaths() {
				if _, sErr := os.Stat(p); sErr == nil {
					cs.ConfigExists = true
					break
				}
			}
			if st, aErr := w.InspectAuth(); aErr == nil {
				cs.CredentialState, cs.OAuthConfigured, cs.KeyConfigured = st.State, st.OAuthPresent, st.KeyConfigured
				cs.BaseURL, cs.Model, cs.AuthMode, cs.ConflictReason = st.BaseURL, st.Model, st.AuthMode, st.ConflictReason
				cs.Configured = st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth
				res.Configured = cs.Configured
			}
			res.ConfigSnapshot = cs
		}
	}
	return res, nil
}

func (a *cliAdapter) Install(ctx context.Context, deps agent.RuntimeDeps, _ *agent.DetectResult, st *state.State) error {
	_, err := install.InstallAntigravityCLI(ctx, st, install.AntigravityInstallOptions{
		AppHome: deps.AppHome, TargetOS: deps.TargetOS, TargetArch: deps.TargetArch,
		IsMusl: install.DetectLinuxMusl(), HTTPClient: deps.HTTPClient, PathStore: deps.PathStore,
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
	w := NewWriter(dir)
	if deps.LookupEnv != nil {
		w.LookupEnv = deps.LookupEnv
	}
	return w, nil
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
	return verify.ProbeGeminiGenerateContentWithAuth(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, model, cfg.AuthMode, proxyArgs...)
}

func (a *cliAdapter) WrapUpHints(_ *agent.DetectResult, _ *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{
		LaunchCommand: BinaryName,
		SamplePrompt:  "Explain the structure of this repository",
		ExtraLaunchNotes: []string{i18n.T(
			"API Key 模式直接写入 ~/.gemini/config/config.json（需 agy >= 1.2.15），任意终端运行 agy 立即生效；该文件与 Antigravity 桌面端/IDE 共用（桌面端需重启生效）。官方 Google 登录与桌面端共享登录态。",
			"API Key mode is written directly to ~/.gemini/config/config.json (requires agy >= 1.2.15) and takes effect immediately in any terminal; this file is shared with Antigravity Desktop/IDE (restart Desktop to apply). Official Google login also shares credentials with Desktop.",
		)},
	}
}

func (a *cliAdapter) LaunchEnv(deps agent.RuntimeDeps) (map[string]string, []string) {
	dir, err := a.ConfigHome(deps)
	if err != nil || strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	w := NewWriter(dir)
	if gwDoc, _, gwExists, gErr := w.readGatewayConfig(); gErr == nil && gwExists && parseGatewayConfig(gwDoc).enabled {
		return nil, nil
	}
	settings, _, _, err := w.readSettings()
	if err != nil {
		return nil, nil
	}
	prov, _ := settings["modelProvider"].(string)
	if !strings.EqualFold(strings.TrimSpace(prov), providerValueGemini) {
		return nil, nil
	}
	apiKey, baseURL, exists, err := readManagedEnvFile(w.envPath())
	if err != nil || !exists || strings.TrimSpace(apiKey) == "" {
		return nil, nil
	}
	extra := map[string]string{envKeyAPIKey: strings.TrimSpace(apiKey)}
	var unset []string
	if trimmedURL := strings.TrimSpace(baseURL); trimmedURL != "" {
		extra[envKeyBaseURL] = trimmedURL
	} else {
		unset = append(unset, envKeyBaseURL)
	}
	return extra, unset
}

func (a *cliAdapter) SelectModel(models []string) (string, bool) { return SelectModel(models) }
func (a *cliAdapter) RankModels(models []string) []string        { return RankModels(models) }

// RankModels sorts Gemini chat models (4.x / 3.x / 2.5 Pro -> Flash -> Flash-Lite) via agent.RankModels.
func RankModels(models []string) []string {
	cleaned := make([]string, 0, len(models))
	for _, raw := range models {
		if m := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "models/")); m != "" {
			cleaned = append(cleaned, m)
		}
	}
	return agent.RankModels(cleaned, geminiModelTier)
}

// SelectModel picks the top-ranked Gemini model or falls back to DefaultModel.
func SelectModel(models []string) (string, bool) {
	if best := agent.SelectBestModel(RankModels(models), geminiModelTier); best != "" {
		return best, false
	}
	return DefaultModel, true
}

func gemini4CodenameBonus(lower string) (int, bool) {
	for _, tok := range strings.FieldsFunc(lower, func(r rune) bool {
		return r == '-' || r == '_' || r == ':' || r == '/' || r == '.'
	}) {
		switch tok {
		case "neon":
			return 60, true
		case "carbon":
			return 55, true
		case "helium":
			return 50, true
		case "hydrogen":
			return 45, true
		case "argon":
			return 40, true
		}
	}
	return 0, false
}

func geminiModelTier(lower string, major, _, _ int) int {
	if !strings.Contains(lower, "gemini") || strings.Contains(lower, "imagen") ||
		strings.Contains(lower, "veo") || strings.Contains(lower, "aqa") || strings.Contains(lower, "learnlm") {
		return 0
	}
	g4Bonus, isG4Name := gemini4CodenameBonus(lower)
	tier := 100
	if major >= 4 || isG4Name {
		tier = 500
	} else if major >= 3 {
		tier = 400
	} else if strings.Contains(lower, "gemini-2.5") {
		tier = 300
	} else if major >= 2 {
		tier = 200
	}
	switch {
	case isG4Name:
		tier += g4Bonus
	case strings.Contains(lower, "pro"):
		tier += 60
	case strings.Contains(lower, "flash-lite"):
		tier += 20
	case strings.Contains(lower, "flash"):
		tier += 40
	}
	if strings.Contains(lower, "preview") || strings.Contains(lower, "exp") {
		tier -= 5
	}
	return tier
}
