package fsutil

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// AtomicWriteFile writes data to a temporary sibling file, syncs it, and atomically replaces path.
// If mode is 0, it defaults to 0o600.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	target := fixLongPlatformPath(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-onboard-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = RemoveAllWithRetry(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ReplaceFile(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// SwapFileWithOld atomically swaps srcPath into dstPath by first moving an existing
// dstPath to dstPath+".old" and rolling back if replacement fails.
// Callers decide whether to remove the returned backupPath (e.g., Windows self-update
// keeps .old until next startup because the running executable is locked).
func SwapFileWithOld(srcPath, dstPath string, renameFn, replaceFn func(string, string) error, removeFn func(string) error) (string, error) {
	if renameFn == nil {
		renameFn = RenameWithRetry
	}
	if replaceFn == nil {
		replaceFn = ReplaceFile
	}
	if removeFn == nil {
		removeFn = RemoveAllWithRetry
	}
	backupPath := dstPath + ".old"
	_ = removeFn(backupPath)
	if err := renameFn(dstPath, backupPath); err != nil {
		return "", fmt.Errorf(i18n.T("备份旧版程序失败：%w", "failed to back up previous binary: %w"), err)
	}
	if err := replaceFn(srcPath, dstPath); err != nil {
		if rbErr := renameFn(backupPath, dstPath); rbErr != nil {
			_ = replaceFn(backupPath, dstPath)
		}
		return "", fmt.Errorf(i18n.T("写入新版程序失败：%w", "failed to write new binary: %w"), err)
	}
	return backupPath, nil
}
