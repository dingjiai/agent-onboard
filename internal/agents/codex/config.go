package codex

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated tests.
var userHomeDirFn = os.UserHomeDir

// Compile-time interface assertions.
var (
	_ config.Writer                    = (*CodexWriter)(nil)
	_ config.AuthInspector             = (*CodexWriter)(nil)
	_ config.OfficialLoginPreparer     = (*CodexWriter)(nil)
	_ config.OfficialLoginPathProvider = (*CodexWriter)(nil)
	_ config.LiveProfileReader         = (*CodexWriter)(nil)
	_ config.PresetSyncer              = (*CodexWriter)(nil)
)

// CodexWriter manages ~/.codex/config.toml using stable pelletier/go-toml/v2 and
// immutable first-touch .bak snapshots. It never writes or mutates ~/.codex/auth.json
// so official OAuth sessions remain physically isolated.
type CodexWriter struct {
	Home      string
	LookupEnv func(name string) string
}

// CodexHome resolves the Codex config directory, honoring CODEX_HOME.
func CodexHome() (string, error) {
	if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
		return filepath.Clean(v), nil
	}
	home, err := userHomeDirFn()
	if err != nil {
		return "", fmt.Errorf(i18n.T("无法确定用户主目录：%w", "failed to resolve user home directory: %w"), err)
	}
	return filepath.Join(home, ".codex"), nil
}

// NewCodexWriter constructs a CodexWriter targeting home.
// LookupEnv defaults to os.Getenv so isolated package tests never touch host registries;
// Engine injects detect.LookupEffectiveEnv in production.
func NewCodexWriter(home string) *CodexWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &CodexWriter{Home: trimmed, LookupEnv: os.Getenv}
}

func (w *CodexWriter) lookupEnv(name string) string {
	key := strings.TrimSpace(name)
	if key == "" {
		return ""
	}
	fn := w.LookupEnv
	if fn == nil {
		fn = os.Getenv
	}
	return strings.TrimSpace(fn(key))
}

func (w *CodexWriter) homeDir() (string, error) {
	if w == nil || strings.TrimSpace(w.Home) == "" {
		return "", errors.New(i18n.T("Codex 配置目录未指定", "Codex config directory is not set"))
	}
	return filepath.Clean(strings.TrimSpace(w.Home)), nil
}

func (w *CodexWriter) ClientID() string { return AgentID }

func (w *CodexWriter) BackupDir() string {
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, config.BackupDirName)
}

func (w *CodexWriter) TargetPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, configFileName),
	}
}

// OfficialLoginPaths returns all files that PrepareOfficialLogin may clean so cfgflow
// can capture an atomic in-memory PreLoginSnapshot (including auth.json) without adding
// auth.json to TargetPaths() or backup-agent-onboard/manifest.json.
func (w *CodexWriter) OfficialLoginPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, configFileName),
		filepath.Join(home, authFileName),
		filepath.Join(home, catalogFileName),
	}
}

// PreviewDefaults reports the safe out-of-box defaults that CodexWriter.Write will
// apply (or keep untouched if already set) for targetOS.
func (w *CodexWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var cachedDoc map[string]any
	docLoaded := false

	return config.PreviewDefaultRules(DefaultRules(), targetOS, func(rule config.DefaultRule) (bool, error) {
		if rule.Kind != config.PresetKindScalar {
			return false, nil
		}
		if !docLoaded {
			raw, exists, err := config.ReadOptional(filepath.Join(home, rule.FileKey))
			if err != nil {
				return false, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), rule.FileKey, err)
			}
			if exists {
				cachedDoc, err = config.ParseTOMLDoc(raw, rule.FileKey)
				if err != nil {
					return false, err
				}
			} else {
				cachedDoc = map[string]any{}
			}
			docLoaded = true
		}
		_, found, err := config.GetMapPath(cachedDoc, rule.Path)
		return found, err
	})
}

func (w *CodexWriter) PresetItems(targetOS, locale string, prefs map[string]bool) []config.PresetItem {
	return config.BuildPresetItems(DefaultRules(), targetOS, locale, prefs)
}

