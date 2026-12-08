//go:build windows

package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// assertPrivateFileACLByWellKnownSIDs verifies that path carries an explicit
// protected NTFS DACL granting FILE_ALL_ACCESS strictly to current TokenUser
// and LocalSystem (S-1-5-18), and explicitly forbids Builtin Users (S-1-5-32-545),
// Everyone (S-1-1-0), and Authenticated Users (S-1-5-11) purely via binary SIDs
// (never localized English account names, and never calling windows.LocalFree).
func assertPrivateFileACLByWellKnownSIDs(t *testing.T, path string) {
	t.Helper()

	// NOTE (NS-P0-2): windows.GetNamedSecurityInfo returns a Go-heap copy; NEVER LocalFree(sd).
	sd, err := windows.GetNamedSecurityInfo(
		fixLongWinPath(path),
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}

	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("sd.Control(%s): %v", path, err)
	}
	if (ctrl & windows.SE_DACL_PROTECTED) == 0 {
		t.Fatalf("%s: expected SE_DACL_PROTECTED bit set, got control=0x%x", path, ctrl)
	}

	dacl, defaulted, err := sd.DACL()
	if err != nil {
		t.Fatalf("sd.DACL(%s): %v", path, err)
	}
	if dacl == nil || defaulted {
		t.Fatalf("%s: expected explicit non-defaulted DACL, got dacl=%v defaulted=%v", path, dacl, defaulted)
	}

	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	userSID := tokenUser.User.Sid
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		t.Fatalf("StringToSid(S-1-5-18): %v", err)
	}

	expectedSIDs := []*windows.SID{userSID}
	if !userSID.Equals(systemSID) {
		expectedSIDs = append(expectedSIDs, systemSID)
	}

	forbiddenSIDStrings := []string{
		"S-1-5-32-545", // BUILTIN\Users (SID-only, locale-independent)
		"S-1-1-0",      // Everyone / World
		"S-1-5-11",     // Authenticated Users
	}
	forbiddenSIDs := make([]*windows.SID, 0, len(forbiddenSIDStrings))
	for _, s := range forbiddenSIDStrings {
		parsed, err := windows.StringToSid(s)
		if err != nil {
			t.Fatalf("StringToSid(%s): %v", s, err)
		}
		forbiddenSIDs = append(forbiddenSIDs, parsed)
	}

	if int(dacl.AceCount) != len(expectedSIDs) {
		t.Fatalf("%s: expected exactly %d ACE(s), got %d", path, len(expectedSIDs), dacl.AceCount)
	}

	matched := make([]bool, len(expectedSIDs))
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatalf("GetAce(%s, %d): %v", path, i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("%s: ACE %d unexpected AceType=0x%x", path, i, ace.Header.AceType)
		}
		if (ace.Header.AceFlags & windows.INHERITED_ACE) != 0 {
			t.Fatalf("%s: ACE %d unexpectedly marked INHERITED_ACE (flags=0x%x)", path, i, ace.Header.AceFlags)
		}
		if ace.Mask != fileAllAccess {
			t.Fatalf("%s: ACE %d mask=0x%x, want 0x%x", path, i, ace.Mask, fileAllAccess)
		}

		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		for idx, fSID := range forbiddenSIDs {
			if sid.Equals(fSID) {
				t.Fatalf("%s: forbidden Well-Known SID %s present in DACL", path, forbiddenSIDStrings[idx])
			}
		}

		foundExpected := false
		for idx, exp := range expectedSIDs {
			if sid.Equals(exp) {
				matched[idx] = true
				foundExpected = true
				break
			}
		}
		if !foundExpected {
			t.Fatalf("%s: unexpected SID %s in DACL", path, sid.String())
		}
	}

	for idx, ok := range matched {
		if !ok {
			t.Fatalf("%s: missing expected SID %s in DACL", path, expectedSIDs[idx].String())
		}
	}
}

