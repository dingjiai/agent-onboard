package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	_ config.Writer = (*AntigravityWriter)(nil)

	checkKeyringFn      func(configDir string) bool
	lookupEnvFn         func(key string) (string, bool)
	adminSettingsPathFn func() string
)

// SetTestHooks overrides platform keyring and env lookup hooks for isolated tests.
func SetTestHooks(
	keyringFn func(configDir string) bool,
	envFn func(key string) (string, bool),
) func() {
	origK, origL := checkKeyringFn, lookupEnvFn
	checkKeyringFn, lookupEnvFn = keyringFn, envFn
	return func() { checkKeyringFn, lookupEnvFn = origK, origL }
}

// SetAdminSettingsPathForTest overrides the system admin_settings.json path in tests.
func SetAdminSettingsPathForTest(fn func() string) func() {
	orig := adminSettingsPathFn
	adminSettingsPathFn = fn
	return func() { adminSettingsPathFn = orig }
}

// ResolveGatewayConfigFile resolves ~/.gemini/config/config.json in production
// (when configDir matches ~/.gemini/antigravity-cli), or <configDir>/config/config.json
// when configDir is isolated (e.g. SetAgentHome / AgentHomeRoot / t.TempDir()).
func ResolveGatewayConfigFile(configDir string) string {
	trimmed := strings.TrimSpace(configDir)
	if trimmed == "" {
		return ""
	}
	cleanDir := filepath.Clean(trimmed)
	if uh, err := userHomeDirFn(); err == nil && strings.TrimSpace(uh) != "" {
		defaultDir := filepath.Clean(filepath.Join(uh, ".gemini", "antigravity-cli"))
		if fsutil.SamePath(cleanDir, defaultDir) {
			return filepath.Join(filepath.Clean(uh), ".gemini", "config", gatewayConfigFileName)
		}
	}
	return filepath.Join(cleanDir, "config", gatewayConfigFileName)
}

// AntigravityWriter manages ~/.gemini/config/config.json (native gateway) and
// ~/.gemini/antigravity-cli/settings.json (+ legacy .agent-onboard.env cleanup).
type AntigravityWriter struct {
	configDir         string
	GatewayConfigPath string
	LookupEnv         func(string) string
}

func NewWriter(configDir string) *AntigravityWriter {
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir, _ = defaultConfigHome()
	}
	return &AntigravityWriter{
		configDir: dir,
		LookupEnv: os.Getenv,
	}
}

var agyGatewayEnvVars = []string{
	"AGY_LLM_GATEWAY_URL",
	"AGY_LLM_GATEWAY_API_KEY",
	"AGY_LLM_GATEWAY_WIRE_PROTOCOL",
	"AGY_LLM_GATEWAY_MODELS",
	"AGY_LLM_GATEWAY_HEADERS",
	"AGY_LLM_GATEWAY_CA_CERT",
}

func (w *AntigravityWriter) lookupEnv(key string) string {
	if lookupEnvFn != nil {
		v, ok := lookupEnvFn(key)
		if !ok {
			return ""
		}
		return strings.TrimSpace(v)
	}
	if w != nil && w.LookupEnv != nil {
		return strings.TrimSpace(w.LookupEnv(key))
	}
	return strings.TrimSpace(os.Getenv(key))
}

func (w *AntigravityWriter) gatewayEnvConflicts() []string {
	var conflicts []string
	for _, k := range agyGatewayEnvVars {
		if w.lookupEnv(k) != "" {
			conflicts = append(conflicts, k)
		}
	}
	return conflicts
}

