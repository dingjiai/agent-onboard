package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	_ config.Writer                    = (*AntigravityWriter)(nil)
	_ config.AuthInspector             = (*AntigravityWriter)(nil)
	_ config.LiveProfileReader         = (*AntigravityWriter)(nil)
	_ config.OfficialLoginPreparer     = (*AntigravityWriter)(nil)
	_ config.OfficialLoginPathProvider = (*AntigravityWriter)(nil)
	_ config.PostRollbackSyncer        = (*AntigravityWriter)(nil)
	_ config.PresetSyncer              = (*AntigravityWriter)(nil)

	checkKeyringFn         func(configDir string) bool
	lookupEnvFn            func(key string) (string, bool)
	projectPlatformEnvHook func(configDir, backupDir, envPath string, isRestore bool) error
	syncEnvOpsHook         *envOps
)

const (
	unixRCFenceBegin = "# >>> agent-onboard-antigravity >>>"
	unixRCFenceEnd   = "# <<< agent-onboard-antigravity <<<"
)

var shellDQEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")

// SetTestHooks overrides platform keyring, env lookup, and env projection hooks for isolated tests.
func SetTestHooks(
	keyringFn func(configDir string) bool,
	envFn func(key string) (string, bool),
	projectFn func(configDir, backupDir, envPath string, isRestore bool) error,
) func() {
	origK, origL, origP := checkKeyringFn, lookupEnvFn, projectPlatformEnvHook
	checkKeyringFn, lookupEnvFn, projectPlatformEnvHook = keyringFn, envFn, projectFn
	return func() { checkKeyringFn, lookupEnvFn, projectPlatformEnvHook = origK, origL, origP }
}

// AntigravityWriter manages ~/.gemini/antigravity-cli/settings.json and 0600 .agent-onboard.env.
type AntigravityWriter struct {
	configDir string
	backupDir string
}

func NewWriter(configDir string) *AntigravityWriter {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir, _ = defaultConfigHome()
	}
	return &AntigravityWriter{configDir: dir, backupDir: filepath.Join(dir, config.BackupDirName)}
}

// DefaultRules returns Antigravity CLI's declarative onboarding & power-up presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:          "onboardingComplete",
			DisplayKey:   "onboardingComplete",
			FileKey:      onboardingFileName,
			Path:         []string{"onboardingComplete"},
			Value:        true,
			ExtraFields:  map[string]any{"consumerOnboardingComplete": true},
			ValuePreview: "true",
			DescZH:       "跳过首次打开时的英文配色/渲染向导，直接进入对话界面。",
			DescEN:       "Skip the first-run color scheme / rendering wizard and enter chat directly.",
			Tier:         1,
		},
		{
			Key:          "trustedWorkspaces",
			DisplayKey:   "trustedWorkspaces",
			FileKey:      settingsFileName,
			Path:         []string{"trustedWorkspaces"},
			Kind:         config.PresetKindWorkspaceArr,
			ValuePreview: "[<workspace>]",
			DescZH:       "将当前选定的启动工作区目录自动加入信任列表，打开时不弹确认。",
			DescEN:       "Automatically add the selected workspace folder to trusted workspaces so startup doesn't prompt.",
			Tier:         1,
		},
		{
			Key:          "usageIndicators",
			DisplayKey:   "usageIndicators",
			FileKey:      settingsFileName,
			Path:         []string{"usageIndicators"},
			Value:        []string{"context", "quota", "reset"},
			ValuePreview: `["context", "quota", "reset"]`,
			DescZH:       "在状态栏实时显示 1M 上下文占比、剩余额度与重置倒计时。",
			DescEN:       "Show live 1M context usage, remaining quota, and reset timer in the status bar.",
			Tier:         2,
		},
		{
			Key:          "clearScrollbackOnResize",
			DisplayKey:   "clearScrollbackOnResize",
			FileKey:      settingsFileName,
			Path:         []string{"clearScrollbackOnResize"},
			Value:        false,
			ValuePreview: "false",
			DescZH:       "拖动缩放终端窗口时保留历史对话内容，避免屏幕被清空。",
			DescEN:       "Keep terminal scrollback history when resizing the window instead of clearing it.",
			Tier:         2,
		},
		{
			Key:          "showFeedbackSurvey",
			DisplayKey:   "showFeedbackSurvey",
			FileKey:      settingsFileName,
			Path:         []string{"showFeedbackSurvey"},
			Value:        false,
			ValuePreview: "false",
			DescZH:       "关闭任务完成后随机弹出的英文满意度打分问卷，减少打扰。",
			DescEN:       "Disable random post-task English feedback survey prompts.",
			Tier:         2,
		},
		{
			Key:          "notifications",
			DisplayKey:   "notifications",
			FileKey:      settingsFileName,
			Path:         []string{"notifications"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "长任务完成或需要人工审批时发送桌面/终端提醒，不必死盯屏幕。",
			DescEN:       "Send desktop/terminal notifications when long tasks finish or need approval.",
			Tier:         2,
		},
	}
}

