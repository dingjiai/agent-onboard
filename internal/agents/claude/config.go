package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn defaults to os.UserHomeDir and allows isolated unit testing.
var userHomeDirFn = os.UserHomeDir

var _ config.Writer = (*ClaudeWriter)(nil)

// DefaultAuthModeForBaseURL returns the preferred offline Claude Code auth mode for baseURL:
// official api.anthropic.com defaults to x-api-key (ANTHROPIC_API_KEY), whereas third-party
// relay / gateway URLs default to Bearer (ANTHROPIC_AUTH_TOKEN).
func DefaultAuthModeForBaseURL(baseURL string) config.AuthMode {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return config.AuthModeXAPIKey
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		if !strings.Contains(raw, "://") {
			u, err = url.Parse("https://" + raw)
		}
	}
	if err == nil && strings.TrimSpace(u.Hostname()) != "" && !strings.EqualFold(u.Hostname(), "api.anthropic.com") {
		return config.AuthModeBearer
	}
	return config.AuthModeXAPIKey
}

// ClaudeConfigDir resolves the Claude Code config directory, honoring CLAUDE_CONFIG_DIR first.
func ClaudeConfigDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
		return filepath.Clean(v), nil
	}
	home, err := userHomeDirFn()
	if err != nil {
		return "", fmt.Errorf(i18n.T("无法确定用户主目录：%w", "failed to resolve user home directory: %w"), err)
	}
	return filepath.Join(home, ".claude"), nil
}

// ResolveClaudeStateFile resolves the .claude.json state file path for configDir.
func ResolveClaudeStateFile(configDir string) string {
	cleanDir := filepath.Clean(strings.TrimSpace(configDir))
	if strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")) == "" {
		if uh, err := userHomeDirFn(); err == nil && strings.TrimSpace(uh) != "" {
			defaultDir := filepath.Clean(filepath.Join(uh, ".claude"))
			if fsutil.SamePath(cleanDir, defaultDir) {
				return filepath.Join(filepath.Clean(uh), stateFileName)
			}
		}
	}
	return filepath.Join(cleanDir, stateFileName)
}

// ClaudeWriter manages Claude Code's settings.json and .claude.json files.
type ClaudeWriter struct {
	Home      string
	StatePath string
	LookupEnv func(name string) string
}

// NewClaudeWriter constructs a ClaudeWriter targeting home.
// LookupEnv defaults to os.Getenv so isolated package tests never touch host registries;
// Engine injects detect.LookupEffectiveEnv in production.
func NewClaudeWriter(home string) *ClaudeWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &ClaudeWriter{Home: trimmed, LookupEnv: os.Getenv}
}

func (w *ClaudeWriter) lookupEnv(name string) string {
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

func (w *ClaudeWriter) homeDir() (string, error) {
	if w == nil || strings.TrimSpace(w.Home) == "" {
		return "", errors.New(i18n.T("Claude Code 配置目录未指定", "Claude Code config directory is not set"))
	}
	return filepath.Clean(strings.TrimSpace(w.Home)), nil
}

func (w *ClaudeWriter) ClientID() string { return AgentID }

func (w *ClaudeWriter) stateFilePath() string {
	if p := strings.TrimSpace(w.StatePath); p != "" {
		return filepath.Clean(p)
	}
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return ResolveClaudeStateFile(home)
}

func (w *ClaudeWriter) TargetPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, settingsFileName), w.stateFilePath()}
}

// PreviewDefaults reports the out-of-box defaults that ClaudeWriter.Write will apply.
func (w *ClaudeWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	docs := map[string]map[string]any{}
	loadDoc := func(fileKey string) (map[string]any, error) {
		if d, ok := docs[fileKey]; ok {
			return d, nil
		}
		path := filepath.Join(home, fileKey)
		if fileKey == stateFileName {
			path = w.stateFilePath()
		}
		raw, exists, rErr := config.ReadOptional(path)
		if rErr != nil {
			return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), fileKey, rErr)
		}
		var obj map[string]any
		if exists {
			obj, rErr = config.ParseJSONObject(raw, fileKey)
			if rErr != nil {
				return nil, rErr
			}
		} else {
			obj = map[string]any{}
		}
		docs[fileKey] = obj
		return obj, nil
	}
	return config.PreviewDefaultRules(DefaultRules(), targetOS, func(rule config.DefaultRule) (bool, error) {
		if rule.Kind != config.PresetKindScalar {
			return false, nil
		}
		doc, dErr := loadDoc(rule.FileKey)
		if dErr != nil {
			return false, dErr
		}
		_, alreadySet, gErr := config.GetMapPath(doc, rule.Path)
		return alreadySet, gErr
	})
}