// DefaultRules returns Antigravity CLI's declarative onboarding & power-up presets.
func DefaultRules() []config.DefaultRule {
	return []config.DefaultRule{
		{
			Key:         "onboardingComplete",
			DisplayKey:  "onboardingComplete",
			Control:     config.PresetControlSwitch,
			FileKey:     onboardingFileName,
			Path:        []string{"onboardingComplete"},
			Value:       true,
			ExtraFields: map[string]any{"consumerOnboardingComplete": true},
			DescZH:      "跳过首次打开时的英文配色/渲染向导，直接进入对话。",
			DescEN:      "Skip the first-run color scheme / rendering wizard and enter chat directly.",
			Tier:        1,
		},
		{
			Key:        "trustedWorkspaces",
			DisplayKey: "trustedWorkspaces",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"trustedWorkspaces"},
			Kind:       config.PresetKindWorkspaceArr,
			DescZH:     "将选定的启动工作区加入信任列表，打开时不弹确认。",
			DescEN:     "Add the selected workspace folder to trusted workspaces to skip prompts.",
			Tier:       1,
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
			FileKey: settingsFileName,
			Path:    []string{"colorScheme"},
			Value:   "adaptive",
			DescZH:  "预设终端界面配色主题，打开即用更舒服的视觉样式（终端内也可随时用 /config 切换）。",
			DescEN:  "Preset terminal color scheme (also changeable anytime via /config).",
			Tier:    2,
		},
		{
			Key:        "usageIndicators",
			DisplayKey: "usageIndicators",
			Control:    config.PresetControlText,
			FileKey:    settingsFileName,
			Path:       []string{"usageIndicators"},
			Value:      []string{"context", "quota", "reset"},
			DescZH:     "底部状态栏要显示哪些信息（用逗号隔开）：context=上下文占比、quota=剩余额度、reset=重置倒计时。",
			DescEN:     "Status bar items (comma-separated): context = context usage, quota = remaining quota, reset = reset timer.",
			Tier:       2,
		},
		{
			Key:        "clearScrollbackOnResize",
			DisplayKey: "clearScrollbackOnResize",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"clearScrollbackOnResize"},
			Value:      false,
			DescZH:     "拖动缩放终端窗口时保留历史对话，避免屏幕被清空。",
			DescEN:     "Keep terminal scrollback history when resizing the window.",
			Tier:       2,
		},
		{
			Key:        "showFeedbackSurvey",
			DisplayKey: "showFeedbackSurvey",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"showFeedbackSurvey"},
			Value:      false,
			DescZH:     "关闭任务完成后随机弹出的英文满意度打分问卷。",
			DescEN:     "Disable random post-task English feedback survey prompts.",
			Tier:       2,
		},
		{
			Key:        "notifications",
			DisplayKey: "notifications",
			Control:    config.PresetControlSwitch,
			FileKey:    settingsFileName,
			Path:       []string{"notifications"},
			Value:      true,
			DescZH:     "长任务完成或需要人工审批时发送桌面/终端提醒。",
			DescEN:     "Send desktop/terminal notifications when long tasks finish or need approval.",
			Tier:       2,
		},
		{
			Key:        "showThinking",
			DisplayKey: "showThinking",
			Control:    config.PresetControlSwitch,
			DefaultOff: true,
			FileKey:    settingsFileName,
			Path:       []string{"showThinking"},
			Value:      true,
			DescZH:     "可选（默认关闭）：实时展开显示 AI 的完整思考推理过程，想看详细分析思路时可手动打开。",
			DescEN:     "Optional (off by default): expand full live AI reasoning stream in the terminal.",
			Tier:       2,
		},
	}
}

func (w *AntigravityWriter) ClientID() string { return TargetID }
func (w *AntigravityWriter) gatewayConfigPath() string {
	if p := strings.TrimSpace(w.GatewayConfigPath); p != "" {
		return filepath.Clean(p)
	}
	return ResolveGatewayConfigFile(w.configDir)
}
func (w *AntigravityWriter) settingsPath() string {
	return filepath.Join(w.configDir, settingsFileName)
}
func (w *AntigravityWriter) onboardingPath() string {
	return filepath.Join(w.configDir, "cache", onboardingFileName)
}
func (w *AntigravityWriter) envPath() string { return filepath.Join(w.configDir, envFileName) }
func (w *AntigravityWriter) TargetPaths() []string {
	var paths []string
	if gp := w.gatewayConfigPath(); gp != "" {
		paths = append(paths, gp)
	}
	if sp := w.settingsPath(); sp != "" {
		paths = append(paths, sp)
	}
	return paths
}
func (w *AntigravityWriter) OfficialLoginPaths() []string {
	var paths []string
	if gp := w.gatewayConfigPath(); gp != "" {
		paths = append(paths, gp)
	}
	return append(paths, w.settingsPath(), w.envPath(), w.onboardingPath())
}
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
		return &config.WriteResult{ManagedPresets: oRes.Managed}, nil
	}
	var staged []config.StagedWrite
	if sRes.Modified {
		raw, mErr := config.MarshalJSONObject(settings)
		if mErr != nil {
			return nil, mErr
		}
		staged = append(staged, config.StagedWrite{
			TargetPath: w.settingsPath(), OrigData: origSettings, OrigExisted: settingsExisted, NewData: raw,
		})
	}
	if oRes.Modified {
		if len(onb) == 0 && onbExisted {
			staged = append(staged, config.StagedWrite{
				TargetPath: w.onboardingPath(), OrigData: origOnb, OrigExisted: true, Delete: true,
			})
		} else if len(onb) > 0 {
			raw, mErr := config.MarshalJSONObject(onb)
			if mErr != nil {
				return nil, mErr
			}
			staged = append(staged, config.StagedWrite{
				TargetPath: w.onboardingPath(), OrigData: origOnb, OrigExisted: onbExisted, NewData: raw,
			})
		}
	}
	if len(staged) == 0 {
		return &config.WriteResult{ManagedPresets: oRes.Managed}, nil
	}
	res, err := config.CommitFiles(staged)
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

