package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn defaults to os.UserHomeDir and allows isolated unit testing.
var userHomeDirFn = os.UserHomeDir

var (
	_ config.Writer                = (*ClaudeWriter)(nil)
	_ config.BaselineWriter        = (*ClaudeWriter)(nil)
	_ config.AuthInspector         = (*ClaudeWriter)(nil)
	_ config.OfficialLoginPreparer = (*ClaudeWriter)(nil)
	_ config.LiveProfileReader     = (*ClaudeWriter)(nil)
)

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

func (w *ClaudeWriter) BackupDir() string {
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, config.BackupDirName)
}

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

func (w *ClaudeWriter) stateScope(home, statePath string) config.TargetScope {
	stateParent := filepath.Dir(statePath)
	if fsutil.SamePath(stateParent, home) {
		return config.ScopeConfigHome
	}
	if uh, err := userHomeDirFn(); err == nil && strings.TrimSpace(uh) != "" {
		if fsutil.SamePath(stateParent, filepath.Clean(uh)) {
			return config.ScopeUserHome
		}
	}
	return config.ScopeConfigHome
}

func (w *ClaudeWriter) TargetPaths() []string {
	home, err := w.homeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, settingsFileName), w.stateFilePath()}
}

// PreviewDefaults reports whether Tier 1 hasCompletedOnboarding will be applied to .claude.json.
func (w *ClaudeWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	if _, err := w.homeDir(); err != nil {
		return nil, err
	}
	statePath := w.stateFilePath()
	var cachedObj map[string]any
	loaded := false

	return config.PreviewDefaultRules(DefaultRules(), targetOS, func(rule config.DefaultRule) (bool, error) {
		if !loaded {
			raw, exists, err := config.ReadOptional(statePath)
			if err != nil {
				return false, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), stateFileName, err)
			}
			if exists {
				cachedObj, err = config.ParseJSONObject(raw, stateFileName)
				if err != nil {
					return false, err
				}
			} else {
				cachedObj = map[string]any{}
			}
			loaded = true
		}
		_, alreadySet, err := config.GetMapPath(cachedObj, rule.Path)
		return alreadySet, err
	})
}

