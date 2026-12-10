package codex

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated tests.
var userHomeDirFn = os.UserHomeDir

const networkFileName = "agent-onboard-network.json"

// Compile-time interface assertions.
var (
	_ config.Writer                = (*CodexWriter)(nil)
	_ config.BaselineWriter        = (*CodexWriter)(nil)
	_ config.AuthInspector         = (*CodexWriter)(nil)
	_ config.NetworkConfigurator   = (*CodexWriter)(nil)
	_ config.OfficialLoginPreparer = (*CodexWriter)(nil)
)

// CodexWriter manages ~/.codex/config.toml and ~/.codex/auth.json using standard
// encoding/json, stable pelletier/go-toml/v2, and immutable first-touch .bak snapshots.
type CodexWriter struct {
	Home string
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
func NewCodexWriter(home string) *CodexWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &CodexWriter{Home: trimmed}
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
		filepath.Join(home, authFileName),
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

// MergeConfigTOML merges Codex model, custom provider, and active DefaultRules into original TOML bytes
// while preserving unrelated user TOML keys and tables (such as mcp_servers and projects).
func MergeConfigTOML(original []byte, opts config.WriteOptions) ([]byte, []string, error) {
	out, applied, _, err := mergeConfigTOML(original, opts)
	return out, applied, err
}

func mergeConfigTOML(original []byte, opts config.WriteOptions) ([]byte, []string, []string, error) {
	doc, err := config.ParseTOMLDoc(original, configFileName)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := config.SetMapPath(doc, []string{"model"}, strings.TrimSpace(opts.Model)); err != nil {
		return nil, nil, nil, err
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
		{"requires_openai_auth", true},
	}
	for _, field := range providerFields {
		if err := config.SetMapPath(doc, []string{"model_providers", CodexProviderID, field.key}, field.val); err != nil {
			return nil, nil, nil, err
		}
	}
	config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID, "env_key"})
	config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID, "experimental_bearer_token"})
	applied, defaultCreatedKeys, err := config.ApplyDefaultRulesToMap(doc, DefaultRules(), configFileName, strings.TrimSpace(opts.TargetOS))
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := config.MarshalTOMLDoc(doc)
	if err != nil {
		return nil, nil, nil, err
	}
	createdKeys := append([]string{
		"model",
		"model_provider",
		"model_providers." + CodexProviderID,
	}, defaultCreatedKeys...)
	return out, applied, createdKeys, nil
}

// MergeAuthJSON updates OPENAI_API_KEY inside auth.json while preserving unrelated keys.
// If an existing OAuth auth_mode ("chatgpt") is present, it is switched to "apikey" so
// Codex CLI / App uses the configured API key instead of stale OAuth tokens.
func MergeAuthJSON(original []byte, apiKey string) ([]byte, error) {
	obj, err := config.ParseJSONObject(original, authFileName)
	if err != nil {
		return nil, err
	}
	obj[codexEnvKey] = strings.TrimSpace(apiKey)
	if mode, ok := obj["auth_mode"].(string); ok && strings.EqualFold(strings.TrimSpace(mode), "chatgpt") {
		obj["auth_mode"] = "apikey"
	}
	return config.MarshalJSONObject(obj)
}