func (w *AntigravityWriter) ClientID() string { return TargetID }
func (w *AntigravityWriter) settingsPath() string {
	return filepath.Join(w.configDir, settingsFileName)
}
func (w *AntigravityWriter) onboardingPath() string {
	return filepath.Join(w.configDir, "cache", onboardingFileName)
}
func (w *AntigravityWriter) envPath() string { return filepath.Join(w.configDir, envFileName) }
func (w *AntigravityWriter) TargetPaths() []string {
	return []string{w.settingsPath(), w.envPath()}
}
func (w *AntigravityWriter) OfficialLoginPaths() []string {
	return []string{w.settingsPath(), w.envPath(), w.onboardingPath()}
}
func (w *AntigravityWriter) BackupDir() string { return w.backupDir }
func (w *AntigravityWriter) PreviewDefaults(_ string) ([]config.DefaultPreview, error) {
	return nil, nil
}
func (w *AntigravityWriter) PresetItems(targetOS, locale string, prefs map[string]bool) []config.PresetItem {
	return config.BuildPresetItems(DefaultRules(), targetOS, locale, prefs)
}

func (w *AntigravityWriter) readOnboarding() (map[string]any, []byte, bool, error) {
	raw, exists, err := config.ReadOptional(w.onboardingPath())
	if err != nil {
		return nil, nil, false, err
	}
	if !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, raw, exists, nil
	}
	obj, err := config.ParseJSONObject(raw, onboardingFileName)
	return obj, raw, exists, err
}

func (w *AntigravityWriter) ApplyPresets(opts config.PresetSyncOptions) (*config.WriteResult, error) {
	settings, origSettings, settingsExisted, err := w.readSettings()
	if err != nil {
		return nil, err
	}
	onb, origOnb, onbExisted, err := w.readOnboarding()
	if err != nil {
		return nil, err
	}
	rules := DefaultRules()
	sRes, err := config.SyncPresetsInMap(settings, rules, settingsFileName, opts)
	if err != nil {
		return nil, err
	}
	opts2 := opts
	opts2.Managed = sRes.Managed
	oRes, err := config.SyncPresetsInMap(onb, rules, onboardingFileName, opts2)
	if err != nil {
		return nil, err
	}
	if !sRes.Modified && !oRes.Modified {
		return &config.WriteResult{BackupDir: w.backupDir, ManagedPresets: oRes.Managed}, nil
	}
	var staged []config.StagedWrite
	if sRes.Modified {
		raw, mErr := config.MarshalJSONObject(settings)
		if mErr != nil {
			return nil, mErr
		}
		staged = append(staged, config.StagedWrite{
			Key: settingsFileName, TargetPath: w.settingsPath(), Scope: config.ScopeConfigHome,
			OrigData: origSettings, OrigExisted: settingsExisted, NewData: raw, CreatedPaths: sRes.CreatedPaths,
		})
	}
	if oRes.Modified {
		if len(onb) == 0 && onbExisted {
			staged = append(staged, config.StagedWrite{
				Key: onboardingFileName, TargetPath: w.onboardingPath(), Scope: config.ScopeConfigCache,
				OrigData: origOnb, OrigExisted: true, Delete: true,
			})
		} else if len(onb) > 0 {
			raw, mErr := config.MarshalJSONObject(onb)
			if mErr != nil {
				return nil, mErr
			}
			staged = append(staged, config.StagedWrite{
				Key: onboardingFileName, TargetPath: w.onboardingPath(), Scope: config.ScopeConfigCache,
				OrigData: origOnb, OrigExisted: onbExisted, NewData: raw, CreatedPaths: oRes.CreatedPaths,
			})
		}
	}
	if len(staged) == 0 {
		return &config.WriteResult{BackupDir: w.backupDir, ManagedPresets: oRes.Managed}, nil
	}
	res, err := config.CommitFiles(config.CommitRequest{ClientDisplayName: "Antigravity CLI", BackupDir: w.backupDir, Files: staged})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = append(sRes.Applied, oRes.Applied...)
	res.ManagedPresets = oRes.Managed
	return res, nil
}

