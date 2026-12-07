//go:build windows

package state

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// AcquireInstanceLock acquires a process-scoped named Win32 mutex derived from
// appHome so concurrent invocations targeting the same appHome are prevented.
// The kernel automatically releases the mutex if the process exits or crashes,
// and no lock files are written to disk.
func AcquireInstanceLock(appHome string) (release func(), err error) {
	if strings.TrimSpace(appHome) == "" {
		return nil, errors.New("appHome 不能为空")
	}
	namePtr, err := windows.UTF16PtrFromString(windowsMutexName(appHome))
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
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = windows.CloseHandle(h)
		})
	}, nil
}
