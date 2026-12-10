package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	// BackupDirName is the managed backup folder inside each client's config home.
	BackupDirName = "backup-agent-onboard"
	// ManifestFile tracks initial first-touch .bak snapshots inside BackupDirName.
	ManifestFile = "manifest.json"
	// BackupSchemaVersion identifies the v0.2 whole-file .bak backup index format.
	BackupSchemaVersion = 1

	claudeSiblingStateKey = ".claude.json"
)

// writeAtomicFn defaults to fsutil.AtomicWriteFile and allows unit tests to inject write faults.
var writeAtomicFn = fsutil.AtomicWriteFile

// TargetScope constrains where a backed-up configuration file lives without persisting
// arbitrary absolute paths inside manifest.json.
type TargetScope string

const (
	ScopeConfigHome TargetScope = "config_home"
	ScopeUserHome   TargetScope = "user_home"
)

// BackupFileEntry records the first-touch state of one managed config file.
type BackupFileEntry struct {
	Scope           TargetScope `json:"scope,omitempty"`
	OriginalExisted bool        `json:"original_existed"`
	BackupFile      string      `json:"backup_file,omitempty"`
	CreatedKeys     []string    `json:"created_keys,omitempty"`
}

// BackupIndex is stored in backup-agent-onboard/manifest.json.
type BackupIndex struct {
	SchemaVersion int                        `json:"schema_version"`
	Files         map[string]BackupFileEntry `json:"files"`
}

// StagedWrite describes one file to back up (on first touch) and atomically write.
type StagedWrite struct {
	Key         string
	TargetPath  string
	Scope       TargetScope
	OrigData    []byte
	OrigExisted bool
	NewData     []byte
	SkipWrite   bool
	CreatedKeys []string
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
		return fmt.Errorf("非法的备份文件名键：%q", key)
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
		return nil, fmt.Errorf("%s 不是有效的 JSON 对象", ManifestFile)
	}
	var idx BackupIndex
	if err := json.Unmarshal(trimmed, &idx); err != nil {
		return nil, err
	}
	if idx.SchemaVersion > BackupSchemaVersion {
		return nil, fmt.Errorf("%s 版本（v%d）高于当前工具支持上限（v%d），请升级 agent-onboard 后再还原", ManifestFile, idx.SchemaVersion, BackupSchemaVersion)
	}
	if idx.Files == nil {
		return nil, fmt.Errorf("%s 缺少 files 字段", ManifestFile)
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
		label = "客户端"
	}
	idx, err := ReadBackupIndex(backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &ui.UserError{
				Title: fmt.Sprintf("未找到 %s 配置备份", label),
				Cause: fmt.Sprintf("备份索引 %s 不存在。", filepath.Join(backupDir, ManifestFile)),
				Fix:   []string{"只有通过 agent-onboard 写入过的配置才会生成可还原的初始备份。"},
				Err:   err,
			}
		}
		return &ui.UserError{
			Title: fmt.Sprintf("%s 配置备份索引已损坏，无法自动还原", label),
			Cause: fmt.Sprintf("解析 %s 失败：%v", filepath.Join(backupDir, ManifestFile), err),
			Fix:   []string{fmt.Sprintf("请手动查看目录 %s 下的 .bak 备份文件进行恢复。", backupDir)},
			Err:   err,
		}
	}
	for key, entry := range idx.Files {
		if entry.Scope == ScopeUserHome && key != claudeSiblingStateKey {
			return &ui.UserError{
				Title: fmt.Sprintf("%s 配置备份目标路径校验未通过", label),
				Cause: fmt.Sprintf("不允许将 %q 还原到用户主目录作用域", key),
				Fix:   []string{fmt.Sprintf("请检查备份目录 %s 是否被异常篡改。", backupDir)},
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
					Title: fmt.Sprintf("缺少 %s 初始备份文件，已中止还原", label),
					Cause: fmt.Sprintf("未找到有效的备份快照 %s。", bakPath),
					Fix:   []string{"为避免误删你当前的配置，本次还原已中止，请手动检查配置目录。"},
					Err:   sErr,
				}
			}
		}
	}
	return nil
}

