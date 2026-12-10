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

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const InstanceLockFileName = ".agent-onboard.lock"

var ErrAlreadyRunning = i18n.NewError("另一个 agent-onboard 实例正在运行", "another agent-onboard instance is already running")

type InstanceLock struct {
	file       *os.File
	lockPath   string
	once       sync.Once
	releaseErr error
}

func AcquireInstanceLock(appHome string) (*InstanceLock, error) {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return nil, errors.New(i18n.T("appHome 不能为空", "appHome cannot be empty"))
	}
	cleanHome, err := filepath.Abs(trimmed)
	if err != nil {
		cleanHome = filepath.Clean(trimmed)
	}
	if err := os.MkdirAll(cleanHome, 0o700); err != nil {
		return nil, fmt.Errorf(i18n.T("创建实例锁目录失败：%w", "failed to create instance lock directory: %w"), err)
	}
	lockPath := filepath.Join(cleanHome, InstanceLockFileName)

	for attempt := 0; attempt < 3; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf(i18n.T("打开实例锁文件失败：%w", "failed to open instance lock file: %w"), err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
				return nil, ErrAlreadyRunning
			}
			return nil, fmt.Errorf(i18n.T("获取实例锁失败：%w", "failed to acquire instance lock: %w"), err)
		}
		fStat, fErr := f.Stat()
		pStat, pErr := os.Stat(lockPath)
		if fErr == nil && pErr == nil && os.SameFile(fStat, pStat) {
			return &InstanceLock{file: f, lockPath: lockPath}, nil
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return nil, errors.New(i18n.T("获取实例锁失败：锁文件并发竞争超时", "failed to acquire instance lock: lock file contention timed out"))
}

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
		pStat, pErr := os.Stat(l.lockPath)
		if fErr == nil && pErr == nil && os.SameFile(fStat, pStat) {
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