// Write backs up original files on first touch (.bak), atomically writes settings.json
// (exclusively persisting ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN + both env.ANTHROPIC_MODEL
// and top-level "model" + optional env.CLAUDE_CODE_GIT_BASH_PATH) and .claude.json.
func (w *ClaudeWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	opts, err = config.NormalizeWriteOptions(opts)
	if err != nil {
		return nil, err
	}
	normalizedBase, err := provider.NormalizeAnthropicBaseURL(opts.BaseURL)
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
	if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_BASE_URL"}, normalizedBase); err != nil {
		return nil, err
	}

	var (
		warnings            []string
		settingsCreatedKeys = []string{"env.ANTHROPIC_BASE_URL"}
	)
	if opts.AuthMode == config.AuthModeBearer {
		if prevKey, _ := readStringMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}); prevKey != "" {
			warnings = append(warnings, i18n.T(
				"已自动清理 settings.json 中冲突的旧 ANTHROPIC_API_KEY（原值已保存在备份中），避免与 Bearer 鉴权冲突。",
				"Removed conflicting ANTHROPIC_API_KEY from settings.json (original saved in backup) to avoid conflict with Bearer auth.",
			))
		}
		if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}, opts.APIKey); err != nil {
			return nil, err
		}
		if config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}) {
			settingsCreatedKeys = append(settingsCreatedKeys, "env.ANTHROPIC_API_KEY")
		}
		settingsCreatedKeys = append(settingsCreatedKeys, "env.ANTHROPIC_AUTH_TOKEN")
	} else {
		if prevToken, _ := readStringMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}); prevToken != "" {
			warnings = append(warnings, i18n.T(
				"已自动清理 settings.json 中冲突的旧 ANTHROPIC_AUTH_TOKEN（原值已保存在备份中），避免与 ANTHROPIC_API_KEY 鉴权冲突。",
				"Removed conflicting ANTHROPIC_AUTH_TOKEN from settings.json (original saved in backup) to avoid conflict with ANTHROPIC_API_KEY auth.",
			))
		}
		if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}, opts.APIKey); err != nil {
			return nil, err
		}
		if config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}) {
			settingsCreatedKeys = append(settingsCreatedKeys, "env.ANTHROPIC_AUTH_TOKEN")
		}
		settingsCreatedKeys = append(settingsCreatedKeys, "env.ANTHROPIC_API_KEY")
	}

	if opts.Model != "" {
		if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_MODEL"}, opts.Model); err != nil {
			return nil, err
		}
		if err := config.SetMapPath(settingsObj, []string{"model"}, opts.Model); err != nil {
			return nil, err
		}
		settingsCreatedKeys = append(settingsCreatedKeys, "env.ANTHROPIC_MODEL", "model")
	} else {
		config.DeleteMapPath(settingsObj, []string{"env", "ANTHROPIC_MODEL"})
		config.DeleteMapPath(settingsObj, []string{"model"})
	}
	if opts.GitBashPath != "" {
		if err := config.SetMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"}, opts.GitBashPath); err != nil {
			return nil, err
		}
		settingsCreatedKeys = append(settingsCreatedKeys, "env.CLAUDE_CODE_GIT_BASH_PATH")
	}
	newSettings, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		return nil, err
	}

	stateObj, err := config.ParseJSONObject(origState, stateFileName)
	if err != nil {
		return nil, err
	}
	appliedDefaults, createdKeys, err := config.ApplyDefaultRulesToMap(stateObj, DefaultRules(), stateFileName, opts.TargetOS)
	if err != nil {
		return nil, err
	}
	stateModified := len(appliedDefaults) > 0
	if opts.AuthMode != config.AuthModeBearer {
		addedTopKey, changed := approveCustomAPIKeyTail20(stateObj, opts.APIKey)
		if changed {
			stateModified = true
		}
		if addedTopKey && !slices.Contains(createdKeys, customAPIKeyResponsesKey) {
			createdKeys = append(createdKeys, customAPIKeyResponsesKey)
		}
	}

	var newState []byte
	if stateModified {
		newState, err = config.MarshalJSONObject(stateObj)
		if err != nil {
			return nil, err
		}
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         settingsFileName,
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origSettings,
				OrigExisted: settingsExisted,
				NewData:     newSettings,
				CreatedKeys: settingsCreatedKeys,
			},
			{
				Key:         stateFileName,
				TargetPath:  statePath,
				Scope:       w.stateScope(home, statePath),
				OrigData:    origState,
				OrigExisted: stateExisted,
				NewData:     newState,
				SkipWrite:   !stateModified,
				CreatedKeys: createdKeys,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = appliedDefaults
	res.Warnings = append(res.Warnings, warnings...)
	return res, nil
}

