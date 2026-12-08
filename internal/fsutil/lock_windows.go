//go:build windows

package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// InstanceLockFileName is the lockfile basename used inside appHome on Unix platforms.
const InstanceLockFileName = ".agent-onboard.lock"

// ErrAlreadyRunning indicates another agent-onboard instance already holds the
// single-instance lock for the same appHome directory.
var ErrAlreadyRunning = errors.New("另一个 agent-onboard 实例正在运行")

// InstanceLock represents an acquired single-instance process lock for an appHome directory.
type InstanceLock struct {
	handle     windows.Handle
	appHome    string
	once       sync.Once
	releaseErr error
}

func instanceLockHash(appHome string) string {
	trimmed := strings.TrimSpace(appHome)
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	canon, err := CanonicalizePath(abs)
	if err != nil || canon == "" {
		canon = normalizeComparablePath(abs)
	}
	key := strings.ToLower(canon)
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func windowsMutexName(appHome string) string {
	return `Local\agent-onboard-` + instanceLockHash(appHome)
}

// AcquireInstanceLock acquires a process-scoped named Win32 mutex derived from
// canonicalized appHome so concurrent invocations targeting the same appHome are
// prevented. The kernel automatically releases the mutex if the process exits or
// crashes, and zero lockfiles are written to disk.
func AcquireInstanceLock(appHome string) (*InstanceLock, error) {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return nil, errors.New("appHome 不能为空")
	}
	absHome, err := filepath.Abs(trimmed)
	if err != nil {
		absHome = filepath.Clean(trimmed)
	}
	namePtr, err := windows.UTF16PtrFromString(windowsMutexName(absHome))
	if err != nil {
		return nil, fmt.Errorf("编码实例锁名称失败：%w", err)
	}
	h, createErr := windows.CreateMutex(nil, false, namePtr)
	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, ErrAlreadyRunning
	}
	if createErr != nil {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, fmt.Errorf("创建实例互斥锁失败：%w", createErr)
	}
	return &InstanceLock{
		handle:  h,
		appHome: absHome,
	}, nil
}

// Release releases the single-instance lock. It is safe to call multiple times.
func (l *InstanceLock) Release() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		if l.handle != 0 {
			l.releaseErr = windows.CloseHandle(l.handle)
			l.handle = 0
		}
	})
	return l.releaseErr
}

// ReleaseAndUnlink removes any residual .agent-onboard.lock file inside appHome
// while still holding the mutex and then closes the mutex handle. Use exclusively
// during full uninstall teardown so os.Remove(appHome) never fails with ENOTEMPTY.
func (l *InstanceLock) ReleaseAndUnlink() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		var unlinkErr error
		if l.appHome != "" {
			lockPath := fixLongWinPath(filepath.Join(l.appHome, InstanceLockFileName))
			if info, err := os.Lstat(lockPath); err == nil {
				if info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 && info.Mode().IsRegular() {
					if rmErr := RemoveAllWithRetry(lockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
						unlinkErr = rmErr
					}
				}
			}
		}
		var closeErr error
		if l.handle != 0 {
			closeErr = windows.CloseHandle(l.handle)
			l.handle = 0
		}
		if unlinkErr != nil {
			l.releaseErr = unlinkErr
		} else {
			l.releaseErr = closeErr
		}
	})
	return l.releaseErr
}
