package state

import (
	"os"
	"time"
)

// fileOpRetryDelays defines the exponential backoff delays between retries for
// transient Windows antivirus/search-indexer file locks (8 total attempts, ~5.05s max).
var fileOpRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
	800 * time.Millisecond,
	1500 * time.Millisecond,
	2000 * time.Millisecond,
}

// isTransientFileLockFn is a package hook defaulting to the platform classifier.
var isTransientFileLockFn = isTransientFileLockErr

// RetryFileOp executes fn and retries with bounded exponential backoff when fn
// fails with a transient Windows file-lock/sharing error.
func RetryFileOp(fn func() error) error {
	if fn == nil {
		return nil
	}
	err := fn()
	if err == nil || !isTransientFileLockFn(err) {
		return err
	}
	for _, delay := range fileOpRetryDelays {
		time.Sleep(delay)
		err = fn()
		if err == nil || !isTransientFileLockFn(err) {
			return err
		}
	}
	return err
}

// RenameWithRetry wraps os.Rename with RetryFileOp for transient file-lock resilience.
func RenameWithRetry(oldpath, newpath string) error {
	return RetryFileOp(func() error {
		return os.Rename(oldpath, newpath)
	})
}

// RemoveAllWithRetry wraps os.RemoveAll with RetryFileOp for transient file-lock resilience.
func RemoveAllWithRetry(path string) error {
	return RetryFileOp(func() error {
		return os.RemoveAll(path)
	})
}