const (
	retiredWSLSetupPresetKey  = "windows_wsl_setup_acknowledged"
	retiredPreferMXCPresetKey = "features.prefer_mxc"
)

var retiredCodexPresets = []struct {
	key  string
	path []string
}{
	{key: retiredWSLSetupPresetKey, path: []string{retiredWSLSetupPresetKey}},
	{key: retiredPreferMXCPresetKey, path: []string{"features", "prefer_mxc"}},
}

func retireDeprecatedCodexPresets(doc map[string]any, pRes *config.PresetSyncResult) {
	if pRes == nil || len(pRes.Managed) == 0 {
		return
	}
	var toStrip []string
	for _, item := range retiredCodexPresets {
		if !slices.Contains(pRes.Managed, item.key) {
			continue
		}
		if doc != nil && config.DeleteMapPath(doc, item.path) {
			pRes.Modified = true
		}
		toStrip = append(toStrip, item.key)
	}
	if len(toStrip) == 0 {
		return
	}
	filtered := make([]string, 0, len(pRes.Managed))
	for _, tok := range pRes.Managed {
		if !slices.Contains(toStrip, tok) {
			filtered = append(filtered, tok)
		}
	}
	pRes.Managed = filtered
}

func (w *CodexWriter) ApplyPresets(opts config.PresetSyncOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), configFileName, err)
	}
	doc, err := config.ParseTOMLDoc(origConfig, configFileName)
	if err != nil {
		return nil, err
	}
	pRes, err := config.SyncPresetsInMap(doc, DefaultRules(), configFileName, opts)
	if err != nil {
		return nil, err
	}
	retireDeprecatedCodexPresets(doc, &pRes)
	if !pRes.Modified {
		return &config.WriteResult{BackupDir: filepath.Join(home, config.BackupDirName), ManagedPresets: pRes.Managed}, nil
	}
	newConfig, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return nil, err
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{{
			Key: configFileName, TargetPath: configPath, Scope: config.ScopeConfigHome,
			OrigData: origConfig, OrigExisted: configExisted, NewData: newConfig, CreatedPaths: pRes.CreatedPaths,
		}},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = pRes.Applied
	res.ManagedPresets = pRes.Managed
	return res, nil
}

func isManagedCatalogPath(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	base := trimmed
	if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.EqualFold(base, catalogFileName)
}

func canManageCatalogPath(raw string) bool {
	return strings.TrimSpace(raw) == "" || isManagedCatalogPath(raw)
}

type mergedCodexTOML struct {
	configBytes    []byte
	catalogBytes   []byte
	deleteCatalog  bool
	applied        []string
	createdKeys    []string
	createdPaths   [][]string
	managedPresets []string
}

