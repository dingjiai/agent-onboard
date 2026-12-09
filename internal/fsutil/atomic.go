package fsutil

import (
	"os"
	"path/filepath"
)

// PrivateWriteReport is a lightweight transitional report retained until Wave 2 replaces internal/config.
type PrivateWriteReport struct {
	Hardened bool
	Warning  string
}

// AtomicWriteFile writes data to a temporary sibling file, syncs it, and atomically replaces path.
// If mode is 0, it defaults to 0o600.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	target := fixLongPlatformPath(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-onboard-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = RemoveAllWithRetry(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ReplaceFile(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// AtomicWritePrivateFile atomically writes a user-private file with 0600 permissions.
func AtomicWritePrivateFile(path string, data []byte, _ os.FileMode) error {
	return AtomicWriteFile(path, data, 0o600)
}

// AtomicWritePrivateFileWithReport delegates to AtomicWriteFile with 0600 permissions.
func AtomicWritePrivateFileWithReport(path string, data []byte, _ os.FileMode) (PrivateWriteReport, error) {
	if err := AtomicWriteFile(path, data, 0o600); err != nil {
		return PrivateWriteReport{}, err
	}
	return PrivateWriteReport{Hardened: true}, nil
}