// EnsureBaseline idempotently initializes credential-free Claude Code platform defaults
// using Set-if-Absent semantics (.claude.json hasCompletedOnboarding=true and, on Windows,
// settings.json env.CLAUDE_CODE_GIT_BASH_PATH). When nothing changes, no files or backup
// manifests are created.
func (w *ClaudeWriter) EnsureBaseline(opts config.BaselineOptions) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	targetOS := strings.TrimSpace(opts.TargetOS)
	gitBashPath := strings.TrimSpace(opts.GitBashPath)

	statePath := w.stateFilePath()
	origState, stateExisted, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), stateFileName, err)
	}
	stateObj, err := config.ParseJSONObject(origState, stateFileName)
	if err != nil {
		return nil, err
	}
	appliedDefaults, stateCreatedKeys, err := config.ApplyDefaultRulesToMap(stateObj, DefaultRules(), stateFileName, targetOS)
	if err != nil {
		return nil, err
	}
	stateModified := len(appliedDefaults) > 0
	var newState []byte
	if stateModified {
		newState, err = config.MarshalJSONObject(stateObj)
		if err != nil {
			return nil, err
		}
	}

	settingsPath := filepath.Join(home, settingsFileName)
	var (
		origSettings        []byte
		settingsExisted     bool
		newSettings         []byte
		settingsModified    bool
		settingsCreatedKeys []string
	)
	if strings.EqualFold(targetOS, "windows") && gitBashPath != "" {
		origSettings, settingsExisted, err = config.ReadOptional(settingsPath)
		if err != nil {
			return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), settingsFileName, err)
		}
		settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
		if err != nil {
			return nil, err
		}
		curGitBash, err := readStringMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
		if err != nil {
			return nil, err
		}
		if curGitBash == "" {
			if err := config.SetMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"}, gitBashPath); err != nil {
				return nil, err
			}
			newSettings, err = config.MarshalJSONObject(settingsObj)
			if err != nil {
				return nil, err
			}
			settingsModified = true
			settingsCreatedKeys = []string{"env.CLAUDE_CODE_GIT_BASH_PATH"}
		}
	}

	if !stateModified && !settingsModified {
		return &config.WriteResult{}, nil
	}

	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         settingsFileName,
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origSettings,
				OrigExisted: settingsExisted,
				NewData:     newSettings,
				SkipWrite:   !settingsModified,
				CreatedKeys: settingsCreatedKeys,
			},
			{
				Key:         stateFileName,
				TargetPath:  statePath,
				Scope:       w.stateScope(home, statePath),
				OrigData:    origState,
				OrigExisted: stateExisted,
				NewData:     newState,
				SkipWrite:   !stateModified,
				CreatedKeys: stateCreatedKeys,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	res.AppliedDefaults = appliedDefaults
	return res, nil
}

func existingRegularFile(path string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return false
	}
	info, err := os.Stat(trimmed)
	return err == nil && !info.IsDir()
}

// EnsureGitBashPath idempotently writes env.CLAUDE_CODE_GIT_BASH_PATH into settings.json
// ONLY when the current value is empty or points to a non-existent path on disk.
// A valid existing user-customized path is never overwritten.
func (w *ClaudeWriter) EnsureGitBashPath(bashPath string) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	bashPath = strings.TrimSpace(bashPath)
	if bashPath == "" {
		return &config.WriteResult{}, nil
	}
	settingsPath := filepath.Join(home, settingsFileName)
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("读取 %s 失败：%w", "failed to read %s: %w"), settingsFileName, err)
	}
	settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
	if err != nil {
		return nil, err
	}
	curGitBash, err := readStringMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
	if err != nil {
		return nil, err
	}
	if curGitBash != "" && existingRegularFile(curGitBash) {
		return &config.WriteResult{}, nil
	}
	if err := config.SetMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"}, bashPath); err != nil {
		return nil, err
	}
	newSettings, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		return nil, err
	}
	return config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         settingsFileName,
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origSettings,
				OrigExisted: settingsExisted,
				NewData:     newSettings,
				CreatedKeys: []string{"env.CLAUDE_CODE_GIT_BASH_PATH"},
			},
		},
	})
}

// ClearManagedGitBashPath removes env.CLAUDE_CODE_GIT_BASH_PATH from settings.json
// ONLY when the current value lies strictly inside managedGitDir. User-customized
// or system Git Bash paths outside managedGitDir are left untouched.
func (w *ClaudeWriter) ClearManagedGitBashPath(managedGitDir string) (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	managedGitDir = strings.TrimSpace(managedGitDir)
	if managedGitDir == "" {
		return &config.WriteResult{}, nil
	}
	settingsPath := filepath.Join(home, settingsFileName)
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil || !settingsExisted {
		return &config.WriteResult{}, err
	}
	settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
	if err != nil {
		return nil, err
	}
	curGitBash, err := readStringMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
	if err != nil || curGitBash == "" {
		return &config.WriteResult{}, err
	}
	if !fsutil.IsSameOrDescendant(managedGitDir, curGitBash) {
		return &config.WriteResult{}, nil
	}
	if !config.DeleteMapPath(settingsObj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"}) {
		return &config.WriteResult{}, nil
	}
	newSettings, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		return nil, err
	}
	return config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code",
		BackupDir:         filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{
			{
				Key:         settingsFileName,
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origSettings,
				OrigExisted: true,
				NewData:     newSettings,
				CreatedKeys: []string{"env.CLAUDE_CODE_GIT_BASH_PATH"},
			},
		},
	})
}