func (w *AntigravityWriter) isProductionHome() bool {
	if strings.TrimSpace(w.GatewayConfigPath) != "" || strings.TrimSpace(w.configDir) == "" {
		return false
	}
	def, err := defaultConfigHome()
	return err == nil && strings.TrimSpace(def) != "" && fsutil.SamePath(w.configDir, def)
}

func (w *AntigravityWriter) checkAdminSettingsWarning() string {
	var adminPath string
	if adminSettingsPathFn != nil {
		adminPath = strings.TrimSpace(adminSettingsPathFn())
	} else if !testing.Testing() && w.isProductionHome() {
		adminPath = strings.TrimSpace(defaultAdminSettingsPath())
	}
	if adminPath == "" {
		return ""
	}
	raw, exists, err := config.ReadOptional(adminPath)
	if err != nil || !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return ""
	}
	doc, err := config.ParseJSONObject(raw, "admin_settings.json")
	if err != nil {
		return ""
	}
	if parseGatewayConfig(doc).enabled {
		return i18n.Tf(
			"检测到系统级企业策略文件 %s 已启用 gateway，其优先级高于用户 ~/.gemini/config/config.json 且可能覆盖本地切换或官方登录；请联系管理员或移除该策略文件。",
			"Detected system-level policy file %s with gateway.enabled=true; it overrides user ~/.gemini/config/config.json and may block local switching or official login.",
			adminPath,
		)
	}
	return ""
}

func (w *AntigravityWriter) readGatewayConfig() (map[string]any, []byte, bool, error) {
	gp := w.gatewayConfigPath()
	if gp == "" {
		return map[string]any{}, nil, false, nil
	}
	raw, exists, err := config.ReadOptional(gp)
	if err != nil {
		return nil, nil, false, err
	}
	if !exists || len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, raw, exists, nil
	}
	obj, err := config.ParseJSONObject(raw, "Antigravity config.json")
	return obj, raw, exists, err
}

type gatewayState struct {
	enabled      bool
	url          string
	wireProtocol string
	apiKey       string
	authMode     config.AuthMode
	model        string
}

func parseGatewayConfig(doc map[string]any) gatewayState {
	if doc == nil {
		return gatewayState{}
	}
	gw, ok := doc["gateway"].(map[string]any)
	if !ok || gw == nil {
		return gatewayState{}
	}
	enabled, _ := gw["enabled"].(bool)
	if !enabled {
		return gatewayState{}
	}
	st := gatewayState{enabled: true}
	if u, ok := gw["url"].(string); ok {
		st.url = strings.TrimSpace(u)
	}
	if wp, ok := gw["wireProtocol"].(string); ok {
		st.wireProtocol = strings.TrimSpace(wp)
	}
	// Auth precedence matching agy runtime: non-empty gateway.apiKey always sends Bearer;
	// otherwise fall back to customHeaders["x-goog-api-key"].
	if k, ok := gw["apiKey"].(string); ok && strings.TrimSpace(k) != "" {
		st.apiKey = strings.TrimSpace(k)
		st.authMode = config.AuthModeBearer
	} else if hdrs, ok := gw["customHeaders"].(map[string]any); ok {
		for hk, hv := range hdrs {
			if strings.EqualFold(strings.TrimSpace(hk), headerGoogAPIKey) {
				if s, ok := hv.(string); ok && strings.TrimSpace(s) != "" {
					st.apiKey = strings.TrimSpace(s)
					st.authMode = config.AuthModeXAPIKey
					break
				}
			}
		}
	}
	if modelsObj, ok := doc["models"].(map[string]any); ok {
		if m, ok := modelsObj["defaultModelId"].(string); ok {
			st.model = strings.TrimSpace(m)
		}
	}
	return st
}