func (w *ClaudeWriter) PresetItems(targetOS, locale string, prefs map[string]bool) []config.PresetItem {
	docs := map[string]map[string]any{}
	if home, err := w.homeDir(); err == nil {
		if raw, exists, rErr := config.ReadOptional(filepath.Join(home, settingsFileName)); rErr == nil && exists {
			if obj, pErr := config.ParseJSONObject(raw, settingsFileName); pErr == nil {
				docs[settingsFileName] = obj
			}
		}
		if raw, exists, rErr := config.ReadOptional(w.stateFilePath()); rErr == nil && exists {
			if obj, pErr := config.ParseJSONObject(raw, stateFileName); pErr == nil {
				docs[stateFileName] = obj
			}
		}
	}
	return config.BuildPresetItemsWithDocs(DefaultRules(), targetOS, locale, prefs, docs)
}

func (w *ClaudeWriter) ApplyPresets(opts config.PresetSyncOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(home, settingsFileName)
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), settingsFileName, err)
	}
	statePath := w.stateFilePath()
	origState, stateExisted, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), stateFileName, err)
	}
	settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
	if err != nil {
		return nil, err
	}
	stateObj, err := config.ParseJSONObject(origState, stateFileName)
	if err != nil {
		return nil, err
	}
	rules := DefaultRules()
	sRes, err := config.SyncPresetsInMap(settingsObj, rules, settingsFileName, opts)
	if err != nil {
		return nil, err
	}
	opts2 := opts
	opts2.Managed = sRes.Managed
	stRes, err := config.SyncPresetsInMap(stateObj, rules, stateFileName, opts2)
	if err != nil {
		return nil, err
	}
	if !sRes.Modified && !stRes.Modified {
		return &config.WriteResult{ManagedPresets: stRes.Managed}, nil
	}
	var files []config.StagedWrite
	if sRes.Modified {
		raw, mErr := config.MarshalJSONObject(settingsObj)
		if mErr != nil {
			return nil, mErr
		}
		files = append(files, config.StagedWrite{
			TargetPath: settingsPath, OrigData: origSettings, OrigExisted: settingsExisted, NewData: raw,
		})
	}
	if stRes.Modified {
		raw, mErr := config.MarshalJSONObject(stateObj)
		if mErr != nil {
			return nil, mErr
		}
		files = append(files, config.StagedWrite{
			TargetPath: statePath, OrigData: origState, OrigExisted: stateExisted, NewData: raw,
		})
	}
	res, err := config.CommitFiles(files)
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = append(sRes.Applied, stRes.Applied...)
	res.ManagedPresets = stRes.Managed
	return res, nil
}

