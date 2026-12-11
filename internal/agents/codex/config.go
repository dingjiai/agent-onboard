package codex

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated tests.
var userHomeDirFn = os.UserHomeDir

// Compile-time interface assertions.
var (
	_ config.Writer                = (*CodexWriter)(nil)
	_ config.BaselineWriter        = (*CodexWriter)(nil)
	_ config.AuthInspector         = (*CodexWriter)(nil)
	_ config.OfficialLoginPreparer = (*CodexWriter)(nil)
	_ config.LiveProfileReader     = (*CodexWriter)(nil)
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

func mergeConfigTOML(original []byte, opts config.WriteOptions) ([]byte, []string, []string, error) {
	doc, err := config.ParseTOMLDoc(original, configFileName)
	if err != nil {
		return nil, nil, nil, err
	}
	model := strings.TrimSpace(opts.Model)
	var createdKeys []string
	if model != "" {
		if err := config.SetMapPath(doc, []string{"model"}, model); err != nil {
			return nil, nil, nil, err
		}
		createdKeys = append(createdKeys, "model")
	} else {
		delete(doc, "model")
	}
	if err := config.SetMapPath(doc, []string{"model_provider"}, CodexProviderID); err != nil {
		return nil, nil, nil, err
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
			return nil, nil, nil, err
		}
	}
	config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID, "env_key"})
	applied, defaultCreatedKeys, err := config.ApplyDefaultRulesToMap(doc, DefaultRules(), configFileName, strings.TrimSpace(opts.TargetOS))
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return nil, nil, nil, err
	}
	createdKeys = append(createdKeys,
		"model_provider",
		"model_providers."+CodexProviderID,
	)
	createdKeys = append(createdKeys, defaultCreatedKeys...)
	return out, applied, createdKeys, nil
}

// Write backs up pre-existing config.toml on first touch (.bak), merges isolated
// third-party provider settings (experimental_bearer_token + requires_openai_auth=false)
// and active DefaultRules, and atomically commits config.toml without touching auth.json.
func (w *CodexWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}

	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), configFileName, err)
	}

	newConfig, appliedDefaults, configCreatedKeys, err := mergeConfigTOML(origConfig, opts)
	if err != nil {
		return nil, err
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         configFileName,
				TargetPath:  configPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origConfig,
				OrigExisted: configExisted,
				NewData:     newConfig,
				CreatedKeys: configCreatedKeys,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = appliedDefaults
	return res, nil
}

