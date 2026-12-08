package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	commitGuardHooksMu sync.RWMutex
	commitGuardEnterFn func()
	commitGuardExitFn  func()
)

// SetCommitGuardHooks registers optional enter/exit callbacks invoked around live multi-file
// configuration and manifest commits (`CommitMultiFileTx`, `PlanMultiFileRestore`, and
// `PlanMultiFileStagedRestore`). Wired at the Composition Root (`cmd/agent-onboard/main.go`)
// so 2nd-`Ctrl+C` waits (`UCI-3` / `RT-NEW-8`) protect active commits without upward import cycles.
func SetCommitGuardHooks(enter, exit func()) {
	commitGuardHooksMu.Lock()
	commitGuardEnterFn = enter
	commitGuardExitFn = exit
	commitGuardHooksMu.Unlock()
}

// EnterCommitGuard marks the start of an atomic multi-file configuration/manifest commit
// critical section using the registered hooks and returns an idempotent release closure.
func EnterCommitGuard() (release func()) {
	commitGuardHooksMu.RLock()
	enter := commitGuardEnterFn
	exit := commitGuardExitFn
	commitGuardHooksMu.RUnlock()
	if enter == nil && exit == nil {
		return func() {}
	}
	if enter != nil {
		enter()
	}
	return sync.OnceFunc(func() {
		if exit != nil {
			exit()
		}
	})
}

// FileFormat identifies the structured syntax of a managed config file.
type FileFormat string

const (
	FormatTOML FileFormat = "toml"
	FormatJSON FileFormat = "json"
)

// StagedFileWrite describes one pre-validated file mutation inside a MultiFileTxRequest.
type StagedFileWrite struct {
	BackupKey      string
	TargetPath     string
	Scope          TargetScope
	Private        bool
	OrigData       []byte
	OrigExisted    bool
	NewData        []byte
	ManagedEntries []ManagedEntry
	SkipWrite      bool // True when untouched on disk (e.g. .claude.json with pre-existing onboarding)
	KeepInManifest bool // True when ManagedEntries is non-empty OR a previous manifest entry exists
}

// MultiFileTxRequest bundles all inputs for an atomic multi-file configuration commit.
type MultiFileTxRequest struct {
	ConfigHome       string
	BackupDir        string
	ExistingManifest *BackupManifest
	Files            []StagedFileWrite
}

// MultiFileRestoreRequest configures two-phase validation and rollback-safe execution of Restore.
type MultiFileRestoreRequest struct {
	ClientDisplayName     string
	ConfigHome            string
	UserHome              string
	BackupDir             string
	Force                 bool
	FormatForKey          func(backupKey string) FileFormat
	DefaultPrivate        func(backupKey string) bool
	ExplicitPathOverrides map[string]string // Trusted in-memory struct field overrides only (never from manifest)
}

