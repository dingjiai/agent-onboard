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
	ValidateOnly          bool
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

func validatedBackupIndex(backupDir, label string) (*BackupIndex, error) {
	idx, err := ReadBackupIndex(backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &ui.UserError{
				Title: i18n.Tf("未找到 %s 配置备份", "No %s config backup found", label),
				Cause: i18n.Tf("备份索引 %s 不存在。", "Backup manifest %s does not exist.", filepath.Join(backupDir, ManifestFile)),
				Fix:   []string{i18n.T("只有通过 agent-onboard 写入过的配置才会生成可还原的初始备份。", "Only configurations written by agent-onboard have a restorable initial backup.")},
				Err:   err,
			}
		}
		return nil, &ui.UserError{
			Title: i18n.Tf("%s 配置备份索引已损坏，无法自动还原", "%s config backup manifest is corrupted; cannot restore automatically", label),
			Cause: i18n.Tf("解析 %s 失败：%v", "Failed to parse %s: %v", filepath.Join(backupDir, ManifestFile), err),
			Fix:   []string{i18n.Tf("请手动查看目录 %s 下的 .bak 备份文件进行恢复。", "Please inspect the .bak files in %s and restore manually.", backupDir)},
			Err:   err,
		}
	}
	for key, entry := range idx.Files {
		if entry.Scope == ScopeUserHome && key != claudeSiblingStateKey {
			return nil, &ui.UserError{
				Title: i18n.Tf("%s 配置备份目标路径校验未通过", "%s config backup target path validation failed", label),
				Cause: i18n.Tf("不允许将 %q 还原到用户主目录作用域", "Restoring %q into user home scope is not allowed", key),
				Fix:   []string{i18n.Tf("请检查备份目录 %s 是否被异常篡改。", "Check whether backup directory %s has been tampered with.", backupDir)},
			}
		}
		if entry.Scope == ScopeConfigCache && key != antigravityOnboardingKey {
			return nil, &ui.UserError{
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
				return nil, &ui.UserError{
					Title: i18n.Tf("缺少 %s 初始备份文件，已中止还原", "Missing initial %s backup file; restore aborted", label),
					Cause: i18n.Tf("未找到有效的备份快照 %s。", "Valid backup snapshot %s was not found.", bakPath),
					Fix:   []string{i18n.T("为避免误删你当前的配置，本次还原已中止，请手动检查配置目录。", "Restore was aborted to avoid losing your current config; please inspect the config directory manually.")},
					Err:   sErr,
				}
			}
		}
	}
	return idx, nil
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

func retractClaudeApprovedFingerprints(obj map[string]any, fingerprints []string) error {
	if len(fingerprints) == 0 {
		return nil
	}
	path := []string{"customApiKeyResponses", "approved"}
	raw, found, err := GetMapPath(obj, path)
	if err != nil || !found {
		return err
	}
	items, ok := raw.([]any)
	if !ok {
		return errors.New(i18n.T("customApiKeyResponses.approved 不是数组", "customApiKeyResponses.approved is not an array"))
	}
	filtered := slices.DeleteFunc(items, func(item any) bool {
		text, ok := item.(string)
		return ok && slices.Contains(fingerprints, text)
	})
	if len(filtered) == len(items) {
		return nil
	}
	if len(filtered) == 0 {
		DeleteMapPath(obj, path)
		return nil
	}
	return SetMapPath(obj, path, filtered)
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

func planRestoreFile(key, target string, entry BackupFileEntry, backup []byte, force bool) (StagedWrite, error) {
	step := StagedWrite{TargetPath: target, NewData: backup, Delete: !entry.OriginalExisted}
	raw, exists, err := ReadOptional(target)
	if err != nil {
		return step, err
	}
	claudeState := key == claudeSiblingStateKey
	step.SkipWrite = !exists && (claudeState || step.Delete)
	ext := strings.ToLower(filepath.Ext(key))
	if (force && !claudeState) || (ext != ".json" && ext != ".toml") {
		return step, nil
	}
	var original map[string]any
	if entry.OriginalExisted {
		var valid bool
		original, valid = parseStructuredObject(key, backup)
		if !valid {
			return step, errors.New(i18n.T("备份快照格式错误，请检查备份文件", "invalid backup snapshot; check the backup file"))
		}
	}
	if !exists {
		return step, nil
	}
	current, valid := parseStructuredObject(key, raw)
	if !valid {
		return step, errors.New(i18n.T("当前文件格式错误，请修复后重试", "invalid current file; correct it and retry"))
	}
	if !claudeState && len(entry.CreatedPaths) == 0 {
		return step, nil
	}
	for _, path := range entry.CreatedPaths {
		value, found, err := GetMapPath(original, path)
		if err != nil {
			return step, err
		}
		if found {
			if err := SetMapPath(current, path, value); err != nil {
				return step, err
			}
		} else {
			if _, _, err := GetMapPath(current, path); err != nil {
				return step, err
			}
			DeleteMapPath(current, path)
		}
	}
	if claudeState {
		if err := retractClaudeApprovedFingerprints(current, entry.ApprovedKeyFingerprints); err != nil {
			return step, err
		}
	} else if entry.OriginalExisted && reflect.DeepEqual(current, original) {
		return step, nil
	}
	if !entry.OriginalExisted && len(current) == 0 {
		return step, nil
	}
	step.Delete = false
	if ext == ".json" {
		step.NewData, err = MarshalJSONObject(current)
	} else {
		step.NewData, err = MarshalTOMLDoc(current)
	}
	return step, err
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
	idx, err := validatedBackupIndex(backupDir, label)
	if err != nil {
		return err
	}

	steps := make([]StagedWrite, 0, len(idx.Files))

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
		var backup []byte
		if entry.OriginalExisted {
			bakName := entry.BackupFile
			if bakName == "" {
				bakName = key + ".bak"
			}
			bakPath := filepath.Join(backupDir, bakName)
			backup, err = os.ReadFile(bakPath)
			if err != nil {
				return fmt.Errorf(i18n.T("读取备份快照 %s 失败：%w", "failed to read backup snapshot %s: %w"), bakPath, err)
			}
		}
		step, err := planRestoreFile(key, targetPath, entry, backup, req.Force)
		if err != nil {
			return fmt.Errorf(i18n.T("无法安全还原 %s，已保留当前文件和备份：%w", "cannot safely restore %s; current file and backup retained: %w"), targetPath, err)
		}
		if !step.SkipWrite {
			steps = append(steps, step)
		}
	}
	if req.ValidateOnly {
		return nil
	}

	for _, step := range steps {
		if !step.Delete {
			if err := writeAtomicFn(step.TargetPath, step.NewData, 0o600); err != nil {
				return fmt.Errorf(i18n.T("还原配置文件 %s 失败：%w", "failed to restore config file %s: %w"), step.TargetPath, err)
			}
			continue
		}
		if err := fsutil.RemoveFilePreservingSymlink(step.TargetPath); err != nil {
			return fmt.Errorf(i18n.T("移除新建配置文件 %s 失败：%w", "failed to remove newly created config file %s: %w"), step.TargetPath, err)
		}
		if cfgHome := strings.TrimSpace(req.ConfigHome); cfgHome != "" && filepath.Clean(filepath.Dir(step.TargetPath)) == filepath.Join(filepath.Clean(cfgHome), "cache") {
			_ = os.Remove(filepath.Dir(step.TargetPath))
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