// CommitFiles captures immutable first-touch .bak snapshots (never overwriting existing .bak files),
// atomically writes updated config files with rollback on error, and updates manifest.json.
func CommitFiles(req CommitRequest) (*WriteResult, error) {
	backupDir := strings.TrimSpace(req.BackupDir)
	if backupDir == "" {
		return nil, errors.New("未指定配置备份目录")
	}

	existingIdx, err := ReadBackupIndex(backupDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		label := strings.TrimSpace(req.ClientDisplayName)
		if label == "" {
			label = "配置"
		}
		return nil, &ui.UserError{
			Title: fmt.Sprintf("%s备份索引损坏，已中止写入以保护初始备份", label),
			Cause: fmt.Sprintf("读取 %s 失败：%v", filepath.Join(backupDir, ManifestFile), err),
			Fix:   []string{fmt.Sprintf("请先检查并手动备份目录 %s 后再重试。", backupDir)},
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

	// Step 1: Capture initial .bak snapshots ONLY on first touch (never overwrite existing .bak!).
	for _, f := range req.Files {
		if err := validateFlatKey(f.Key); err != nil {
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

		if alreadyIndexed {
			if !f.SkipWrite && !existing.OriginalExisted && len(f.CreatedKeys) > 0 {
				merged := append([]string(nil), existing.CreatedKeys...)
				for _, k := range f.CreatedKeys {
					if k != "" && !slices.Contains(merged, k) {
						merged = append(merged, k)
					}
				}
				existing.CreatedKeys = merged
				nextIdx.Files[f.Key] = existing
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
		if f.SkipWrite {
			continue
		}
		if f.OrigExisted {
			if err := writeAtomicFn(bakPath, f.OrigData, 0o600); err != nil {
				return nil, fmt.Errorf("写入初始备份文件 %s 失败：%w", bakPath, err)
			}
			nextIdx.Files[f.Key] = BackupFileEntry{
				Scope:           scope,
				OriginalExisted: true,
				BackupFile:      bakName,
			}
		} else {
			nextIdx.Files[f.Key] = BackupFileEntry{
				Scope:           scope,
				OriginalExisted: false,
				CreatedKeys:     append([]string(nil), f.CreatedKeys...),
			}
		}
	}

	// Step 2: Atomically write live target files; roll back any earlier writes on failure.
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
				_ = fsutil.RemoveAllWithRetry(item.path)
			}
		}
	}

	for _, f := range req.Files {
		if f.SkipWrite {
			continue
		}
		if err := writeAtomicFn(f.TargetPath, f.NewData, 0o600); err != nil {
			rollbackApplied()
			return nil, fmt.Errorf("写入配置文件 %s 失败：%w", f.TargetPath, err)
		}
		applied = append(applied, appliedWrite{
			path:        f.TargetPath,
			origData:    f.OrigData,
			origExisted: f.OrigExisted,
		})
		writtenPaths = append(writtenPaths, f.TargetPath)
	}

	// Step 3: Persist backup-agent-onboard/manifest.json.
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
		return nil, fmt.Errorf("写入备份索引 %s 失败：%w", ManifestFile, err)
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
			return "", errors.New("未指定配置目录，无法还原备份")
		}
		target := filepath.Join(filepath.Clean(cfgHome), key)
		if _, err := fsutil.EnsureStrictDescendant(cfgHome, target); err != nil {
			return "", err
		}
		return target, nil
	case ScopeUserHome:
		if key != claudeSiblingStateKey {
			return "", fmt.Errorf("不允许将 %q 还原到用户主目录作用域", key)
		}
		userHome := strings.TrimSpace(req.UserHome)
		if userHome == "" {
			return "", errors.New("无法解析用户主目录以还原 .claude.json")
		}
		target := filepath.Join(filepath.Clean(userHome), key)
		if _, err := fsutil.EnsureStrictDescendant(userHome, target); err != nil {
			return "", err
		}
		return target, nil
	default:
		return "", fmt.Errorf("未知的备份目标作用域：%q", scope)
	}
}