// ReadExistingManifest loads backupDir/manifest.json if present.
// Returns (nil, nil) if manifest.json does not exist, and fails closed with a UserError
// if manifest.json exists but is unreadable or corrupt (protecting original backups).
func ReadExistingManifest(backupDir, clientDisplayName string) (*BackupManifest, error) {
	m, err := ReadManifest(backupDir)
	if err == nil {
		return m, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	label := strings.TrimSpace(clientDisplayName)
	title := "检测到备份清单损坏或无法读取，已停止写入"
	if label != "" {
		title = fmt.Sprintf("读取 %s 备份清单失败，已停止写入配置", label)
	}
	return nil, &ui.UserError{
		Title: title,
		Cause: fmt.Sprintf("读取 %s 失败：%v（为防止覆盖首次备份快照已中止本次写入）。", filepath.Join(backupDir, ManifestFile), err),
		Fix: []string{
			"请先检查并妥善留存备份目录中的原始配置文件。",
			"确认原始备份无误后，请检查权限或修复/移走损坏的 manifest.json 再重试。",
		},
		Err: err,
	}
}

// CommitMultiFileTx atomically backs up first-touch originals, writes staged config files
// with memory rollback if a subsequent file or manifest write fails, and writes a scoped
// v2 manifest (omitting legacy target_path and carrying forward ManagedSHA256 on SkipWrite).
func CommitMultiFileTx(req MultiFileTxRequest) (*WriteResult, error) {
	if strings.TrimSpace(req.ConfigHome) == "" {
		return nil, errors.New("配置目录未指定")
	}
	if strings.TrimSpace(req.BackupDir) == "" {
		return nil, errors.New("备份目录未指定")
	}

	for _, f := range req.Files {
		if err := ValidateBackupKey(f.BackupKey); err != nil {
			return nil, err
		}
		if strings.TrimSpace(f.TargetPath) == "" {
			return nil, fmt.Errorf("文件 %s 的目标路径为空", f.BackupKey)
		}
		if err := VerifySafeTargetFile(f.TargetPath); err != nil {
			return nil, err
		}
	}

	releaseGuard := EnterCommitGuard()
	defer releaseGuard()

	if err := os.MkdirAll(req.ConfigHome, 0o700); err != nil {
		return nil, fmt.Errorf("创建配置目录失败：%w", err)
	}
	for _, f := range req.Files {
		if f.SkipWrite {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f.TargetPath), 0o700); err != nil {
			return nil, fmt.Errorf("创建 %s 所在目录失败：%w", f.BackupKey, err)
		}
	}

	inCrashRecovery := req.ExistingManifest == nil && HasPreCrashBackupDir(req.BackupDir)
	_, backupStatErr := os.Stat(req.BackupDir)
	cleanupBackupDir := req.ExistingManifest == nil && errors.Is(backupStatErr, os.ErrNotExist)
	defer func() {
		if cleanupBackupDir {
			_ = fsutil.RemoveAllWithRetry(req.BackupDir)
		}
	}()

	var warnings []string
	if !inCrashRecovery {
		for _, f := range req.Files {
			if f.SkipWrite {
				continue
			}
			warn, err := EnsureFileBackup(req.BackupDir, req.ExistingManifest, f.BackupKey, f.OrigData, f.OrigExisted, f.Private)
			if err != nil {
				return nil, err
			}
			warnings = AppendUniqueWarning(warnings, warn)
		}
	}

	var committed []StagedFileWrite
	var writtenPaths []string
	rollbackCommitted := func() {
		for i := len(committed) - 1; i >= 0; i-- {
			c := committed[i]
			RollbackFile(c.TargetPath, c.OrigData, c.OrigExisted, c.Private)
		}
	}

	for _, f := range req.Files {
		if f.SkipWrite {
			continue
		}
		if f.Private {
			_, warn, err := WritePrivateFile(f.TargetPath, f.NewData, 0o600)
			if err != nil {
				rollbackCommitted()
				return nil, fmt.Errorf("写入 %s 失败：%w", f.BackupKey, err)
			}
			warnings = AppendUniqueWarning(warnings, warn)
		} else {
			if err := WriteFileAtomic(f.TargetPath, f.NewData, 0o600); err != nil {
				rollbackCommitted()
				return nil, fmt.Errorf("写入 %s 失败：%w", f.BackupKey, err)
			}
		}
		committed = append(committed, f)
		writtenPaths = append(writtenPaths, f.TargetPath)
	}

	manifest := &BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files:         map[string]FileBackupRecord{},
	}
	if req.ExistingManifest != nil {
		for k, v := range req.ExistingManifest.Files {
			manifest.Files[k] = v
		}
	}

	for _, f := range req.Files {
		var prevRec *FileBackupRecord
		if req.ExistingManifest != nil {
			if rec, ok := req.ExistingManifest.Files[f.BackupKey]; ok {
				recCopy := rec
				prevRec = &recCopy
			}
		}

		if f.SkipWrite && !f.KeepInManifest && prevRec == nil {
			continue
		}

		origExistedFlag := f.OrigExisted
		if prevRec != nil {
			origExistedFlag = prevRec.OriginalExisted
		} else if inCrashRecovery {
			// Multi-file crash-recovery check (RT-NEW-8): only files backed up into req.BackupDir
			// before the interrupted run existed prior to onboarding.
			_, statErr := os.Lstat(filepath.Join(req.BackupDir, f.BackupKey))
			origExistedFlag = (statErr == nil)
		} else if req.ExistingManifest == nil {
			// Crash-recovery check (RT-NEW-8): if a backup file already existed on disk from an
			// interrupted prior run where manifest.json was not written, OriginalExisted was true.
			if _, statErr := os.Lstat(filepath.Join(req.BackupDir, f.BackupKey)); statErr == nil {
				origExistedFlag = true
			}
		}

		managedSHA := SHA256Hex(f.NewData)
		if f.SkipWrite {
			if prevRec != nil && prevRec.ManagedSHA256 != "" {
				managedSHA = prevRec.ManagedSHA256
			} else {
				managedSHA = SHA256Hex(f.OrigData)
			}
		}

		scope := f.Scope
		if scope == "" {
			scope = ScopeConfigHome
		}

		manifest.Files[f.BackupKey] = FileBackupRecord{
			TargetScope:     scope,
			TargetPath:      "", // Omitted in all new v2 manifests (UCI-2).
			Private:         f.Private,
			OriginalExisted: origExistedFlag,
			ManagedSHA256:   managedSHA,
			ManagedEntries:  f.ManagedEntries,
		}
	}

	manifestWarn, err := WriteManifestWithReport(req.BackupDir, manifest)
	if err != nil {
		rollbackCommitted()
		return nil, fmt.Errorf("写入恢复清单失败：%w", err)
	}
	warnings = AppendUniqueWarning(warnings, manifestWarn)
	cleanupBackupDir = false

	return &WriteResult{
		WrittenPaths: writtenPaths,
		BackupDir:    req.BackupDir,
		Warnings:     warnings,
	}, nil
}