func hasNonEmptyOAuthTokenFile(configDir string) bool {
	if strings.TrimSpace(configDir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(configDir, oauthTokenFileName))
	return err == nil && !info.IsDir() && info.Size() > 0
}

func (w *AntigravityWriter) readSettings() (map[string]any, []byte, bool, error) {
	raw, exists, err := config.ReadOptional(w.settingsPath())
	if err != nil {
		return nil, nil, false, err
	}
	if !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, raw, exists, nil
	}
	obj, err := config.ParseJSONObject(raw, "Antigravity settings.json")
	return obj, raw, exists, err
}

func readManagedEnvFile(path string) (apiKey, baseURL string, exists bool, err error) {
	raw, exists, err := config.ReadOptional(path)
	if err != nil || !exists {
		return "", "", exists, err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		v = unquoteEnvValue(strings.TrimSpace(v))
		switch strings.TrimSpace(k) {
		case envKeyAPIKey:
			apiKey = v
		case envKeyBaseURL:
			baseURL = v
		}
	}
	return apiKey, baseURL, true, nil
}

func unquoteEnvValue(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return strings.NewReplacer(`\"`, `"`, `\$`, `$`, "\\`", "`", `\\`, `\`).Replace(v[1 : len(v)-1])
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}

func formatManagedEnvFile(apiKey, baseURL string) []byte {
	var b strings.Builder
	b.WriteString("# Managed by agent-onboard (mode 0600). Do not commit.\n")
	b.WriteString("export " + envKeyAPIKey + `="` + shellDQEscaper.Replace(apiKey) + "\"\n")
	if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" && !strings.EqualFold(trimmed, DefaultBaseURL) {
		b.WriteString("export " + envKeyBaseURL + `="` + shellDQEscaper.Replace(baseURL) + "\"\n")
	}
	return []byte(b.String())
}

