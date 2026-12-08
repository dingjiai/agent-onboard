//go:build windows

package state

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	moveFileReplaceExisting = 0x1
	moveFileWriteThrough    = 0x8
	winLongPathThreshold    = 248
)

var moveFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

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

// toExtendedWinPath converts a Windows path into extended-length \\?\ form
// (or \\?\UNC\ for UNC paths), cleaning relative segments and slashes first.
// Paths already starting with \\?\ or \\.\ are returned unchanged.
func toExtendedWinPath(path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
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
		return toExtendedWinPath(clean)
	}
	if !filepath.IsAbs(clean) {
		if abs, err := filepath.Abs(clean); err == nil && len(abs) >= winLongPathThreshold {
			return toExtendedWinPath(abs)
		}
	}
	return path
}

func clearReadOnlyAttr(pathPtr *uint16) {
	attrs, err := windows.GetFileAttributes(pathPtr)
	if err != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
		return
	}
	if (attrs & windows.FILE_ATTRIBUTE_READONLY) != 0 {
		newAttrs := attrs &^ windows.FILE_ATTRIBUTE_READONLY
		if newAttrs == 0 {
			newAttrs = windows.FILE_ATTRIBUTE_NORMAL
		}
		_ = windows.SetFileAttributes(pathPtr, newAttrs)
	}
}

// ReplaceFile atomically replaces target with source on Windows, retrying
// transient AV/indexer sharing or access-denied errors.
func ReplaceFile(source, target string) error {
	s, err := syscall.UTF16PtrFromString(fixLongWinPath(source))
	if err != nil {
		return err
	}
	t, err := syscall.UTF16PtrFromString(fixLongWinPath(target))
	if err != nil {
		return err
	}
	return RetryFileOp(func() error {
		clearReadOnlyAttr(t)
		r, _, callErr := moveFileEx.Call(
			uintptr(unsafe.Pointer(s)),
			uintptr(unsafe.Pointer(t)),
			moveFileReplaceExisting|moveFileWriteThrough,
		)
		if r == 0 {
			return callErr
		}
		return nil
	})
}
