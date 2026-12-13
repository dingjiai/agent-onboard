package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	// BackupDirName is the managed backup folder inside each client's config home.
	BackupDirName = "backup-agent-onboard"
	// ManifestFile tracks initial first-touch .bak snapshots inside BackupDirName.
	ManifestFile = "manifest.json"
	// BackupSchemaVersion identifies the v0.2 whole-file .bak backup index format.
	BackupSchemaVersion = 1

	claudeSiblingStateKey    = ".claude.json"
	antigravityOnboardingKey = "onboarding.json"
)

// writeAtomicFn defaults to fsutil.AtomicWriteFile and allows unit tests to inject write faults.
var writeAtomicFn = fsutil.AtomicWriteFile

// TargetScope constrains where a backed-up configuration file lives without persisting
// arbitrary absolute paths inside manifest.json.
type TargetScope string

const (
	ScopeConfigHome  TargetScope = "config_home"
	ScopeUserHome    TargetScope = "user_home"
	ScopeConfigCache TargetScope = "config_cache"
)

// BackupFileEntry records the first-touch state of one managed config file.
type BackupFileEntry struct {
	Scope                   TargetScope `json:"scope,omitempty"`
	OriginalExisted         bool        `json:"original_existed"`
	BackupFile              string      `json:"backup_file,omitempty"`
	CreatedPaths            [][]string  `json:"created_paths,omitempty"`
	ApprovedKeyFingerprints []string    `json:"approved_key_fingerprints,omitempty"`
}

// BackupIndex is stored in backup-agent-onboard/manifest.json.
type BackupIndex struct {
	SchemaVersion int                        `json:"schema_version"`
	Files         map[string]BackupFileEntry `json:"files"`
}

// StagedWrite describes one file to back up (on first touch) and atomically write or delete.
type StagedWrite struct {
	Key                     string
	TargetPath              string
	Scope                   TargetScope
	OrigData                []byte
	OrigExisted             bool
	NewData                 []byte
	SkipWrite               bool
	Delete                  bool
	CreatedPaths            [][]string
	ApprovedKeyFingerprints []string
}

// CommitRequest commits one or more config files and updates the first-touch backup index.
type CommitRequest struct {
	ClientDisplayName string
	BackupDir         string
	Files             []StagedWrite
}

// RestoreRequest restores all files recorded in BackupDir/manifest.json and removes BackupDir.
type RestoreRequest struct {
	ClientDisplayName     string
	ConfigHome            string
	UserHome              string
	BackupDir             string
	Force                 bool
	ExplicitPathOverrides map[string]string
}

func validateFlatKey(key string) error {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" || trimmed != key || trimmed == "." || trimmed == ".." ||
		strings.ContainsAny(trimmed, `/\:`) || filepath.Base(trimmed) != trimmed {
		return fmt.Errorf(i18n.T("非法的备份文件名键：%q", "invalid backup file key: %q"), key)
	}
	return nil
}

// ReadBackupIndex reads and validates backupDir/manifest.json.
// Returns (nil, os.ErrNotExist) when manifest.json does not exist yet.
func ReadBackupIndex(backupDir string) (*BackupIndex, error) {
	manifestPath := filepath.Join(backupDir, ManifestFile)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	if err := CheckUTF16BOM(raw, ManifestFile); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(StripUTF8BOM(raw))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf(i18n.T("%s 不是有效的 JSON 对象", "%s is not a valid JSON object"), ManifestFile)
	}
	var idx BackupIndex
	if err := json.Unmarshal(trimmed, &idx); err != nil {
		return nil, err
	}
	if idx.SchemaVersion > BackupSchemaVersion {
		return nil, fmt.Errorf(
			i18n.T("%s 版本（v%d）高于当前工具支持上限（v%d），请升级 agent-onboard 后再还原", "%s schema version (v%d) is newer than supported (v%d); please upgrade agent-onboard before restoring"),
			ManifestFile, idx.SchemaVersion, BackupSchemaVersion,
		)
	}
	if idx.Files == nil {
		return nil, fmt.Errorf(i18n.T("%s 缺少 files 字段", "%s is missing the files field"), ManifestFile)
	}
	for k, entry := range idx.Files {
		if err := validateFlatKey(k); err != nil {
			return nil, err
		}
		if entry.BackupFile != "" {
			if err := validateFlatKey(entry.BackupFile); err != nil {
				return nil, err
			}
		}
	}
	return &idx, nil
}