func isBuiltinModelFamily(modelID string) bool {
	low := strings.ToLower(strings.TrimSpace(modelID))
	return strings.Contains(low, "gemini") || strings.Contains(low, "gpt") || strings.Contains(low, "claude")
}

func jsonPositiveInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, n > 0
	case int64:
		return int(n), n > 0
	case float64:
		return int(n), n >= 1
	case json.Number:
		if i, err := n.Int64(); err == nil && i > 0 {
			return int(i), true
		}
		if f, err := strconv.ParseFloat(n.String(), 64); err == nil && f >= 1 {
			return int(f), true
		}
	}
	return 0, false
}

func buildGatewayModelEntry(existingDoc map[string]any, modelID string) map[string]any {
	entry := map[string]any{"modelId": modelID}
	if modelsObj, ok := existingDoc["models"].(map[string]any); ok {
		if list, ok := modelsObj["list"].([]any); ok {
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					if id, _ := m["modelId"].(string); strings.EqualFold(strings.TrimSpace(id), modelID) {
						for k, v := range m {
							entry[k] = v
						}
						entry["modelId"] = modelID
						break
					}
				}
			}
		}
	}
	if !isBuiltinModelFamily(modelID) {
		maxTok, hasMaxTok := jsonPositiveInt(entry["maxTokens"])
		if !hasMaxTok || maxTok < 2 {
			maxTok = defaultNonBuiltinMaxTokens
			entry["maxTokens"] = maxTok
		}
		maxOut, hasMaxOut := jsonPositiveInt(entry["maxOutputTokens"])
		if !hasMaxOut {
			maxOut = defaultNonBuiltinMaxOutputTokens
		}
		if half := maxTok / 2; maxOut > half {
			maxOut = half
			hasMaxOut = false
		}
		if !hasMaxOut {
			entry["maxOutputTokens"] = maxOut
		}
	}
	return entry
}

func mergeGatewayModelsDoc(existingDoc map[string]any, modelID string) (map[string]any, error) {
	var modelsObj map[string]any
	if existingModels, exists := existingDoc["models"]; exists && existingModels != nil {
		castModels, ok := existingModels.(map[string]any)
		if !ok {
			return nil, &ui.UserError{
				Title: i18n.T("现有 config.json 中存在类型冲突，无法安全合并", "Type conflict in existing config.json; cannot merge safely"),
				Cause: i18n.T(`配置项 "models" 已存在但不是对象结构。`, `Config key "models" already exists but is not an object.`),
				Fix:   []string{i18n.T("请检查并修复 config.json 中的 models 字段后重试。", "Inspect and fix the models field in config.json and retry.")},
			}
		}
		modelsObj = castModels
	} else {
		modelsObj = map[string]any{}
	}

	var existingList []any
	if rawList, exists := modelsObj["list"]; exists && rawList != nil {
		castList, ok := rawList.([]any)
		if !ok {
			return nil, &ui.UserError{
				Title: i18n.T("现有 config.json 中存在类型冲突，无法安全合并", "Type conflict in existing config.json; cannot merge safely"),
				Cause: i18n.T(`配置项 "models.list" 已存在但不是数组结构。`, `Config key "models.list" already exists but is not an array.`),
				Fix:   []string{i18n.T("请检查并修复 config.json 中的 models.list 字段后重试。", "Inspect and fix the models.list field in config.json and retry.")},
			}
		}
		existingList = castList
	}

	entry := buildGatewayModelEntry(existingDoc, modelID)
	merged := make([]any, 0, len(existingList)+1)
	merged = append(merged, entry)
	seen := map[string]struct{}{strings.ToLower(strings.TrimSpace(modelID)): {}}
	for _, item := range existingList {
		if m, ok := item.(map[string]any); ok {
			if id, _ := m["modelId"].(string); strings.TrimSpace(id) != "" {
				key := strings.ToLower(strings.TrimSpace(id))
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
			}
		}
		merged = append(merged, item)
	}
	modelsObj["defaultModelId"] = modelID
	modelsObj["list"] = merged
	return modelsObj, nil
}