// Write atomically writes settings.json (exclusively persisting ANTHROPIC_API_KEY or
// ANTHROPIC_AUTH_TOKEN, top-level "model", and optional env.ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU}_MODEL
// mappings) and .claude.json.
func (w *ClaudeWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}

	settingsPath := filepath.Join(home, settingsFileName)
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), settingsFileName, err)
	}
	statePath := w.stateFilePath()
	origState, stateExisted, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), stateFileName, err)
	}

	var warnings []string
	settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
	if err != nil {
		if !settingsExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(settingsPath, origSettings, settingsFileName)
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		settingsObj = map[string]any{}
	}
	prevBaseURL, _ := readStringMapPath(settingsObj, []string{"env", "ANTHROPIC_BASE_URL"})
	if prevBaseURL == "" {
		prevBaseURL = defaultAnthropicBaseURL
	}
	if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_BASE_URL"}, opts.BaseURL); err != nil {
		return nil, err
	}
	// Drop inherited custom headers on origin change (including unset/official -> relay) so Provider A auth headers never leak to Provider B.
	if !config.SameOrigin(prevBaseURL, opts.BaseURL) && config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_CUSTOM_HEADERS"}) {
		warnings = append(warnings, i18n.T(
			"已自动清理 settings.json 中旧接口地址的 ANTHROPIC_CUSTOM_HEADERS，避免将旧提供商请求头发送到新地址。",
			"Removed stale ANTHROPIC_CUSTOM_HEADERS from settings.json on Base URL origin change to prevent forwarding old provider headers to the new endpoint.",
		))
	}

	effectiveAuthMode := opts.AuthMode
	if effectiveAuthMode == config.AuthModeDefault {
		effectiveAuthMode = DefaultAuthModeForBaseURL(opts.BaseURL)
	}
	if effectiveAuthMode == config.AuthModeBearer {
		if prevKey, _ := readStringMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}); prevKey != "" {
			warnings = append(warnings, i18n.T(
				"已自动清理 settings.json 中冲突的旧 ANTHROPIC_API_KEY，避免与 Bearer 鉴权冲突。",
				"Removed conflicting ANTHROPIC_API_KEY from settings.json to avoid conflict with Bearer auth.",
			))
		}
		if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}, opts.APIKey); err != nil {
			return nil, err
		}
		config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"})
	} else {
		if prevToken, _ := readStringMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}); prevToken != "" {
			warnings = append(warnings, i18n.T(
				"已自动清理 settings.json 中冲突的旧 ANTHROPIC_AUTH_TOKEN，避免与 ANTHROPIC_API_KEY 鉴权冲突。",
				"Removed conflicting ANTHROPIC_AUTH_TOKEN from settings.json to avoid conflict with ANTHROPIC_API_KEY auth.",
			))
		}
		if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}, opts.APIKey); err != nil {
			return nil, err
		}
		config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"})
	}

	if oauthTok, _ := readStringMapPath(settingsObj, []string{"env", "CLAUDE_CODE_OAUTH_TOKEN"}); oauthTok != "" {
		warnings = append(warnings, i18n.T(
			"检测到 settings.json 中仍保留 env.CLAUDE_CODE_OAUTH_TOKEN，与本次写入的 API Key 共存可能导致鉴权冲突；为防丢失已为您保留，如需纯 API Key 模式请手动移除该字段。",
			"Detected existing env.CLAUDE_CODE_OAUTH_TOKEN in settings.json; coexisting with API Key auth may cause conflicts. It was preserved so you don't lose your token—remove it manually if you want API Key auth only.",
		))
	}

	config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_MODEL"})
	config.DeleteMapPath(settingsObj, []string{"env", "CLAUDE_CODE_SUBAGENT_MODEL"})
	config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_SMALL_FAST_MODEL"})
	clearedCloudSwitches, clearedTopKeys := deleteClaudeFloorConflicts(settingsObj)
	if len(clearedCloudSwitches) > 0 {
		warnings = append(warnings, i18n.Tf(
			"已自动清理 settings.json 中冲突的云后端路由开关（%s），避免劫持自定义 API 地址。",
			"Removed conflicting cloud routing switch(es) (%s) from settings.json to prevent hijacking the custom API endpoint.",
			strings.Join(clearedCloudSwitches, ", "),
		))
	}
	if len(clearedTopKeys) > 0 {
		warnings = append(warnings, i18n.Tf(
			"已自动清理 settings.json 中冲突的顶层凭据/地址字段（%s），避免覆盖本次保存的配置。",
			"Removed conflicting top-level credential/endpoint field(s) (%s) from settings.json to prevent overriding the saved configuration.",
			strings.Join(clearedTopKeys, ", "),
		))
	}
	if opts.Model != "" {
		if err := config.SetMapPath(settingsObj, []string{"model"}, opts.Model); err != nil {
			return nil, err
		}
	} else {
		config.DeleteMapPath(settingsObj, []string{"model"})
	}

	autoFallbackSlots := isNonClaudePrimaryModel(opts.Model)
	for _, slot := range []struct {
		envKey string
		val    string
	}{
		{"ANTHROPIC_DEFAULT_OPUS_MODEL", opts.OpusModel},
		{"ANTHROPIC_DEFAULT_SONNET_MODEL", opts.SonnetModel},
		{"ANTHROPIC_DEFAULT_HAIKU_MODEL", opts.HaikuModel},
	} {
		val := slot.val
		if val == "" && autoFallbackSlots {
			val = opts.Model
		}
		if val != "" {
			if err := config.SetMapPath(settingsObj, []string{"env", slot.envKey}, val); err != nil {
				return nil, err
			}
		} else {
			config.DeleteMapPath(settingsObj, []string{"env", slot.envKey})
		}
	}
	rules := DefaultRules()
	pOpts := config.PresetSyncOptions{
		TargetOS: opts.TargetOS, Locale: opts.Locale, WorkspaceDir: opts.WorkspaceDir,
		Prefs: opts.PresetPrefs, Values: opts.PresetValues, Explicit: opts.PresetExplicit, Managed: opts.ManagedPresets,
	}
	sRes, err := config.SyncPresetsInMap(settingsObj, rules, settingsFileName, pOpts)
	if err != nil {
		return nil, err
	}
	newSettings, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		return nil, err
	}

	stateRepaired := false
	stateObj, err := config.ParseJSONObject(origState, stateFileName)
	if err != nil {
		if !stateExisted {
			return nil, err
		}
		warn, bErr := config.BackupCorruptFile(statePath, origState, stateFileName)
		if bErr != nil {
			return nil, bErr
		}
		warnings = append(warnings, warn)
		stateObj = map[string]any{}
		stateRepaired = true
	}
	pOpts.Managed = sRes.Managed
	stRes, err := config.SyncPresetsInMap(stateObj, rules, stateFileName, pOpts)
	if err != nil {
		return nil, err
	}
	stateModified := stRes.Modified || stateRepaired
	if effectiveAuthMode != config.AuthModeBearer {
		if approveCustomAPIKeyTail20(stateObj, opts.APIKey) {
			stateModified = true
		}
	}

	var newState []byte
	if stateModified {
		newState, err = config.MarshalJSONObject(stateObj)
		if err != nil {
			return nil, err
		}
	}

	res, err := config.CommitFiles([]config.StagedWrite{
		{
			TargetPath:  settingsPath,
			OrigData:    origSettings,
			OrigExisted: settingsExisted,
			NewData:     newSettings,
		},
		{
			TargetPath:  statePath,
			OrigData:    origState,
			OrigExisted: stateExisted,
			NewData:     newState,
			SkipWrite:   !stateModified,
		},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = append(sRes.Applied, stRes.Applied...)
	res.ManagedPresets = stRes.Managed
	res.Warnings = append(res.Warnings, warnings...)
	return res, nil
}

// approveCustomAPIKeyTail20 records the last 20 characters of apiKey in
// stateObj["customApiKeyResponses"]["approved"] (matching Claude Code's slice(-20) key fingerprint)
// so first launch never interrupts the user with an English custom-key confirmation screen.
func approveCustomAPIKeyTail20(stateObj map[string]any, apiKey string) bool {
	fp := apiKeyTail20(apiKey)
	if fp == "" || stateObj == nil {
		return false
	}
	rawContainer, hadTop := stateObj[customAPIKeyResponsesKey]
	container, ok := rawContainer.(map[string]any)
	createdTopKey := false
	if !hadTop || !ok || container == nil {
		container = map[string]any{}
		stateObj[customAPIKeyResponsesKey] = container
		createdTopKey = !hadTop
	}

	readStringList := func(key string) []string {
		var out []string
		if rawList, exists := container[key]; exists {
			switch list := rawList.(type) {
			case []string:
				for _, s := range list {
					if strings.TrimSpace(s) != "" {
						out = append(out, s)
					}
				}
			case []any:
				for _, item := range list {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, s)
					}
				}
			}
		}
		return out
	}

	removedRejected := false
	if _, hasRejected := container["rejected"]; hasRejected {
		rejected := readStringList("rejected")
		filtered := make([]string, 0, len(rejected))
		for _, item := range rejected {
			if item == fp {
				removedRejected = true
				continue
			}
			filtered = append(filtered, item)
		}
		if removedRejected {
			container["rejected"] = filtered
		}
	}

	approved := readStringList("approved")
	addedApproved := false
	if !slices.Contains(approved, fp) {
		approved = append(approved, fp)
		container["approved"] = approved
		addedApproved = true
	}
	return createdTopKey || addedApproved || removedRejected
}

