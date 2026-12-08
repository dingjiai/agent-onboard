//go:build windows

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"golang.org/x/sys/windows"
)

const expectedPrivateFileMask windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x01FF

func assertPrivateAuthACL(t *testing.T, path string) {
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
			t.Fatalf("%s: ACE %d unexpectedly inherited", path, i)
		}
		if ace.Mask != expectedPrivateFileMask {
			t.Fatalf("%s: ACE %d mask=0x%x, want 0x%x", path, i, ace.Mask, expectedPrivateFileMask)
		}

		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		for _, f := range forbiddenSIDs {
			if sid.Equals(f.sid) {
				t.Fatalf("%s: forbidden SID %s (%s) present in DACL", path, f.name, sid.String())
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

func TestCodexWriterHardensAuthJSONAndBackupAndRestoresCleanly(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "codex-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}

	origTOML := "# existing user config\napproval_policy = \"on-request\"\n"
	origAuth := "{\n  \"OPENAI_API_KEY\": \"sk-original-user-key\",\n  \"extra\": \"keep\"\n}\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(home)
	res1, err := w.Write(WriteOptions{
		BaseURL: "https://first.example.com/v1",
		APIKey:  "sk-first-hardened-key",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if len(res1.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on NTFS, got %v", res1.Warnings)
	}

	configPath := filepath.Join(home, "config.toml")
	backupConfigPath := filepath.Join(w.BackupDir(), "config.toml")
	authPath := filepath.Join(home, "auth.json")
	backupAuthPath := filepath.Join(w.BackupDir(), "auth.json")
	manifestPath := filepath.Join(w.BackupDir(), ManifestFile)
	assertPrivateAuthACL(t, configPath)
	assertPrivateAuthACL(t, backupConfigPath)
	assertPrivateAuthACL(t, authPath)
	assertPrivateAuthACL(t, backupAuthPath)
	assertPrivateAuthACL(t, manifestPath)

	// Repeated overwrite must succeed cleanly as a normal user and maintain protected DACLs.
	res2, err := w.Write(WriteOptions{
		BaseURL: "https://second.example.com/v1",
		APIKey:  "sk-second-hardened-key",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(res2.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on repeat NTFS write, got %v", res2.Warnings)
	}
	assertPrivateAuthACL(t, configPath)
	assertPrivateAuthACL(t, backupConfigPath)
	assertPrivateAuthACL(t, authPath)
	assertPrivateAuthACL(t, backupAuthPath)
	assertPrivateAuthACL(t, manifestPath)

	// Restore reverts config.toml and auth.json to original content with protected DACL and deletes backup dir cleanly.
	if err := w.Restore(RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restoredAuth, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("ReadFile restored auth.json: %v", err)
	}
	if string(restoredAuth) != origAuth {
		t.Fatalf("restored auth.json mismatch:\ngot: %s\nwant: %s", string(restoredAuth), origAuth)
	}
	assertPrivateAuthACL(t, configPath)
	assertPrivateAuthACL(t, authPath)

	if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected backup dir removed on Restore, stat err=%v", err)
	}

	// Verify os.RemoveAll removes hardened files cleanly as a normal user.
	if err := os.RemoveAll(home); err != nil {
		t.Fatalf("os.RemoveAll on hardened codex home failed: %v", err)
	}
}

func TestCodexWriterFreshInstallHardensAuthJSONAndRestoreDeletes(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fresh-codex")
	w := NewCodexWriter(home)

	res, err := w.Write(WriteOptions{
		BaseURL: "https://fresh.example.com/v1",
		APIKey:  "sk-fresh-hardened-key",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("Write fresh: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on fresh NTFS write, got %v", res.Warnings)
	}
	assertPrivateAuthACL(t, filepath.Join(home, "config.toml"))
	assertPrivateAuthACL(t, filepath.Join(home, "auth.json"))
	assertPrivateAuthACL(t, filepath.Join(w.BackupDir(), ManifestFile))

	if err := w.Restore(RestoreOptions{}); err != nil {
		t.Fatalf("Restore fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected fresh auth.json removed on Restore, stat err=%v", err)
	}
}

func TestCodexWriterCollectsACLDegradationWarningsAndRollbackUsesPrivateWriter(t *testing.T) {
	home := t.TempDir()
	origAuth := "{\"OPENAI_API_KEY\":\"sk-orig-degrade\"}\n"
	authPath := filepath.Join(home, "auth.json")
	if err := os.WriteFile(authPath, []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	origWriter := writePrivateFileWithReport
	t.Cleanup(func() { writePrivateFileWithReport = origWriter })

	var privatePaths []string
	const degradedWarn = "目标卷文件系统（FAT32）不支持 NTFS 权限保护，已跳过 auth.json 的访问控制加固"
	writePrivateFileWithReport = func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		privatePaths = append(privatePaths, path)
		if err := fsutil.AtomicWriteFile(path, data, perm); err != nil {
			return false, "", err
		}
		return false, degradedWarn, nil
	}

	w := NewCodexWriter(home)
	res, err := w.Write(WriteOptions{
		BaseURL: "https://degrade.example.com/v1",
		APIKey:  "sk-degrade-new-key",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("Write under ACL degradation should not fail: %v", err)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != degradedWarn {
		t.Fatalf("expected deduplicated warning %q, got %v", degradedWarn, res.Warnings)
	}
	// backup/auth.json + live config.toml + live auth.json + backup/manifest.json all use private writer.
	if len(privatePaths) != 4 {
		t.Fatalf("expected backup auth.json, config.toml, auth.json, and manifest.json to use private writer, got %v", privatePaths)
	}
	if !strings.HasSuffix(strings.ToLower(privatePaths[0]), strings.ToLower(filepath.Join(backupDirName, "auth.json"))) {
		t.Fatalf("expected first private write to target backup auth.json, got %s", privatePaths[0])
	}
	if privatePaths[1] != filepath.Join(home, "config.toml") {
		t.Fatalf("expected second private write to target live config.toml, got %s", privatePaths[1])
	}
	if privatePaths[2] != authPath {
		t.Fatalf("expected third private write to target live auth.json, got %s", privatePaths[2])
	}
	if !strings.HasSuffix(strings.ToLower(privatePaths[3]), strings.ToLower(filepath.Join(backupDirName, ManifestFile))) {
		t.Fatalf("expected fourth private write to target manifest.json, got %s", privatePaths[3])
	}

	// Verify rollbackFile on auth.json also uses writePrivateFileWithReport.
	privatePaths = nil
	rollbackFile(authPath, []byte(origAuth), true)
	if len(privatePaths) != 1 || privatePaths[0] != authPath {
		t.Fatalf("expected rollbackFile on auth.json to invoke private writer, got %v", privatePaths)
	}
	gotAfterRollback, err := os.ReadFile(authPath)
	if err != nil || string(gotAfterRollback) != origAuth {
		t.Fatalf("rollbackFile content mismatch: err=%v got=%q", err, string(gotAfterRollback))
	}
}
