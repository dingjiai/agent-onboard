package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	// AgentID is the canonical identifier for the Claude Code adapter and writer.
	AgentID = "claude"

	settingsFileName = "settings.json"
	stateFileName    = ".claude.json"

	pathEnvBaseURL   = "env.ANTHROPIC_BASE_URL"
	pathEnvAuthToken = "env.ANTHROPIC_AUTH_TOKEN"
	pathEnvAPIKey    = "env.ANTHROPIC_API_KEY"
	pathEnvModel     = "env.ANTHROPIC_MODEL"
	pathTopModel     = "model"

	// DefaultKeyOnboarding is the Tier 1 Set-if-Absent key applied to .claude.json.
	DefaultKeyOnboarding = "hasCompletedOnboarding"

	onboardingPreviewApplyLabel = "跳过首次英文引导（hasCompletedOnboarding=true，避免首次打开弹出英文登录向导；卸载时自动撤回）"
	onboardingPreviewKeptLabel  = "检测到你已配置过首启引导状态，将保持原样不修改"
)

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
			if sameCleanPath(cleanDir, defaultDir) {
				return filepath.Join(filepath.Clean(uh), stateFileName)
			}
		}
	}
	return filepath.Join(cleanDir, stateFileName)
}

func sameCleanPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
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

func (w *ClaudeWriter) ClientID() string { return AgentID }

func (w *ClaudeWriter) BackupDir() string {
	return filepath.Join(w.Home, config.BackupDirName)
}

func (w *ClaudeWriter) settingsPath() string {
	return filepath.Join(w.Home, settingsFileName)
}

func (w *ClaudeWriter) stateFilePath() string {
	if p := strings.TrimSpace(w.StatePath); p != "" {
		return filepath.Clean(p)
	}
	return ResolveClaudeStateFile(w.Home)
}

func (w *ClaudeWriter) TargetPaths() []string {
	return []string{
		w.settingsPath(),
		w.stateFilePath(),
	}
}

// PreviewDefaults reports whether Tier 1 hasCompletedOnboarding will be applied
// to .claude.json or kept as-is, sharing the exact same detection logic as Write.
func (w *ClaudeWriter) PreviewDefaults(_ string) ([]config.DefaultPreview, error) {
	if strings.TrimSpace(w.Home) == "" {
		return nil, errors.New("Claude Code 配置目录未指定")
	}
	statePath := w.stateFilePath()
	raw, exists, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", stateFileName, err)
	}
	alreadySet := false
	if exists {
		obj, err := config.ParseJSONObject(raw, stateFileName)
		if err != nil {
			return nil, err
		}
		_, alreadySet, err = config.GetJSONPath(obj, DefaultKeyOnboarding)
		if err != nil {
			return nil, err
		}
	}
	label := onboardingPreviewApplyLabel
	if alreadySet {
		label = onboardingPreviewKeptLabel
	}
	return []config.DefaultPreview{
		{
			Key:        DefaultKeyOnboarding,
			Label:      label,
			AlreadySet: alreadySet,
			Tier:       1,
		},
	}, nil
}