// Write backs up pre-existing config.toml and auth.json on first touch (.bak), merges
// connection settings and active DefaultRules, and atomically commits both files.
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

	authPath := filepath.Join(home, authFileName)
	origAuth, authExisted, err := config.ReadOptional(authPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), authFileName, err)
	}

	newConfig, appliedDefaults, configCreatedKeys, err := mergeConfigTOML(origConfig, opts)
	if err != nil {
		return nil, err
	}
	newAuth, err := MergeAuthJSON(origAuth, opts.APIKey)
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
			{
				Key:         authFileName,
				TargetPath:  authPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origAuth,
				OrigExisted: authExisted,
				NewData:     newAuth,
				CreatedKeys: []string{codexEnvKey},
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

// Restore restores config.toml and auth.json from their initial .bak snapshots (or deletes newly created files).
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

// ReadCurrent reads the active Codex connection settings from config.toml and auth.json.
func (w *CodexWriter) ReadCurrent() (*config.CurrentConfig, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(home, configFileName)
	raw, exists, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), configFileName, err)
	}
	if !exists {
		return nil, &ui.UserError{
			Title: i18n.T("未找到 Codex 配置文件", "Codex configuration file not found"),
			Cause: i18n.Tf("文件 %s 不存在。", "File %s does not exist.", configPath),
			Fix:   []string{i18n.T("请先运行 agent-onboard 或 agent-onboard configure 完成配置。", "Run agent-onboard or `agent-onboard configure` first.")},
		}
	}

	doc, err := config.ParseTOMLDoc(raw, configFileName)
	if err != nil {
		return nil, err
	}

	model, _ := doc["model"].(string)
	providerID, _ := doc["model_provider"].(string)
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		providerID = CodexProviderID
	}

	var baseURL, bearerToken string
	if providers, ok := doc["model_providers"].(map[string]any); ok {
		if sec, ok := providers[providerID].(map[string]any); ok {
			if v, ok := sec["base_url"].(string); ok {
				baseURL = strings.TrimSpace(v)
			}
			if v, ok := sec["experimental_bearer_token"].(string); ok {
				bearerToken = strings.TrimSpace(v)
			}
		}
	}

	cfg := &config.CurrentConfig{
		Model:   strings.TrimSpace(model),
		BaseURL: baseURL,
	}
	if bearerToken != "" {
		cfg.APIKey = bearerToken
	} else {
		authRaw, authExists, err := config.ReadOptional(filepath.Join(home, authFileName))
		if err != nil {
			return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), authFileName, err)
		}
		if authExists {
			authMap, err := config.ParseJSONObject(authRaw, authFileName)
			if err != nil {
				return nil, err
			}
			if v, ok := authMap[codexEnvKey].(string); ok {
				cfg.APIKey = strings.TrimSpace(v)
			}
		}
	}

	if cfg.BaseURL == "" || cfg.Model == "" || cfg.APIKey == "" {
		return nil, &ui.UserError{
			Title: i18n.T("Codex 配置不完整，无法执行验活", "Codex configuration is incomplete"),
			Cause: i18n.T("未能从 config.toml / auth.json 中同时读取到接口地址、模型和 API Key。", "Could not read Base URL, Model, and API Key from config.toml / auth.json."),
			Fix:   []string{i18n.T("请重新运行 agent-onboard configure 补齐配置。", "Run `agent-onboard configure` to complete the configuration.")},
		}
	}
	return cfg, nil
}

func mapStr(m map[string]any, k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }

func isChatGPTBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(u.Hostname(), "chatgpt.com")
}

func inspectCodexTOML(doc map[string]any) (model, rawProvider, baseURL string, hasBearer, hasCustom bool) {
	model, rawProvider = mapStr(doc, "model"), mapStr(doc, "model_provider")
	lookupID := rawProvider
	if lookupID == "" {
		lookupID = CodexProviderID
	}
	if providers, ok := doc["model_providers"].(map[string]any); ok {
		sec, _ := providers[lookupID].(map[string]any)
		if sec == nil && rawProvider == "" {
			sec, _ = providers["openai"].(map[string]any)
		}
		baseURL = mapStr(sec, "base_url")
		hasBearer = mapStr(sec, "experimental_bearer_token") != ""
	}
	hasCustom = (rawProvider != "" && !strings.EqualFold(rawProvider, "openai")) || (baseURL != "" && !isChatGPTBaseURL(baseURL)) || hasBearer
	return
}