func apiKeyTail20(key string) string {
	s := strings.TrimSpace(key)
	if len(s) > 20 {
		return s[len(s)-20:]
	}
	return s
}

const defaultAnthropicBaseURL = "https://api.anthropic.com"

var claudeCloudRoutingEnvKeys = []string{
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY",
	"CLAUDE_CODE_USE_GATEWAY",
	"CLAUDE_CODE_USE_MANTLE",
	"CLAUDE_CODE_USE_ANTHROPIC_AWS",
	"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
}

var claudeTopConflictKeys = []string{
	"apiKeyHelper",
	"apiBaseUrl",
}

func isClaudeSkipAuthEnvKey(k string) bool {
	return strings.HasPrefix(k, "CLAUDE_CODE_SKIP_") && strings.HasSuffix(k, "_AUTH")
}

func isActiveClaudeSwitchValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		return s != "" && s != "0" && s != "false"
	case float64:
		return val != 0
	case int:
		return val != 0
	case int64:
		return val != 0
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return i != 0
		}
		if f, err := val.Float64(); err == nil {
			return f != 0
		}
		return strings.TrimSpace(val.String()) != ""
	default:
		return true
	}
}

func collectClaudeFloorConflicts(obj map[string]any) []string {
	if obj == nil {
		return nil
	}
	var conflicts []string
	for _, k := range claudeTopConflictKeys {
		if s, _ := readStringMapPath(obj, []string{k}); s != "" {
			conflicts = append(conflicts, k)
		}
	}
	if envMap, ok := obj["env"].(map[string]any); ok {
		for _, k := range claudeCloudRoutingEnvKeys {
			if v, exists := envMap[k]; exists && isActiveClaudeSwitchValue(v) {
				conflicts = append(conflicts, k)
			}
		}
		var skipKeys []string
		for k, v := range envMap {
			if isClaudeSkipAuthEnvKey(k) && isActiveClaudeSwitchValue(v) {
				skipKeys = append(skipKeys, k)
			}
		}
		sort.Strings(skipKeys)
		conflicts = append(conflicts, skipKeys...)
	}
	return conflicts
}

