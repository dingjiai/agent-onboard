package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const maxSymlinkHops = 16

func resolveSymlinkTarget(path string) (string, error) {
	cur := path
	for range maxSymlinkHops {
		info, err := os.Lstat(fixLongPlatformPath(cur))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cur, nil
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		linkTarget, err := os.Readlink(fixLongPlatformPath(cur))
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
		}
		cur = filepath.Clean(linkTarget)
	}
	return "", fmt.Errorf(i18n.T("符号链接层数过多或存在循环引用：%s", "too many symlink levels or circular symlink: %s"), path)
}

// AtomicWriteFile writes data to a temporary sibling file, syncs it, and atomically replaces path.
// If path is a symlink, it resolves the underlying target (up to 16 hops, supporting dangling links)
// so dotfiles symlinks are preserved. If mode is 0, it defaults to 0o600.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	resolved, err := resolveSymlinkTarget(path)
	if err != nil {
		return err
	}
	target := fixLongPlatformPath(resolved)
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

// RemoveFilePreservingSymlink removes path, or—when path is a symlink—removes the
// resolved underlying target file while preserving the symlink itself.
// Dangling symlinks and non-existent paths are treated as no-ops (nil).
func RemoveFilePreservingSymlink(path string) error {
	if path == "" {
		return nil
	}
	lp := fixLongPlatformPath(path)
	info, err := os.Lstat(lp)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return RemoveAllWithRetry(path)
	}
	resolved, err := resolveSymlinkTarget(path)
	if err != nil {
		return err
	}
	target := fixLongPlatformPath(resolved)
	if tInfo, sErr := os.Stat(target); sErr == nil {
		if tInfo.IsDir() {
			return fmt.Errorf(i18n.T("拒绝删除符号链接指向的目录：%s", "refusing to remove directory referenced by symlink: %s"), resolved)
		}
	} else if errors.Is(sErr, os.ErrNotExist) {
		return nil
	} else {
		return sErr
	}
	return RetryFileOp(func() error {
		rErr := os.Remove(target)
		if errors.Is(rErr, os.ErrNotExist) {
			return nil
		}
		if rErr != nil {
			clearReadOnlyPath(target)
		}
		return rErr
	})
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