func (w *AntigravityWriter) resolveKeyAndURL() (apiKey, baseURL string, fromEnv bool, err error) {
	fileKey, fileBase, _, err := readManagedEnvFile(w.envPath())
	if err != nil {
		return "", "", false, err
	}
	fileKey, fileBase = strings.TrimSpace(fileKey), strings.TrimSpace(fileBase)
	baseURL = fileBase
	if fileKey != "" {
		apiKey = fileKey
	} else if fileBase == "" || config.SameOrigin(fileBase, DefaultBaseURL) {
		if envKey := strings.TrimSpace(w.lookupEnv(envKeyAPIKey)); envKey != "" {
			apiKey = envKey
			fromEnv = true
		}
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(w.lookupEnv(envKeyBaseURL))
	}
	return apiKey, baseURL, fromEnv, nil
}

// ReadLiveProfile returns the active API key profile or (nil, nil) when not in API Key mode.
func (w *AntigravityWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	gwDoc, _, _, err := w.readGatewayConfig()
	if err != nil {
		return nil, err
	}
	if gw := parseGatewayConfig(gwDoc); gw.enabled {
		if gw.wireProtocol != "" && !strings.EqualFold(gw.wireProtocol, wireProtocolGenAI) {
			return nil, nil
		}
		if gw.url == "" || gw.apiKey == "" {
			return nil, nil
		}
		return &config.CurrentConfig{BaseURL: gw.url, APIKey: gw.apiKey, Model: gw.model, AuthMode: gw.authMode}, nil
	}
	// Read-only legacy fallback for un-migrated modelProvider="gemini" + .agent-onboard.env installs.
	settings, _, _, err := w.readSettings()
	if err != nil {
		return nil, err
	}
	provider, _ := settings["modelProvider"].(string)
	if !strings.EqualFold(strings.TrimSpace(provider), providerValueGemini) {
		return nil, nil
	}
	apiKey, baseURL, fromEnv, err := w.resolveKeyAndURL()
	if err != nil || apiKey == "" {
		return nil, err
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	model, _ := settings["model"].(string)
	return &config.CurrentConfig{BaseURL: baseURL, APIKey: apiKey, Model: strings.TrimSpace(model), AuthMode: config.AuthModeXAPIKey, FromEnv: fromEnv}, nil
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
		Cause: i18n.T("当前 ~/.gemini/config/config.json 未启用 gateway 或缺少有效的 API Key。", "gateway is not enabled in ~/.gemini/config/config.json or API Key is missing."),
		Fix:   []string{i18n.T("请先运行 agent-onboard configure --agent agy 完成 API Key 配置，或使用 --base-url 执行临时内存检测。", "Run `agent-onboard configure --agent agy` first, or pass --base-url for an in-memory probe.")},
	}
}