func TestAtomicWritePrivateFileNTFSACLAndLifecycle(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "private-lifecycle")
	target := filepath.Join(workDir, "auth.json")
	secret1 := []byte("{\"OPENAI_API_KEY\":\"sk-first-secret\"}\n")
	secret2 := []byte("{\"OPENAI_API_KEY\":\"sk-second-secret\"}\n")

	rep, err := AtomicWritePrivateFileWithReport(target, secret1, 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport initial: %v", err)
	}
	if !rep.Hardened || rep.Warning != "" || rep.OwnerMismatch {
		t.Fatalf("expected clean NTFS hardening, got %+v", rep)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, secret1) {
		t.Fatalf("initial content mismatch: err=%v got=%q", err, got)
	}
	assertPrivateFileACLByWellKnownSIDs(t, target)

	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "auth.json" {
		t.Fatalf("unexpected directory entries after atomic private write: %v", entries)
	}

	if err := AtomicWritePrivateFile(target, secret2, 0o600); err != nil {
		t.Fatalf("AtomicWritePrivateFile overwrite: %v", err)
	}
	got2, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got2, secret2) {
		t.Fatalf("overwrite content mismatch: err=%v got=%q", err, got2)
	}
	assertPrivateFileACLByWellKnownSIDs(t, target)

	if err := os.RemoveAll(workDir); err != nil {
		t.Fatalf("os.RemoveAll on hardened dir failed: %v", err)
	}
}

func TestAtomicWritePrivateFileZeroPlaintextExposureBeforeACL(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "auth.json")
	secret := []byte("{\"OPENAI_API_KEY\":\"sk-zero-window-secret\"}\n")

	origApply := applyPrivateFileACLFn
	t.Cleanup(func() { applyPrivateFileACLFn = origApply })

	called := false
	applyPrivateFileACLFn = func(tmpPath string) error {
		called = true
		info, err := os.Stat(tmpPath)
		if err != nil {
			t.Fatalf("Stat(%s) during ACL apply: %v", tmpPath, err)
		}
		if info.Size() != 0 {
			t.Fatalf("plaintext exposure window: temp file size=%d before ACL applied, want 0", info.Size())
		}
		return origApply(tmpPath)
	}

	rep, err := AtomicWritePrivateFileWithReport(target, secret, 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport: %v", err)
	}
	if !called || !rep.Hardened || rep.Warning != "" {
		t.Fatalf("expected called=true hardened=true warn='', got called=%v rep=%+v", called, rep)
	}
	assertPrivateFileACLByWellKnownSIDs(t, target)
}

func TestAtomicWritePrivateFileNonNTFSAndSMBDegradeNonFatally(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.toml")
	payload := []byte("model = \"gpt-5\"\n")

	origVol := volumeSupportsACLFn
	origApply := applyPrivateFileACLFn
	t.Cleanup(func() {
		volumeSupportsACLFn = origVol
		applyPrivateFileACLFn = origApply
	})

	// 1. exFAT / non-NTFS lacking FILE_PERSISTENT_ACLS.
	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return false, "exFAT", nil
	}
	applyPrivateFileACLFn = func(_ string) error {
		t.Fatalf("applyPrivateFileACLFn must not run when volume lacks FILE_PERSISTENT_ACLS")
		return nil
	}

	rep1, err := AtomicWritePrivateFileWithReport(target, payload, 0o600)
	if err != nil {
		t.Fatalf("exFAT write failed: %v", err)
	}
	if rep1.Hardened || !strings.Contains(rep1.Warning, "exFAT") {
		t.Fatalf("expected Hardened=false with exFAT warning, got %+v", rep1)
	}

	// 2. WSL 9P / volume probe error.
	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return false, "", windows.ERROR_NOT_SUPPORTED
	}
	rep2, err := AtomicWritePrivateFileWithReport(target, payload, 0o600)
	if err != nil {
		t.Fatalf("WSL-9P volume probe error write failed: %v", err)
	}
	if rep2.Hardened || rep2.Warning == "" {
		t.Fatalf("expected Hardened=false and non-empty warning, got %+v", rep2)
	}

	// 3. SMB / FUSE share where SetNamedSecurityInfo fails.
	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return true, "SMB", nil
	}
	applyPrivateFileACLFn = func(_ string) error {
		return windows.ERROR_NOT_SUPPORTED
	}
	rep3, err := AtomicWritePrivateFileWithReport(target, payload, 0o600)
	if err != nil {
		t.Fatalf("SMB SetNamedSecurityInfo error write failed: %v", err)
	}
	if rep3.Hardened || !strings.Contains(rep3.Warning, "config.toml") {
		t.Fatalf("expected Hardened=false mentioning config.toml, got %+v", rep3)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("written payload mismatch: err=%v got=%q", err, got)
	}
}

