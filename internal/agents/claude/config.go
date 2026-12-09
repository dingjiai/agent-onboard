package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir for isolated unit tests.
var userHomeDirFn = os.UserHomeDir

// Compile-time interface check.
var _ config.Writer = (*ClaudeWriter)(nil)

// ClaudeConfigDir resolves the Claude Code config directory, honoring CLAUDE_CONFIG_DIR
// first and defaulting to ~/.claude.
func ClaudeConfigDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
		return filepath.Clean(v), nil
	}
	home, err := userHomeDirFn()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录：%w", err)
	}
	return filepath.Join(home, ".claude"), nil
}

// ResolveClaudeStateFile resolves the .claude.json state file path for configDir.
// When CLAUDE_CONFIG_DIR is unset AND configDir matches the default ~/.claude directory,
// Claude Code stores its state at the sibling ~/.claude.json.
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

// ClaudeWriter manages Claude Code's settings.json and .claude.json files
// using standard encoding/json and immutable first-touch .bak snapshots.
type ClaudeWriter struct {
	Home      string
	StatePath string // Optional override; resolved via ResolveClaudeStateFile(Home) when empty.
}

// NewClaudeWriter constructs a ClaudeWriter targeting home.
func NewClaudeWriter(home string) *ClaudeWriter {
	trimmed := strings.TrimSpace(home)
	if trimmed != "" {
		trimmed = filepath.Clean(trimmed)
	}
	return &ClaudeWriter{Home: trimmed}
}

func (w *ClaudeWriter) homeDir() (string, error) {
	if w == nil || strings.TrimSpace(w.Home) == "" {
		return "", errors.New("Claude Code 配置目录未指定")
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
	return []string{
		filepath.Join(home, settingsFileName),
		w.stateFilePath(),
	}
}

// PreviewDefaults reports whether Tier 1 hasCompletedOnboarding will be applied to .claude.json.
func (w *ClaudeWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	if _, err := w.homeDir(); err != nil {
		return nil, err
	}
	statePath := w.stateFilePath()
	var cachedObj map[string]any
	loaded := false

	return config.PreviewDefaultRules(DefaultRules, targetOS, func(rule config.DefaultRule) (bool, error) {
		if !loaded {
			raw, exists, err := config.ReadOptional(statePath)
			if err != nil {
				return false, fmt.Errorf("读取 %s 失败：%w", stateFileName, err)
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
// and .claude.json (Set-if-Absent hasCompletedOnboarding=true), and updates the backup index.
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
		return nil, fmt.Errorf("读取 %s 失败：%w", settingsFileName, err)
	}

	statePath := w.stateFilePath()
	origState, stateExisted, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", stateFileName, err)
	}

	settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
	if err != nil {
		return nil, err
	}
	hasConflictingAuthToken := false
	if rawTok, found, getErr := config.GetMapPath(settingsObj, []string{"env", "ANTHROPIC_AUTH_TOKEN"}); getErr == nil && found && rawTok != nil {
		if s, ok := rawTok.(string); !ok || strings.TrimSpace(s) != "" {
			hasConflictingAuthToken = true
		}
	}

	if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_BASE_URL"}, normalizedBase); err != nil {
		return nil, err
	}
	if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_API_KEY"}, opts.APIKey); err != nil {
		return nil, err
	}
	if err := config.SetMapPath(settingsObj, []string{"env", "ANTHROPIC_MODEL"}, opts.Model); err != nil {
		return nil, err
	}
	newSettings, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		return nil, err
	}

	stateObj, err := config.ParseJSONObject(origState, stateFileName)
	if err != nil {
		return nil, err
	}
	appliedDefaults, createdKeys, err := config.ApplyDefaultRulesToMap(stateObj, DefaultRules, stateFileName, opts.TargetOS)
	if err != nil {
		return nil, err
	}
	writeStateFile := len(appliedDefaults) > 0
	var newState []byte
	if writeStateFile {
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
			},
			{
				Key:         stateFileName,
				TargetPath:  statePath,
				Scope:       w.stateScope(home, statePath),
				OrigData:    origState,
				OrigExisted: stateExisted,
				NewData:     newState,
				SkipWrite:   !writeStateFile,
				CreatedKeys: createdKeys,
			},
		},
	})
	if err != nil {
		return nil, err
	}

	if hasConflictingAuthToken {
		res.Warnings = config.AppendUniqueWarning(res.Warnings, authTokenConflictWarning)
	}
	res.AppliedDefaults = appliedDefaults
	return res, nil
}

// Restore restores settings.json and .claude.json from their initial .bak snapshots
// (or cleans newly created keys/files).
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

// ReadCurrent reads active Claude Code connection settings from settings.json.
func (w *ClaudeWriter) ReadCurrent() (*config.CurrentConfig, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	settingsPath := filepath.Join(home, settingsFileName)
	raw, exists, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", settingsFileName, err)
	}
	if !exists {
		return nil, &ui.UserError{
			Title: "未找到 Claude Code 配置文件",
			Cause: fmt.Sprintf("文件 %s 不存在。", settingsPath),
			Fix:   []string{"请先运行 agent-onboard --agent claude 或 agent-onboard configure --agent claude 完成配置。"},
		}
	}

	obj, err := config.ParseJSONObject(raw, settingsFileName)
	if err != nil {
		return nil, err
	}

	baseURL, err := readStringMapPath(obj, []string{"env", "ANTHROPIC_BASE_URL"})
	if err != nil {
		return nil, err
	}

	apiKey, err := readStringMapPath(obj, []string{"env", "ANTHROPIC_API_KEY"})
	if err != nil {
		return nil, err
	}
	if apiKey == "" {
		apiKey, err = readStringMapPath(obj, []string{"env", "ANTHROPIC_AUTH_TOKEN"})
		if err != nil {
			return nil, err
		}
	}

	model, err := readStringMapPath(obj, []string{"env", "ANTHROPIC_MODEL"})
	if err != nil {
		return nil, err
	}
	if model == "" {
		model, err = readStringMapPath(obj, []string{"model"})
		if err != nil {
			return nil, err
		}
	}

	cfg := &config.CurrentConfig{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Model:   model,
	}
	if cfg.BaseURL == "" || cfg.Model == "" || cfg.APIKey == "" {
		return nil, &ui.UserError{
			Title: "Claude Code 配置不完整，无法执行验活",
			Cause: "未能从 settings.json 中同时读取到接口地址（ANTHROPIC_BASE_URL）、模型（ANTHROPIC_MODEL / model）和凭证（ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN）。",
			Fix:   []string{"请重新运行 agent-onboard configure --agent claude 补齐配置。"},
		}
	}
	return cfg, nil
}

func readStringMapPath(obj map[string]any, path []string) (string, error) {
	val, exists, err := config.GetMapPath(obj, path)
	if err != nil {
		return "", err
	}
	if !exists || val == nil {
		return "", nil
	}
	s, ok := val.(string)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(s), nil
}
