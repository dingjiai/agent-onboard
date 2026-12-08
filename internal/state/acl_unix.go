//go:build !windows

package state

import "os"

func atomicWritePrivateFileWithReport(path string, data []byte, perm os.FileMode) (bool, string, error) {
	if perm == 0 {
		perm = 0o600
	}
	if err := AtomicWriteFile(path, data, perm); err != nil {
		return false, "", err
	}
	return true, "", nil
}