func deleteClaudeFloorConflicts(obj map[string]any) (clearedEnv, clearedTop []string) {
	if obj == nil {
		return nil, nil
	}
	for _, k := range claudeCloudRoutingEnvKeys {
		if config.DeleteMapPath(obj, []string{"env", k}) {
			clearedEnv = append(clearedEnv, k)
		}
	}
	if envMap, ok := obj["env"].(map[string]any); ok {
		var skipKeys []string
		for k := range envMap {
			if isClaudeSkipAuthEnvKey(k) {
				skipKeys = append(skipKeys, k)
			}
		}
		sort.Strings(skipKeys)
		for _, k := range skipKeys {
			if config.DeleteMapPath(obj, []string{"env", k}) {
				clearedEnv = append(clearedEnv, k)
			}
		}
	}
	for _, k := range claudeTopConflictKeys {
		if config.DeleteMapPath(obj, []string{k}) {
			clearedTop = append(clearedTop, k)
		}
	}
	return clearedEnv, clearedTop
}

type claudeReadOnlyState struct {
	settingsPath           string
	settingsExists         bool
	settingsHasBaseURL     bool
	settingsHasAPIKey      bool
	baseURL                string
	apiKey                 string
	keyFromEnv             bool
	model                  string
	opusModel              string
	sonnetModel            string
	haikuModel             string
	authMode               config.AuthMode
	gitBashPath            string
	envOAuth               bool
	fileOAuth              bool
	envConflictVars        []string
	settingsFloorConflicts []string
}