// InspectAuth returns a read-only, secret-free snapshot of Codex's on-disk auth state.
func (w *CodexWriter) InspectAuth() (config.AuthStatus, error) {
	home, err := w.homeDir()
	if err != nil {
		return config.AuthStatus{}, err
	}
	var model, baseURL string
	var hasBearer, hasCustomProvider, hasAuthAPIKey, oauthPresent bool
	if raw, ok, err := config.ReadOptional(filepath.Join(home, configFileName)); err != nil {
		return config.AuthStatus{}, err
	} else if ok {
		doc, err := config.ParseTOMLDoc(raw, configFileName)
		if err != nil {
			return config.AuthStatus{}, err
		}
		model, _, baseURL, hasBearer, hasCustomProvider = inspectCodexTOML(doc)
	}
	if raw, ok, err := config.ReadOptional(filepath.Join(home, authFileName)); err != nil {
		return config.AuthStatus{}, err
	} else if ok {
		obj, err := config.ParseJSONObject(raw, authFileName)
		if err != nil {
			return config.AuthStatus{}, err
		}
		hasAuthAPIKey = mapStr(obj, codexEnvKey) != ""
		if tokens, ok := obj["tokens"].(map[string]any); ok && !strings.EqualFold(mapStr(obj, "auth_mode"), "apikey") {
			oauthPresent = mapStr(tokens, "access_token") != "" || mapStr(tokens, "refresh_token") != ""
		}
	}
	hasAPIKey := hasBearer || hasAuthAPIKey
	st := config.AuthStatus{State: config.CredUnconfigured, BaseURL: baseURL, Model: model, KeyConfigured: hasAPIKey, OAuthPresent: oauthPresent}
	switch {
	case oauthPresent && (hasAuthAPIKey || hasCustomProvider):
		st.State = config.CredConflict
		st.ConflictReason = i18n.T("同时存在官方 OAuth 登录与自定义 Provider / OPENAI_API_KEY 配置，可能导致官方登录报 401 或静默消耗 API Key 额度。", "Official OAuth login coexists with custom provider / OPENAI_API_KEY settings, which may cause 401 or silently bill your API key.")
	case oauthPresent:
		st.State = config.CredOfficialOAuth
	case baseURL != "" && hasAPIKey && model != "":
		st.State = config.CredAPIKey
	}
	return st, nil
}

// PrepareOfficialLogin clears conflicting third-party provider / OPENAI_API_KEY settings
// while preserving platform baselines, OAuth tokens, and unrelated user keys.
func (w *CodexWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	configPath, authPath := filepath.Join(home, configFileName), filepath.Join(home, authFileName)
	origConfig, configExisted, err := config.ReadOptional(configPath)
	if err != nil {
		return nil, err
	}
	origAuth, authExisted, err := config.ReadOptional(authPath)
	if err != nil {
		return nil, err
	}
	var newConfig, newAuth []byte
	var configChanged, authChanged bool
	if configExisted {
		doc, err := config.ParseTOMLDoc(origConfig, configFileName)
		if err != nil {
			return nil, err
		}
		if _, rawProvider, _, _, hasCustom := inspectCodexTOML(doc); hasCustom {
			if rawProvider != "" && !strings.EqualFold(rawProvider, "openai") {
				config.DeleteMapPath(doc, []string{"model_provider"})
				config.DeleteMapPath(doc, []string{"model_providers", rawProvider})
			}
			config.DeleteMapPath(doc, []string{"model"})
			config.DeleteMapPath(doc, []string{"model_providers", CodexProviderID})
			if providers, ok := doc["model_providers"].(map[string]any); ok {
				for k, v := range providers {
					if sec, ok := v.(map[string]any); ok && strings.EqualFold(k, "openai") {
						config.DeleteMapPath(doc, []string{"model_providers", k, "experimental_bearer_token"})
						if b := mapStr(sec, "base_url"); b != "" && !isChatGPTBaseURL(b) {
							config.DeleteMapPath(doc, []string{"model_providers", k, "base_url"})
						}
					}
				}
			}
			if newConfig, err = config.MarshalTOMLDoc(doc); err != nil {
				return nil, err
			}
			configChanged = true
		}
	}
	if authExisted {
		obj, err := config.ParseJSONObject(origAuth, authFileName)
		if err != nil {
			return nil, err
		}
		if mapStr(obj, codexEnvKey) != "" || strings.EqualFold(mapStr(obj, "auth_mode"), "apikey") {
			delete(obj, codexEnvKey)
			tokens, _ := obj["tokens"].(map[string]any)
			if mapStr(tokens, "access_token") != "" || mapStr(tokens, "refresh_token") != "" {
				obj["auth_mode"] = "chatgpt"
			} else {
				delete(obj, "auth_mode")
			}
			if newAuth, err = config.MarshalJSONObject(obj); err != nil {
				return nil, err
			}
			authChanged = true
		}
	}
	if !configChanged && !authChanged {
		return &config.WriteResult{}, nil
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex", BackupDir: filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{Key: configFileName, TargetPath: configPath, Scope: config.ScopeConfigHome, OrigData: origConfig, OrigExisted: configExisted, NewData: newConfig, SkipWrite: !configChanged},
			{Key: authFileName, TargetPath: authPath, Scope: config.ScopeConfigHome, OrigData: origAuth, OrigExisted: authExisted, NewData: newAuth, SkipWrite: !authChanged},
		},
	})
	if err == nil {
		res.Warnings = append(res.Warnings, i18n.T("已清理 Codex 配置中冲突的自定义 Provider / OPENAI_API_KEY（原配置已保存在备份中）。", "Cleared conflicting custom provider / OPENAI_API_KEY from Codex config (original saved in backup)."))
	}
	return res, err
}

