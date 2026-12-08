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

const (
	// AgentID is the canonical identifier for the Claude Code adapter and writer.
	AgentID = "claude"

	settingsFileName = "settings.json"
	stateFileName    = ".claude.json"

	pathEnvBaseURL   = "env.ANTHROPIC_BASE_URL"
	pathEnvAPIKey    = "env.ANTHROPIC_API_KEY"
	pathEnvAuthToken = "env.ANTHROPIC_AUTH_TOKEN"
	pathEnvModel     = "env.ANTHROPIC_MODEL"
	pathTopModel     = "model"

	// DefaultKeyOnboarding is the Tier 1 Set-if-Absent key applied to .claude.json.
	DefaultKeyOnboarding = "hasCompletedOnboarding"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"

	authTokenConflictWarning = "检测到 settings.json 的 env 中已存在 ANTHROPIC_AUTH_TOKEN，可能与本次写入的 ANTHROPIC_API_KEY 产生双凭证冲突；如连接异常请移除旧的 ANTHROPIC_AUTH_TOKEN"
)

// ClaudeDefaultRules declaratively specifies Claude Code's out-of-box Set-if-Absent defaults.
var ClaudeDefaultRules = []config.DefaultRule{
	{
		Key:        DefaultKeyOnboarding,
		FileKey:    stateFileName,
		Path:       []string{DefaultKeyOnboarding},
		Value:      true,
		Tier:       1,
		TargetOS:   "",
		ApplyLabel: onboardingPreviewApplyLabel,
		KeptLabel:  onboardingPreviewKeptLabel,
		WrapUpNote: "已为你跳过首次英文登录引导，打开后可直接开始中文对话",
	},
}

// userHomeDirFn is a package-level seam defaulting to os.UserHomeDir so unit tests
// can verify default ~/.claude + ~/.claude.json resolution without touching the host.
var userHomeDirFn = os.UserHomeDir

// Compile-time interface checks.
var (
	_ config.Writer            = (*ClaudeWriter)(nil)
	_ config.DefaultsPreviewer = (*ClaudeWriter)(nil)
	_ config.BackupLocator     = (*ClaudeWriter)(nil)
	_ config.RestorePlanner    = (*ClaudeWriter)(nil)
)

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
//
// When CLAUDE_CONFIG_DIR is unset AND configDir matches the default ~/.claude
// directory, Claude Code stores its state at the sibling ~/.claude.json.
// When CLAUDE_CONFIG_DIR is set (or configDir is a custom/isolated directory
// such as t.TempDir()), state is kept inside <configDir>/.claude.json so tests
// and isolated overrides never touch the host's ~/.claude.json.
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
// with manifest v2 surgical rollback, private ACLs, and cross-file atomicity.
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

func (w *ClaudeWriter) settingsPath() string {
	home, err := w.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, settingsFileName)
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

// PreviewDefaults reports whether Tier 1 hasCompletedOnboarding will be applied
// to .claude.json or kept as-is, sharing the exact same declarative DefaultRule table as Write.
func (w *ClaudeWriter) PreviewDefaults(targetOS string) ([]config.DefaultPreview, error) {
	if _, err := w.homeDir(); err != nil {
		return nil, err
	}
	statePath := w.stateFilePath()
	var cachedObj map[string]any
	loaded := false

	return config.PreviewDefaultRules(ClaudeDefaultRules, targetOS, func(rule config.DefaultRule) (bool, error) {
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
		_, alreadySet, err := config.GetJSONPath(cachedObj, rule.DotPath())
		return alreadySet, err
	})
}

