//go:build !windows

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// AcquireInstanceLock acquires an exclusive non-blocking flock on a lockfile
// inside appHome so concurrent invocations targeting the same appHome are prevented.
func AcquireInstanceLock(appHome string) (release func(), err error) {
	cleanHome := strings.TrimSpace(appHome)
	if cleanHome == "" {
		return nil, errors.New("appHome 不能为空")
	}
	if err := os.MkdirAll(cleanHome, 0o700); err != nil {
		return nil, fmt.Errorf("创建实例锁目录失败：%w", err)
	}
	lockPath := filepath.Join(cleanHome, ".agent-onboard.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开实例锁文件失败：%w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("获取实例锁失败：%w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
			_ = os.Remove(lockPath)
		})
	}, nil
}
