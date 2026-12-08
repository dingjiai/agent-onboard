//go:build windows

package claude

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/config"
	"golang.org/x/sys/windows"
)

const expectedPrivateFileMask windows.ACCESS_MASK = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x01FF

func assertPrivateClaudeACL(t *testing.T, path string) {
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

func TestClaudeWriterHardensSettingsStateAndBackupsAndRestoresCleanly(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "claude-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}

	origSettings := "{\n  \"theme\": \"dark\",\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://orig.example.com\"\n  }\n}\n"
	origState := "{\n  \"userID\": \"u-12345\"\n}\n"
	settingsPath := filepath.Join(home, "settings.json")
	statePath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(settingsPath, []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte(origState), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewClaudeWriter(home)
	res1, err := w.Write(config.WriteOptions{
		BaseURL: "https://first.example.com/v1",
		APIKey:  "sk-claude-first-hardened",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if len(res1.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on NTFS, got %v", res1.Warnings)
	}

	backupSettingsPath := filepath.Join(w.BackupDir(), "settings.json")
	backupStatePath := filepath.Join(w.BackupDir(), ".claude.json")
	assertPrivateClaudeACL(t, settingsPath)
	assertPrivateClaudeACL(t, statePath)
	assertPrivateClaudeACL(t, backupSettingsPath)
	assertPrivateClaudeACL(t, backupStatePath)

	// Repeated write must succeed as a normal user and preserve protected DACLs.
	res2, err := w.Write(config.WriteOptions{
		BaseURL: "https://second.example.com/v1",
		APIKey:  "sk-claude-second-hardened",
		Model:   "claude-opus-4-1-20250805",
	})
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(res2.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on repeat NTFS write, got %v", res2.Warnings)
	}
	assertPrivateClaudeACL(t, settingsPath)
	assertPrivateClaudeACL(t, statePath)
	assertPrivateClaudeACL(t, backupSettingsPath)
	assertPrivateClaudeACL(t, backupStatePath)

	// Restore reverts both files with protected DACLs and removes backup dir cleanly.
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := string(mustReadFile(t, settingsPath)); got != origSettings {
		t.Fatalf("restored settings.json mismatch:\ngot: %s\nwant: %s", got, origSettings)
	}
	if got := string(mustReadFile(t, statePath)); got != origState {
		t.Fatalf("restored .claude.json mismatch:\ngot: %s\nwant: %s", got, origState)
	}
	assertPrivateClaudeACL(t, settingsPath)
	assertPrivateClaudeACL(t, statePath)

	if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected backup dir removed on Restore, stat err=%v", err)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatalf("os.RemoveAll on hardened claude home failed: %v", err)
	}
}

func TestClaudeWriterFreshInstallHardensBothFilesAndRestoreDeletes(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fresh-claude")
	w := NewClaudeWriter(home)

	res, err := w.Write(config.WriteOptions{
		BaseURL: "https://fresh.example.com/v1",
		APIKey:  "sk-claude-fresh-hardened",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Write fresh: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected zero ACL warnings on fresh NTFS write, got %v", res.Warnings)
	}
	assertPrivateClaudeACL(t, filepath.Join(home, "settings.json"))
	assertPrivateClaudeACL(t, filepath.Join(home, ".claude.json"))

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore fresh: %v", err)
	}
	for _, name := range []string{"settings.json", ".claude.json"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("expected fresh %s removed on Restore, stat err=%v", name, err)
		}
	}
}