// PlanMultiFileRestore executes Phase 1 (read-only manifest & tamper validation across all
// managed files) and returns a Phase 2 execution closure with multi-file rollback on mid-flight
// write failure and checked backupDir cleanup (CFG-P0-4).
func PlanMultiFileRestore(req MultiFileRestoreRequest) (func() error, error) {
	staged, err := PlanMultiFileStagedRestore(req)
	if err != nil {
		return nil, err
	}
	return func() error {
		releaseGuard := EnterCommitGuard()
		defer releaseGuard()

		rollback, err := staged.ApplyFiles()
		if err != nil {
			return err
		}
		if err := staged.UnlinkManifest(); err != nil {
			if rollback != nil {
				rollback()
			}
			return err
		}
		return staged.RemoveBackupDir()
	}, nil
}

// PlanMultiFileStagedRestore executes Phase 1 validation and returns a three-step
// StagedRestorePlan enabling cross-agent atomic Phase-2 rollback (A-NEW-2).
func PlanMultiFileStagedRestore(req MultiFileRestoreRequest) (*StagedRestorePlan, error) {
	if strings.TrimSpace(req.ConfigHome) == "" {
		if req.ClientDisplayName != "" {
			return nil, fmt.Errorf("%s 配置目录未指定", req.ClientDisplayName)
		}
		return nil, errors.New("配置目录未指定")
	}
	if strings.TrimSpace(req.BackupDir) == "" {
		return nil, errors.New("备份目录未指定")
	}

	m, err := ReadManifest(req.BackupDir)
	if err != nil {
		title := "未找到可还原的配置备份"
		fix := "如果你此前未通过 agent-onboard 写入过配置，无需还原。"
		if req.ClientDisplayName != "" {
			title = fmt.Sprintf("未找到可还原的 %s 配置备份", req.ClientDisplayName)
			fix = fmt.Sprintf("如果你此前未通过 agent-onboard 写入过 %s 配置，无需还原。", req.ClientDisplayName)
		}
		return nil, &ui.UserError{
			Title: title,
			Cause: fmt.Sprintf("目录 %s 中不存在有效的恢复清单。", req.BackupDir),
			Fix:   []string{fix},
			Err:   err,
		}
	}

	keys := make([]string, 0, len(m.Files))
	for k := range m.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	type plannedFileItem struct {
		backupKey  string
		targetPath string
		private    bool
		isNoop     bool
		jsonPlan   *JSONRestorePlan
		tomlPlan   *TOMLRestorePlan
	}
	items := make([]plannedFileItem, 0, len(keys))

	for _, name := range keys {
		rec := m.Files[name]
		if req.DefaultPrivate != nil && req.DefaultPrivate(name) {
			rec.Private = true
		}
		if override, ok := req.ExplicitPathOverrides[name]; ok && strings.TrimSpace(override) != "" {
			rec.TargetPath = filepath.Clean(strings.TrimSpace(override))
		}

		format := FormatJSON
		if req.FormatForKey != nil {
			format = req.FormatForKey(name)
		} else if strings.EqualFold(filepath.Ext(name), ".toml") {
			format = FormatTOML
		}

		// If an explicit in-memory struct field override (e.g. ClaudeWriter.StatePath in tests)
		// points outside normal scopes, resolve via VerifySafeTargetFile directly rather than untrusted manifest validation.
		hasTrustedOverride := false
		if override, ok := req.ExplicitPathOverrides[name]; ok && strings.TrimSpace(override) != "" {
			hasTrustedOverride = true
		}

		switch format {
		case FormatJSON:
			var jp *JSONRestorePlan
			if hasTrustedOverride {
				savedTP := rec.TargetPath
				if err := VerifySafeTargetFile(savedTP); err != nil {
					return nil, err
				}
				recNoTP := rec
				recNoTP.TargetPath = ""
				recNoTP.TargetScope = ScopeConfigHome
				jp, err = planJSONWithResolvedTarget(req.BackupDir, savedTP, name, recNoTP, m.SchemaVersion, req.Force)
			} else {
				jp, err = PlanJSONRestoreWithScope(req.BackupDir, req.ConfigHome, req.UserHome, name, rec, m.SchemaVersion, req.Force)
			}
			if err != nil {
				return nil, err
			}
			items = append(items, plannedFileItem{
				backupKey:  name,
				targetPath: jp.TargetPath,
				private:    jp.Private,
				isNoop:     jp.Action == JSONRestoreNoop,
				jsonPlan:   jp,
			})

		case FormatTOML:
			tp, err := PlanTOMLRestoreWithScope(req.BackupDir, req.ConfigHome, req.UserHome, name, rec, m.SchemaVersion, req.Force)
			if err != nil {
				return nil, err
			}
			items = append(items, plannedFileItem{
				backupKey:  name,
				targetPath: tp.TargetPath,
				private:    tp.Private,
				isNoop:     tp.Action == TOMLRestoreNoop,
				tomlPlan:   tp,
			})

		default:
			return nil, fmt.Errorf("不支持的配置文件格式 %q（%s）", format, name)
		}
	}

	applyFiles := func() (func(), error) {
		releaseGuard := EnterCommitGuard()
		defer releaseGuard()

		type undoEntry struct {
			targetPath string
			preBytes   []byte
			preExisted bool
			private    bool
		}
		var undoStack []undoEntry
		rollbackRestored := func() {
			for i := len(undoStack) - 1; i >= 0; i-- {
				u := undoStack[i]
				RollbackFile(u.targetPath, u.preBytes, u.preExisted, u.private)
			}
		}

		for _, item := range items {
			if item.isNoop {
				continue
			}
			preBytes, preExisted, err := ReadOptional(item.targetPath)
			if err != nil {
				rollbackRestored()
				return nil, fmt.Errorf("还原前读取 %s 失败：%w", item.backupKey, err)
			}

			if item.jsonPlan != nil {
				err = ExecuteJSONRestorePlan(item.jsonPlan)
			} else {
				err = ExecuteTOMLRestorePlan(item.tomlPlan)
			}
			if err != nil {
				rollbackRestored()
				return nil, err
			}
			undoStack = append(undoStack, undoEntry{
				targetPath: item.targetPath,
				preBytes:   preBytes,
				preExisted: preExisted,
				private:    item.private,
			})
		}
		return rollbackRestored, nil
	}

	unlinkManifest := func() error {
		releaseGuard := EnterCommitGuard()
		defer releaseGuard()

		manifestPath := filepath.Join(req.BackupDir, ManifestFile)
		if err := fsutil.RetryFileOp(func() error {
			rmErr := os.Remove(manifestPath)
			if errors.Is(rmErr, os.ErrNotExist) {
				return nil
			}
			return rmErr
		}); err != nil {
			return fmt.Errorf("清理恢复清单 %s 失败：%w", manifestPath, err)
		}
		return nil
	}

	anyConfigHomeExisted := false
	for _, rec := range m.Files {
		if (rec.TargetScope == "" || rec.TargetScope == ScopeConfigHome) && rec.OriginalExisted {
			anyConfigHomeExisted = true
			break
		}
	}

	removeBackupDir := func() error {
		releaseGuard := EnterCommitGuard()
		defer releaseGuard()

		if err := fsutil.RemoveAllWithRetry(req.BackupDir); err != nil {
			return fmt.Errorf("清理备份目录 %s 失败：%w", req.BackupDir, err)
		}
		if !anyConfigHomeExisted {
			// Best-effort zero-trace removal of a newly-created empty ConfigHome (e.g. ~/.codex or ~/.claude).
			// os.Remove only removes an empty directory, leaving any CLI session/history or user files untouched.
			_ = os.Remove(req.ConfigHome)
		}
		return nil
	}

	return &StagedRestorePlan{
		ApplyFiles:      applyFiles,
		UnlinkManifest:  unlinkManifest,
		RemoveBackupDir: removeBackupDir,
	}, nil
}

// planJSONWithResolvedTarget runs PlanJSONRestore against an explicit trusted in-memory targetPath
// (such as ClaudeWriter.StatePath set directly by a caller/test).
func planJSONWithResolvedTarget(backupDir, targetPath, backupKey string, rec FileBackupRecord, schemaVersion int, force bool) (*JSONRestorePlan, error) {
	dir := filepath.Dir(targetPath)
	base := filepath.Base(targetPath)
	if !sameBaseName(base, backupKey) {
		return nil, fmt.Errorf("覆盖状态路径文件名 %q 与备份键 %q 不匹配", base, backupKey)
	}
	return PlanJSONRestoreWithScope(backupDir, dir, "", backupKey, rec, schemaVersion, force)
}
