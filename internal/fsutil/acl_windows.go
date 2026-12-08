//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// fileAllAccess grants full NTFS file permissions (FILE_ALL_ACCESS = 0x001F01FF),
// ensuring the owning user can read, overwrite, delete, and manage ACLs on private files.
const fileAllAccess windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x01FF

// Package-level hooks for deterministic unit testing of non-NTFS / SMB paths.
var (
	volumeSupportsACLFn   = windowsVolumeSupportsACL
	applyPrivateFileACLFn = windowsApplyPrivateFileACL
	currentTokenUserFn    = windowsCurrentTokenUserSID
)

func atomicWritePrivateFileWithReport(path string, data []byte, _ os.FileMode) (PrivateWriteReport, error) {
	target := fixLongWinPath(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return PrivateWriteReport{}, err
	}

	// Create a 0-byte sibling temp file BEFORE writing any secret bytes so there is
	// zero plaintext exposure window under inherited parent permissions.
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return PrivateWriteReport{}, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = RemoveAllWithRetry(tmpPath)
		}
	}()

	baseName := filepath.Base(path)
	var rep PrivateWriteReport

	supported, fsName, volErr := volumeSupportsACLFn(tmp)
	if volErr != nil {
		rep.Warning = fmt.Sprintf("无法检测目标卷 NTFS 权限支持（%v），已跳过 %s 的访问控制加固", volErr, baseName)
	} else if !supported {
		if fsName != "" {
			rep.Warning = fmt.Sprintf("目标卷文件系统（%s）不支持 NTFS 权限保护，已跳过 %s 的访问控制加固", fsName, baseName)
		} else {
			rep.Warning = fmt.Sprintf("目标卷不支持 NTFS 权限保护，已跳过 %s 的访问控制加固", baseName)
		}
	} else {
		if aclErr := applyPrivateFileACLFn(tmpPath); aclErr != nil {
			// Degrade non-fatally on exotic SMB/WSL-9P/FUSE shares rather than aborting user onboarding.
			rep.Warning = fmt.Sprintf("未能为 %s 应用 NTFS 访问控制保护（%v），已降级为常规写入", baseName, aclErr)
		} else {
			rep.Hardened = true
		}
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return PrivateWriteReport{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return PrivateWriteReport{}, err
	}
	if err := tmp.Close(); err != nil {
		return PrivateWriteReport{}, err
	}
	if err := ReplaceFile(tmpPath, target); err != nil {
		return PrivateWriteReport{}, err
	}
	cleanup = false
	return rep, nil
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
	// CRITICAL CRASH GUARD (NS-P0-2): NEVER call windows.LocalFree on dacl!
	// golang.org/x/sys/windows.ACLFromEntries already defers LocalFree internally
	// and returns a Go-heap copy.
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
	userSID, err := currentTokenUserFn()
	if err != nil {
		return nil, err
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

	// NOTE (NS-P0-2): windows.ACLFromEntries returns a Go-heap copy and frees the
	// underlying Win32 LocalAlloc buffer internally; NEVER call windows.LocalFree(dacl).
	dacl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return nil, fmt.Errorf("ACLFromEntries: %w", err)
	}
	return dacl, nil
}

func windowsCurrentTokenUserSID() (*windows.SID, error) {
	tok := windows.GetCurrentProcessToken()
	tokenUser, err := tok.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("GetTokenUser: %w", err)
	}
	if tokenUser.User.Sid == nil {
		return nil, errors.New("GetTokenUser returned nil SID")
	}
	return tokenUser.User.Sid, nil
}