// ValidateBackupDir verifies that backupDir/manifest.json is well-formed and all referenced
// .bak files exist as regular files, without mutating disk.
func ValidateBackupDir(backupDir, clientDisplayName string) error {
	label := strings.TrimSpace(clientDisplayName)
	if label == "" {
		label = i18n.T("客户端", "client")
	}
	idx, err := ReadBackupIndex(backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &ui.UserError{
				Title: i18n.Tf("未找到 %s 配置备份", "No %s config backup found", label),
				Cause: i18n.Tf("备份索引 %s 不存在。", "Backup manifest %s does not exist.", filepath.Join(backupDir, ManifestFile)),
				Fix:   []string{i18n.T("只有通过 agent-onboard 写入过的配置才会生成可还原的初始备份。", "Only configurations written by agent-onboard have a restorable initial backup.")},
				Err:   err,
			}
		}
		return &ui.UserError{
			Title: i18n.Tf("%s 配置备份索引已损坏，无法自动还原", "%s config backup manifest is corrupted; cannot restore automatically", label),
			Cause: i18n.Tf("解析 %s 失败：%v", "Failed to parse %s: %v", filepath.Join(backupDir, ManifestFile), err),
			Fix:   []string{i18n.Tf("请手动查看目录 %s 下的 .bak 备份文件进行恢复。", "Please inspect the .bak files in %s and restore manually.", backupDir)},
			Err:   err,
		}
	}
	for key, entry := range idx.Files {
		if entry.Scope == ScopeUserHome && key != claudeSiblingStateKey {
			return &ui.UserError{
				Title: i18n.Tf("%s 配置备份目标路径校验未通过", "%s config backup target path validation failed", label),
				Cause: i18n.Tf("不允许将 %q 还原到用户主目录作用域", "Restoring %q into user home scope is not allowed", key),
				Fix:   []string{i18n.Tf("请检查备份目录 %s 是否被异常篡改。", "Check whether backup directory %s has been tampered with.", backupDir)},
			}
		}
		if entry.Scope == ScopeConfigCache && key != antigravityOnboardingKey {
			return &ui.UserError{
				Title: i18n.Tf("%s 配置备份目标路径校验未通过", "%s config backup target path validation failed", label),
				Cause: i18n.Tf("不允许将 %q 还原到缓存子目录作用域", "Restoring %q into cache subdirectory scope is not allowed", key),
				Fix:   []string{i18n.Tf("请检查备份目录 %s 是否被异常篡改。", "Check whether backup directory %s has been tampered with.", backupDir)},
			}
		}
		if entry.OriginalExisted {
			bakName := entry.BackupFile
			if bakName == "" {
				bakName = key + ".bak"
			}
			bakPath := filepath.Join(backupDir, bakName)
			info, sErr := os.Lstat(bakPath)
			if sErr != nil || !info.Mode().IsRegular() {
				return &ui.UserError{
					Title: i18n.Tf("缺少 %s 初始备份文件，已中止还原", "Missing initial %s backup file; restore aborted", label),
					Cause: i18n.Tf("未找到有效的备份快照 %s。", "Valid backup snapshot %s was not found.", bakPath),
					Fix:   []string{i18n.T("为避免误删你当前的配置，本次还原已中止，请手动检查配置目录。", "Restore was aborted to avoid losing your current config; please inspect the config directory manually.")},
					Err:   sErr,
				}
			}
		}
	}
	return nil
}

func parseStructuredObject(fileKey string, raw []byte) (map[string]any, bool) {
	switch strings.ToLower(filepath.Ext(fileKey)) {
	case ".json":
		obj, err := ParseJSONObject(raw, fileKey)
		return obj, err == nil
	case ".toml":
		obj, err := ParseTOMLDoc(raw, fileKey)
		return obj, err == nil
	default:
		return nil, false
	}
}