func mergeConfigTOML(original []byte, opts config.WriteOptions, absCatalogPath string) (mergedCodexTOML, error) {
	doc, err := config.ParseTOMLDoc(original, configFileName)
	if err != nil {
		return mergedCodexTOML{}, err
	}
	model := strings.TrimSpace(opts.Model)
	var createdKeys []string
	if model != "" {
		if err := config.SetMapPath(doc, []string{"model"}, model); err != nil {
			return mergedCodexTOML{}, err
		}
		createdKeys = append(createdKeys, "model")
	} else {
		delete(doc, "model")
	}
	if err := config.SetMapPath(doc, []string{"model_provider"}, CodexProviderID); err != nil {
		return mergedCodexTOML{}, err
	}
	providerFields := []struct {
		key string
		val any
	}{
		{"name", CodexProviderID},
		{"base_url", strings.TrimSpace(opts.BaseURL)},
		{"wire_api", "responses"},
		{"experimental_bearer_token", strings.TrimSpace(opts.APIKey)},
		{"requires_openai_auth", false},
	}
	for _, field := range providerFields {
		if err := config.SetMapPath(doc, []string{"model_providers", CodexProviderID, field.key}, field.val); err != nil {
			return mergedCodexTOML{}, err
		}
	}
	config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID, "env_key"})

	var (
		catalogBytes  []byte
		deleteCatalog bool
	)
	rawCatalog := mapStr(doc, "model_catalog_json")
	if canManageCatalogPath(rawCatalog) {
		if len(opts.CatalogModels) > 0 {
			catBytes, catErr := BuildCodexModelCatalogJSON(opts.CatalogModels, model)
			if catErr != nil {
				return mergedCodexTOML{}, catErr
			}
			if len(catBytes) > 0 {
				if err := config.SetMapPath(doc, []string{"model_catalog_json"}, absCatalogPath); err != nil {
					return mergedCodexTOML{}, err
				}
				createdKeys = append(createdKeys, "model_catalog_json")
				catalogBytes = catBytes
			} else {
				if isManagedCatalogPath(rawCatalog) {
					delete(doc, "model_catalog_json")
				}
				deleteCatalog = true
			}
		} else {
			if isManagedCatalogPath(rawCatalog) {
				delete(doc, "model_catalog_json")
			}
			deleteCatalog = true
		}
	}

	pRes, err := config.SyncPresetsInMap(doc, DefaultRules(), configFileName, config.PresetSyncOptions{
		TargetOS: strings.TrimSpace(opts.TargetOS), Locale: opts.Locale, WorkspaceDir: opts.WorkspaceDir,
		Prefs: opts.PresetPrefs, Managed: opts.ManagedPresets,
	})
	if err != nil {
		return mergedCodexTOML{}, err
	}
	retireDeprecatedCodexPresets(doc, &pRes)
	out, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return mergedCodexTOML{}, err
	}
	createdKeys = append(createdKeys,
		"model_provider",
		"model_providers."+CodexProviderID,
	)
	return mergedCodexTOML{
		configBytes:    out,
		catalogBytes:   catalogBytes,
		deleteCatalog:  deleteCatalog,
		applied:        pRes.Applied,
		createdKeys:    createdKeys,
		createdPaths:   pRes.CreatedPaths,
		managedPresets: pRes.Managed,
	}, nil
}

// Write backs up pre-existing config.toml on first touch (.bak), merges isolated
// third-party provider settings (experimental_bearer_token + requires_openai_auth=false)
// and active DefaultRules, and atomically commits config.toml (and optional onboard-models.json)
// without touching auth.json.
func (w *CodexWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}
	absHome, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}

	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), configFileName, err)
	}
	catalogPath := filepath.Join(home, catalogFileName)
	origCat, catExisted, err := config.ReadOptional(catalogPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), catalogFileName, err)
	}

	absCatalogPath := filepath.Join(absHome, catalogFileName)
	merged, err := mergeConfigTOML(origConfig, opts, absCatalogPath)
	if err != nil {
		return nil, err
	}

	stagedFiles := []config.StagedWrite{
		{
			Key:          configFileName,
			TargetPath:   configPath,
			Scope:        config.ScopeConfigHome,
			OrigData:     origConfig,
			OrigExisted:  configExisted,
			NewData:      merged.configBytes,
			CreatedKeys:  merged.createdKeys,
			CreatedPaths: merged.createdPaths,
		},
	}
	if len(merged.catalogBytes) > 0 {
		stagedFiles = append(stagedFiles, config.StagedWrite{
			Key:         catalogFileName,
			TargetPath:  catalogPath,
			Scope:       config.ScopeConfigHome,
			OrigData:    origCat,
			OrigExisted: catExisted,
			NewData:     merged.catalogBytes,
		})
	} else if merged.deleteCatalog && catExisted {
		stagedFiles = append(stagedFiles, config.StagedWrite{
			Key:         catalogFileName,
			TargetPath:  catalogPath,
			Scope:       config.ScopeConfigHome,
			OrigData:    origCat,
			OrigExisted: true,
			Delete:      true,
		})
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files:             stagedFiles,
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = merged.applied
	res.ManagedPresets = merged.managedPresets
	return res, nil
}

