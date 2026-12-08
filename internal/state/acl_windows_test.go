//go:build windows

package state

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func assertPrivateFileACL(t *testing.T, path string) {
	t.Helper()

	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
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
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatalf("CreateWellKnownSid(SYSTEM): %v", err)
	}

	expectedSIDs := []*windows.SID{userSID}
	if !userSID.Equals(systemSID) {
		expectedSIDs = append(expectedSIDs, systemSID)
	}

	forbiddenTypes := []struct {
		name string
		kind windows.WELL_KNOWN_SID_TYPE
	}{
		{"Users", windows.WinBuiltinUsersSid},
		{"Authenticated Users", windows.WinAuthenticatedUserSid},
		{"Everyone", windows.WinWorldSid},
	}
	forbiddenSIDs := make([]struct {
		name string
		sid  *windows.SID
	}, 0, len(forbiddenTypes))
	for _, ft := range forbiddenTypes {
		s, err := windows.CreateWellKnownSid(ft.kind)
		if err != nil {
			t.Fatalf("CreateWellKnownSid(%s): %v", ft.name, err)
		}
		forbiddenSIDs = append(forbiddenSIDs, struct {
			name string
			sid  *windows.SID
		}{ft.name, s})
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
		if (ace.Header.AceFlags & windows.INHERITED_ACE) != 0 {
			t.Fatalf("%s: ACE %d unexpectedly marked INHERITED_ACE (flags=0x%x)", path, i, ace.Header.AceFlags)
		}
		if ace.Mask != fileAllAccess {
			t.Fatalf("%s: ACE %d mask=0x%x, want 0x%x", path, i, ace.Mask, fileAllAccess)
		}

		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		for _, f := range forbiddenSIDs {
			if sid.Equals(f.sid) {
				t.Fatalf("%s: forbidden SID %s (%s) found in DACL", path, f.name, sid.String())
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

	hardened, warnReason, err := AtomicWritePrivateFileWithReport(target, secret1, 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport initial: %v", err)
	}
	if !hardened || warnReason != "" {
		t.Fatalf("expected NTFS hardening success, got hardened=%v warn=%q", hardened, warnReason)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile initial: %v", err)
	}
	if !bytes.Equal(got, secret1) {
		t.Fatalf("initial content mismatch: got %q, want %q", got, secret1)
	}
	assertPrivateFileACL(t, target)

	// Ensure no leftover temp sibling files remain.
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "auth.json" {
		t.Fatalf("unexpected directory entries after atomic write: %v", entries)
	}

	// Repeated overwrite via convenience wrapper must succeed cleanly and preserve protected DACL.
	if err := AtomicWritePrivateFile(target, secret2, 0o600); err != nil {
		t.Fatalf("AtomicWritePrivateFile overwrite: %v", err)
	}
	got2, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile overwrite: %v", err)
	}
	if !bytes.Equal(got2, secret2) {
		t.Fatalf("overwrite content mismatch: got %q, want %q", got2, secret2)
	}
	assertPrivateFileACL(t, target)

	// Explicit os.RemoveAll must succeed cleanly as a normal user.
	if err := os.RemoveAll(workDir); err != nil {
		t.Fatalf("os.RemoveAll on hardened dir failed: %v", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("expected workDir removed, stat err=%v", err)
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

	hardened, warnReason, err := AtomicWritePrivateFileWithReport(target, secret, 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport: %v", err)
	}
	if !called {
		t.Fatalf("expected applyPrivateFileACLFn to be called")
	}
	if !hardened || warnReason != "" {
		t.Fatalf("expected hardened=true warn='', got hardened=%v warn=%q", hardened, warnReason)
	}
	assertPrivateFileACL(t, target)
}

func TestAtomicWritePrivateFileNonNTFSDegradesNonFatally(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "auth.json")
	payload := []byte("{\"OPENAI_API_KEY\":\"sk-fat32-degrade\"}\n")

	origVol := volumeSupportsACLFn
	origApply := applyPrivateFileACLFn
	t.Cleanup(func() {
		volumeSupportsACLFn = origVol
		applyPrivateFileACLFn = origApply
	})

	// Case 1: FILE_PERSISTENT_ACLS absent (FAT32 / exFAT).
	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return false, "exFAT", nil
	}
	applyPrivateFileACLFn = func(_ string) error {
		t.Fatalf("applyPrivateFileACLFn must not be called when volume lacks FILE_PERSISTENT_ACLS")
		return nil
	}

	hardened, warnReason, err := AtomicWritePrivateFileWithReport(target, payload, 0o600)
	if err != nil {
		t.Fatalf("expected non-fatal write on exFAT, got err=%v", err)
	}
	if hardened {
		t.Fatalf("expected hardened=false on non-NTFS volume")
	}
	if warnReason == "" || !strings.Contains(warnReason, "exFAT") {
		t.Fatalf("expected concise warning mentioning exFAT, got %q", warnReason)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("written payload mismatch: err=%v got=%q", err, got)
	}

	// Case 2: GetVolumeInformationByHandle returns an OS error.
	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return false, "", windows.ERROR_NOT_SUPPORTED
	}
	payload2 := []byte("{\"OPENAI_API_KEY\":\"sk-volerr-degrade\"}\n")
	hardened2, warnReason2, err := AtomicWritePrivateFileWithReport(target, payload2, 0o600)
	if err != nil {
		t.Fatalf("expected non-fatal write on volume probe error, got err=%v", err)
	}
	if hardened2 || warnReason2 == "" {
		t.Fatalf("expected hardened=false and non-empty warnReason, got hardened=%v warn=%q", hardened2, warnReason2)
	}
	got2, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got2, payload2) {
		t.Fatalf("written payload2 mismatch: err=%v got=%q", err, got2)
	}
}

func TestAtomicWritePrivateFileSMBACLErrorDegradesNonFatally(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "auth.json")
	payload := []byte("{\"OPENAI_API_KEY\":\"sk-smb-degrade\"}\n")

	origVol := volumeSupportsACLFn
	origApply := applyPrivateFileACLFn
	t.Cleanup(func() {
		volumeSupportsACLFn = origVol
		applyPrivateFileACLFn = origApply
	})

	volumeSupportsACLFn = func(_ *os.File) (bool, string, error) {
		return true, "SMB", nil
	}
	applyPrivateFileACLFn = func(_ string) error {
		return windows.ERROR_NOT_SUPPORTED
	}

	hardened, warnReason, err := AtomicWritePrivateFileWithReport(target, payload, 0o600)
	if err != nil {
		t.Fatalf("expected non-fatal degradation when SetNamedSecurityInfo fails, got err=%v", err)
	}
	if hardened {
		t.Fatalf("expected hardened=false on SMB ACL failure")
	}
	if warnReason == "" || !strings.Contains(warnReason, "auth.json") {
		t.Fatalf("expected non-empty concise warning mentioning auth.json, got %q", warnReason)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("written payload mismatch: err=%v got=%q", err, got)
	}
}