// approveCustomAPIKeyTail20 records the last 20 characters of apiKey in
// stateObj["customApiKeyResponses"]["approved"] (matching Claude Code's slice(-20) key fingerprint)
// so first launch never interrupts the user with an English custom-key confirmation screen.
func approveCustomAPIKeyTail20(stateObj map[string]any, apiKey string) (createdTopKey bool, modified bool) {
	fp := apiKeyTail20(apiKey)
	if fp == "" || stateObj == nil {
		return false, false
	}
	rawContainer, hadTop := stateObj[customAPIKeyResponsesKey]
	container, ok := rawContainer.(map[string]any)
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
	return createdTopKey, createdTopKey || addedApproved || removedRejected
}

func apiKeyTail20(key string) string {
	s := strings.TrimSpace(key)
	if len(s) > 20 {
		return s[len(s)-20:]
	}
	return s
}

// Restore restores settings.json and .claude.json from their initial .bak snapshots.
func (w *ClaudeWriter) Restore(opts config.RestoreOptions) error {
	home, err := w.homeDir()
	if err != nil {
		return err
	}
	var userHome string
	if uh, uhErr := userHomeDirFn(); uhErr == nil && strings.TrimSpace(uh) != "" {
		userHome = filepath.Clean(strings.TrimSpace(uh))
	}
	var overrides map[string]string
	if sp := strings.TrimSpace(w.StatePath); sp != "" {
		overrides = map[string]string{stateFileName: filepath.Clean(sp)}
	}
	return config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName:     "Claude Code",
		ConfigHome:            home,
		UserHome:              userHome,
		BackupDir:             filepath.Join(home, config.BackupDirName),
		Force:                 opts.Force,
		ExplicitPathOverrides: overrides,
	})
}

const defaultAnthropicBaseURL = "https://api.anthropic.com"

type claudeReadOnlyState struct {
	settingsPath   string
	settingsExists bool
	baseURL        string
	apiKey         string
	model          string
	authMode       config.AuthMode
	gitBashPath    string
	envOAuth       bool
	fileOAuth      bool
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
		if st.model, err = readStringMapPath(obj, []string{"model"}); err != nil {
			return st, err
		}
		if st.model == "" {
			if st.model, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_MODEL"}); err != nil {
				return st, err
			}
		}
		st.gitBashPath, _ = readStringMapPath(obj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
	}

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

	// 3. Fallback to process / Windows registry env vars and .claude.json primaryApiKey
	// when no clean OAuth session is active (or when settings.json already carries custom routing).
	settingsHasCustom := st.baseURL != "" || st.apiKey != ""
	allowAmbientFallback := !st.fileOAuth || settingsHasCustom
	if allowAmbientFallback {
		if st.baseURL == "" {
			st.baseURL = w.lookupEnv("ANTHROPIC_BASE_URL")
		}
		if st.apiKey == "" {
			if k := w.lookupEnv("ANTHROPIC_API_KEY"); k != "" {
				st.apiKey = k
				st.authMode = config.AuthModeXAPIKey
			} else if tok := w.lookupEnv("ANTHROPIC_AUTH_TOKEN"); tok != "" {
				st.apiKey = tok
				st.authMode = config.AuthModeBearer
			} else if statePrimaryKey != "" {
				st.apiKey = statePrimaryKey
				st.authMode = config.AuthModeXAPIKey
			}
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
		AuthMode:    st.authMode,
		GitBashPath: st.gitBashPath,
	}, nil
}