// Restore restores config.toml from its initial .bak snapshot (or deletes newly created config.toml)
// without touching auth.json.
func (w *CodexWriter) Restore(opts config.RestoreOptions) error {
	home, err := w.homeDir()
	if err != nil {
		return err
	}
	return config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Codex",
		ConfigHome:        home,
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Force:             opts.Force,
	})
}

const defaultOpenAIBaseURL = "https://api.openai.com/v1"

type codexReadOnlyState struct {
	configPath        string
	configExists      bool
	model             string
	rawProvider       string
	baseURL           string
	effectiveKey      string
	authJSONKey       string
	authJSONMode      string
	authJSONErr       error
	oauthPresent      bool
	isolatedAPIKey    bool
	hasCustomRouting  bool
	hasManagedCatalog bool
	prefAuthAPIKey    bool
	envConflictVars   []string
}

func (w *CodexWriter) resolveReadOnlyState() (codexReadOnlyState, error) {
	home, err := w.homeDir()
	if err != nil {
		return codexReadOnlyState{}, err
	}
	st := codexReadOnlyState{
		configPath: filepath.Join(home, configFileName),
	}

	// 1. Read ~/.codex/auth.json strictly read-only (defer parse errors so valid config.toml
	// bearer credentials remain readable by ReadCurrent even if auth.json is corrupt).
	if raw, ok, err := config.ReadOptional(filepath.Join(home, authFileName)); err != nil {
		st.authJSONErr = err
	} else if ok {
		obj, err := config.ParseJSONObject(raw, authFileName)
		if err != nil {
			st.authJSONErr = err
		} else {
			st.authJSONMode = mapStr(obj, "auth_mode")
			if tokens, ok := obj["tokens"].(map[string]any); ok {
				st.oauthPresent = mapStr(tokens, "access_token") != "" || mapStr(tokens, "refresh_token") != ""
			}
			st.authJSONKey = mapStr(obj, codexEnvKey)
		}
	}

	// 2. Read ~/.codex/config.toml strictly read-only.
	var (
		topBase            string
		secBaseURL         string
		bearerToken        string
		envKeyName         string
		reqOpenAIAuthFalse bool
	)
	if raw, ok, err := config.ReadOptional(st.configPath); err != nil {
		return st, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), configFileName, err)
	} else if ok {
		st.configExists = true
		doc, err := config.ParseTOMLDoc(raw, configFileName)
		if err != nil {
			return st, err
		}
		st.model = mapStr(doc, "model")
		st.rawProvider = mapStr(doc, "model_provider")
		st.prefAuthAPIKey = strings.EqualFold(mapStr(doc, "preferred_auth_method"), "apikey")
		st.hasManagedCatalog = isManagedCatalogPath(mapStr(doc, "model_catalog_json"))
		topBase = mapStr(doc, "openai_base_url")
		if providers, ok := doc["model_providers"].(map[string]any); ok {
			sec := findProviderSection(providers, st.rawProvider)
			// When model_provider is omitted and no OAuth session is present, fall back to a sole
			// custom provider table containing connection settings so hand-edited configs work out of the box.
			if sec == nil && st.rawProvider == "" && !st.oauthPresent && len(providers) == 1 {
				for _, v := range providers {
					if cand, ok := v.(map[string]any); ok && (mapStr(cand, "base_url") != "" || mapStr(cand, "experimental_bearer_token") != "" || mapStr(cand, "env_key") != "") {
						sec = cand
					}
				}
			}
			if sec != nil {
				secBaseURL = mapStr(sec, "base_url")
				bearerToken = mapStr(sec, "experimental_bearer_token")
				envKeyName = mapStr(sec, "env_key")
				if v, exists := sec["requires_openai_auth"]; exists {
					if b, isBool := v.(bool); isBool && !b {
						reqOpenAIAuthFalse = true
					}
				}
			}
		}
	}

	// 3. Resolve effective Base URL, API Key, and conflicting env vars across config.toml, auth.json, and env.
	envKeyVal := ""
	if envKeyName != "" {
		envKeyVal = w.lookupEnv(envKeyName)
	}
	envBaseURL := w.lookupEnv("OPENAI_BASE_URL")
	envCodexKey := w.lookupEnv(codexAPIKeyEnv)
	envOpenAIKey := w.lookupEnv(codexEnvKey)

	if envOpenAIKey != "" {
		st.envConflictVars = append(st.envConflictVars, codexEnvKey)
	}
	if envCodexKey != "" {
		st.envConflictVars = append(st.envConflictVars, codexAPIKeyEnv)
	}
	if envBaseURL != "" && !isChatGPTBaseURL(envBaseURL) {
		st.envConflictVars = append(st.envConflictVars, "OPENAI_BASE_URL")
	}

	switch {
	case secBaseURL != "":
		st.baseURL = secBaseURL
	case topBase != "":
		st.baseURL = topBase
	case envBaseURL != "":
		st.baseURL = envBaseURL
	}

	hasTopCustom := topBase != "" && !isChatGPTBaseURL(topBase)
	isCustomProvider := st.rawProvider != "" && !strings.EqualFold(st.rawProvider, "openai")
	st.isolatedAPIKey = !hasTopCustom && isCustomProvider &&
		(bearerToken != "" || envKeyVal != "") &&
		st.baseURL != "" && !isChatGPTBaseURL(st.baseURL) &&
		reqOpenAIAuthFalse
	st.hasCustomRouting = isCustomProvider ||
		(secBaseURL != "" && !isChatGPTBaseURL(secBaseURL)) ||
		hasTopCustom ||
		bearerToken != ""

	switch {
	case bearerToken != "":
		st.effectiveKey = bearerToken
	case envKeyVal != "":
		st.effectiveKey = envKeyVal
	case st.authJSONKey != "":
		st.effectiveKey = st.authJSONKey
	case envCodexKey != "":
		st.effectiveKey = envCodexKey
	case envOpenAIKey != "":
		st.effectiveKey = envOpenAIKey
	}

	return st, nil
}

