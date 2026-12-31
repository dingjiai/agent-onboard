//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

const winLongPathThreshold = 248

func isTransientFileLockErr(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case windows.ERROR_ACCESS_DENIED,
			windows.ERROR_SHARING_VIOLATION,
			windows.ERROR_LOCK_VIOLATION,
			windows.ERROR_DIR_NOT_EMPTY,
			windows.ERROR_DELETE_PENDING,
			windows.ERROR_USER_MAPPED_FILE:
			return true
		}
	}
	return false
}

// ToExtendedWinPath converts a Windows path into extended-length \\?\ form
// (or \\?\UNC\ for UNC paths), cleaning relative segments and slashes first.
// Paths already starting with \\?\ or \\.\ are returned unchanged.
func ToExtendedWinPath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return trimmed
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	} else {
		abs = filepath.Clean(abs)
	}
	if strings.HasPrefix(abs, `\\?\`) || strings.HasPrefix(abs, `\\.\`) {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(abs, `\\`)
	}
	if len(abs) >= 2 && abs[1] == ':' {
		return `\\?\` + abs
	}
	return abs
}

// fixLongWinPath converts path to extended-length \\?\ form when its length
// reaches or exceeds 248 characters (matching Go stdlib os.fixLongPath).
func fixLongWinPath(path string) string {
	if path == "" || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	clean := filepath.Clean(path)
	if len(path) >= winLongPathThreshold || len(clean) >= winLongPathThreshold {
		return ToExtendedWinPath(clean)
	}
	if !filepath.IsAbs(clean) {
		if abs, err := filepath.Abs(clean); err == nil && len(abs) >= winLongPathThreshold {
			return ToExtendedWinPath(abs)
		}
	}
	return path
}

func fixLongPlatformPath(path string) string {
	return fixLongWinPath(path)
}

// resolveStrictExistingPath resolves symlinks, NTFS directory junctions, and
// 8.3 short names via GetFinalPathNameByHandle (Go's filepath.EvalSymlinks
// leaves ModeIrregular Windows junctions unresolved in some cases).
func resolveStrictExistingPath(path string) (string, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(
		ptr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if n >= uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
	}
	return windows.UTF16ToString(buf[:n]), nil
}

func clearReadOnlyWithAttrs(pathPtr *uint16, attrs uint32) {
	if (attrs & windows.FILE_ATTRIBUTE_READONLY) != 0 {
		newAttrs := attrs &^ windows.FILE_ATTRIBUTE_READONLY
		if newAttrs == 0 {
			newAttrs = windows.FILE_ATTRIBUTE_NORMAL
		}
		_ = windows.SetFileAttributes(pathPtr, newAttrs)
	}
}

func clearReadOnlyAttr(pathPtr *uint16) {
	attrs, err := windows.GetFileAttributes(pathPtr)
	if err != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
		return
	}
	clearReadOnlyWithAttrs(pathPtr, attrs)
}

func clearReadOnlyPath(path string) {
	root := fixLongWinPath(path)
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
		return
	}
	clearReadOnlyWithAttrs(ptr, attrs)
	if (attrs&windows.FILE_ATTRIBUTE_DIRECTORY) == 0 || (attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || p == root {
			return nil
		}
		pPtr, pErr := windows.UTF16PtrFromString(fixLongWinPath(p))
		if pErr != nil {
			return nil
		}
		pAttrs, aErr := windows.GetFileAttributes(pPtr)
		if aErr != nil || pAttrs == windows.INVALID_FILE_ATTRIBUTES {
			return nil
		}
		if (pAttrs & windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		clearReadOnlyWithAttrs(pPtr, pAttrs)
		return nil
	})
}

// DefaultDesktopDir resolves the active user's Desktop folder via KnownFolderPath,
// which transparently follows OneDrive Desktop redirection on Windows.
func DefaultDesktopDir() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", fmt.Errorf(i18n.T("定位 Windows 桌面目录失败：%w", "failed to locate Windows Desktop directory: %w"), err)
	}
	return dir, nil
}

// ReplaceFile atomically replaces target with source on Windows using
// golang.org/x/sys/windows.MoveFileEx, retrying transient AV/indexer sharing
// or access-denied errors.
func ReplaceFile(source, target string) error {
	fromPtr, err := windows.UTF16PtrFromString(fixLongWinPath(source))
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(fixLongWinPath(target))
	if err != nil {
		return err
	}
	return RetryFileOp(func() error {
		clearReadOnlyAttr(toPtr)
		return windows.MoveFileEx(
			fromPtr,
			toPtr,
			windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH,
		)
	})
}