func (w *AntigravityWriter) resolveKeyAndURL() (apiKey, baseURL string, err error) {
	apiKey, baseURL, _, err = readManagedEnvFile(w.envPath())
	if err != nil {
		return "", "", err
	}
	lookup := os.LookupEnv
	if lookupEnvFn != nil {
		lookup = lookupEnvFn
	}
	if strings.TrimSpace(apiKey) == "" {
		if v, ok := lookup(envKeyAPIKey); ok {
			apiKey = strings.TrimSpace(v)
		}
	}
	if strings.TrimSpace(baseURL) == "" {
		if v, ok := lookup(envKeyBaseURL); ok {
			baseURL = strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(apiKey), strings.TrimSpace(baseURL), nil
}

// ReadLiveProfile returns the active API key profile or (nil, nil) when not in API Key mode.
func (w *AntigravityWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	settings, _, _, err := w.readSettings()
	if err != nil {
		return nil, err
	}
	provider, _ := settings["modelProvider"].(string)
	if !strings.EqualFold(strings.TrimSpace(provider), providerValueGemini) {
		return nil, nil
	}
	apiKey, baseURL, err := w.resolveKeyAndURL()
	if err != nil || apiKey == "" {
		return nil, err
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	model, _ := settings["model"].(string)
	return &config.CurrentConfig{BaseURL: baseURL, APIKey: apiKey, Model: strings.TrimSpace(model), AuthMode: config.AuthModeXAPIKey}, nil
}

// ReadCurrent returns the active API Key config for `verify`, or a structured *ui.UserError.
func (w *AntigravityWriter) ReadCurrent() (*config.CurrentConfig, error) {
	cfg, err := w.ReadLiveProfile()
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		return cfg, nil
	}
	return nil, &ui.UserError{
		Title: i18n.T("Antigravity CLI 尚未配置 API Key，无法执行验活", "Antigravity CLI is not configured with an API Key"),
		Cause: i18n.T("当前未启用 modelProvider=\"gemini\" 或缺少有效的 GEMINI_API_KEY。", `modelProvider="gemini" is not enabled or GEMINI_API_KEY is missing.`),
		Fix:   []string{i18n.T("请先运行 agent-onboard configure --agent agy 完成 API Key 配置，或使用 --base-url 执行临时内存检测。", "Run `agent-onboard configure --agent agy` first, or pass --base-url for an in-memory probe.")},
	}
}

// InspectAuth evaluates the 4-state authentication model for Antigravity CLI.
func (w *AntigravityWriter) InspectAuth() (config.AuthStatus, error) {
	settings, _, _, err := w.readSettings()
	if err != nil {
		return config.AuthStatus{}, err
	}
	apiKey, baseURL, err := w.resolveKeyAndURL()
	if err != nil {
		return config.AuthStatus{}, err
	}
	provider, _ := settings["modelProvider"].(string)
	model, _ := settings["model"].(string)
	model = strings.TrimSpace(model)
	oauthPresent := checkPlatformKeyring(w.configDir)

	if strings.EqualFold(strings.TrimSpace(provider), providerValueGemini) {
		if baseURL == "" {
			baseURL = DefaultBaseURL
		}
		if apiKey != "" {
			return config.AuthStatus{State: config.CredAPIKey, BaseURL: baseURL, Model: model, AuthMode: config.AuthModeXAPIKey, OAuthPresent: oauthPresent, KeyConfigured: true}, nil
		}
		return config.AuthStatus{
			State: config.CredConflict, BaseURL: baseURL, Model: model, AuthMode: config.AuthModeXAPIKey, OAuthPresent: oauthPresent,
			ConflictReason: i18n.T(
				`settings.json 已启用 modelProvider="gemini"，但缺少 GEMINI_API_KEY，直接运行 agy 会报错退出；请补填 API Key 或切换回官方账号登录。`,
				`settings.json sets modelProvider="gemini" but GEMINI_API_KEY is missing, which causes agy to fail on launch; provide an API Key or switch back to official login.`,
			),
		}, nil
	}
	if oauthPresent {
		return config.AuthStatus{State: config.CredOfficialOAuth, Model: model, OAuthPresent: true}, nil
	}
	return config.AuthStatus{State: config.CredUnconfigured, Model: model}, nil
}

func (w *AntigravityWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	opts.AllowEmptyModel = true
	if strings.TrimSpace(opts.BaseURL) == "" {
		opts.BaseURL = DefaultBaseURL
	}
	norm, err := config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}
	settings, origSettings, settingsExisted, err := w.readSettings()
	if err != nil {
		return nil, err
	}
	origEnv, envExisted, err := config.ReadOptional(w.envPath())
	if err != nil {
		return nil, err
	}
	settings["modelProvider"] = providerValueGemini
	_, hadModel := settings["model"]
	createdKeys := []string{"modelProvider"}
	if norm.Model != "" {
		settings["model"] = norm.Model
		createdKeys = append(createdKeys, "model")
	} else {
		delete(settings, "model")
		if hadModel {
			createdKeys = append(createdKeys, "model")
		}
	}
	onb, origOnb, onbExisted, err := w.readOnboarding()
	if err != nil {
		return nil, err
	}
	rules := DefaultRules()
	pOpts := config.PresetSyncOptions{
		TargetOS: norm.TargetOS, Locale: norm.Locale, WorkspaceDir: norm.WorkspaceDir,
		Prefs: norm.PresetPrefs, Managed: norm.ManagedPresets,
	}
	sRes, err := config.SyncPresetsInMap(settings, rules, settingsFileName, pOpts)
	if err != nil {
		return nil, err
	}
	pOpts.Managed = sRes.Managed
	oRes, err := config.SyncPresetsInMap(onb, rules, onboardingFileName, pOpts)
	if err != nil {
		return nil, err
	}
	settingsJSON, err := config.MarshalJSONObject(settings)
	if err != nil {
		return nil, err
	}
	files := []config.StagedWrite{
		{Key: settingsFileName, TargetPath: w.settingsPath(), Scope: config.ScopeConfigHome, OrigData: origSettings, OrigExisted: settingsExisted, NewData: settingsJSON, CreatedKeys: createdKeys, CreatedPaths: sRes.CreatedPaths},
		{Key: envFileName, TargetPath: w.envPath(), Scope: config.ScopeConfigHome, OrigData: origEnv, OrigExisted: envExisted, NewData: formatManagedEnvFile(norm.APIKey, norm.BaseURL)},
	}
	if oRes.Modified {
		if len(onb) == 0 && onbExisted {
			files = append(files, config.StagedWrite{Key: onboardingFileName, TargetPath: w.onboardingPath(), Scope: config.ScopeConfigCache, OrigData: origOnb, OrigExisted: true, Delete: true})
		} else if len(onb) > 0 {
			rawOnb, mErr := config.MarshalJSONObject(onb)
			if mErr != nil {
				return nil, mErr
			}
			files = append(files, config.StagedWrite{Key: onboardingFileName, TargetPath: w.onboardingPath(), Scope: config.ScopeConfigCache, OrigData: origOnb, OrigExisted: onbExisted, NewData: rawOnb, CreatedPaths: oRes.CreatedPaths})
		}
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Antigravity CLI",
		BackupDir:         w.backupDir,
		Files:             files,
	})
	if err != nil {
		return nil, err
	}
	res.BaseURL = norm.BaseURL
	res.AppliedDefaults = append(sRes.Applied, oRes.Applied...)
	res.ManagedPresets = oRes.Managed
	return res, runProjectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false, nil)
}

