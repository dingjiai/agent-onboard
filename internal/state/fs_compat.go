package state

import (
	"os"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

// ErrAlreadyRunning aliases fsutil.ErrAlreadyRunning for Wave-2 ABI compatibility.
var ErrAlreadyRunning = fsutil.ErrAlreadyRunning

// InstanceLock aliases fsutil.InstanceLock for Wave-2 ABI compatibility.
type InstanceLock = fsutil.InstanceLock

// AcquireInstanceLock delegates single-instance locking directly to internal/fsutil.
func AcquireInstanceLock(appHome string) (release func(), err error) {
	lk, err := fsutil.AcquireInstanceLock(appHome)
	if err != nil {
		return nil, err
	}
	return func() { _ = lk.Release() }, nil
}

// AtomicWriteFile delegates atomic file writing directly to internal/fsutil.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	return fsutil.AtomicWriteFile(path, data, mode)
}

// AtomicWritePrivateFile delegates owner-private atomic file writing directly to internal/fsutil.
func AtomicWritePrivateFile(path string, data []byte, perm os.FileMode) error {
	return fsutil.AtomicWritePrivateFile(path, data, perm)
}

// AtomicWritePrivateFileWithReport delegates owner-private atomic file writing directly to internal/fsutil.
func AtomicWritePrivateFileWithReport(path string, data []byte, perm os.FileMode) (hardened bool, warnReason string, err error) {
	rep, err := fsutil.AtomicWritePrivateFileWithReport(path, data, perm)
	return rep.Hardened, rep.Warning, err
}

// ReplaceFile delegates atomic file replacement directly to internal/fsutil.
func ReplaceFile(source, target string) error {
	return fsutil.ReplaceFile(source, target)
}

// RetryFileOp delegates transient file-lock retry execution directly to internal/fsutil.
func RetryFileOp(fn func() error) error {
	return fsutil.RetryFileOp(fn)
}

// RenameWithRetry delegates retry-hardened file/directory rename directly to internal/fsutil.
func RenameWithRetry(oldpath, newpath string) error {
	return fsutil.RenameWithRetry(oldpath, newpath)
}

// RemoveAllWithRetry delegates retry-hardened recursive removal directly to internal/fsutil.
func RemoveAllWithRetry(path string) error {
	return fsutil.RemoveAllWithRetry(path)
}