// Write backs up original files on first touch, atomically writes settings.json
// (with normalized Anthropic BaseURL, API key, and model) and .claude.json
// (Tier 1 Set-if-Absent hasCompletedOnboarding=true only), and updates scoped manifest v2.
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

	backupDir := filepath.Join(home, config.BackupDirName)
	existingManifest, err := config.ReadExistingManifest(backupDir, "Claude Code")
	if err != nil {
		return nil, err
	}

	prevSettingsRec := resolvePrevClaudeSettingsRecord(backupDir, existingManifest)
	prevStateRec := resolvePrevClaudeStateRecord(backupDir, existingManifest)

	// Pre-check existing settings.json for residual conflicting env.ANTHROPIC_AUTH_TOKEN (CFG-P1-6).
	hasConflictingAuthToken := false
	if settingsExisted {
		if origObj, parseErr := config.ParseJSONObject(origSettings, settingsFileName); parseErr == nil {
			if rawTok, found, getErr := config.GetJSONPath(origObj, pathEnvAuthToken); getErr == nil && found && rawTok != nil {
				if s, ok := rawTok.(string); !ok || strings.TrimSpace(s) != "" {
					hasConflictingAuthToken = true
				}
			}
		}
	}

	settingsOps := []config.JSONPatchOp{
		{Path: pathEnvBaseURL, Policy: config.PolicyOverwrite, Value: normalizedBase},
		{Path: pathEnvAPIKey, Policy: config.PolicyOverwrite, Value: opts.APIKey},
		{Path: pathEnvModel, Policy: config.PolicyOverwrite, Value: opts.Model},
	}
	resSettings, err := config.ApplyJSONPatch(origSettings, settingsFileName, settingsOps, prevSettingsRec)
	if err != nil {
		return nil, err
	}

	stateOps := config.BuildDefaultJSONOps(ClaudeDefaultRules, stateFileName, opts.TargetOS)
	resState, err := config.ApplyJSONPatch(origState, stateFileName, stateOps, prevStateRec)
	if err != nil {
		return nil, err
	}

	writeStateFile := len(resState.AppliedPaths) > 0
	keepStateManaged := len(resState.ManagedEntries) > 0

	txRes, err := config.CommitMultiFileTx(config.MultiFileTxRequest{
		ConfigHome:       home,
		BackupDir:        backupDir,
		ExistingManifest: existingManifest,
		Files: []config.StagedFileWrite{
			{
				BackupKey:      settingsFileName,
				TargetPath:     settingsPath,
				Scope:          config.ScopeConfigHome,
				Private:        true,
				OrigData:       origSettings,
				OrigExisted:    settingsExisted,
				NewData:        resSettings.Data,
				ManagedEntries: resSettings.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      stateFileName,
				TargetPath:     statePath,
				Scope:          w.stateScope(home, statePath),
				Private:        true,
				OrigData:       origState,
				OrigExisted:    stateExisted,
				NewData:        resState.Data,
				ManagedEntries: resState.ManagedEntries,
				SkipWrite:      !writeStateFile,
				KeepInManifest: keepStateManaged,
			},
		},
	})
	if err != nil {
		return nil, err
	}

	if hasConflictingAuthToken {
		txRes.Warnings = config.AppendUniqueWarning(txRes.Warnings, authTokenConflictWarning)
	}
	txRes.AppliedDefaults = resState.AppliedDefaults
	return txRes, nil
}

// PlanRestore executes Phase 1 (read-only validation & restore planning) for all managed
// Claude Code files without mutating disk, returning an executable Phase 2 commit closure.
func (w *ClaudeWriter) PlanRestore(opts config.RestoreOptions) (func() error, error) {
	home, err := w.homeDir()
	if err != nil {
		return nil, err
	}
	var userHome string
	if uh, uhErr := userHomeDirFn(); uhErr == nil && strings.TrimSpace(uh) != "" {
		userHome = filepath.Clean(strings.TrimSpace(uh))
	}
	var overrides map[string]string
	if sp := strings.TrimSpace(w.StatePath); sp != "" {
		overrides = map[string]string{stateFileName: filepath.Clean(sp)}
	}
	return config.PlanMultiFileRestore(config.MultiFileRestoreRequest{
		ClientDisplayName:     "Claude Code",
		ConfigHome:            home,
		UserHome:              userHome,
		BackupDir:             filepath.Join(home, config.BackupDirName),
		Force:                 opts.Force,
		FormatForKey:          func(_ string) config.FileFormat { return config.FormatJSON },
		DefaultPrivate:        func(_ string) bool { return true },
		ExplicitPathOverrides: overrides,
	})
}