func (w *ClaudeWriter) resolveReadOnlyState() (claudeReadOnlyState, error) {
	home, err := w.homeDir()
	if err != nil {
		return claudeReadOnlyState{}, err
	}
	st := claudeReadOnlyState{
		settingsPath: filepath.Join(home, settingsFileName),
		authMode:     config.AuthModeXAPIKey,
	}

	// 1. Read settings.json (primary source).
	if raw, exists, err := config.ReadOptional(st.settingsPath); err != nil {
		return st, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), settingsFileName, err)
	} else if exists {
		st.settingsExists = true
		obj, err := config.ParseJSONObject(raw, settingsFileName)
		if err != nil {
			return st, err
		}
		if st.baseURL, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_BASE_URL"}); err != nil {
			return st, err
		}
		if st.apiKey, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_API_KEY"}); err != nil {
			return st, err
		}
		if st.apiKey == "" {
			if tok, err := readStringMapPath(obj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}); err != nil {
				return st, err
			} else if tok != "" {
				st.apiKey = tok
				st.authMode = config.AuthModeBearer
			}
		}
		if tok, _ := readStringMapPath(obj, []string{"env", "CLAUDE_CODE_OAUTH_TOKEN"}); tok != "" {
			st.envOAuth = true
		}
		if st.model, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_MODEL"}); err != nil {
			return st, err
		}
		if st.model == "" {
			if st.model, err = readStringMapPath(obj, []string{"model"}); err != nil {
				return st, err
			}
		}
		if st.opusModel, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_DEFAULT_OPUS_MODEL"}); err != nil {
			return st, err
		}
		if st.sonnetModel, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_DEFAULT_SONNET_MODEL"}); err != nil {
			return st, err
		}
		if st.haikuModel, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_DEFAULT_HAIKU_MODEL"}); err != nil {
			return st, err
		}
		st.gitBashPath, _ = readStringMapPath(obj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
		st.settingsFloorConflicts = collectClaudeFloorConflicts(obj)
	}

	st.settingsHasBaseURL = st.baseURL != ""
	st.settingsHasAPIKey = st.apiKey != ""

	// 2. Read .credentials.json and .claude.json (OAuth + optional primaryApiKey fallback).
	readJSON := func(path, name string) (map[string]any, error) {
		raw, ok, err := config.ReadOptional(path)
		if err != nil || !ok {
			return nil, err
		}
		return config.ParseJSONObject(raw, name)
	}
	if obj, err := readJSON(filepath.Join(home, credentialsFileName), credentialsFileName); err != nil {
		return st, err
	} else if oauth, ok := obj["claudeAiOauth"].(map[string]any); ok {
		acc, _ := oauth["accessToken"].(string)
		ref, _ := oauth["refreshToken"].(string)
		st.fileOAuth = strings.TrimSpace(acc) != "" || strings.TrimSpace(ref) != ""
	}
	var statePrimaryKey string
	if obj, err := readJSON(w.stateFilePath(), stateFileName); err != nil {
		return st, err
	} else if obj != nil {
		if !st.fileOAuth {
			if acct, ok := obj["oauthAccount"].(map[string]any); ok && hasActiveOAuthAccount(acct) {
				st.fileOAuth = true
			}
		}
		if pk, ok := obj["primaryApiKey"].(string); ok && strings.TrimSpace(pk) != "" {
			statePrimaryKey = strings.TrimSpace(pk)
		}
	}
	if !st.fileOAuth && checkPlatformKeychain(home, w.lookupEnv) {
		st.fileOAuth = true
	}

	// 3. Unconditionally inspect effective process / Windows registry env vars so residual
	// ANTHROPIC_* overrides never hide behind local OAuth as a false green light.
	// Keep the !st.fileOAuth guard on .claude.json primaryApiKey because PrepareOfficialLogin
	// intentionally only clears settings.json and does not mutate .claude.json.
	envBaseURL := w.lookupEnv("ANTHROPIC_BASE_URL")
	envAPIKey := w.lookupEnv("ANTHROPIC_API_KEY")
	envAuthToken := w.lookupEnv("ANTHROPIC_AUTH_TOKEN")
	if envAPIKey != "" {
		st.envConflictVars = append(st.envConflictVars, "ANTHROPIC_API_KEY")
	}
	if envAuthToken != "" {
		st.envConflictVars = append(st.envConflictVars, "ANTHROPIC_AUTH_TOKEN")
	}
	if envBaseURL != "" {
		st.envConflictVars = append(st.envConflictVars, "ANTHROPIC_BASE_URL")
	}
	if st.baseURL == "" {
		st.baseURL = envBaseURL
	}
	if st.model == "" {
		st.model = w.lookupEnv("ANTHROPIC_MODEL")
	}
	if st.apiKey == "" {
		allowEnvKey := !st.settingsHasBaseURL || config.SameOrigin(st.baseURL, defaultAnthropicBaseURL)
		allowPrimaryKey := !st.fileOAuth && statePrimaryKey != "" && (st.baseURL == "" || config.SameOrigin(st.baseURL, defaultAnthropicBaseURL))
		switch {
		case allowEnvKey && envAPIKey != "":
			st.apiKey = envAPIKey
			st.authMode = config.AuthModeXAPIKey
			st.keyFromEnv = true
		case allowEnvKey && envAuthToken != "":
			st.apiKey = envAuthToken
			st.authMode = config.AuthModeBearer
			st.keyFromEnv = true
		case allowPrimaryKey:
			st.apiKey = statePrimaryKey
			st.authMode = config.AuthModeXAPIKey
		}
	}
	if !st.envOAuth && w.lookupEnv("CLAUDE_CODE_OAUTH_TOKEN") != "" {
		st.envOAuth = true
	}

	return st, nil
}

// ReadLiveProfile permissively reads active Claude Code BaseURL + APIKey/AuthToken
// (and optional Model) from settings.json, effective env vars, or .claude.json.
// Returns (nil, nil) if no API key is present.
func (w *ClaudeWriter) ReadLiveProfile() (*config.CurrentConfig, error) {
	st, err := w.resolveReadOnlyState()
	if err != nil {
		return nil, err
	}
	if st.apiKey == "" {
		return nil, nil
	}
	baseURL := st.baseURL
	if baseURL == "" {
		baseURL = defaultAnthropicBaseURL
	}
	return &config.CurrentConfig{
		BaseURL:     baseURL,
		APIKey:      st.apiKey,
		Model:       st.model,
		OpusModel:   st.opusModel,
		SonnetModel: st.sonnetModel,
		HaikuModel:  st.haikuModel,
		AuthMode:    st.authMode,
		GitBashPath: st.gitBashPath,
		FromEnv:     st.keyFromEnv,
	}, nil
}

