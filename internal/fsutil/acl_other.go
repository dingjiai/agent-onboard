//go:build !windows

package fsutil

import "os"

func atomicWritePrivateFileWithReport(path string, data []byte, perm os.FileMode) (PrivateWriteReport, error) {
	if perm == 0 {
		perm = 0o600
	}
	if err := AtomicWriteFile(path, data, perm); err != nil {
		return PrivateWriteReport{}, err
	}
	return PrivateWriteReport{Hardened: true}, nil
}

func checkDirOwnerMismatch(_ string) (bool, string) {
	return false, ""
}
