package fsutil

import (
	"context"
	"os"
	"time"
)

// fileOpRetryDelays defines the exponential backoff delays between retries for
// transient Windows antivirus/search-indexer single-file locks (8 attempts, ~5.05s max).
var fileOpRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
	800 * time.Millisecond,
	1500 * time.Millisecond,
	2000 * time.Millisecond,
}

// dirOpRetryDelays defines a wider backoff schedule for whole-directory atomic
// swaps where real-time AV scanners inspect thousands of freshly extracted files
// (12 attempts, ~14.55s max).
var dirOpRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
	800 * time.Millisecond,
	1500 * time.Millisecond,
	2000 * time.Millisecond,
	2000 * time.Millisecond,
	2500 * time.Millisecond,
	2500 * time.Millisecond,
	2500 * time.Millisecond,
}

// isTransientFileLockFn is a package hook defaulting to the platform classifier.
var isTransientFileLockFn = isTransientFileLockErr

// RetryFileOp executes fn and retries with bounded exponential backoff when fn
// fails with a transient Windows file-lock or sharing-violation error.
func RetryFileOp(fn func() error) error {
	return RetryFileOpContext(context.Background(), fn)
}

// RetryFileOpContext executes fn and retries with bounded exponential backoff on
// transient file-lock errors, aborting early if ctx is canceled during backoff.
func RetryFileOpContext(ctx context.Context, fn func() error) error {
	return retryFileOpWithDelays(ctx, fileOpRetryDelays, fn)
}

func retryFileOpWithDelays(ctx context.Context, delays []time.Duration, fn func() error) error {
	if fn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := fn()
	if err == nil || !isTransientFileLockFn(err) {
		return err
	}
	for _, delay := range delays {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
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
		return os.Rename(fixLongPlatformPath(oldpath), fixLongPlatformPath(newpath))
	})
}

// RenameDirWithRetry wraps os.Rename with the wider directory-level backoff schedule
// to tolerate real-time AV scans across freshly extracted runtime/CLI trees.
func RenameDirWithRetry(oldpath, newpath string) error {
	return retryFileOpWithDelays(context.Background(), dirOpRetryDelays, func() error {
		return os.Rename(fixLongPlatformPath(oldpath), fixLongPlatformPath(newpath))
	})
}

// RemoveAllWithRetry wraps os.RemoveAll with RetryFileOp for transient file-lock resilience.
func RemoveAllWithRetry(path string) error {
	return RemoveAllWithRetryContext(context.Background(), path)
}

// RemoveAllWithRetryContext wraps os.RemoveAll with RetryFileOpContext so callers
// such as shutdown cleanup can bound retry wait time on persistently locked directories.
func RemoveAllWithRetryContext(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	target := fixLongPlatformPath(path)
	return RetryFileOpContext(ctx, func() error {
		err := os.RemoveAll(target)
		if err != nil {
			clearReadOnlyPath(target)
		}
		return err
	})
}