// Write backs up original files on first touch, atomically writes settings.json
// (with normalized Anthropic BaseURL, auth token/key, and model) and .claude.json
// (Tier 1 Set-if-Absent hasCompletedOnboarding=true only), and updates manifest v2.
func (w *ClaudeWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	if strings.TrimSpace(w.Home) == "" {
		return nil, errors.New("Claude Code 配置目录未指定")
	}
	rawBase := strings.TrimSpace(opts.BaseURL)
	apiKey := strings.TrimSpace(opts.APIKey)
	model := strings.TrimSpace(opts.Model)
	if rawBase == "" || apiKey == "" || model == "" {
		return nil, errors.New("BaseURL、APIKey 和 Model 均不能为空")
	}

	normalizedBase, err := provider.NormalizeAnthropicBaseURL(rawBase)
	if err != nil {
		return nil, err
	}

	authKeyPath, otherAuthKeyPath := resolveAuthEnvPaths(opts.AuthScheme)

	settingsPath := w.settingsPath()
	origSettings, settingsExisted, err := config.ReadOptional(settingsPath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", settingsFileName, err)
	}

	statePath := w.stateFilePath()
	origState, stateExisted, err := config.ReadOptional(statePath)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", stateFileName, err)
	}

	backupDir := w.BackupDir()
	existingManifest, err := config.ReadManifest(backupDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, &ui.UserError{
				Title: "读取 Claude Code 备份清单失败，已停止写入配置",
				Cause: fmt.Sprintf("目录 %s 中的恢复清单无法读取或已损坏：%v", backupDir, err),
				Fix: []string{
					"为避免覆盖你首次修改前的原始配置备份，已安全中止本次写入。",
					"请检查备份目录权限或 manifest.json 内容后重试。",
				},
				Err: err,
			}
		}
		existingManifest = nil
	}

	var prevSettingsRec *config.FileBackupRecord
	var prevStateRec *config.FileBackupRecord
	if existingManifest != nil {
		if rec, ok := existingManifest.Files[settingsFileName]; ok {
			recCopy := rec
			prevSettingsRec = &recCopy
		}
		if rec, ok := existingManifest.Files[stateFileName]; ok {
			recCopy := rec
			prevStateRec = &recCopy
		}
	}

	// Prepare settings.json bytes before patching: if switching auth scheme
	// (Bearer <-> x-api-key), cleanly remove the opposite auth env key so Claude Code
	// never observes conflicting ANTHROPIC_AUTH_TOKEN and ANTHROPIC_API_KEY values.
	settingsInput := origSettings
	removedOtherAuthKey := false
	if settingsExisted {
		settingsObj, err := config.ParseJSONObject(origSettings, settingsFileName)
		if err != nil {
			return nil, err
		}
		removed, err := config.DeleteJSONPath(settingsObj, otherAuthKeyPath, false)
		if err != nil {
			return nil, err
		}
		removedOtherAuthKey = removed
		if removed {
			settingsInput, err = config.MarshalJSONObject(settingsObj)
			if err != nil {
				return nil, fmt.Errorf("处理 %s 鉴权切换失败：%w", settingsFileName, err)
			}
		}
	}

	settingsOps := []config.JSONPatchOp{
		{Path: pathEnvBaseURL, Policy: config.PolicyOverwrite, Value: normalizedBase},
		{Path: authKeyPath, Policy: config.PolicyOverwrite, Value: apiKey},
		{Path: pathEnvModel, Policy: config.PolicyOverwrite, Value: model},
	}
	resSettings, err := config.ApplyJSONPatch(settingsInput, settingsFileName, settingsOps, prevSettingsRec)
	if err != nil {
		return nil, err
	}
	// Preserve first-touch env section creation and PreExisted metadata across auth-scheme switches,
	// and record PolicyDeleted when a pre-existing opposite auth key was removed.
	reconcileSwitchedAuthMetadata(resSettings, prevSettingsRec, backupDir, authKeyPath, otherAuthKeyPath, removedOtherAuthKey)

	// Prepare .claude.json patch (Tier 1 Set-if-Absent only; never touches Tier 3 trust/permission keys).
	stateOps := []config.JSONPatchOp{
		{Path: DefaultKeyOnboarding, Policy: config.PolicySetIfAbsent, Value: true},
	}
	resState, err := config.ApplyJSONPatch(origState, stateFileName, stateOps, prevStateRec)
	if err != nil {
		return nil, err
	}

	writeStateFile := len(resState.AppliedPaths) > 0
	keepStateManaged := len(resState.ManagedEntries) > 0

	if err := os.MkdirAll(w.Home, 0o700); err != nil {
		return nil, fmt.Errorf("创建 Claude Code 配置目录失败：%w", err)
	}
	if writeStateFile {
		if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
			return nil, fmt.Errorf("创建 %s 所在目录失败：%w", stateFileName, err)
		}
	}

	var warnings []string
	if warn, err := config.EnsureFileBackup(backupDir, existingManifest, settingsFileName, origSettings, settingsExisted, true); err != nil {
		return nil, err
	} else {
		warnings = config.AppendUniqueWarning(warnings, warn)
	}
	if writeStateFile {
		if warn, err := config.EnsureFileBackup(backupDir, existingManifest, stateFileName, origState, stateExisted, true); err != nil {
			return nil, err
		} else {
			warnings = config.AppendUniqueWarning(warnings, warn)
		}
	}

	// Write file 1: settings.json (private: true -> 0600 + Windows NTFS Protected DACL).
	if _, warn, err := config.WritePrivateFile(settingsPath, resSettings.Data, 0o600); err != nil {
		return nil, fmt.Errorf("写入 %s 失败：%w", settingsFileName, err)
	} else {
		warnings = config.AppendUniqueWarning(warnings, warn)
	}
	writtenPaths := []string{settingsPath}

	// Write file 2: .claude.json (private: true); roll back settings.json on failure.
	if writeStateFile {
		if _, warn, err := config.WritePrivateFile(statePath, resState.Data, 0o600); err != nil {
			config.RollbackFile(settingsPath, origSettings, settingsExisted, true)
			return nil, fmt.Errorf("写入 %s 失败：%w", stateFileName, err)
		} else {
			warnings = config.AppendUniqueWarning(warnings, warn)
		}
		writtenPaths = append(writtenPaths, statePath)
	}

	manifest := &config.BackupManifest{
		SchemaVersion: config.ManifestSchemaV2,
		Files:         map[string]config.FileBackupRecord{},
	}
	if existingManifest != nil {
		for k, v := range existingManifest.Files {
			manifest.Files[k] = v
		}
	}

	origSettingsFlag := settingsExisted
	if prevSettingsRec != nil {
		origSettingsFlag = prevSettingsRec.OriginalExisted
	}
	manifest.Files[settingsFileName] = config.FileBackupRecord{
		TargetPath:      settingsPath,
		Private:         true,
		OriginalExisted: origSettingsFlag,
		ManagedSHA256:   config.SHA256Hex(resSettings.Data),
		ManagedEntries:  resSettings.ManagedEntries,
	}

	if keepStateManaged || prevStateRec != nil {
		origStateFlag := stateExisted
		stateSHA := config.SHA256Hex(resState.Data)
		if prevStateRec != nil {
			origStateFlag = prevStateRec.OriginalExisted
			if !writeStateFile {
				// Preserve last written hash when .claude.json was not rewritten on repeat configure.
				stateSHA = prevStateRec.ManagedSHA256
			}
		}
		manifest.Files[stateFileName] = config.FileBackupRecord{
			TargetPath:      statePath,
			Private:         true,
			OriginalExisted: origStateFlag,
			ManagedSHA256:   stateSHA,
			ManagedEntries:  resState.ManagedEntries,
		}
	}

	if err := config.WriteManifest(backupDir, manifest); err != nil {
		config.RollbackFile(settingsPath, origSettings, settingsExisted, true)
		if writeStateFile {
			config.RollbackFile(statePath, origState, stateExisted, true)
		}
		return nil, fmt.Errorf("写入恢复清单失败：%w", err)
	}

	var appliedDefaults []string
	for _, p := range resState.AppliedPaths {
		if p == DefaultKeyOnboarding {
			appliedDefaults = append(appliedDefaults, DefaultKeyOnboarding)
		}
	}

	return &config.WriteResult{
		WrittenPaths:    writtenPaths,
		BackupDir:       backupDir,
		Warnings:        warnings,
		AppliedDefaults: appliedDefaults,
	}, nil
}