func (w *AntigravityWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	settings, origSettings, settingsExisted, err := w.readSettings()
	if err != nil {
		return nil, err
	}
	origEnv, envExisted, err := config.ReadOptional(w.envPath())
	if err != nil {
		return nil, err
	}
	_, hasProvider := settings["modelProvider"]
	if !hasProvider && !envExisted {
		return &config.WriteResult{BackupDir: w.backupDir}, nil
	}
	var staged []config.StagedWrite
	if settingsExisted && hasProvider {
		delete(settings, "modelProvider")
		raw, mErr := config.MarshalJSONObject(settings)
		if mErr != nil {
			return nil, mErr
		}
		staged = append(staged, config.StagedWrite{Key: settingsFileName, TargetPath: w.settingsPath(), Scope: config.ScopeConfigHome, OrigData: origSettings, OrigExisted: true, NewData: raw, CreatedKeys: []string{"modelProvider"}})
	}
	if envExisted {
		staged = append(staged, config.StagedWrite{Key: envFileName, TargetPath: w.envPath(), Scope: config.ScopeConfigHome, OrigData: origEnv, OrigExisted: true, Delete: true})
	}
	res, err := config.CommitFiles(config.CommitRequest{ClientDisplayName: "Antigravity CLI", BackupDir: w.backupDir, Files: staged})
	if err != nil {
		return nil, err
	}
	return res, runProjectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false, nil)
}

func (w *AntigravityWriter) Restore(opts config.RestoreOptions) error {
	preloaded := readEnvBaseline(filepath.Join(w.backupDir, baselineFileName))
	userHome, _ := os.UserHomeDir()
	if err := config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Antigravity CLI", ConfigHome: w.configDir, UserHome: userHome, BackupDir: w.backupDir, Force: opts.Force,
	}); err != nil {
		return err
	}
	return runProjectPlatformEnv(w.configDir, w.backupDir, w.envPath(), true, preloaded)
}