func TestSeparateAdminParentOwnerSIDMismatchWarning(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "config.toml")

	origOwnerFn := dirOwnerSIDFn
	origTokenFn := currentTokenUserFn
	t.Cleanup(func() {
		dirOwnerSIDFn = origOwnerFn
		currentTokenUserFn = origTokenFn
	})

	// Real current process token against temp dir must NOT report mismatch.
	if mismatch, warn := CheckParentOwnerMismatch(target); mismatch || warn != "" {
		t.Fatalf("unexpected mismatch on own temp dir: mismatch=%v warn=%q", mismatch, warn)
	}

	adminUserSID, err := windows.StringToSid("S-1-5-21-100000001-200000002-300000003-500")
	if err != nil {
		t.Fatal(err)
	}
	standardUserSID, err := windows.StringToSid("S-1-5-21-100000001-200000002-300000003-1002")
	if err != nil {
		t.Fatal(err)
	}
	adminsGroupSID, err := windows.StringToSid("S-1-5-32-544")
	if err != nil {
		t.Fatal(err)
	}
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: Elevated separate admin (TokenUser = -500) writing into standard user's profile (-1002) -> MISMATCH!
	currentTokenUserFn = func() (*windows.SID, bool, error) {
		return adminUserSID, true, nil
	}
	dirOwnerSIDFn = func(_ string) (*windows.SID, error) {
		return standardUserSID, nil
	}
	mismatch, warn := CheckParentOwnerMismatch(target)
	if !mismatch || !strings.Contains(warn, standardUserSID.String()) || !strings.Contains(warn, adminUserSID.String()) {
		t.Fatalf("expected separate-admin owner mismatch warning with both SIDs, got mismatch=%v warn=%q", mismatch, warn)
	}

	// Restore real currentTokenUserFn for buildPrivateFileDACL while keeping simulated separate owner on dirOwnerSIDFn.
	currentTokenUserFn = origTokenFn
	dirOwnerSIDFn = func(_ string) (*windows.SID, error) {
		return standardUserSID, nil
	}
	rep, err := AtomicWritePrivateFileWithReport(target, []byte("model = \"gpt-5\"\n"), 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport with owner mismatch: %v", err)
	}
	if !rep.Hardened || !rep.OwnerMismatch || !strings.Contains(rep.Warning, standardUserSID.String()) {
		t.Fatalf("expected Hardened=true OwnerMismatch=true Warning!=empty, got %+v", rep)
	}

	// Case 2: Same-user split-token UAC elevation where directory owner is BUILTIN\Administrators (S-1-5-32-544) -> NO mismatch.
	currentTokenUserFn = func() (*windows.SID, bool, error) {
		return adminUserSID, true, nil
	}
	dirOwnerSIDFn = func(_ string) (*windows.SID, error) {
		return adminsGroupSID, nil
	}
	if mismatch, warn := CheckDirOwnerMismatch(dir); mismatch || warn != "" {
		t.Fatalf("elevated BUILTIN\\Administrators dir owner must not false-positive: mismatch=%v warn=%q", mismatch, warn)
	}

	// Case 3: SYSTEM-owned directory (S-1-5-18) -> NO mismatch.
	dirOwnerSIDFn = func(_ string) (*windows.SID, error) {
		return systemSID, nil
	}
	if mismatch, warn := CheckDirOwnerMismatch(dir); mismatch || warn != "" {
		t.Fatalf("SYSTEM dir owner must not false-positive: mismatch=%v warn=%q", mismatch, warn)
	}
}

