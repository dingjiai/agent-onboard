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

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

const InstanceLockFileName = ".agent-onboard.lock"

var ErrAlreadyRunning = i18n.NewError("另一个 agent-onboard 实例正在运行", "another agent-onboard instance is already running")

type InstanceLock struct {
	handle     windows.Handle
	appHome    string
	once       sync.Once
	releaseErr error
}

func windowsMutexName(appHome string) string {
	abs, err := filepath.Abs(strings.TrimSpace(appHome))
	if err != nil {
		abs = filepath.Clean(strings.TrimSpace(appHome))
	}
	key := strings.ToLower(evalExistingPrefix(NormalizePath(abs)))
	sum := sha256.Sum256([]byte(key))
	return `Local\agent-onboard-` + hex.EncodeToString(sum[:8])
}

func AcquireInstanceLock(appHome string) (*InstanceLock, error) {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return nil, errors.New(i18n.T("appHome 不能为空", "appHome cannot be empty"))
	}
	absHome, err := filepath.Abs(trimmed)
	if err != nil {
		absHome = filepath.Clean(trimmed)
	}
	namePtr, err := windows.UTF16PtrFromString(windowsMutexName(absHome))
	if err != nil {
		return nil, fmt.Errorf(i18n.T("编码实例锁名称失败：%w", "failed to encode instance lock name: %w"), err)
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
		return nil, fmt.Errorf(i18n.T("创建实例互斥锁失败：%w", "failed to create instance mutex: %w"), createErr)
	}
	return &InstanceLock{handle: h, appHome: absHome}, nil
}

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

func (l *InstanceLock) ReleaseAndUnlink() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		var unlinkErr error
		if l.appHome != "" {
			lockPath := fixLongWinPath(filepath.Join(l.appHome, InstanceLockFileName))
			if err := RemoveAllWithRetry(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				unlinkErr = err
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
