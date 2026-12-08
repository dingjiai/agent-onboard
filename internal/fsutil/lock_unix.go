//go:build !windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// InstanceLockFileName is the lockfile basename used inside appHome on Unix platforms.
const InstanceLockFileName = ".agent-onboard.lock"

// ErrAlreadyRunning indicates another agent-onboard instance already holds the
// single-instance lock for the same appHome directory.
var ErrAlreadyRunning = errors.New("另一个 agent-onboard 实例正在运行")

// InstanceLock represents an acquired single-instance process lock for an appHome directory.
type InstanceLock struct {
	file       *os.File
	lockPath   string
	once       sync.Once
	releaseErr error
}

// AcquireInstanceLock acquires an exclusive non-blocking flock on .agent-onboard.lock
// inside appHome using O_NOFOLLOW and immediate os.SameFile inode verification.
func AcquireInstanceLock(appHome string) (*InstanceLock, error) {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return nil, errors.New("appHome 不能为空")
	}
	cleanHome, err := filepath.Abs(trimmed)
	if err != nil {
		cleanHome = filepath.Clean(trimmed)
	}
	if err := os.MkdirAll(cleanHome, 0o700); err != nil {
		return nil, fmt.Errorf("创建实例锁目录失败：%w", err)
	}
	lockPath := filepath.Join(cleanHome, InstanceLockFileName)

	// Retry if a concurrent full-uninstall ReleaseAndUnlink unlinked/replaced the
	// lockfile between OpenFile and Flock.
	const maxOpenAttempts = 3
	for attempt := 0; attempt < maxOpenAttempts; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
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

		fStat, fErr := f.Stat()
		pathLstat, lErr := os.Lstat(lockPath)
		if fErr == nil && lErr == nil &&
			pathLstat.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 &&
			os.SameFile(fStat, pathLstat) {
			return &InstanceLock{
				file:     f,
				lockPath: lockPath,
			}, nil
		}

		// The file descriptor points to an unlinked or replaced inode; unlock, close, and retry.
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}

	return nil, errors.New("获取实例锁失败：锁文件在并发打开期间连续被替换")
}

// Release unlocks and closes the lockfile descriptor WITHOUT removing lockPath,
// preventing the classic POSIX flock + unlink race on normal operations.
func (l *InstanceLock) Release() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		if l.file != nil {
			_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
			l.releaseErr = l.file.Close()
			l.file = nil
		}
	})
	return l.releaseErr
}

// ReleaseAndUnlink unlinks lockPath while still holding LOCK_EX (verifying inode
// identity via os.SameFile first) before unlocking and closing the descriptor.
// Use exclusively during full uninstall teardown so os.Remove(appHome) never fails
// with ENOTEMPTY.
func (l *InstanceLock) ReleaseAndUnlink() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		if l.file == nil {
			return
		}
		var unlinkErr error
		fStat, fErr := l.file.Stat()
		pathLstat, lErr := os.Lstat(l.lockPath)
		if fErr == nil && lErr == nil && os.SameFile(fStat, pathLstat) {
			if err := os.Remove(l.lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				unlinkErr = err
			}
		}
		_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		closeErr := l.file.Close()
		l.file = nil
		if unlinkErr != nil {
			l.releaseErr = unlinkErr
		} else {
			l.releaseErr = closeErr
		}
	})
	return l.releaseErr
}