// ReadCurrent reads active Claude Code connection settings and AuthMode (allowing an empty
// Model so callers such as in-memory connectivity tests can auto-select or fall back).
func (w *ClaudeWriter) ReadCurrent() (*config.CurrentConfig, error) {
	st, err := w.resolveReadOnlyState()
	if err != nil {
		return nil, err
	}
	if !st.settingsExists && st.apiKey == "" {
		return nil, &ui.UserError{
			Title: i18n.T("未找到 Claude Code 配置文件", "Claude Code configuration file not found"),
			Cause: i18n.Tf("文件 %s 不存在。", "File %s does not exist.", st.settingsPath),
			Fix:   []string{i18n.T("请先运行 agent-onboard --agent claude 或 agent-onboard configure --agent claude 完成配置。", "Run `agent-onboard --agent claude` or `agent-onboard configure --agent claude` first.")},
		}
	}
	baseURL := st.baseURL
	if baseURL == "" && st.apiKey != "" {
		baseURL = defaultAnthropicBaseURL
	}
	if baseURL == "" || st.apiKey == "" {
		return nil, &ui.UserError{
			Title: i18n.T("Claude Code 配置不完整，无法执行验活", "Claude Code configuration is incomplete"),
			Cause: i18n.T(
				"未能从 settings.json、.claude.json 或环境变量中同时读取到接口地址（ANTHROPIC_BASE_URL）和凭证（ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN）。",
				"Could not read both ANTHROPIC_BASE_URL and credentials (ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN) from settings.json, .claude.json, or environment variables.",
			),
			Fix: []string{i18n.T("请重新运行 agent-onboard configure --agent claude 补齐配置。", "Run `agent-onboard configure --agent claude` to complete the configuration.")},
		}
	}
	return &config.CurrentConfig{
		BaseURL:     baseURL,
		APIKey:      st.apiKey,
		Model:       st.model,
		AuthMode:    st.authMode,
		GitBashPath: st.gitBashPath,
	}, nil
}

// InspectAuth returns a read-only, secret-free snapshot of Claude Code's effective auth state.
func (w *ClaudeWriter) InspectAuth() (config.AuthStatus, error) {
	ro, err := w.resolveReadOnlyState()
	if err != nil {
		return config.AuthStatus{}, err
	}
	hasAPIKey := ro.apiKey != ""
	oauthPresent := ro.envOAuth || ro.fileOAuth
	st := config.AuthStatus{
		State:         config.CredUnconfigured,
		BaseURL:       ro.baseURL,
		Model:         ro.model,
		KeyConfigured: hasAPIKey,
		OAuthPresent:  oauthPresent,
	}
	switch {
	case ro.envOAuth && hasAPIKey:
		st.State = config.CredConflict
		st.ConflictReason = i18n.T("settings.json 中同时存在 CLAUDE_CODE_OAUTH_TOKEN 与 API Key 配置，可能导致鉴权冲突。", "settings.json contains both CLAUDE_CODE_OAUTH_TOKEN and an API Key, which may cause auth conflicts.")
	case hasAPIKey && ro.baseURL != "":
		st.State = config.CredAPIKey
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

// PrepareOfficialLogin clears conflicting third-party API key / Base URL / model settings
// while preserving platform baselines, proxy settings, OAuth tokens, and user keys.
func (w *ClaudeWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(home, settingsFileName)
	orig, existed, err := config.ReadOptional(settingsPath)
	if err != nil || !existed {
		return &config.WriteResult{}, err
	}
	obj, err := config.ParseJSONObject(orig, settingsFileName)
	if err != nil {
		return nil, err
	}
	var deletedKeys []string
	for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL"} {
		if config.DeleteMapPath(obj, []string{"env", k}) {
			deletedKeys = append(deletedKeys, "env."+k)
		}
	}
	if len(deletedKeys) == 0 {
		return &config.WriteResult{}, nil
	}
	if config.DeleteMapPath(obj, []string{"model"}) {
		deletedKeys = append(deletedKeys, "model")
	}
	newData, err := config.MarshalJSONObject(obj)
	if err != nil {
		return nil, err
	}
	res, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code", BackupDir: filepath.Join(home, config.BackupDirName),
		Files: []config.StagedWrite{{Key: settingsFileName, TargetPath: settingsPath, Scope: config.ScopeConfigHome, OrigData: orig, OrigExisted: true, NewData: newData, CreatedKeys: deletedKeys}},
	})
	if err != nil {
		return nil, err
	}
	res.Warnings = append(res.Warnings, i18n.T("已清理 settings.json 中冲突的自定义 API Key / Base URL 配置，以便进行官方账号登录。", "Cleared conflicting custom API Key / Base URL settings from settings.json for official login."))
	return res, nil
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