// InspectAuth evaluates the 4-state authentication model for Antigravity CLI.
func (w *AntigravityWriter) InspectAuth() (config.AuthStatus, error) {
	gwDoc, _, _, err := w.readGatewayConfig()
	if err != nil {
		return config.AuthStatus{}, err
	}
	settings, _, _, err := w.readSettings()
	if err != nil {
		return config.AuthStatus{}, err
	}
	provider, _ := settings["modelProvider"].(string)
	legacyGemini := strings.EqualFold(strings.TrimSpace(provider), providerValueGemini)
	oauthPresent := checkPlatformKeyring(w.configDir)

	if gw := parseGatewayConfig(gwDoc); gw.enabled {
		if gw.wireProtocol != "" && !strings.EqualFold(gw.wireProtocol, wireProtocolGenAI) {
			return config.AuthStatus{
				State: config.CredConflict, BaseURL: gw.url, Model: gw.model, AuthMode: gw.authMode,
				OAuthPresent: oauthPresent, KeyConfigured: gw.apiKey != "",
				ConflictReason: i18n.Tf(
					`config.json 中 gateway.wireProtocol=%q 不是受支持的 "genai" 协议，请重新保存 API Key 或切回官方账号登录。`,
					`config.json sets unsupported gateway.wireProtocol=%q (expected "genai"); re-save API Key or switch back to official login.`,
					gw.wireProtocol,
				),
			}, nil
		}
		if gw.url == "" || gw.apiKey == "" {
			return config.AuthStatus{
				State: config.CredConflict, BaseURL: gw.url, Model: gw.model, AuthMode: gw.authMode,
				OAuthPresent: oauthPresent, KeyConfigured: gw.apiKey != "",
				ConflictReason: i18n.T(
					`config.json 已启用 gateway，但缺少有效的接口地址或 API Key；请补填后保存或切回官方账号登录。`,
					`config.json enables gateway but is missing a valid URL or API Key; complete the config or switch back to official login.`,
				),
			}, nil
		}
		if legacyGemini {
			return config.AuthStatus{
				State: config.CredConflict, BaseURL: gw.url, Model: gw.model, AuthMode: gw.authMode,
				OAuthPresent: oauthPresent, KeyConfigured: true,
				ConflictReason: i18n.T(
					`检测到 config.json 已启用 gateway，但旧版 settings.json 仍残留 modelProvider="gemini"，可能导致 agy 启动报错；请重新保存 API Key 或切回官方账号登录以自动清理。`,
					`config.json enables gateway while legacy settings.json still has modelProvider="gemini", which can cause agy to fail on launch; re-save API Key or switch to official login to clean up.`,
				),
			}, nil
		}
		return config.AuthStatus{
			State: config.CredAPIKey, BaseURL: gw.url, Model: gw.model, AuthMode: gw.authMode,
			OAuthPresent: oauthPresent, KeyConfigured: true,
		}, nil
	}

	model, _ := settings["model"].(string)
	model = strings.TrimSpace(model)
	if legacyGemini {
		apiKey, baseURL, _, rErr := w.resolveKeyAndURL()
		if rErr != nil {
			return config.AuthStatus{}, rErr
		}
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
		if gwEnv := w.gatewayEnvConflicts(); len(gwEnv) > 0 {
			return config.AuthStatus{
				State:        config.CredConflict,
				Model:        model,
				OAuthPresent: true,
				ConflictReason: i18n.Tf(
					"检测到环境变量（%s）与官方 Google 登录冲突，会覆盖本地配置并劫持 Antigravity 网关请求；请先清理上述系统/用户环境变量后重启终端。",
					"Environment variable(s) (%s) conflict with your official Google login and override local Antigravity gateway settings; remove them from your OS/user environment and reopen your terminal.",
					strings.Join(gwEnv, ", "),
				),
			}, nil
		}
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

	gwDoc, origGW, gwExisted, err := w.readGatewayConfig()
	if err != nil {
		if !gwExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(w.gatewayConfigPath(), origGW, "Antigravity config.json")
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		gwDoc = map[string]any{}
	}
	var gw map[string]any
	if existingGW, exists := gwDoc["gateway"]; exists && existingGW != nil {
		castGW, ok := existingGW.(map[string]any)
		if !ok {
			return nil, &ui.UserError{
				Title: i18n.T("现有 config.json 中存在类型冲突，无法安全合并", "Type conflict in existing config.json; cannot merge safely"),
				Cause: i18n.T(`配置项 "gateway" 已存在但不是对象结构。`, `Config key "gateway" already exists but is not an object.`),
				Fix:   []string{i18n.T("请检查并修复 config.json 中的 gateway 字段后重试。", "Inspect and fix the gateway field in config.json and retry.")},
			}
		}
		gw = castGW
	} else {
		gw = map[string]any{}
	}
	var headers map[string]any
	if existingHdr, exists := gw["customHeaders"]; exists && existingHdr != nil {
		castHdr, ok := existingHdr.(map[string]any)
		if !ok {
			return nil, &ui.UserError{
				Title: i18n.T("现有 config.json 中存在类型冲突，无法安全合并", "Type conflict in existing config.json; cannot merge safely"),
				Cause: i18n.T(`配置项 "gateway.customHeaders" 已存在但不是对象结构。`, `Config key "gateway.customHeaders" already exists but is not an object.`),
				Fix:   []string{i18n.T("请检查并修复 config.json 中的 gateway.customHeaders 字段后重试。", "Inspect and fix gateway.customHeaders in config.json and retry.")},
			}
		}
		headers = castHdr
	} else {
		headers = map[string]any{}
	}
	for k := range headers {
		if strings.EqualFold(strings.TrimSpace(k), headerGoogAPIKey) {
			delete(headers, k)
		}
	}
	gw["enabled"] = true
	gw["url"] = norm.BaseURL
	gw["wireProtocol"] = wireProtocolGenAI
	if norm.AuthMode == config.AuthModeBearer {
		gw["apiKey"] = norm.APIKey
		if len(headers) == 0 {
			delete(gw, "customHeaders")
		} else {
			gw["customHeaders"] = headers
		}
	} else {
		delete(gw, "apiKey")
		headers[headerGoogAPIKey] = norm.APIKey
		gw["customHeaders"] = headers
	}
	gwDoc["gateway"] = gw

	if norm.Model != "" {
		modelsObj, mErr := mergeGatewayModelsDoc(gwDoc, norm.Model)
		if mErr != nil {
			return nil, mErr
		}
		gwDoc["models"] = modelsObj
	} else if existingModels, exists := gwDoc["models"]; exists && existingModels != nil {
		modelsObj, ok := existingModels.(map[string]any)
		if !ok {
			return nil, &ui.UserError{
				Title: i18n.T("现有 config.json 中存在类型冲突，无法安全合并", "Type conflict in existing config.json; cannot merge safely"),
				Cause: i18n.T(`配置项 "models" 已存在但不是对象结构。`, `Config key "models" already exists but is not an object.`),
				Fix:   []string{i18n.T("请检查并修复 config.json 中的 models 字段后重试。", "Inspect and fix the models field in config.json and retry.")},
			}
		}
		prevDefault, _ := modelsObj["defaultModelId"].(string)
		delete(modelsObj, "defaultModelId")
		if rawList, ok := modelsObj["list"].([]any); ok && len(rawList) == 1 && strings.TrimSpace(prevDefault) != "" {
			if m, ok := rawList[0].(map[string]any); ok && len(m) == 1 {
				if id, _ := m["modelId"].(string); strings.EqualFold(strings.TrimSpace(id), strings.TrimSpace(prevDefault)) {
					delete(modelsObj, "list")
				}
			}
		}
		if len(modelsObj) == 0 {
			delete(gwDoc, "models")
		} else {
			gwDoc["models"] = modelsObj
		}
	}
	gwJSON, err := config.MarshalJSONObject(gwDoc)
	if err != nil {
		return nil, err
	}

	settingsRepaired := false
	settings, origSettings, settingsExisted, err := w.readSettings()
	if err != nil {
		if !settingsExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(w.settingsPath(), origSettings, "Antigravity settings.json")
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		settings = map[string]any{}
		settingsRepaired = true
	}
	settingsModified := false
	if _, hasLegacyProvider := settings["modelProvider"]; hasLegacyProvider {
		delete(settings, "modelProvider")
		settingsModified = true
	}

	origEnv, envExisted, err := config.ReadOptional(w.envPath())
	if err != nil {
		return nil, err
	}

	onbRepaired := false
	onb, origOnb, onbExisted, err := w.readOnboarding()
	if err != nil {
		if !onbExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(w.onboardingPath(), origOnb, onboardingFileName)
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
	pOpts.Managed = sRes.Managed
	oRes, err := config.SyncPresetsInMap(onb, rules, onboardingFileName, pOpts)
	if err != nil {
		return nil, err
	}

	files := []config.StagedWrite{
		{TargetPath: w.gatewayConfigPath(), OrigData: origGW, OrigExisted: gwExisted, NewData: gwJSON},
	}
	if settingsModified || sRes.Modified || settingsRepaired {
		settingsJSON, mErr := config.MarshalJSONObject(settings)
		if mErr != nil {
			return nil, mErr
		}
		files = append(files, config.StagedWrite{
			TargetPath: w.settingsPath(), OrigData: origSettings, OrigExisted: settingsExisted, NewData: settingsJSON,
		})
	}
	if envExisted {
		files = append(files, config.StagedWrite{
			TargetPath: w.envPath(), OrigData: origEnv, OrigExisted: true, Delete: true,
		})
	}
	if oRes.Modified || onbRepaired {
		if len(onb) == 0 && onbExisted && !onbRepaired {
			files = append(files, config.StagedWrite{TargetPath: w.onboardingPath(), OrigData: origOnb, OrigExisted: true, Delete: true})
		} else if len(onb) > 0 || onbRepaired {
			rawOnb, mErr := config.MarshalJSONObject(onb)
			if mErr != nil {
				return nil, mErr
			}
			files = append(files, config.StagedWrite{TargetPath: w.onboardingPath(), OrigData: origOnb, OrigExisted: onbExisted, NewData: rawOnb})
		}
	}
	res, err := config.CommitFiles(files)
	if err != nil {
		return nil, err
	}
	res.BaseURL = norm.BaseURL
	res.AppliedDefaults = append(sRes.Applied, oRes.Applied...)
	res.ManagedPresets = oRes.Managed
	if adminWarn := w.checkAdminSettingsWarning(); adminWarn != "" {
		warnings = append(warnings, adminWarn)
	}
	if gwEnv := w.gatewayEnvConflicts(); len(gwEnv) > 0 {
		warnings = append(warnings, i18n.Tf(
			"检测到当前环境变量设置了 %s，可能会覆盖 config.json 中的网关配置。",
			"Detected %s in environment; it may override the gateway config in config.json.",
			strings.Join(gwEnv, " / "),
		))
	}
	res.Warnings = append(res.Warnings, warnings...)
	return res, nil
}

func (w *AntigravityWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	gwDoc, origGW, gwExisted, err := w.readGatewayConfig()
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
	_, hasGW := gwDoc["gateway"]
	_, hasModels := gwDoc["models"]
	_, hasProvider := settings["modelProvider"]

	var staged []config.StagedWrite
	if gwExisted && (hasGW || hasModels) {
		delete(gwDoc, "gateway")
		delete(gwDoc, "models")
		if len(gwDoc) == 0 {
			staged = append(staged, config.StagedWrite{
				TargetPath: w.gatewayConfigPath(), OrigData: origGW, OrigExisted: true, Delete: true,
			})
		} else {
			rawGW, mErr := config.MarshalJSONObject(gwDoc)
			if mErr != nil {
				return nil, mErr
			}
			staged = append(staged, config.StagedWrite{
				TargetPath: w.gatewayConfigPath(), OrigData: origGW, OrigExisted: true, NewData: rawGW,
			})
		}
	}
	if settingsExisted && hasProvider {
		delete(settings, "modelProvider")
		raw, mErr := config.MarshalJSONObject(settings)
		if mErr != nil {
			return nil, mErr
		}
		staged = append(staged, config.StagedWrite{TargetPath: w.settingsPath(), OrigData: origSettings, OrigExisted: true, NewData: raw})
	}
	if envExisted {
		staged = append(staged, config.StagedWrite{TargetPath: w.envPath(), OrigData: origEnv, OrigExisted: true, Delete: true})
	}

	var res *config.WriteResult
	if len(staged) == 0 {
		res = &config.WriteResult{}
	} else {
		res, err = config.CommitFiles(staged)
		if err != nil {
			return nil, err
		}
	}
	if adminWarn := w.checkAdminSettingsWarning(); adminWarn != "" {
		res.Warnings = append(res.Warnings, adminWarn)
	}
	if gwEnv := w.gatewayEnvConflicts(); len(gwEnv) > 0 {
		res.Warnings = append(res.Warnings, i18n.Tf(
			"检测到系统/进程环境变量中仍存在冲突变量（%s），请手动清理并重启终端以确保官方 Google 登录生效。",
			"Conflicting OS/process environment variable(s) (%s) are still set; remove them manually and reopen your terminal for official Google login to take effect.",
			strings.Join(gwEnv, ", "),
		))
	}
	return res, nil
}
