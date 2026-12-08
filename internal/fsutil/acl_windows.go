//go:build windows

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// fileAllAccess grants full NTFS file permissions (FILE_ALL_ACCESS = 0x001F01FF),
// ensuring the owning user can read, overwrite, delete, and manage ACLs on private files.
const fileAllAccess windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x01FF

// Package-level hooks for deterministic unit testing of non-NTFS / SMB / separate-admin paths.
var (
	volumeSupportsACLFn   = windowsVolumeSupportsACL
	applyPrivateFileACLFn = windowsApplyPrivateFileACL
	dirOwnerSIDFn         = windowsPathOwnerSID
	currentTokenUserFn    = windowsCurrentTokenUserInfo
)

func atomicWritePrivateFileWithReport(path string, data []byte, _ os.FileMode) (PrivateWriteReport, error) {
	rawDir := filepath.Dir(path)
	// Probe parent directory ownership BEFORE os.MkdirAll creates new directories under
	// the current process token, so separate-account UAC elevation targeting another
	// user's profile directory is accurately detected.
	ownerMismatch, ownerWarn := checkDirOwnerMismatch(rawDir)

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
	rep := PrivateWriteReport{
		OwnerMismatch: ownerMismatch,
	}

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

	if ownerMismatch && ownerWarn != "" {
		if rep.Warning == "" {
			rep.Warning = ownerWarn
		} else {
			rep.Warning = rep.Warning + "；" + ownerWarn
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
	userSID, _, err := currentTokenUserFn()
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

func windowsCurrentTokenUserInfo() (userSID *windows.SID, isAdminOrElevated bool, err error) {
	tok := windows.GetCurrentProcessToken()
	tokenUser, err := tok.GetTokenUser()
	if err != nil {
		return nil, false, fmt.Errorf("GetTokenUser: %w", err)
	}
	if tokenUser.User.Sid == nil {
		return nil, false, errors.New("GetTokenUser returned nil SID")
	}
	elevated := tok.IsElevated()
	if !elevated {
		if adminsSID, sidErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); sidErr == nil {
			if member, memErr := tok.IsMember(adminsSID); memErr == nil && member {
				elevated = true
			}
		}
	}
	return tokenUser.User.Sid, elevated, nil
}

func windowsPathOwnerSID(dirPath string) (*windows.SID, error) {
	// NOTE (NS-P0-2): windows.GetNamedSecurityInfo returns a self-relative
	// SECURITY_DESCRIPTOR on the Go heap; NEVER call windows.LocalFree(sd).
	sd, err := windows.GetNamedSecurityInfo(
		fixLongWinPath(dirPath),
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION,
	)
	if err != nil {
		return nil, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	if owner == nil {
		return nil, errors.New("security descriptor has nil owner SID")
	}
	return owner, nil
}

func deepestExistingDir(dirPath string) string {
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	} else {
		abs = filepath.Clean(abs)
	}
	cur := abs
	for {
		info, err := os.Stat(fixLongWinPath(cur))
		if err == nil && info.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur || parent == "." || parent == "" {
			return ""
		}
		cur = parent
	}
}

func checkDirOwnerMismatch(dirPath string) (bool, string) {
	existingDir := deepestExistingDir(dirPath)
	if existingDir == "" {
		return false, ""
	}
	userSID, isAdminOrElevated, err := currentTokenUserFn()
	if err != nil || userSID == nil {
		return false, ""
	}
	ownerSID, err := dirOwnerSIDFn(existingDir)
	if err != nil || ownerSID == nil {
		return false, ""
	}
	if ownerSID.Equals(userSID) {
		return false, ""
	}
	if systemSID, sErr := windows.CreateWellKnownSid(windows.WinLocalSystemSid); sErr == nil && ownerSID.Equals(systemSID) {
		return false, ""
	}
	// On Windows, directories created under an elevated split-token admin session
	// (including CI runners) have BUILTIN\Administrators (S-1-5-32-544) as default owner
	// even though TokenUser is the real logged-in user account.
	if isAdminOrElevated {
		if adminsSID, aErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid); aErr == nil && ownerSID.Equals(adminsSID) {
			return false, ""
		}
	}
	warn := fmt.Sprintf(
		"当前运行账户（%s）与目标目录所有者（%s）不一致（可能使用了独立管理员账户提权运行），加固后的私有配置文件可能导致原普通用户无法读取；建议退回目标用户普通权限重新运行",
		userSID.String(),
		ownerSID.String(),
	)
	return true, warn
}