// Restore surgically reverts managed Claude Code fields (or restores full original snapshots
// when unchanged or Force==true) using two-phase validation before any disk mutation.
func (w *ClaudeWriter) Restore(opts config.RestoreOptions) error {
	execFn, err := w.PlanRestore(opts)
	if err != nil {
		return err
	}
	return execFn()
}

// ReadCurrent reads active Claude Code connection settings from settings.json
// (env.ANTHROPIC_BASE_URL, env.ANTHROPIC_API_KEY with fallback to env.ANTHROPIC_AUTH_TOKEN,
// and env.ANTHROPIC_MODEL with fallback to top-level model).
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

	baseURL, err := readStringJSONPath(obj, pathEnvBaseURL)
	if err != nil {
		return nil, err
	}

	apiKey, err := readStringJSONPath(obj, pathEnvAPIKey)
	if err != nil {
		return nil, err
	}
	if apiKey == "" {
		apiKey, err = readStringJSONPath(obj, pathEnvAuthToken)
		if err != nil {
			return nil, err
		}
	}

	model, err := readStringJSONPath(obj, pathEnvModel)
	if err != nil {
		return nil, err
	}
	if model == "" {
		model, err = readStringJSONPath(obj, pathTopModel)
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

func resolvePrevClaudeSettingsRecord(backupDir string, existing *config.BackupManifest) *config.FileBackupRecord {
	if existing != nil {
		if rec, ok := existing.Files[settingsFileName]; ok {
			recCopy := rec
			return &recCopy
		}
	}
	backupPath := filepath.Join(backupDir, settingsFileName)
	if _, err := os.Lstat(backupPath); err != nil {
		return nil
	}
	// Crash-recovery synthesis (RT-NEW-8): recover PreExisted/SectionCreated from pre-crash backup snapshot.
	var origObj map[string]any
	if raw, err := os.ReadFile(backupPath); err == nil {
		origObj, _ = config.ParseJSONObject(raw, settingsFileName+"（备份）")
	}
	if origObj == nil {
		origObj = map[string]any{}
	}
	_, hasEnv, _ := config.GetJSONPath(origObj, "env")
	_, basePre, _ := config.GetJSONPath(origObj, pathEnvBaseURL)
	_, keyPre, _ := config.GetJSONPath(origObj, pathEnvAPIKey)
	_, modelPre, _ := config.GetJSONPath(origObj, pathEnvModel)
	return &config.FileBackupRecord{
		Private:         true,
		OriginalExisted: true,
		ManagedEntries: []config.ManagedEntry{
			{Path: pathEnvBaseURL, Policy: config.PolicyOverwrite, PreExisted: basePre, SectionCreated: !hasEnv},
			{Path: pathEnvAPIKey, Policy: config.PolicyOverwrite, PreExisted: keyPre, SectionCreated: !hasEnv},
			{Path: pathEnvModel, Policy: config.PolicyOverwrite, PreExisted: modelPre, SectionCreated: !hasEnv},
		},
	}
}

func resolvePrevClaudeStateRecord(backupDir string, existing *config.BackupManifest) *config.FileBackupRecord {
	if existing != nil {
		if rec, ok := existing.Files[stateFileName]; ok {
			recCopy := rec
			return &recCopy
		}
	}
	backupPath := filepath.Join(backupDir, stateFileName)
	if _, err := os.Lstat(backupPath); err != nil {
		return nil
	}
	var origObj map[string]any
	if raw, err := os.ReadFile(backupPath); err == nil {
		origObj, _ = config.ParseJSONObject(raw, stateFileName+"（备份）")
	}
	if origObj == nil {
		origObj = map[string]any{}
	}
	_, onboardPre, _ := config.GetJSONPath(origObj, DefaultKeyOnboarding)
	var entries []config.ManagedEntry
	if !onboardPre {
		entries = append(entries, config.ManagedEntry{
			Path:       DefaultKeyOnboarding,
			Policy:     config.PolicySetIfAbsent,
			PreExisted: false,
		})
	}
	return &config.FileBackupRecord{
		Private:         true,
		OriginalExisted: true,
		ManagedEntries:  entries,
	}
}

func readStringJSONPath(obj map[string]any, dotPath string) (string, error) {
	val, exists, err := config.GetJSONPath(obj, dotPath)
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
