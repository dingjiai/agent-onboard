package antigravity

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	_ config.Writer = (*AntigravityWriter)(nil)

	checkKeyringFn func(configDir string) bool
	lookupEnvFn    func(key string) (string, bool)
)

var shellDQEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")

// SetTestHooks overrides platform keyring and env lookup hooks for isolated tests.
func SetTestHooks(
	keyringFn func(configDir string) bool,
	envFn func(key string) (string, bool),
) func() {
	origK, origL := checkKeyringFn, lookupEnvFn
	checkKeyringFn, lookupEnvFn = keyringFn, envFn
	return func() { checkKeyringFn, lookupEnvFn = origK, origL }
}

// AntigravityWriter manages ~/.gemini/antigravity-cli/settings.json and 0600 .agent-onboard.env.
type AntigravityWriter struct {
	configDir string
	backupDir string
	LookupEnv func(string) string
}

func NewWriter(configDir string) *AntigravityWriter {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir, _ = defaultConfigHome()
	}
	return &AntigravityWriter{
		configDir: dir,
		backupDir: filepath.Join(dir, config.BackupDirName),
		LookupEnv: os.Getenv,
	}
}

func (w *AntigravityWriter) lookupEnv(key string) string {
	if lookupEnvFn != nil {
		v, _ := lookupEnvFn(key)
		return strings.TrimSpace(v)
	}
	if w != nil && w.LookupEnv != nil {
		return strings.TrimSpace(w.LookupEnv(key))
	}
	return strings.TrimSpace(os.Getenv(key))
}

