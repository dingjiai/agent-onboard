//go:build windows

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// fileAllAccess grants full NTFS file permissions (FILE_ALL_ACCESS = 0x001F01FF),
// ensuring the owning user can read, overwrite, delete, and manage ACLs on auth.json.
const fileAllAccess windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x01FF

// Package-level hooks for deterministic unit testing of non-NTFS / SMB degradation paths.
var (
	volumeSupportsACLFn   = windowsVolumeSupportsACL
	applyPrivateFileACLFn = windowsApplyPrivateFileACL
)

func atomicWritePrivateFileWithReport(path string, data []byte, _ os.FileMode) (bool, string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, "", err
	}

	// Create a 0-byte sibling temp file BEFORE writing any secret bytes so there is
	// zero plaintext exposure window under inherited parent permissions.
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return false, "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = RemoveAllWithRetry(tmpPath)
		}
	}()

	baseName := filepath.Base(path)
	hardened := false
	warnReason := ""

	supported, fsName, volErr := volumeSupportsACLFn(tmp)
	if volErr != nil {
		warnReason = fmt.Sprintf("无法检测目标卷 NTFS 权限支持（%v），已跳过 %s 的访问控制加固", volErr, baseName)
	} else if !supported {
		if fsName != "" {
			warnReason = fmt.Sprintf("目标卷文件系统（%s）不支持 NTFS 权限保护，已跳过 %s 的访问控制加固", fsName, baseName)
		} else {
			warnReason = fmt.Sprintf("目标卷不支持 NTFS 权限保护，已跳过 %s 的访问控制加固", baseName)
		}
	} else {
		if aclErr := applyPrivateFileACLFn(tmpPath); aclErr != nil {
			// Degrade non-fatally on exotic SMB/FUSE shares rather than aborting user onboarding.
			warnReason = fmt.Sprintf("未能为 %s 应用 NTFS 访问控制保护（%v），已降级为常规写入", baseName, aclErr)
		} else {
			hardened = true
		}
	}

	// Skip redundant os.Chmod on Windows once the explicit ACL path has been handled.
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, "", err
	}
	if err := tmp.Close(); err != nil {
		return false, "", err
	}
	if err := ReplaceFile(tmpPath, path); err != nil {
		return false, "", err
	}
	cleanup = false
	return hardened, warnReason, nil
}

func windowsVolumeSupportsACL(f *os.File) (bool, string, error) {
	var flags uint32
	fsBuf := make([]uint16, 64)
	err := windows.GetVolumeInformationByHandle(
		windows.Handle(f.Fd()),
		nil, 0,
		nil, nil,
		&flags,
		&fsBuf[0], uint32(len(fsBuf)),
	)
	if err != nil {
		return false, "", err
	}
	return (flags & windows.FILE_PERSISTENT_ACLS) != 0, windows.UTF16ToString(fsBuf), nil
}

func windowsApplyPrivateFileACL(tmpPath string) error {
	dacl, err := buildPrivateFileDACL()
	if err != nil {
		return err
	}
	targetPath := fixLongWinPath(tmpPath)
	return RetryFileOp(func() error {
		return windows.SetNamedSecurityInfo(
			targetPath,
			windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
			nil,
			nil,
			dacl,
			nil,
		)
	})
}

func buildPrivateFileDACL() (*windows.ACL, error) {
	// Use TokenUser (NOT TokenOwner) so UAC elevated split-token runs still grant
	// access to the real user account rather than BUILTIN\Administrators.
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("GetTokenUser: %w", err)
	}
	userSID := tokenUser.User.Sid
	if userSID == nil {
		return nil, errors.New("GetTokenUser returned nil SID")
	}

	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return nil, fmt.Errorf("CreateWellKnownSid(SYSTEM): %w", err)
	}

	entries := make([]windows.EXPLICIT_ACCESS, 0, 2)
	entries = append(entries, windows.EXPLICIT_ACCESS{
		AccessPermissions: fileAllAccess,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(userSID),
		},
	})
	if !userSID.Equals(systemSID) {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: fileAllAccess,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(systemSID),
			},
		})
	}

	dacl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return nil, fmt.Errorf("ACLFromEntries: %w", err)
	}
	return dacl, nil
}