// ReadCurrent reads active Claude Code connection settings and AuthMode (allowing an empty
// Model so callers such as in-memory connectivity tests can auto-select or fall back).
func (w *ClaudeWriter) ReadCurrent() (*config.CurrentConfig, error) {
	cfg, err := w.ReadLiveProfile()
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		return cfg, nil
	}
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(home, settingsFileName)
	if _, statErr := os.Stat(settingsPath); os.IsNotExist(statErr) {
		return nil, &ui.UserError{
			Title: i18n.T("未找到 Claude Code 配置文件", "Claude Code configuration file not found"),
			Cause: i18n.Tf("文件 %s 不存在。", "File %s does not exist.", settingsPath),
			Fix:   []string{i18n.T("请先运行 agent-onboard --agent claude 或 agent-onboard configure --agent claude 完成配置。", "Run `agent-onboard --agent claude` or `agent-onboard configure --agent claude` first.")},
		}
	}
	return nil, &ui.UserError{
		Title: i18n.T("Claude Code 配置不完整，无法执行验活", "Claude Code configuration is incomplete"),
		Cause: i18n.T(
			"未能从 settings.json、.claude.json 或环境变量中同时读取到接口地址（ANTHROPIC_BASE_URL）和凭证（ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN）。",
			"Could not read both ANTHROPIC_BASE_URL and credentials (ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN) from settings.json, .claude.json, or environment variables.",
		),
		Fix: []string{i18n.T("请重新运行 agent-onboard configure --agent claude 补齐配置。", "Run `agent-onboard configure --agent claude` to complete the configuration.")},
	}
}

// InspectAuth returns a read-only, secret-free snapshot of Claude Code's effective auth state.
func (w *ClaudeWriter) InspectAuth() (config.AuthStatus, error) {
	ro, err := w.resolveReadOnlyState()
	if err != nil {
		return config.AuthStatus{}, err
	}
	hasAPIKey := ro.apiKey != ""
	oauthPresent := ro.envOAuth || ro.fileOAuth
	settingsCompleteAPIKey := ro.settingsHasAPIKey && ro.settingsHasBaseURL
	hasEnvConflict := len(ro.envConflictVars) > 0
	st := config.AuthStatus{
		State:         config.CredUnconfigured,
		BaseURL:       ro.baseURL,
		Model:         ro.model,
		OpusModel:     ro.opusModel,
		SonnetModel:   ro.sonnetModel,
		HaikuModel:    ro.haikuModel,
		AuthMode:      ro.authMode,
		KeyConfigured: hasAPIKey,
		OAuthPresent:  oauthPresent,
	}
	switch {
	case ro.envOAuth && hasAPIKey:
		st.State = config.CredConflict
		st.ConflictReason = i18n.T("settings.json 中同时存在 CLAUDE_CODE_OAUTH_TOKEN 与 API Key 配置，可能导致鉴权冲突。", "settings.json contains both CLAUDE_CODE_OAUTH_TOKEN and an API Key, which may cause auth conflicts.")
	case len(ro.settingsFloorConflicts) > 0 && (oauthPresent || hasAPIKey):
		st.State = config.CredConflict
		st.ConflictReason = i18n.Tf(
			"检测到 settings.json 中存在冲突的路由/凭据配置（%s），可能劫持请求或与当前认证方式冲突；重新保存 API Key 或切换到官方账号可自动清理。",
			"Detected conflicting routing/credential setting(s) (%s) in settings.json that may hijack requests or conflict with your active auth mode; re-saving API Key or switching to Official Account cleans them automatically.",
			strings.Join(ro.settingsFloorConflicts, ", "),
		)
	case settingsCompleteAPIKey:
		st.State = config.CredAPIKey
	case oauthPresent && hasEnvConflict:
		st.State = config.CredConflict
		envList := strings.Join(ro.envConflictVars, ", ")
		if ro.settingsHasAPIKey || ro.settingsHasBaseURL {
			st.ConflictReason = i18n.Tf(
				"同时存在官方 OAuth 登录、settings.json 残留配置以及冲突环境变量（%s）；切换官方账号可清理 settings.json，但仍需手动清理上述系统/用户环境变量并重启终端。",
				"Official OAuth coexists with residual settings.json entries and conflicting environment variable(s) (%s); switching cleans settings.json, but you still need to remove those OS/user env vars manually and reopen your terminal.",
				envList,
			)
		} else {
			st.ConflictReason = i18n.Tf(
				"检测到环境变量（%s）与本地官方 OAuth 会话冲突，可能导致 Claude Code 走旧 API Key 或报 401；请先清理系统/用户环境变量并重启终端。",
				"Environment variable(s) (%s) conflict with your local official OAuth session and may cause Claude Code to use a stale API key or return 401; remove them from your OS/user environment and reopen your terminal.",
				envList,
			)
		}
	case oauthPresent && (hasAPIKey || ro.baseURL != ""):
		st.State = config.CredConflict
		st.ConflictReason = i18n.T("同时存在官方 OAuth 登录与不完整的自定义 API Key / Base URL 配置，可能导致官方登录报 401 或鉴权冲突。", "Official OAuth login coexists with incomplete custom API Key / Base URL settings, which may cause 401 or auth conflicts.")
	case oauthPresent:
		st.State = config.CredOfficialOAuth
	case hasAPIKey:
		st.State = config.CredAPIKey
	}
	return st, nil
}