func resolveAuthEnvPaths(authScheme string) (activePath, otherPath string) {
	if strings.EqualFold(strings.TrimSpace(authScheme), provider.AuthSchemeXAPIKey) {
		return pathEnvAPIKey, pathEnvAuthToken
	}
	return pathEnvAuthToken, pathEnvAPIKey
}

func reconcileSwitchedAuthMetadata(
	res *config.JSONPatchResult,
	prevRec *config.FileBackupRecord,
	backupDir string,
	authKeyPath string,
	otherAuthKeyPath string,
	removedOtherAuthKey bool,
) {
	if res == nil {
		return
	}

	var origBackupObj map[string]any
	checkedOrigBackup := false
	origBackupHasPath := func(dotPath string) bool {
		if !checkedOrigBackup {
			checkedOrigBackup = true
			if prevRec != nil && prevRec.OriginalExisted {
				if b, err := os.ReadFile(filepath.Join(backupDir, settingsFileName)); err == nil {
					if obj, err := config.ParseJSONObject(b, settingsFileName); err == nil {
						origBackupObj = obj
					}
				}
			}
		}
		if origBackupObj == nil {
			return false
		}
		_, found, err := config.GetJSONPath(origBackupObj, dotPath)
		return err == nil && found
	}

	envSectionCreated := false
	hadAuthEntry := false
	prevOtherPreExisted := false
	if prevRec != nil {
		for _, e := range prevRec.ManagedEntries {
			if strings.HasPrefix(e.Path, "env.") && e.SectionCreated {
				envSectionCreated = true
			}
			if e.Path == authKeyPath {
				hadAuthEntry = true
			}
			if e.Path == otherAuthKeyPath && e.PreExisted {
				prevOtherPreExisted = true
			}
		}
	}

	for i := range res.ManagedEntries {
		if envSectionCreated && strings.HasPrefix(res.ManagedEntries[i].Path, "env.") {
			res.ManagedEntries[i].SectionCreated = true
		}
		if prevRec != nil && res.ManagedEntries[i].Path == authKeyPath && !hadAuthEntry && prevRec.OriginalExisted {
			res.ManagedEntries[i].PreExisted = origBackupHasPath(authKeyPath)
		}
	}

	// Track removal of a pre-existing mutually exclusive auth key (ANTHROPIC_API_KEY <-> ANTHROPIC_AUTH_TOKEN)
	// so surgical restore can safely backfill the user's original credential from the ACL-protected backup.
	otherPreExistedInOrig := false
	if prevRec == nil {
		otherPreExistedInOrig = removedOtherAuthKey
	} else {
		otherPreExistedInOrig = prevOtherPreExisted || origBackupHasPath(otherAuthKeyPath)
	}
	if otherPreExistedInOrig {
		res.ManagedEntries = append(res.ManagedEntries, config.ManagedEntry{
			Path:       otherAuthKeyPath,
			Policy:     config.PolicyDeleted,
			PreExisted: true,
		})
	}
}