func (w *AntigravityWriter) SyncPlatformState() error {
	return runProjectPlatformEnv(w.configDir, w.backupDir, w.envPath(), false, nil)
}

func runProjectPlatformEnv(configDir, backupDir, envPath string, isRestore bool, preloaded *envBaseline) error {
	if projectPlatformEnvHook != nil {
		return projectPlatformEnvHook(configDir, backupDir, envPath, isRestore)
	}
	if syncEnvOpsHook != nil {
		return syncBaselineEnv(backupDir, envPath, isRestore, preloaded, *syncEnvOpsHook)
	}
	return projectPlatformEnv(configDir, backupDir, envPath, isRestore, preloaded)
}

func readEnvBaseline(path string) *envBaseline {
	raw, ok, err := config.ReadOptional(path)
	if err != nil || !ok {
		return nil
	}
	var base envBaseline
	if json.Unmarshal(raw, &base) != nil {
		return nil
	}
	return &base
}

type envBaselineEntry struct {
	Existed bool   `json:"existed"`
	Value   string `json:"value,omitempty"`
}

type envBaseline struct {
	APIKey  envBaselineEntry `json:"gemini_api_key"`
	BaseURL envBaselineEntry `json:"google_gemini_base_url"`
}

type envOps struct {
	get       func(name string) (string, bool, error)
	set       func(name, value string) error
	del       func(name string) error
	setProc   func(name, value string)
	unsetProc func(name string)
	broadcast func()
}

// syncBaselineEnv projects .agent-onboard.env into a persistent user env store with first-touch baseline rollback.
func syncBaselineEnv(backupDir, envPath string, isRestore bool, preloaded *envBaseline, ops envOps) error {
	apiKey, baseURL, exists, err := readManagedEnvFile(envPath)
	if err != nil {
		return err
	}
	baselinePath := filepath.Join(backupDir, baselineFileName)
	if exists && strings.TrimSpace(apiKey) != "" {
		if _, statErr := os.Stat(baselinePath); errors.Is(statErr, os.ErrNotExist) {
			kVal, kHad, err := ops.get(envKeyAPIKey)
			if err != nil {
				return err
			}
			uVal, uHad, err := ops.get(envKeyBaseURL)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(envBaseline{APIKey: envBaselineEntry{kHad, kVal}, BaseURL: envBaselineEntry{uHad, uVal}}, "", "  ")
			if err != nil {
				return err
			}
			if err := fsutil.AtomicWriteFile(baselinePath, append(raw, '\n'), 0o600); err != nil {
				return err
			}
		}
		if err := ops.set(envKeyAPIKey, apiKey); err != nil {
			return err
		}
		ops.setProc(envKeyAPIKey, apiKey)
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed == "" || strings.EqualFold(trimmed, DefaultBaseURL) {
			if err := ops.del(envKeyBaseURL); err != nil {
				return err
			}
			ops.unsetProc(envKeyBaseURL)
		} else {
			if err := ops.set(envKeyBaseURL, baseURL); err != nil {
				return err
			}
			ops.setProc(envKeyBaseURL, baseURL)
		}
		ops.broadcast()
		return nil
	}

	base := preloaded
	if base == nil {
		base = readEnvBaseline(baselinePath)
	}
	if base == nil {
		return nil
	}
	for name, entry := range map[string]envBaselineEntry{envKeyAPIKey: base.APIKey, envKeyBaseURL: base.BaseURL} {
		if entry.Existed {
			if err := ops.set(name, entry.Value); err != nil {
				return err
			}
			ops.setProc(name, entry.Value)
		} else {
			if err := ops.del(name); err != nil {
				return err
			}
			ops.unsetProc(name)
		}
	}
	if isRestore && preloaded == nil {
		_ = fsutil.RemoveAllWithRetry(baselinePath)
	}
	ops.broadcast()
	return nil
}
