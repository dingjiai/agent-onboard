//go:build windows

package state

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	moveFileReplaceExisting = 0x1
	moveFileWriteThrough    = 0x8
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
			windows.ERROR_LOCK_VIOLATION:
			return true
		}
	}
	return false
}

// ReplaceFile atomically replaces target with source on Windows, retrying
// transient AV/indexer sharing or access-denied errors.
func ReplaceFile(source, target string) error {
	s, err := syscall.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	t, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return RetryFileOp(func() error {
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