func (w *CodexWriter) ReadNetwork() (config.NetworkStatus, error) {
	home, err := w.homeDir()
	if err != nil {
		return config.NetworkStatus{}, err
	}
	raw, exists, err := config.ReadOptional(filepath.Join(home, networkFileName))
	if err != nil || !exists {
		return config.NetworkStatus{Mode: config.NetworkModeInherit}, err
	}
	obj, err := config.ParseJSONObject(raw, networkFileName)
	if err != nil {
		return config.NetworkStatus{}, err
	}
	str := func(k string) string { s, _ := obj[k].(string); return strings.TrimSpace(s) }
	switch config.NetworkMode(strings.ToLower(str("mode"))) {
	case config.NetworkModeProxy:
		if rawProxy := str("proxy_url"); rawProxy != "" {
			return config.NetworkStatus{Mode: config.NetworkModeProxy, ProxyURL: redact.StripURLCredentials(rawProxy), NoProxy: str("no_proxy"), RawProxyURL: rawProxy}, nil
		}
	case config.NetworkModeDirect:
		offline, _ := obj["offline_tuning"].(bool)
		return config.NetworkStatus{Mode: config.NetworkModeDirect, OfflineTuning: offline}, nil
	}
	return config.NetworkStatus{Mode: config.NetworkModeInherit}, nil
}

func (w *CodexWriter) WriteNetwork(opts config.NetworkOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	mode, err := config.NormalizeNetworkMode(opts.Mode)
	if err != nil {
		return nil, err
	}
	netPath := filepath.Join(home, networkFileName)
	origData, existed, err := config.ReadOptional(netPath)
	if err != nil {
		return nil, err
	}
	if mode == config.NetworkModeInherit {
		if existed {
			return &config.WriteResult{}, fsutil.RemoveAllWithRetry(netPath)
		}
		return &config.WriteResult{}, nil
	}
	payload := map[string]any{"mode": string(mode)}
	if mode == config.NetworkModeProxy {
		cfg, err := netutil.NewExplicitProxyConfig(opts.ProxyURL, opts.NoProxy)
		if err != nil {
			return nil, err
		}
		payload["proxy_url"], payload["no_proxy"] = cfg.RawProxyURL(), cfg.Bypass
	} else if opts.OfflineTuning {
		payload["offline_tuning"] = true
	}
	newData, err := config.MarshalJSONObject(payload)
	if err != nil {
		return nil, err
	}
	return config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Codex", BackupDir: filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{{Key: networkFileName, TargetPath: netPath, Scope: config.ScopeConfigHome, OrigData: origData, OrigExisted: existed, NewData: newData}},
	})
}
