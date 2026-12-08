package fsutil

import (
	"os"
	"path/filepath"
)

// PrivateWriteReport summarizes the access-control outcome of AtomicWritePrivateFileWithReport.
type PrivateWriteReport struct {
	// Hardened is true when owner-private access controls (0600 on Unix, or an
	// explicit protected NTFS DACL granting only current TokenUser + SYSTEM on
	// Windows) were applied before writing secret bytes.
	Hardened bool
	// Warning carries a non-fatal human-readable Chinese warning when ACL hardening
	// degraded (e.g. exFAT / WSL 9P / SMB) or when an elevated separate-admin
	// parent directory owner SID mismatch was detected.
	Warning string
	// OwnerMismatch is true on Windows when the current process TokenUser SID
	// differs from the target parent directory's owner SID (e.g. UAC elevation
	// under a separate administrator account).
	OwnerMismatch bool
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

// AtomicWritePrivateFileWithReport atomically writes a sensitive file (such as auth.json,
// config.toml, or manifest.json) with owner-private access controls. On Windows NTFS volumes
// it creates a 0-byte sibling temp file and applies an explicit protected DACL (current
// process TokenUser + SYSTEM only) before writing any secret bytes; on non-NTFS volumes or
// shares (exFAT, WSL 9P, SMB) where ACLs cannot be applied it degrades non-fatally and
// returns PrivateWriteReport{Hardened: false, Warning: ...}. On Unix it delegates to
// AtomicWriteFile enforcing perm (defaulting to 0o600 if zero).
func AtomicWritePrivateFileWithReport(path string, data []byte, perm os.FileMode) (PrivateWriteReport, error) {
	return atomicWritePrivateFileWithReport(path, data, perm)
}

// AtomicWritePrivateFile atomically writes a sensitive file with owner-private access controls,
// discarding non-fatal ACL degradation warnings.
func AtomicWritePrivateFile(path string, data []byte, perm os.FileMode) error {
	_, err := AtomicWritePrivateFileWithReport(path, data, perm)
	return err
}

// CheckParentOwnerMismatch checks whether the deepest existing ancestor directory of
// targetFilePath is owned by a Windows principal distinct from the current process
// TokenUser (such as running elevated via UAC under a separate administrator account).
// On non-Windows platforms it always returns (false, "").
func CheckParentOwnerMismatch(targetFilePath string) (mismatch bool, warning string) {
	if targetFilePath == "" {
		return false, ""
	}
	return checkDirOwnerMismatch(filepath.Dir(targetFilePath))
}

// CheckDirOwnerMismatch checks whether dirPath (or its deepest existing ancestor directory)
// is owned by a Windows principal distinct from the current process TokenUser.
// On non-Windows platforms it always returns (false, "").
func CheckDirOwnerMismatch(dirPath string) (mismatch bool, warning string) {
	return checkDirOwnerMismatch(dirPath)
}