// RestoreFiles validates all backup snapshots first, restores pre-existing files from their
// immutable .bak snapshots (or deletes/cleans newly created files), and removes BackupDir.
func RestoreFiles(req RestoreRequest) error {
	backupDir := strings.TrimSpace(req.BackupDir)
	label := strings.TrimSpace(req.ClientDisplayName)
	if label == "" {
		label = "客户端"
	}
	if backupDir == "" {
		return errors.New("未指定配置备份目录")
	}
	if err := ValidateBackupDir(backupDir, label); err != nil {
		return err
	}

	idx, err := ReadBackupIndex(backupDir)
	if err != nil {
		return err
	}

	type restoreStep struct {
		key         string
		targetPath  string
		origExisted bool
		bakBytes    []byte
		createdKeys []string
	}
	steps := make([]restoreStep, 0, len(idx.Files))

	for key, entry := range idx.Files {
		targetPath, pErr := resolveRestoreTargetPath(req, key, entry.Scope)
		if pErr != nil {
			return &ui.UserError{
				Title: fmt.Sprintf("%s 配置备份目标路径校验未通过", label),
				Cause: pErr.Error(),
				Fix:   []string{fmt.Sprintf("请检查备份目录 %s 是否被异常篡改。", backupDir)},
				Err:   pErr,
			}
		}
		step := restoreStep{
			key:         key,
			targetPath:  targetPath,
			origExisted: entry.OriginalExisted,
			createdKeys: entry.CreatedKeys,
		}
		if entry.OriginalExisted {
			bakName := entry.BackupFile
			if bakName == "" {
				bakName = key + ".bak"
			}
			bakPath := filepath.Join(backupDir, bakName)
			bakBytes, rErr := os.ReadFile(bakPath)
			if rErr != nil {
				return fmt.Errorf("读取备份快照 %s 失败：%w", bakPath, rErr)
			}
			step.bakBytes = bakBytes
		}
		steps = append(steps, step)
	}

	for _, step := range steps {
		if step.origExisted {
			if err := writeAtomicFn(step.targetPath, step.bakBytes, 0o600); err != nil {
				return fmt.Errorf("还原配置文件 %s 失败：%w", step.targetPath, err)
			}
			continue
		}

		if !req.Force && len(step.createdKeys) > 0 && strings.EqualFold(filepath.Ext(step.key), ".json") {
			raw, exists, rErr := ReadOptional(step.targetPath)
			if rErr == nil && exists {
				if obj, pErr := ParseJSONObject(raw, step.key); pErr == nil {
					for _, dotKey := range step.createdKeys {
						DeleteMapPath(obj, strings.Split(dotKey, "."))
					}
					if len(obj) > 0 {
						outBytes, mErr := MarshalJSONObject(obj)
						if mErr != nil {
							return mErr
						}
						if err := writeAtomicFn(step.targetPath, outBytes, 0o600); err != nil {
							return fmt.Errorf("更新配置文件 %s 失败：%w", step.targetPath, err)
						}
						continue
					}
				}
			}
		}

		if err := fsutil.RemoveAllWithRetry(step.targetPath); err != nil {
			return fmt.Errorf("移除新建配置文件 %s 失败：%w", step.targetPath, err)
		}
	}

	if err := fsutil.RemoveAllWithRetry(backupDir); err != nil {
		return fmt.Errorf("清理备份目录 %s 失败：%w", backupDir, err)
	}
	if cfgHome := strings.TrimSpace(req.ConfigHome); cfgHome != "" && filepath.Clean(filepath.Dir(backupDir)) == filepath.Clean(cfgHome) {
		_ = os.Remove(cfgHome) // only removes if empty, ensuring zero-trace when created by onboarding
	}
	return nil
}