// DefaultRules returns Antigravity CLI's declarative onboarding & power-up presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:          "onboardingComplete",
			DisplayKey:   "onboardingComplete",
			Control:      config.PresetControlSwitch,
			FileKey:      onboardingFileName,
			Path:         []string{"onboardingComplete"},
			Value:        true,
			ExtraFields:  map[string]any{"consumerOnboardingComplete": true},
			ValuePreview: "true",
			DescZH:       "跳过首次打开时的英文配色/渲染向导，直接进入对话。",
			DescEN:       "Skip the first-run color scheme / rendering wizard and enter chat directly.",
			Tier:         1,
		},
		{
			Key:          "trustedWorkspaces",
			DisplayKey:   "trustedWorkspaces",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"trustedWorkspaces"},
			Kind:         config.PresetKindWorkspaceArr,
			ValuePreview: "[<workspace>]",
			DescZH:       "将选定的启动工作区加入信任列表，打开时不弹确认。",
			DescEN:       "Add the selected workspace folder to trusted workspaces to skip prompts.",
			Tier:         1,
		},
		{
			Key:        "colorScheme",
			DisplayKey: "colorScheme",
			Control:    config.PresetControlSelect,
			Options: []config.PresetOption{
				{
					Value:  "adaptive",
					DescZH: "自动跟随终端深浅背景切换配色，深浅终端都舒服（推荐）。",
					DescEN: "Automatically adapts to your terminal's light or dark background (recommended).",
				},
				{
					Value:  "dark",
					DescZH: "标准深色配色，适合大多数黑色/深色终端窗口，长时间看不刺眼。",
					DescEN: "Standard dark color scheme for dark terminals.",
				},
				{
					Value:  "light",
					DescZH: "标准浅色配色，适合白色或浅色背景的终端窗口。",
					DescEN: "Standard light color scheme for light terminals.",
				},
				{
					Value:  "tokyo night",
					DescZH: "热门深蓝紫暗色主题，代码高亮与对话层次更清晰。",
					DescEN: "Popular deep indigo-dark theme with crisp code contrast.",
				},
				{
					Value:  "solarized dark",
					DescZH: "经典护眼低对比度深色配色，长时间阅读更柔和。",
					DescEN: "Classic low-glare Solarized Dark palette.",
				},
				{
					Value:  "solarized light",
					DescZH: "经典护眼暖底浅色配色，适合浅色终端阅读。",
					DescEN: "Classic warm Solarized Light palette.",
				},
				{
					Value:  "colorblind-friendly dark",
					DescZH: "深色色觉友好配色，增强红绿色对比，更易辨认代码差异。",
					DescEN: "Colorblind-friendly dark theme with higher red/green contrast.",
				},
				{
					Value:  "colorblind-friendly light",
					DescZH: "浅色色觉友好配色，适合浅色终端并增强红绿色对比。",
					DescEN: "Colorblind-friendly light theme with higher red/green contrast.",
				},
				{
					Value:  "terminal",
					DescZH: "直接沿用终端自带配色方案（客户端内置默认）。",
					DescEN: "Inherits your terminal's native color palette (client built-in default).",
				},
			},
			FileKey:      settingsFileName,
			Path:         []string{"colorScheme"},
			Value:        "adaptive",
			ValuePreview: `"adaptive"`,
			DescZH:       "预设终端界面配色主题，打开即用更舒服的视觉样式（终端内也可随时用 /config 切换）。",
			DescEN:       "Preset terminal color scheme (also changeable anytime via /config).",
			Tier:         2,
		},
		{
			Key:          "usageIndicators",
			DisplayKey:   "usageIndicators",
			Control:      config.PresetControlText,
			FileKey:      settingsFileName,
			Path:         []string{"usageIndicators"},
			Value:        []string{"context", "quota", "reset"},
			ValuePreview: `["context", "quota", "reset"]`,
			DescZH:       "底部状态栏要显示哪些信息（用逗号隔开）：context=上下文占比、quota=剩余额度、reset=重置倒计时。",
			DescEN:       "Status bar items (comma-separated): context = context usage, quota = remaining quota, reset = reset timer.",
			Tier:         2,
		},
		{
			Key:          "clearScrollbackOnResize",
			DisplayKey:   "clearScrollbackOnResize",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"clearScrollbackOnResize"},
			Value:        false,
			ValuePreview: "false",
			DescZH:       "拖动缩放终端窗口时保留历史对话，避免屏幕被清空。",
			DescEN:       "Keep terminal scrollback history when resizing the window.",
			Tier:         2,
		},
		{
			Key:          "showFeedbackSurvey",
			DisplayKey:   "showFeedbackSurvey",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"showFeedbackSurvey"},
			Value:        false,
			ValuePreview: "false",
			DescZH:       "关闭任务完成后随机弹出的英文满意度打分问卷。",
			DescEN:       "Disable random post-task English feedback survey prompts.",
			Tier:         2,
		},
		{
			Key:          "notifications",
			DisplayKey:   "notifications",
			Control:      config.PresetControlSwitch,
			FileKey:      settingsFileName,
			Path:         []string{"notifications"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "长任务完成或需要人工审批时发送桌面/终端提醒。",
			DescEN:       "Send desktop/terminal notifications when long tasks finish or need approval.",
			Tier:         2,
		},
		{
			Key:          "showThinking",
			DisplayKey:   "showThinking",
			Control:      config.PresetControlSwitch,
			DefaultOff:   true,
			FileKey:      settingsFileName,
			Path:         []string{"showThinking"},
			Value:        true,
			ValuePreview: "true",
			DescZH:       "可选（默认关闭）：实时展开显示 AI 的完整思考推理过程，想看详细分析思路时可手动打开。",
			DescEN:       "Optional (off by default): expand full live AI reasoning stream in the terminal.",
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
	docs := map[string]map[string]any{}
	if settings, _, exists, err := w.readSettings(); err == nil && exists {
		docs[settingsFileName] = settings
	}
	if onb, _, exists, err := w.readOnboarding(); err == nil && exists {
		docs[onboardingFileName] = onb
	}
	return config.BuildPresetItemsWithDocs(DefaultRules(), targetOS, locale, prefs, docs)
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
	if trimmed := strings.TrimSpace(baseURL); trimmed != "" {
		b.WriteString("export " + envKeyBaseURL + `="` + shellDQEscaper.Replace(trimmed) + "\"\n")
	}
	return []byte(b.String())
}

func (w *AntigravityWriter) resolveKeyAndURL() (apiKey, baseURL string, err error) {
	apiKey, baseURL, _, err = readManagedEnvFile(w.envPath())
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(apiKey) == "" {
		apiKey = w.lookupEnv(envKeyAPIKey)
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = w.lookupEnv(envKeyBaseURL)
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
	var warnings []string
	settings, origSettings, settingsExisted, err := w.readSettings()
	if err != nil {
		if !settingsExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(w.backupDir, settingsFileName, origSettings, "Antigravity settings.json")
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		settings = map[string]any{}
	}
	origEnv, envExisted, err := config.ReadOptional(w.envPath())
	if err != nil {
		return nil, err
	}
	settings["modelProvider"] = providerValueGemini
	_, hadModel := settings["model"]
	createdPaths := [][]string{{"modelProvider"}}
	if norm.Model != "" {
		settings["model"] = norm.Model
		createdPaths = append(createdPaths, []string{"model"})
	} else {
		delete(settings, "model")
		if hadModel {
			createdPaths = append(createdPaths, []string{"model"})
		}
	}
	onbRepaired := false
	onb, origOnb, onbExisted, err := w.readOnboarding()
	if err != nil {
		if !onbExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(w.backupDir, onboardingFileName, origOnb, onboardingFileName)
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		onb = map[string]any{}
		onbRepaired = true
	}
	rules := DefaultRules()
	pOpts := config.PresetSyncOptions{
		TargetOS: norm.TargetOS, Locale: norm.Locale, WorkspaceDir: norm.WorkspaceDir,
		Prefs: norm.PresetPrefs, Values: norm.PresetValues, Explicit: norm.PresetExplicit, Managed: norm.ManagedPresets,
	}
	sRes, err := config.SyncPresetsInMap(settings, rules, settingsFileName, pOpts)
	if err != nil {
		return nil, err
	}
	createdPaths = append(createdPaths, sRes.CreatedPaths...)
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
		{Key: settingsFileName, TargetPath: w.settingsPath(), Scope: config.ScopeConfigHome, OrigData: origSettings, OrigExisted: settingsExisted, NewData: settingsJSON, CreatedPaths: createdPaths},
		{Key: envFileName, TargetPath: w.envPath(), Scope: config.ScopeConfigHome, OrigData: origEnv, OrigExisted: envExisted, NewData: formatManagedEnvFile(norm.APIKey, norm.BaseURL)},
	}
	if oRes.Modified || onbRepaired {
		if len(onb) == 0 && onbExisted && !onbRepaired {
			files = append(files, config.StagedWrite{Key: onboardingFileName, TargetPath: w.onboardingPath(), Scope: config.ScopeConfigCache, OrigData: origOnb, OrigExisted: true, Delete: true})
		} else if len(onb) > 0 || onbRepaired {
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
	res.Warnings = append(res.Warnings, warnings...)
	return res, nil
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
		staged = append(staged, config.StagedWrite{Key: settingsFileName, TargetPath: w.settingsPath(), Scope: config.ScopeConfigHome, OrigData: origSettings, OrigExisted: true, NewData: raw, CreatedPaths: [][]string{{"modelProvider"}}})
	}
	if envExisted {
		staged = append(staged, config.StagedWrite{Key: envFileName, TargetPath: w.envPath(), Scope: config.ScopeConfigHome, OrigData: origEnv, OrigExisted: true, Delete: true})
	}
	return config.CommitFiles(config.CommitRequest{ClientDisplayName: "Antigravity CLI", BackupDir: w.backupDir, Files: staged})
}

func (w *AntigravityWriter) Restore(opts config.RestoreOptions) error {
	return config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Antigravity CLI",
		ConfigHome:        w.configDir,
		BackupDir:         w.backupDir,
		Force:             opts.Force,
		ValidateOnly:      opts.ValidateOnly,
	})
}