// ReadLiveProfile permissively reads active Codex BaseURL + API Key (and optional Model)
// from config.toml, auth.json, and effective environment variables without mutating disk.
// Returns (nil, nil) when no active API key is present.
func (w *CodexWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	st, err := w.resolveReadOnlyState()
	if err != nil {
		return nil, err
	}
	if st.effectiveKey == "" {
		return nil, nil
	}
	baseURL := st.baseURL
	if baseURL == "" {
		baseURL = defaultOpenAIBaseURL
	}
	return &config.CurrentConfig{
		Model:   st.model,
		BaseURL: baseURL,
		APIKey:  st.effectiveKey,
	}, nil
}

// ReadCurrent reads active Codex connection settings (allowing an empty Model so callers
// such as in-memory connectivity tests can auto-select or fall back to a default model).
func (w *CodexWriter) ReadCurrent() (*config.CurrentConfig, error) {
	st, err := w.resolveReadOnlyState()
	if err != nil {
		return nil, err
	}
	if !st.configExists && st.effectiveKey == "" {
		return nil, &ui.UserError{
			Title: i18n.T("未找到 Codex 配置文件", "Codex configuration file not found"),
			Cause: i18n.Tf("文件 %s 不存在。", "File %s does not exist.", st.configPath),
			Fix:   []string{i18n.T("请先运行 agent-onboard 或 agent-onboard configure 完成配置。", "Run agent-onboard or `agent-onboard configure` first.")},
		}
	}
	baseURL := st.baseURL
	if baseURL == "" && st.effectiveKey != "" {
		baseURL = defaultOpenAIBaseURL
	}
	if baseURL == "" || st.effectiveKey == "" {
		return nil, &ui.UserError{
			Title: i18n.T("Codex 配置不完整，无法执行验活", "Codex configuration is incomplete"),
			Cause: i18n.T("未能从 Codex 配置、auth.json 或环境变量中同时读取到接口地址和 API Key。", "Could not read both Base URL and API Key from Codex config, auth.json, or environment variables."),
			Fix:   []string{i18n.T("请重新运行 agent-onboard configure 补齐配置。", "Run `agent-onboard configure` to complete the configuration.")},
		}
	}
	return &config.CurrentConfig{
		Model:   st.model,
		BaseURL: baseURL,
		APIKey:  st.effectiveKey,
	}, nil
}