func mergeCreatedPathsForEntry(existingPaths, incomingPaths [][]string, origExisted bool, fileKey string, origData []byte) [][]string {
	if len(incomingPaths) == 0 {
		return existingPaths
	}
	var origObj map[string]any
	if !origExisted && len(origData) > 0 {
		origObj, _ = parseStructuredObject(fileKey, origData)
	}
	merged := append([][]string(nil), existingPaths...)
	for _, p := range incomingPaths {
		if len(p) == 0 {
			continue
		}
		dup := false
		for _, ex := range merged {
			if slices.Equal(ex, p) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if origObj != nil {
			if _, existsInOrig, err := GetMapPath(origObj, p); err == nil && existsInOrig {
				continue
			}
		}
		merged = append(merged, append([]string(nil), p...))
	}
	return merged
}

func mergeStringsUnique(existing, incoming []string) []string {
	if len(incoming) == 0 {
		return existing
	}
	merged := append([]string(nil), existing...)
	for _, s := range incoming {
		s = strings.TrimSpace(s)
		if s == "" || slices.Contains(merged, s) {
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

func retractClaudeApprovedFingerprints(obj map[string]any, fingerprints []string) {
	if obj == nil || len(fingerprints) == 0 {
		return
	}
	rawResp, ok := obj["customApiKeyResponses"]
	if !ok {
		return
	}
	respMap, ok := rawResp.(map[string]any)
	if !ok {
		return
	}
	rawApproved, ok := respMap["approved"]
	if !ok {
		return
	}
	var items []string
	switch v := rawApproved.(type) {
	case []string:
		items = v
	case []any:
		for _, it := range v {
			if s, ok := it.(string); ok {
				items = append(items, s)
			}
		}
	default:
		return
	}
	filtered := make([]string, 0, len(items))
	for _, it := range items {
		if !slices.Contains(fingerprints, it) {
			filtered = append(filtered, it)
		}
	}
	if len(filtered) == 0 {
		delete(respMap, "approved")
	} else {
		respMap["approved"] = filtered
	}
	if len(respMap) == 0 {
		delete(obj, "customApiKeyResponses")
	}
}

// CommitFiles captures immutable first-touch .bak snapshots (never overwriting existing .bak files),
// atomically writes or deletes updated config files with rollback on error, and updates manifest.json.
func CommitFiles(req CommitRequest) (*WriteResult, error) {
	backupDir := strings.TrimSpace(req.BackupDir)
	if backupDir == "" {
		return nil, errors.New(i18n.T("未指定配置备份目录", "config backup directory is not specified"))
	}

	existingIdx, err := ReadBackupIndex(backupDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		label := strings.TrimSpace(req.ClientDisplayName)
		if label == "" {
			label = i18n.T("配置", "Config")
		}
		return nil, &ui.UserError{
			Title: i18n.Tf("%s备份索引损坏，已中止写入以保护初始备份", "%s backup manifest is corrupted; write aborted to protect the initial backup", label),
			Cause: i18n.Tf("读取 %s 失败：%v", "Failed to read %s: %v", filepath.Join(backupDir, ManifestFile), err),
			Fix:   []string{i18n.Tf("请先检查并手动备份目录 %s 后再重试。", "Please inspect and manually back up %s before retrying.", backupDir)},
			Err:   err,
		}
	}

	_, dirStatErr := os.Stat(backupDir)
	createdBackupDir := existingIdx == nil && errors.Is(dirStatErr, os.ErrNotExist)
	cleanupNewBackupDir := createdBackupDir
	defer func() {
		if cleanupNewBackupDir {
			_ = fsutil.RemoveAllWithRetry(backupDir)
		}
	}()

	nextIdx := &BackupIndex{
		SchemaVersion: BackupSchemaVersion,
		Files:         map[string]BackupFileEntry{},
	}
	if existingIdx != nil {
		for k, v := range existingIdx.Files {
			nextIdx.Files[k] = v
		}
	}

	var createdBaks []string
	rollbackBaks := func() {
		for i := len(createdBaks) - 1; i >= 0; i-- {
			_ = fsutil.RemoveAllWithRetry(createdBaks[i])
		}
		if existingIdx == nil {
			_ = os.Remove(backupDir) // removes pre-existing empty backupDir if manifest was never written
		}
	}

	// Step 1: Capture initial .bak snapshots ONLY on first touch (never overwrite existing .bak!).
	for _, f := range req.Files {
		if err := validateFlatKey(f.Key); err != nil {
			rollbackBaks()
			return nil, err
		}
		scope := f.Scope
		if scope == "" {
			scope = ScopeConfigHome
		}
		bakName := f.Key + ".bak"
		bakPath := filepath.Join(backupDir, bakName)
		existing, alreadyIndexed := nextIdx.Files[f.Key]
		_, bakStatErr := os.Lstat(bakPath)
		bakExistsOnDisk := bakStatErr == nil

		if f.Delete {
			if alreadyIndexed {
				if !existing.OriginalExisted {
					delete(nextIdx.Files, f.Key)
				}
				continue
			}
			if bakExistsOnDisk {
				nextIdx.Files[f.Key] = BackupFileEntry{
					Scope:           scope,
					OriginalExisted: true,
					BackupFile:      bakName,
				}
				continue
			}
			if f.OrigExisted {
				if err := writeAtomicFn(bakPath, f.OrigData, 0o600); err != nil {
					rollbackBaks()
					return nil, fmt.Errorf(i18n.T("写入初始备份文件 %s 失败：%w", "failed to write initial backup file %s: %w"), bakPath, err)
				}
				createdBaks = append(createdBaks, bakPath)
				nextIdx.Files[f.Key] = BackupFileEntry{
					Scope:           scope,
					OriginalExisted: true,
					BackupFile:      bakName,
				}
			}
			continue
		}

		if alreadyIndexed {
			if !f.SkipWrite && (len(f.CreatedPaths) > 0 || len(f.ApprovedKeyFingerprints) > 0) {
				existing.CreatedPaths = mergeCreatedPathsForEntry(existing.CreatedPaths, f.CreatedPaths, existing.OriginalExisted, f.Key, f.OrigData)
				existing.ApprovedKeyFingerprints = mergeStringsUnique(existing.ApprovedKeyFingerprints, f.ApprovedKeyFingerprints)
				nextIdx.Files[f.Key] = existing
			}
			continue
		}
		if bakExistsOnDisk {
			var paths [][]string
			var fps []string
			if !f.SkipWrite {
				paths = mergeCreatedPathsForEntry(nil, f.CreatedPaths, true, f.Key, f.OrigData)
				fps = mergeStringsUnique(nil, f.ApprovedKeyFingerprints)
			}
			nextIdx.Files[f.Key] = BackupFileEntry{
				Scope:                   scope,
				OriginalExisted:         true,
				BackupFile:              bakName,
				CreatedPaths:            paths,
				ApprovedKeyFingerprints: fps,
			}
			continue
		}
		if f.SkipWrite {
			continue
		}
		if f.OrigExisted {
			if err := writeAtomicFn(bakPath, f.OrigData, 0o600); err != nil {
				rollbackBaks()
				return nil, fmt.Errorf(i18n.T("写入初始备份文件 %s 失败：%w", "failed to write initial backup file %s: %w"), bakPath, err)
			}
			createdBaks = append(createdBaks, bakPath)
			nextIdx.Files[f.Key] = BackupFileEntry{
				Scope:                   scope,
				OriginalExisted:         true,
				BackupFile:              bakName,
				CreatedPaths:            mergeCreatedPathsForEntry(nil, f.CreatedPaths, true, f.Key, f.OrigData),
				ApprovedKeyFingerprints: mergeStringsUnique(nil, f.ApprovedKeyFingerprints),
			}
		} else {
			nextIdx.Files[f.Key] = BackupFileEntry{
				Scope:                   scope,
				OriginalExisted:         false,
				CreatedPaths:            mergeCreatedPathsForEntry(nil, f.CreatedPaths, false, f.Key, nil),
				ApprovedKeyFingerprints: mergeStringsUnique(nil, f.ApprovedKeyFingerprints),
			}
		}
	}

	// Step 2: Atomically write or delete live target files; roll back any earlier writes on failure.
	type appliedWrite struct {
		path        string
		origData    []byte
		origExisted bool
	}
	var (
		applied      []appliedWrite
		writtenPaths []string
	)
	rollbackApplied := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			item := applied[i]
			if item.origExisted {
				_ = writeAtomicFn(item.path, item.origData, 0o600)
			} else {
				_ = fsutil.RemoveFilePreservingSymlink(item.path)
			}
		}
		rollbackBaks()
	}

	for _, f := range req.Files {
		if f.SkipWrite {
			continue
		}
		if f.Delete {
			if f.OrigExisted {
				if err := fsutil.RemoveFilePreservingSymlink(f.TargetPath); err != nil {
					rollbackApplied()
					return nil, fmt.Errorf(i18n.T("移除配置文件 %s 失败：%w", "failed to remove config file %s: %w"), f.TargetPath, err)
				}
				applied = append(applied, appliedWrite{
					path:        f.TargetPath,
					origData:    f.OrigData,
					origExisted: true,
				})
				writtenPaths = append(writtenPaths, f.TargetPath)
			}
			continue
		}
		if err := writeAtomicFn(f.TargetPath, f.NewData, 0o600); err != nil {
			rollbackApplied()
			return nil, fmt.Errorf(i18n.T("写入配置文件 %s 失败：%w", "failed to write config file %s: %w"), f.TargetPath, err)
		}
		applied = append(applied, appliedWrite{
			path:        f.TargetPath,
			origData:    f.OrigData,
			origExisted: f.OrigExisted,
		})
		writtenPaths = append(writtenPaths, f.TargetPath)
	}

	// Step 3: Persist backup-agent-onboard/manifest.json, or remove empty backupDir when all entries unbound.
	if len(nextIdx.Files) == 0 {
		if _, sErr := os.Stat(backupDir); sErr == nil {
			if err := fsutil.RemoveAllWithRetry(backupDir); err != nil {
				rollbackApplied()
				return nil, fmt.Errorf(i18n.T("清理空备份目录 %s 失败：%w", "failed to remove empty backup directory %s: %w"), backupDir, err)
			}
		}
		cleanupNewBackupDir = false
		return &WriteResult{
			WrittenPaths: writtenPaths,
			BackupDir:    "",
		}, nil
	}
	idxBytes, err := MarshalJSONObject(map[string]any{
		"schema_version": nextIdx.SchemaVersion,
		"files":          nextIdx.Files,
	})
	if err != nil {
		rollbackApplied()
		return nil, err
	}
	if err := writeAtomicFn(filepath.Join(backupDir, ManifestFile), idxBytes, 0o600); err != nil {
		rollbackApplied()
		return nil, fmt.Errorf(i18n.T("写入备份索引 %s 失败：%w", "failed to write backup manifest %s: %w"), ManifestFile, err)
	}

	cleanupNewBackupDir = false
	return &WriteResult{
		WrittenPaths: writtenPaths,
		BackupDir:    backupDir,
	}, nil
}

func resolveRestoreTargetPath(req RestoreRequest, key string, scope TargetScope) (string, error) {
	if err := validateFlatKey(key); err != nil {
		return "", err
	}
	if req.ExplicitPathOverrides != nil {
		if explicit := strings.TrimSpace(req.ExplicitPathOverrides[key]); explicit != "" {
			return filepath.Clean(explicit), nil
		}
	}
	switch scope {
	case "", ScopeConfigHome:
		cfgHome := strings.TrimSpace(req.ConfigHome)
		if cfgHome == "" {
			return "", errors.New(i18n.T("未指定配置目录，无法还原备份", "config directory is not specified; cannot restore backup"))
		}
		target := filepath.Join(filepath.Clean(cfgHome), key)
		if _, err := fsutil.EnsureStrictDescendant(cfgHome, target); err != nil {
			return "", err
		}
		return target, nil
	case ScopeUserHome:
		if key != claudeSiblingStateKey {
			return "", fmt.Errorf(i18n.T("不允许将 %q 还原到用户主目录作用域", "restoring %q into user home scope is not allowed"), key)
		}
		userHome := strings.TrimSpace(req.UserHome)
		if userHome == "" {
			return "", errors.New(i18n.T("无法解析用户主目录以还原 .claude.json", "unable to resolve user home directory to restore .claude.json"))
		}
		target := filepath.Join(filepath.Clean(userHome), key)
		if _, err := fsutil.EnsureStrictDescendant(userHome, target); err != nil {
			return "", err
		}
		return target, nil
	case ScopeConfigCache:
		if key != antigravityOnboardingKey {
			return "", fmt.Errorf(i18n.T("不允许将 %q 还原到缓存子目录作用域", "restoring %q into cache subdirectory scope is not allowed"), key)
		}
		cfgHome := strings.TrimSpace(req.ConfigHome)
		if cfgHome == "" {
			return "", errors.New(i18n.T("未指定配置目录，无法还原备份", "config directory is not specified; cannot restore backup"))
		}
		target := filepath.Join(filepath.Clean(cfgHome), "cache", key)
		if _, err := fsutil.EnsureStrictDescendant(cfgHome, target); err != nil {
			return "", err
		}
		return target, nil
	default:
		return "", fmt.Errorf(i18n.T("未知的备份目标作用域：%q", "unknown backup target scope: %q"), scope)
	}
}

// RestoreFiles validates all backup snapshots first, restores pre-existing files from their
// immutable .bak snapshots (or deletes/cleans newly created files), and removes BackupDir.
func RestoreFiles(req RestoreRequest) error {
	backupDir := strings.TrimSpace(req.BackupDir)
	label := strings.TrimSpace(req.ClientDisplayName)
	if label == "" {
		label = i18n.T("客户端", "client")
	}
	if backupDir == "" {
		return errors.New(i18n.T("未指定配置备份目录", "config backup directory is not specified"))
	}
	if err := ValidateBackupDir(backupDir, label); err != nil {
		return err
	}

	idx, err := ReadBackupIndex(backupDir)
	if err != nil {
		return err
	}

	type restoreStep struct {
		key                  string
		targetPath           string
		origExisted          bool
		bakBytes             []byte
		createdPaths         [][]string
		approvedFingerprints []string
	}
	steps := make([]restoreStep, 0, len(idx.Files))

	for key, entry := range idx.Files {
		targetPath, pErr := resolveRestoreTargetPath(req, key, entry.Scope)
		if pErr != nil {
			return &ui.UserError{
				Title: i18n.Tf("%s 配置备份目标路径校验未通过", "%s config backup target path validation failed", label),
				Cause: pErr.Error(),
				Fix:   []string{i18n.Tf("请检查备份目录 %s 是否被异常篡改。", "Check whether backup directory %s has been tampered with.", backupDir)},
				Err:   pErr,
			}
		}
		step := restoreStep{
			key:                  key,
			targetPath:           targetPath,
			origExisted:          entry.OriginalExisted,
			createdPaths:         entry.CreatedPaths,
			approvedFingerprints: entry.ApprovedKeyFingerprints,
		}
		if entry.OriginalExisted {
			bakName := entry.BackupFile
			if bakName == "" {
				bakName = key + ".bak"
			}
			bakPath := filepath.Join(backupDir, bakName)
			bakBytes, rErr := os.ReadFile(bakPath)
			if rErr != nil {
				return fmt.Errorf(i18n.T("读取备份快照 %s 失败：%w", "failed to read backup snapshot %s: %w"), bakPath, rErr)
			}
			step.bakBytes = bakBytes
		}
		steps = append(steps, step)
	}

	for _, step := range steps {
		allPaths := step.createdPaths

		// High-churn Claude runtime state (~/.claude.json) NEVER gets whole-file .bak overwrite
		// or whole-file deletion when non-empty (even with Force=true), preserving oauthAccount,
		// mcpServers, and projects history.
		if step.key == claudeSiblingStateKey {
			raw, exists, rErr := ReadOptional(step.targetPath)
			if rErr != nil || !exists {
				continue
			}
			curObj, curOK := parseStructuredObject(step.key, raw)
			if !curOK {
				continue
			}
			if step.origExisted {
				bakObj, bakOK := parseStructuredObject(step.key, step.bakBytes)
				for _, path := range allPaths {
					if bakOK {
						if bakVal, existedInBak, gErr := GetMapPath(bakObj, path); gErr == nil && existedInBak {
							_ = SetMapPath(curObj, path, bakVal)
							continue
						}
					}
					DeleteMapPath(curObj, path)
				}
				retractClaudeApprovedFingerprints(curObj, step.approvedFingerprints)
				outBytes, mErr := MarshalJSONObject(curObj)
				if mErr != nil {
					return mErr
				}
				if err := writeAtomicFn(step.targetPath, outBytes, 0o600); err != nil {
					return fmt.Errorf(i18n.T("还原配置文件 %s 失败：%w", "failed to restore config file %s: %w"), step.targetPath, err)
				}
				continue
			}
			for _, path := range allPaths {
				DeleteMapPath(curObj, path)
			}
			retractClaudeApprovedFingerprints(curObj, step.approvedFingerprints)
			if len(curObj) == 0 {
				if err := fsutil.RemoveFilePreservingSymlink(step.targetPath); err != nil {
					return fmt.Errorf(i18n.T("移除新建配置文件 %s 失败：%w", "failed to remove newly created config file %s: %w"), step.targetPath, err)
				}
				continue
			}
			outBytes, mErr := MarshalJSONObject(curObj)
			if mErr != nil {
				return mErr
			}
			if err := writeAtomicFn(step.targetPath, outBytes, 0o600); err != nil {
				return fmt.Errorf(i18n.T("更新配置文件 %s 失败：%w", "failed to update config file %s: %w"), step.targetPath, err)
			}
			continue
		}

		if step.origExisted {
			if !req.Force && len(allPaths) > 0 {
				ext := strings.ToLower(filepath.Ext(step.key))
				if ext == ".json" || ext == ".toml" {
					raw, exists, rErr := ReadOptional(step.targetPath)
					if rErr == nil && exists {
						bakObj, bakOK := parseStructuredObject(step.key, step.bakBytes)
						curObj, curOK := parseStructuredObject(step.key, raw)
						if bakOK && curOK {
							mergeOK := true
							for _, path := range allPaths {
								bakVal, existedInBak, gErr := GetMapPath(bakObj, path)
								if gErr != nil {
									mergeOK = false
									break
								}
								if existedInBak {
									if err := SetMapPath(curObj, path, bakVal); err != nil {
										mergeOK = false
										break
									}
								} else {
									DeleteMapPath(curObj, path)
								}
							}
							if mergeOK {
								outBytes := step.bakBytes
								if !reflect.DeepEqual(curObj, bakObj) {
									var mErr error
									if ext == ".json" {
										outBytes, mErr = MarshalJSONObject(curObj)
									} else {
										outBytes, mErr = MarshalTOMLDoc(curObj)
									}
									if mErr != nil {
										return mErr
									}
								}
								if err := writeAtomicFn(step.targetPath, outBytes, 0o600); err != nil {
									return fmt.Errorf(i18n.T("还原配置文件 %s 失败：%w", "failed to restore config file %s: %w"), step.targetPath, err)
								}
								continue
							}
						}
					}
				}
			}
			if err := writeAtomicFn(step.targetPath, step.bakBytes, 0o600); err != nil {
				return fmt.Errorf(i18n.T("还原配置文件 %s 失败：%w", "failed to restore config file %s: %w"), step.targetPath, err)
			}
			continue
		}

		if !req.Force && len(allPaths) > 0 {
			ext := strings.ToLower(filepath.Ext(step.key))
			if ext == ".json" || ext == ".toml" {
				raw, exists, rErr := ReadOptional(step.targetPath)
				if rErr == nil && exists {
					var (
						obj  map[string]any
						pErr error
					)
					if ext == ".json" {
						obj, pErr = ParseJSONObject(raw, step.key)
					} else {
						obj, pErr = ParseTOMLDoc(raw, step.key)
					}
					if pErr == nil {
						for _, path := range allPaths {
							DeleteMapPath(obj, path)
						}
						if len(obj) > 0 {
							var (
								outBytes []byte
								mErr     error
							)
							if ext == ".json" {
								outBytes, mErr = MarshalJSONObject(obj)
							} else {
								outBytes, mErr = MarshalTOMLDoc(obj)
							}
							if mErr != nil {
								return mErr
							}
							if err := writeAtomicFn(step.targetPath, outBytes, 0o600); err != nil {
								return fmt.Errorf(i18n.T("更新配置文件 %s 失败：%w", "failed to update config file %s: %w"), step.targetPath, err)
							}
							continue
						}
					}
				}
			}
		}

		if err := fsutil.RemoveFilePreservingSymlink(step.targetPath); err != nil {
			return fmt.Errorf(i18n.T("移除新建配置文件 %s 失败：%w", "failed to remove newly created config file %s: %w"), step.targetPath, err)
		}
		if cfgHome := strings.TrimSpace(req.ConfigHome); cfgHome != "" && filepath.Clean(filepath.Dir(step.targetPath)) == filepath.Join(filepath.Clean(cfgHome), "cache") {
			_ = os.Remove(filepath.Dir(step.targetPath)) // only removes if empty
		}
	}

	if err := fsutil.RemoveAllWithRetry(backupDir); err != nil {
		return fmt.Errorf(i18n.T("清理备份目录 %s 失败：%w", "failed to remove backup directory %s: %w"), backupDir, err)
	}
	if cfgHome := strings.TrimSpace(req.ConfigHome); cfgHome != "" && filepath.Clean(filepath.Dir(backupDir)) == filepath.Clean(cfgHome) {
		_ = os.Remove(cfgHome) // only removes if empty, ensuring zero-trace when created by onboarding
	}
	return nil
}