// PlanRestore executes Phase 1 (read-only validation & restore planning) for all managed
// Claude Code files without mutating disk, returning an executable Phase 2 commit closure.
func (w *ClaudeWriter) PlanRestore(opts config.RestoreOptions) (func() error, error) {
	if strings.TrimSpace(w.Home) == "" {
		return nil, errors.New("Claude Code 配置目录未指定")
	}
	backupDir := w.BackupDir()
	m, err := config.ReadManifest(backupDir)
	if err != nil {
		return nil, &ui.UserError{
			Title: "未找到可还原的 Claude Code 配置备份",
			Cause: fmt.Sprintf("目录 %s 中不存在有效的恢复清单。", backupDir),
			Fix:   []string{"如果你此前未通过 agent-onboard 写入过 Claude Code 配置，无需还原。"},
			Err:   err,
		}
	}

	names := make([]string, 0, len(m.Files))
	for name := range m.Files {
		names = append(names, name)
	}
	sort.Strings(names)

	// Phase 1: pre-check and build restore plans for all files without mutating disk.
	plans := make([]*config.JSONRestorePlan, 0, len(names))
	for _, name := range names {
		plan, err := config.PlanJSONRestore(backupDir, w.Home, name, m.Files[name], m.SchemaVersion, opts.Force)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}

	execFn := func() error {
		for _, plan := range plans {
			if err := config.ExecuteJSONRestorePlan(plan); err != nil {
				return err
			}
		}
		_ = os.RemoveAll(backupDir)
		return nil
	}
	return execFn, nil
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

// ReadCurrent reads active Claude Code connection settings from settings.json,
// supporting both env.ANTHROPIC_AUTH_TOKEN / env.ANTHROPIC_API_KEY and
// env.ANTHROPIC_MODEL / top-level model.
func (w *ClaudeWriter) ReadCurrent() (*config.CurrentConfig, error) {
	if strings.TrimSpace(w.Home) == "" {
		return nil, errors.New("Claude Code 配置目录未指定")
	}
	settingsPath := w.settingsPath()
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

	authToken, err := readStringJSONPath(obj, pathEnvAuthToken)
	if err != nil {
		return nil, err
	}
	apiKey, err := readStringJSONPath(obj, pathEnvAPIKey)
	if err != nil {
		return nil, err
	}

	cfg := &config.CurrentConfig{
		BaseURL: baseURL,
	}
	if authToken != "" {
		cfg.APIKey = authToken
		cfg.AuthScheme = provider.AuthSchemeBearer
	} else if apiKey != "" {
		cfg.APIKey = apiKey
		cfg.AuthScheme = provider.AuthSchemeXAPIKey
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
	cfg.Model = model

	if cfg.BaseURL == "" || cfg.Model == "" || cfg.APIKey == "" {
		return nil, &ui.UserError{
			Title: "Claude Code 配置不完整，无法执行验活",
			Cause: "未能从 settings.json 中同时读取到接口地址（ANTHROPIC_BASE_URL）、模型（ANTHROPIC_MODEL / model）和凭证（ANTHROPIC_AUTH_TOKEN / ANTHROPIC_API_KEY）。",
			Fix:   []string{"请重新运行 agent-onboard configure --agent claude 补齐配置。"},
		}
	}
	return cfg, nil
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