func mapStr(m map[string]any, k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }

func isChatGPTBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(u.Hostname(), "chatgpt.com")
}

func findProviderSection(providers map[string]any, providerID string) map[string]any {
	if len(providers) == 0 {
		return nil
	}
	if providerID != "" {
		if sec, ok := providers[providerID].(map[string]any); ok {
			return sec
		}
		if !strings.EqualFold(providerID, "openai") {
			return nil
		}
	}
	for k, v := range providers {
		if strings.EqualFold(k, "openai") {
			if sec, ok := v.(map[string]any); ok {
				return sec
			}
		}
	}
	return nil
}

func codexConflictReason(ro codexReadOnlyState, hasFileConflict, hasEnvConflict bool) string {
	envList := strings.Join(ro.envConflictVars, ", ")
	switch {
	case hasEnvConflict && !hasFileConflict:
		return i18n.Tf(
			"检测到环境变量（%s）与本地官方 OAuth 会话冲突，Codex CLI 可能会将 API Key 发送到官方地址导致 401；请先清理系统/用户环境变量后重启终端。",
			"Environment variable(s) (%s) conflict with your local official OAuth session and may cause Codex CLI to send an API key to OpenAI (401); remove them from your OS/user environment and reopen your terminal.",
			envList,
		)
	case hasEnvConflict && hasFileConflict:
		return i18n.Tf(
			"同时存在官方 OAuth 登录、本地配置文件残留 API Key/自定义 Provider 以及冲突环境变量（%s）；点击「切换到官方账号」可自动备份并清理本地文件，但仍需手动清理上述系统/用户环境变量。",
			"Official OAuth coexists with local API Key/custom provider config and conflicting environment variable(s) (%s); switching to Official Account cleans local files automatically, but you still need to remove those OS/user env vars manually.",
			envList,
		)
	case ro.authJSONKey != "" || strings.EqualFold(ro.authJSONMode, "apikey"):
		return i18n.T(
			"检测到 ~/.codex/auth.json 或 config.toml 中残留 API Key / 自定义 Provider 配置，与官方 OAuth 会话冲突，可能导致报 401；点击「切换到官方账号」可自动备份原 Key 并清理冲突。",
			"Detected residual API Key / custom provider settings in ~/.codex/auth.json or config.toml conflicting with official OAuth (may cause 401); click Switch to Official Account to back up the key and clean the conflict.",
		)
	default:
		return i18n.T(
			"同时存在官方 OAuth 登录与非隔离的自定义 Provider / preferred_auth_method 配置，可能导致官方登录报 401 或将 OAuth 凭证发送至第三方地址。",
			"Official OAuth login coexists with non-isolated custom provider or preferred_auth_method settings in config.toml, which may cause 401 or route OAuth traffic to a third-party endpoint.",
		)
	}
}

// InspectAuth returns a read-only, secret-free snapshot of Codex's effective auth state
// across config.toml, auth.json, and environment variables (never exposing secret values).
func (w *CodexWriter) InspectAuth() (config.AuthStatus, error) {
	ro, err := w.resolveReadOnlyState()
	if err != nil {
		return config.AuthStatus{}, err
	}
	if ro.authJSONErr != nil {
		return config.AuthStatus{}, ro.authJSONErr
	}
	hasKey := ro.effectiveKey != ""
	hasFileConflict := ro.hasCustomRouting || ro.prefAuthAPIKey || ro.authJSONKey != "" || strings.EqualFold(ro.authJSONMode, "apikey") || ro.hasManagedCatalog
	hasEnvConflict := len(ro.envConflictVars) > 0
	st := config.AuthStatus{
		State:         config.CredUnconfigured,
		BaseURL:       ro.baseURL,
		Model:         ro.model,
		KeyConfigured: hasKey,
		OAuthPresent:  ro.oauthPresent,
	}
	switch {
	case ro.isolatedAPIKey:
		st.State = config.CredAPIKey
		st.KeyConfigured = true
	case ro.oauthPresent && (hasFileConflict || hasEnvConflict):
		st.State = config.CredConflict
		st.ConflictReason = codexConflictReason(ro, hasFileConflict, hasEnvConflict)
	case ro.oauthPresent:
		st.State = config.CredOfficialOAuth
		st.KeyConfigured = false
	case hasKey:
		st.State = config.CredAPIKey
		st.KeyConfigured = true
	}
	return st, nil
}