func TestWindowsTransientLockReplaceReadOnlyLongPathAndShortPath(t *testing.T) {
	// 1. Transient lock error classification.
	transient := []error{
		windows.ERROR_ACCESS_DENIED,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_LOCK_VIOLATION,
		windows.ERROR_DIR_NOT_EMPTY,
		windows.ERROR_DELETE_PENDING,
		windows.ERROR_USER_MAPPED_FILE,
		&os.PathError{Op: "remove", Path: `C:\tmp\foo`, Err: windows.ERROR_SHARING_VIOLATION},
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: windows.ERROR_ACCESS_DENIED},
		fmt.Errorf("wrapped: %w", windows.ERROR_USER_MAPPED_FILE),
	}
	for _, err := range transient {
		if !isTransientFileLockErr(err) {
			t.Fatalf("expected transient classification for %v", err)
		}
	}
	for _, err := range []error{nil, windows.ERROR_FILE_NOT_FOUND, os.ErrNotExist} {
		if isTransientFileLockErr(err) {
			t.Fatalf("expected non-transient classification for %v", err)
		}
	}

	// 2. Extended path helpers.
	if got := toExtendedWinPath(`C:/foo/bar/../baz.json`); got != `\\?\C:\foo\baz.json` {
		t.Fatalf("toExtendedWinPath = %q", got)
	}
	if got := toExtendedWinPath(`\\server\share\a\..\b`); got != `\\?\UNC\server\share\b` {
		t.Fatalf("toExtendedWinPath UNC = %q", got)
	}

	// 3. ReplaceFile overwrites FILE_ATTRIBUTE_READONLY target cleanly via windows.MoveFileEx.
	base := t.TempDir()
	roTarget := filepath.Join(base, "readonly.json")
	roSource := filepath.Join(base, "source.tmp")
	if err := os.WriteFile(roTarget, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	roPtr, err := windows.UTF16PtrFromString(roTarget)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(roPtr, windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatalf("SetFileAttributes(READONLY): %v", err)
	}
	t.Cleanup(func() { clearReadOnlyAttr(roPtr) })

	if err := os.WriteFile(roSource, []byte("new-via-movefileex"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceFile(roSource, roTarget); err != nil {
		t.Fatalf("ReplaceFile on read-only target: %v", err)
	}
	if got, err := os.ReadFile(roTarget); err != nil || string(got) != "new-via-movefileex" {
		t.Fatalf("read-only ReplaceFile content = %q, err=%v", string(got), err)
	}

	// 4. >260-char long path support across AtomicWritePrivateFileWithReport, ReplaceFile,
	// EnsureStrictDescendant, and RemoveStrictDescendant.
	seg := strings.Repeat("d", 48)
	longRoot := filepath.Join(base, "long-root")
	longSub := longRoot
	for len(longSub) < 280 {
		longSub = filepath.Join(longSub, seg)
	}
	if err := os.MkdirAll(fixLongWinPath(longSub), 0o700); err != nil {
		t.Fatalf("MkdirAll(longSub len=%d): %v", len(longSub), err)
	}
	longAuth := filepath.Join(longSub, "auth.json")
	rep, err := AtomicWritePrivateFileWithReport(longAuth, []byte("{\"k\":\"v\"}\n"), 0o600)
	if err != nil || !rep.Hardened {
		t.Fatalf("long-path AtomicWritePrivateFileWithReport(len=%d): rep=%+v err=%v", len(longAuth), rep, err)
	}
	assertPrivateFileACLByWellKnownSIDs(t, longAuth)

	if exists, err := EnsureStrictDescendant(longRoot, longSub); err != nil || !exists {
		t.Fatalf("long-path EnsureStrictDescendant(len=%d) = (%v, %v)", len(longSub), exists, err)
	}
	if err := RemoveStrictDescendant(longRoot, filepath.Join(longRoot, seg)); err != nil {
		t.Fatalf("long-path RemoveStrictDescendant: %v", err)
	}
	if exists, err := EnsureStrictDescendant(longRoot, longSub); err != nil || exists {
		t.Fatalf("post-delete long-path EnsureStrictDescendant = (%v, %v), want (false, nil)", exists, err)
	}

	// 5. Windows named mutex leaves zero files on disk and normalizes case/slash/relative variants.
	lockHome := filepath.Join(base, "Win Lock Home Spaces")
	if err := os.MkdirAll(lockHome, 0o700); err != nil {
		t.Fatal(err)
	}
	lk, err := AcquireInstanceLock(lockHome)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer func() { _ = lk.Release() }()
	if entries, err := os.ReadDir(lockHome); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero files on disk for Windows mutex lock, entries=%v err=%v", entries, err)
	}
	if lk2, err := AcquireInstanceLock(strings.ToUpper(lockHome) + `\`); !errors.Is(err, ErrAlreadyRunning) {
		if lk2 != nil {
			_ = lk2.Release()
		}
		t.Fatalf("expected ErrAlreadyRunning for uppercase/trailing-slash path, got %v", err)
	}

	// 6. 8.3 short-path vs long-path equivalence in EnsureStrictDescendant, SamePath, and InstanceLock!
	longParent := filepath.Join(base, "Long Workspace Folder Name For ShortPath")
	longChild := filepath.Join(longParent, "Managed Subdir With Spaces")
	if err := os.MkdirAll(longChild, 0o700); err != nil {
		t.Fatal(err)
	}
	shortParent := tryTestShortPath(longParent)
	shortChild := tryTestShortPath(longChild)
	if shortParent != "" && !strings.EqualFold(shortParent, longParent) {
		if !SamePath(shortParent, longParent) {
			t.Fatalf("expected SamePath(%q, %q) == true", shortParent, longParent)
		}
		// Short root with long target -> valid strict descendant.
		if exists, err := EnsureStrictDescendant(shortParent, longChild); err != nil || !exists {
			t.Fatalf("EnsureStrictDescendant(shortParent=%q, longChild=%q) = (%v, %v), want (true, nil)", shortParent, longChild, exists, err)
		}
		// Long root with short target -> valid strict descendant.
		if shortChild != "" {
			if exists, err := EnsureStrictDescendant(longParent, shortChild); err != nil || !exists {
				t.Fatalf("EnsureStrictDescendant(longParent=%q, shortChild=%q) = (%v, %v), want (true, nil)", longParent, shortChild, exists, err)
			}
		}
		// Short root vs long root (root == target!) -> MUST still be rejected!
		if _, err := EnsureStrictDescendant(shortParent, longParent); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("EnsureStrictDescendant(shortParent, longParent) must reject root==target, got %v", err)
		}
		// Deleted child under short root vs long target -> (false, nil).
		deletedUnderLong := filepath.Join(longParent, "already-deleted-node")
		if exists, err := EnsureStrictDescendant(shortParent, deletedUnderLong); err != nil || exists {
			t.Fatalf("EnsureStrictDescendant(shortParent, deletedUnderLong) = (%v, %v), want (false, nil)", exists, err)
		}
	} else {
		t.Logf("8.3 short-name generation is disabled on temp volume (%s); verified resolveLongPlatformPath identity fallback", longParent)
		if got := resolveLongPlatformPath(longParent); !strings.EqualFold(got, normalizeComparablePath(longParent)) {
			t.Fatalf("resolveLongPlatformPath(%q) = %q", longParent, got)
		}
	}
}

func tryTestShortPath(path string) string {
	ptr, err := windows.UTF16PtrFromString(toExtendedWinPath(path))
	if err != nil {
		return ""
	}
	buf := make([]uint16, 260)
	n, err := windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return ""
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return ""
		}
	}
	return stripExtendedPrefixForScan(windows.UTF16ToString(buf[:n]))
}