// EnsureBaseline idempotently initializes credential-free Codex platform defaults
// (e.g. windows.sandbox="unelevated" on Windows) in config.toml using Set-if-Absent
// semantics without touching auth.json. When no rules apply, no files or backup
// manifests are created.
func (w *CodexWriter) EnsureBaseline(opts config.BaselineOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	targetOS := strings.TrimSpace(opts.TargetOS)
	if len(config.ActiveDefaultRules(DefaultRules(), configFileName, targetOS)) == 0 {
		return &config.WriteResult{}, nil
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
	appliedDefaults, createdKeys, err := config.ApplyDefaultRulesToMap(doc, DefaultRules(), configFileName, targetOS)
	if err != nil {
		return nil, err
	}
	if len(appliedDefaults) == 0 {
		return &config.WriteResult{}, nil
	}
	newConfig, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return nil, err
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         configFileName,
				TargetPath:  configPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origConfig,
				OrigExisted: configExisted,
				NewData:     newConfig,
				CreatedKeys: createdKeys,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = appliedDefaults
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
	configPath       string
	configExists     bool
	model            string
	rawProvider      string
	baseURL          string
	effectiveKey     string
	authJSONKey      string
	authJSONErr      error
	oauthPresent     bool
	isolatedAPIKey   bool
	hasCustomRouting bool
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
			if tokens, ok := obj["tokens"].(map[string]any); ok && !strings.EqualFold(mapStr(obj, "auth_mode"), "apikey") {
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

	// 3. Resolve effective Base URL and API Key across config.toml, auth.json, and env.
	envKeyVal := ""
	if envKeyName != "" {
		envKeyVal = w.lookupEnv(envKeyName)
	}
	envBaseURL := w.lookupEnv("OPENAI_BASE_URL")
	envOpenAIKey := w.lookupEnv(codexEnvKey)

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
	case st.authJSONKey != "" && (!st.oauthPresent || st.hasCustomRouting):
		st.effectiveKey = st.authJSONKey
	case envOpenAIKey != "" && (!st.oauthPresent || st.hasCustomRouting):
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

func inspectCodexTOML(doc map[string]any) (model, rawProvider, baseURL string, hasBearer, isolatedAPIKey, hasCustom bool) {
	model, rawProvider = mapStr(doc, "model"), mapStr(doc, "model_provider")
	topBase := mapStr(doc, "openai_base_url")
	var reqOpenAIAuthFalse bool
	if providers, ok := doc["model_providers"].(map[string]any); ok {
		if sec := findProviderSection(providers, rawProvider); sec != nil {
			baseURL = mapStr(sec, "base_url")
			hasBearer = mapStr(sec, "experimental_bearer_token") != ""
			if v, exists := sec["requires_openai_auth"]; exists {
				if b, isBool := v.(bool); isBool && !b {
					reqOpenAIAuthFalse = true
				}
			}
		}
	}
	if baseURL == "" && topBase != "" {
		baseURL = topBase
	}
	hasTopCustom := topBase != "" && !isChatGPTBaseURL(topBase)
	isCustomProvider := rawProvider != "" && !strings.EqualFold(rawProvider, "openai")
	isolatedAPIKey = !hasTopCustom && isCustomProvider && hasBearer && baseURL != "" && !isChatGPTBaseURL(baseURL) && reqOpenAIAuthFalse
	hasCustom = isCustomProvider ||
		(baseURL != "" && !isChatGPTBaseURL(baseURL)) ||
		hasTopCustom ||
		hasBearer
	return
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
	case ro.oauthPresent && ro.hasCustomRouting:
		st.State = config.CredConflict
		st.ConflictReason = i18n.T("同时存在官方 OAuth 登录与非隔离的自定义 Provider 配置，可能导致官方登录报 401 或将 OAuth 凭证发送至第三方地址。", "Official OAuth login coexists with non-isolated custom provider settings in config.toml, which may cause 401 or route OAuth traffic to a third-party endpoint.")
	case ro.oauthPresent:
		st.State = config.CredOfficialOAuth
		st.KeyConfigured = false
	case hasKey:
		st.State = config.CredAPIKey
		st.KeyConfigured = true
	}
	return st, nil
}

// PrepareOfficialLogin strips third-party provider routing fields strictly from config.toml
// while preserving platform baselines and unrelated user keys. It NEVER touches auth.json.
func (w *CodexWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, configFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil || !configExisted {
		return &config.WriteResult{}, err
	}
	doc, err := config.ParseTOMLDoc(origConfig, configFileName)
	if err != nil {
		return nil, err
	}
	_, rawProvider, _, _, _, hasCustom := inspectCodexTOML(doc)
	if !hasCustom {
		return &config.WriteResult{}, nil
	}
	var configDeletedKeys []string
	if rawProvider != "" && !strings.EqualFold(rawProvider, "openai") {
		if config.DeleteMapPath(doc, []string{"model_provider"}) {
			configDeletedKeys = append(configDeletedKeys, "model_provider")
		}
		if config.DeleteMapPath(doc, []string{"model_providers", rawProvider}) {
			configDeletedKeys = append(configDeletedKeys, "model_providers."+rawProvider)
		}
	}
	if config.DeleteMapPath(doc, []string{"model"}) {
		configDeletedKeys = append(configDeletedKeys, "model")
	}
	if config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID}) {
		configDeletedKeys = append(configDeletedKeys, "model_providers."+CodexProviderID)
	}
	if topBase := mapStr(doc, "openai_base_url"); topBase != "" && !isChatGPTBaseURL(topBase) {
		if config.DeleteMapPath(doc, []string{"openai_base_url"}) {
			configDeletedKeys = append(configDeletedKeys, "openai_base_url")
		}
	}
	if providers, ok := doc["model_providers"].(map[string]any); ok {
		for k, v := range providers {
			if sec, ok := v.(map[string]any); ok && strings.EqualFold(k, "openai") {
				if config.DeleteMapPath(doc, []string{"model_providers", k, "experimental_bearer_token"}) {
					configDeletedKeys = append(configDeletedKeys, "model_providers."+k+".experimental_bearer_token")
				}
				if b := mapStr(sec, "base_url"); b != "" && !isChatGPTBaseURL(b) {
					if config.DeleteMapPath(doc, []string{"model_providers", k, "base_url"}) {
						configDeletedKeys = append(configDeletedKeys, "model_providers."+k+".base_url")
					}
				}
			}
		}
	}
	newConfig, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return nil, err
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         configFileName,
				TargetPath:  configPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origConfig,
				OrigExisted: true,
				NewData:     newConfig,
				CreatedKeys: configDeletedKeys,
			},
		},
	})
	if err == nil {
		res.Warnings = append(res.Warnings, i18n.T("已清理 config.toml 中的第三方 Provider 路由配置，以便使用官方账号登录。", "Cleared third-party provider routing from config.toml for official login."))
		if ro, roErr := w.resolveReadOnlyState(); roErr == nil && ro.authJSONKey != "" {
			res.Warnings = append(res.Warnings, i18n.T("检测到 ~/.codex/auth.json 中存在手动配置的 OPENAI_API_KEY（已保持原样未修改）；如切换后仍走 API Key，请点击「重新登录」刷新官方凭证。", "Detected a manually configured OPENAI_API_KEY in ~/.codex/auth.json (left untouched); click Re-login if Codex still uses the API key."))
		}
	}
	return res, err
}
