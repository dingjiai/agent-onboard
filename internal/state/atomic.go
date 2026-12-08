package state

import (
	"os"
	"path/filepath"
)

// AtomicWriteFile writes data to a temporary sibling file, syncs it, and atomically replaces path.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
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
			_ = os.Remove(tmpPath)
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
	if err := ReplaceFile(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// AtomicWritePrivateFileWithReport atomically writes a sensitive file (such as auth.json)
// with owner-private access controls. On Windows NTFS volumes it creates a 0-byte sibling
// temp file and applies an explicit protected DACL (current process TokenUser + SYSTEM only)
// before writing any secret bytes; on non-NTFS volumes or shares where ACLs cannot be applied
// it degrades non-fatally and returns hardened=false with a concise warning reason. On Unix it
// delegates to AtomicWriteFile enforcing perm (defaulting to 0o600 if zero).
func AtomicWritePrivateFileWithReport(path string, data []byte, perm os.FileMode) (hardened bool, warnReason string, err error) {
	return atomicWritePrivateFileWithReport(path, data, perm)
}

// AtomicWritePrivateFile atomically writes a sensitive file with owner-private access controls,
// discarding any non-fatal ACL hardening degradation warnings.
func AtomicWritePrivateFile(path string, data []byte, perm os.FileMode) error {
	_, _, err := AtomicWritePrivateFileWithReport(path, data, perm)
	return err
}