// PrepareOfficialLogin strips third-party provider routing and preferred_auth_method="apikey"
// from config.toml (committed via config.CommitFiles) and clears residual OPENAI_API_KEY /
// auth_mode="apikey" from auth.json via direct atomic write (intentionally excluded from
// backup-agent-onboard/manifest.json so OAuth token rotations never trigger restore/uninstall conflicts).
func (w *CodexWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	out := &config.WriteResult{}

	// 1. Clean conflicting third-party routing / preferred_auth_method / managed catalog from config.toml (with .bak backup).
	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, err
	}
	catalogPath := filepath.Join(home, catalogFileName)
	origCat, catExisted, err := config.ReadOptional(catalogPath)
	if err != nil {
		return nil, err
	}
	var stagedFiles []config.StagedWrite
	var configCleaned bool
	if configExisted {
		doc, err := config.ParseTOMLDoc(origConfig, configFileName)
		if err != nil {
			return nil, err
		}
		var configDeletedKeys []string
		rawProvider := mapStr(doc, "model_provider")
		if rawProvider != "" && !strings.EqualFold(rawProvider, "openai") {
			if config.DeleteMapPath(doc, []string{"model_provider"}) {
				configDeletedKeys = append(configDeletedKeys, "model_provider")
			}
		}
		if strings.EqualFold(mapStr(doc, "preferred_auth_method"), "apikey") {
			if config.DeleteMapPath(doc, []string{"preferred_auth_method"}) {
				configDeletedKeys = append(configDeletedKeys, "preferred_auth_method")
			}
		}
		if topBase := mapStr(doc, "openai_base_url"); topBase != "" && !isChatGPTBaseURL(topBase) {
			if config.DeleteMapPath(doc, []string{"openai_base_url"}) {
				configDeletedKeys = append(configDeletedKeys, "openai_base_url")
			}
		}
		if providers, ok := doc["model_providers"].(map[string]any); ok {
			keys := make([]string, 0, len(providers))
			for k := range providers {
				keys = append(keys, k)
			}
			for _, k := range keys {
				if !strings.EqualFold(k, "openai") {
					if config.DeleteMapPath(doc, []string{"model_providers", k}) {
						configDeletedKeys = append(configDeletedKeys, "model_providers."+k)
					}
					continue
				}
				if sec, ok := providers[k].(map[string]any); ok {
					if config.DeleteMapPath(doc, []string{"model_providers", k, "experimental_bearer_token"}) {
						configDeletedKeys = append(configDeletedKeys, "model_providers."+k+".experimental_bearer_token")
					}
					if config.DeleteMapPath(doc, []string{"model_providers", k, "env_key"}) {
						configDeletedKeys = append(configDeletedKeys, "model_providers."+k+".env_key")
					}
					if b := mapStr(sec, "base_url"); b != "" && !isChatGPTBaseURL(b) {
						if config.DeleteMapPath(doc, []string{"model_providers", k, "base_url"}) {
							configDeletedKeys = append(configDeletedKeys, "model_providers."+k+".base_url")
						}
					}
				}
			}
		}
		if isManagedCatalogPath(mapStr(doc, "model_catalog_json")) {
			if config.DeleteMapPath(doc, []string{"model_catalog_json"}) {
				configDeletedKeys = append(configDeletedKeys, "model_catalog_json")
			}
		}
		if len(configDeletedKeys) > 0 {
			if config.DeleteMapPath(doc, []string{"model"}) {
				configDeletedKeys = append(configDeletedKeys, "model")
			}
			newConfig, err := config.MarshalTOMLDoc(doc)
			if err != nil {
				return nil, err
			}
			stagedFiles = append(stagedFiles, config.StagedWrite{
				Key:         configFileName,
				TargetPath:  configPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origConfig,
				OrigExisted: true,
				NewData:     newConfig,
				CreatedKeys: configDeletedKeys,
			})
			configCleaned = true
		}
	}
	if catExisted {
		stagedFiles = append(stagedFiles, config.StagedWrite{
			Key:         catalogFileName,
			TargetPath:  catalogPath,
			Scope:       config.ScopeConfigHome,
			OrigData:    origCat,
			OrigExisted: true,
			Delete:      true,
		})
	}
	if len(stagedFiles) > 0 {
		res, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         filepath.Join(home, config.BackupDirName),
			Files:             stagedFiles,
		})
		if err != nil {
			return nil, err
		}
		out.WrittenPaths = append(out.WrittenPaths, res.WrittenPaths...)
		out.BackupDir = res.BackupDir
		out.Warnings = append(out.Warnings, res.Warnings...)
		if configCleaned {
			out.Warnings = append(out.Warnings, i18n.T("已清理 config.toml 中的第三方 Provider 路由配置，以便使用官方账号登录。", "Cleared third-party provider routing from config.toml for official login."))
		}
	}

	// 2. Clean residual OPENAI_API_KEY / auth_mode="apikey" in auth.json via direct atomic write
	// (never registered in manifest.json so Codex CLI OAuth token refreshes never break restore/uninstall).
	authPath := filepath.Join(home, authFileName)
	origAuth, authExisted, err := config.ReadOptional(authPath)
	if err != nil {
		return nil, err
	}
	if authExisted {
		authObj, err := config.ParseJSONObject(origAuth, authFileName)
		if err != nil {
			return nil, err
		}
		hasAuthKey := mapStr(authObj, codexEnvKey) != ""
		isAPIKeyMode := strings.EqualFold(mapStr(authObj, "auth_mode"), "apikey")
		if hasAuthKey || isAPIKeyMode {
			tokens, _ := authObj["tokens"].(map[string]any)
			hasTokens := tokens != nil && (mapStr(tokens, "access_token") != "" || mapStr(tokens, "refresh_token") != "")
			authObj[codexEnvKey] = nil
			if hasTokens {
				authObj["auth_mode"] = "chatgpt"
			} else if isAPIKeyMode {
				delete(authObj, "auth_mode")
			}
			cleanedAuth, err := config.MarshalJSONObject(authObj)
			if err != nil {
				return nil, err
			}
			if err := fsutil.AtomicWriteFile(authPath, cleanedAuth, 0o600); err != nil {
				return nil, fmt.Errorf(i18n.T("清理 %s 失败：%w", "failed to clean %s: %w"), authFileName, err)
			}
			out.WrittenPaths = append(out.WrittenPaths, authPath)
			out.Warnings = append(out.Warnings, i18n.T(
				"已清理 ~/.codex/auth.json 中残留的 OPENAI_API_KEY / auth_mode 配置，保留官方 OAuth 会话（原 API Key 已快照至本地保险箱）。",
				"Cleared residual OPENAI_API_KEY / auth_mode from ~/.codex/auth.json while preserving your official OAuth session (original API key was saved to the local vault).",
			))
		}
	}

	if ro, roErr := w.resolveReadOnlyState(); roErr == nil && len(ro.envConflictVars) > 0 {
		out.Warnings = append(out.Warnings, i18n.Tf(
			"检测到系统/进程环境变量中仍存在冲突变量（%s），请手动清理并重启终端以确保官方 OAuth 生效。",
			"Conflicting OS/process environment variable(s) (%s) are still set; remove them manually and reopen your terminal for official OAuth to take effect.",
			strings.Join(ro.envConflictVars, ", "),
		))
	}
	return out, nil
}