func hasActiveOAuthAccount(acct map[string]any) bool {
	if len(acct) == 0 {
		return false
	}
	for _, k := range []string{"accountUuid", "emailAddress", "organizationUuid", "organizationName", "displayName"} {
		if s, ok := acct[k].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// OfficialLoginPaths restricts PreLoginSnapshot to settings.json only so ~/.claude.json
// runtime state (oauthAccount, mcpServers, projects) is never whole-file overwritten on rollback.
func (w *ClaudeWriter) OfficialLoginPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, settingsFileName)}
}

// PrepareOfficialLogin clears conflicting third-party API key / Base URL / model settings
// while preserving platform baselines, proxy settings, OAuth tokens, and user keys.
func (w *ClaudeWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	out := &config.WriteResult{}
	appendEnvConflictWarning := func() {
		if ro, roErr := w.resolveReadOnlyState(); roErr == nil && len(ro.envConflictVars) > 0 {
			out.Warnings = append(out.Warnings, i18n.Tf(
				"检测到系统/进程环境变量中仍存在冲突变量（%s），请手动清理并重启终端以确保官方 OAuth 生效。",
				"Conflicting OS/process environment variable(s) (%s) are still set; remove them manually and reopen your terminal for official OAuth to take effect.",
				strings.Join(ro.envConflictVars, ", "),
			))
		}
	}
	settingsPath := filepath.Join(home, settingsFileName)
	orig, existed, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, err
	}
	if !existed {
		appendEnvConflictWarning()
		return out, nil
	}
	obj, err := config.ParseJSONObject(orig, settingsFileName)
	if err != nil {
		return nil, err
	}
	changed := false
	for _, k := range []string{
		"ANTHROPIC_BASE_URL",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"ANTHROPIC_CUSTOM_HEADERS",
		"ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"ANTHROPIC_DEFAULT_FABLE_MODEL",
		"ANTHROPIC_SMALL_FAST_MODEL",
		"CLAUDE_CODE_SUBAGENT_MODEL",
	} {
		changed = config.DeleteMapPath(obj, []string{"env", k}) || changed
	}
	clearedEnv, clearedTop := deleteClaudeFloorConflicts(obj)
	if len(clearedEnv) > 0 || len(clearedTop) > 0 {
		changed = true
	}
	if changed {
		config.DeleteMapPath(obj, []string{"model"})
	} else {
		topModel, err := readStringMapPath(obj, []string{"model"})
		if err != nil {
			return nil, err
		}
		if topModel != "" && isNonClaudePrimaryModel(topModel) {
			changed = config.DeleteMapPath(obj, []string{"model"})
		}
		if !changed {
			appendEnvConflictWarning()
			return out, nil
		}
	}
	newData, err := config.MarshalJSONObject(obj)
	if err != nil {
		return nil, err
	}
	res, err := config.CommitFiles([]config.StagedWrite{{
		TargetPath: settingsPath, OrigData: orig, OrigExisted: true, NewData: newData,
	}})
	if err != nil {
		return nil, err
	}
	out = res
	out.Warnings = append(out.Warnings, i18n.T("已清理 settings.json 中冲突的自定义 API Key / Base URL 配置，以便进行官方账号登录。", "Cleared conflicting custom API Key / Base URL settings from settings.json for official login."))
	appendEnvConflictWarning()
	return out, nil
}

func isNonClaudePrimaryModel(m string) bool {
	s := strings.ToLower(strings.TrimSpace(m))
	if s == "" {
		return false
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "[1m]"))
	if s == "" {
		return false
	}
	switch s {
	case "default", "best", "opus", "sonnet", "haiku", "fable", "opusplan", "inherit":
		return false
	}
	if strings.Contains(s, "claude") || strings.Contains(s, "anthropic") {
		return false
	}
	return true
}

func readStringMapPath(obj map[string]any, path []string) (string, error) {
	val, exists, err := config.GetMapPath(obj, path)
	if err != nil || !exists || val == nil {
		return "", err
	}
	s, ok := val.(string)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(s), nil
}
