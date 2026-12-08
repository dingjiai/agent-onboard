package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
	toml "github.com/pelletier/go-toml/v2"
)

func mustReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}

// TestUCI1_GoldenSectionWrittenSHA256AndTOMLSurgicalRestore verifies that PatchTOML computes
// canonical section hashes identically to go-toml/v2 decoded maps and surgically reverts
// managed entries while preserving appended unmanaged tables.
func TestUCI1_GoldenSectionWrittenSHA256AndTOMLSurgicalRestore(t *testing.T) {
	const goldenV014CustomProviderSHA256 = "32e125bde415b685a89b36de43a6c713964adf88ad1997fbb365e20c00e1a53c"

	dir := t.TempDir()
	backupDir := filepath.Join(dir, BackupDirName)
	cfgPath := filepath.Join(dir, "config.toml")
	authPath := filepath.Join(dir, "auth.json")

	tomlOps := []TOMLPatchOp{
		{Path: []string{"model"}, DotPath: "model", Policy: PolicyOverwrite, Value: "gpt-5.4-demo"},
		{Path: []string{"model_provider"}, DotPath: "model_provider", Policy: PolicyOverwrite, Value: "custom"},
		{
			Path:      []string{"model_providers", "custom"},
			DotPath:   "model_providers.custom",
			Policy:    PolicyOverwrite,
			IsSection: true,
			SectionKV: []TOMLKV{
				{Key: "name", Value: "custom"},
				{Key: "base_url", Value: "https://api.example.com/v1"},
				{Key: "wire_api", Value: "responses"},
				{Key: "requires_openai_auth", Value: true},
			},
		},
		{Path: []string{"windows", "sandbox"}, DotPath: "windows.sandbox", Policy: PolicySetIfAbsent, Value: "unelevated"},
	}

	tomlRes, err := PatchTOML(nil, "config.toml", tomlOps, nil)
	if err != nil {
		t.Fatalf("PatchTOML: %v", err)
	}
	gotProviderHash := ""
	for _, e := range tomlRes.ManagedEntries {
		if e.Path == "model_providers.custom" {
			gotProviderHash = e.WrittenSHA256
		}
	}
	if gotProviderHash != goldenV014CustomProviderSHA256 {
		t.Fatalf("UCI-1 ABI BREAK: model_providers.custom WrittenSHA256 = %s, want frozen %s",
			gotProviderHash, goldenV014CustomProviderSHA256)
	}

	authRes, err := ApplyJSONPatch(nil, "auth.json", []JSONPatchOp{
		{Path: "API_KEY", Policy: PolicyOverwrite, Value: "sk-uci1-golden-key-123456"},
	}, nil)
	if err != nil {
		t.Fatalf("ApplyJSONPatch: %v", err)
	}

	if _, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome: dir,
		BackupDir:  backupDir,
		Files: []StagedFileWrite{
			{
				BackupKey:      "config.toml",
				TargetPath:     cfgPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				NewData:        tomlRes.Data,
				ManagedEntries: tomlRes.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      "auth.json",
				TargetPath:     authPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				NewData:        authRes.Data,
				ManagedEntries: authRes.ManagedEntries,
				KeepInManifest: true,
			},
		},
	}); err != nil {
		t.Fatalf("CommitMultiFileTx: %v", err)
	}

	appended := string(mustReadBytes(t, cfgPath)) + "\n[projects.\"D:\\\\work\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(cfgPath, []byte(appended), 0o600); err != nil {
		t.Fatal(err)
	}

	commit, err := PlanMultiFileRestore(MultiFileRestoreRequest{
		ConfigHome: dir,
		BackupDir:  backupDir,
	})
	if err != nil {
		t.Fatalf("PlanMultiFileRestore: %v", err)
	}
	if err := commit(); err != nil {
		t.Fatalf("commit restore: %v", err)
	}

	after := string(mustReadBytes(t, cfgPath))
	if strings.Contains(after, "model_providers") || strings.Contains(after, "[windows]") || strings.Contains(after, "gpt-5.4-demo") {
		t.Fatalf("expected all managed entries removed:\n%s", after)
	}
	if !strings.Contains(after, `[projects."D:\\work"]`) || !strings.Contains(after, `trust_level = "trusted"`) {
		t.Fatalf("expected appended [projects] preserved:\n%s", after)
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("expected newly created auth.json removed")
	}
}

// TestUCI2_ScopedManifestAndLegacyTargetPathContainment verifies that new v2 manifests write
// target_scope without target_path, legacy target_path tolerates CLAUDE_CONFIG_DIR / drive-case /
// deleted-target drift, and outside/symlink/spoofed paths are strictly blocked (CFG-P0-1).
func TestUCI2_ScopedManifestAndLegacyTargetPathContainment(t *testing.T) {
	root := t.TempDir()
	userHome := filepath.Join(root, "user-home")
	claudeHome := filepath.Join(userHome, ".claude")
	customClaudeDir := filepath.Join(root, "custom-claude-dir")
	outsideDir := filepath.Join(root, "outside-sibling")
	for _, d := range []string{claudeHome, customClaudeDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// 1. New v2 manifest writes target_scope and OMITS target_path.
	txHome := filepath.Join(root, "agent-home")
	txBackup := filepath.Join(txHome, BackupDirName)
	patched, err := PatchTOML(nil, "config.toml", []TOMLPatchOp{
		{Path: []string{"model"}, DotPath: "model", Policy: PolicyOverwrite, Value: "m1"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome: txHome,
		BackupDir:  txBackup,
		Files: []StagedFileWrite{
			{
				BackupKey:      "config.toml",
				TargetPath:     filepath.Join(txHome, "config.toml"),
				Scope:          ScopeConfigHome,
				Private:        true,
				NewData:        patched.Data,
				ManagedEntries: patched.ManagedEntries,
				KeepInManifest: true,
			},
		},
	}); err != nil {
		t.Fatalf("CommitMultiFileTx: %v", err)
	}
	rawManifestBytes := mustReadBytes(t, filepath.Join(txBackup, ManifestFile))
	if strings.Contains(string(rawManifestBytes), `"target_path"`) {
		t.Fatalf("new v2 manifest MUST NOT emit target_path:\n%s", string(rawManifestBytes))
	}
	if !strings.Contains(string(rawManifestBytes), `"target_scope": "config_home"`) {
		t.Fatalf("new v2 manifest must emit target_scope:\n%s", string(rawManifestBytes))
	}

	// 2. Legacy target_path for sibling <userHome>/.claude.json works across CLAUDE_CONFIG_DIR toggle,
	// Windows drive-letter case variation, and already-deleted target file.
	siblingClaudeJSON := filepath.Join(userHome, ".claude.json")
	legacyTarget := siblingClaudeJSON
	if runtime.GOOS == "windows" && len(legacyTarget) >= 2 && legacyTarget[1] == ':' {
		c := legacyTarget[0]
		if c >= 'A' && c <= 'Z' {
			legacyTarget = strings.ToLower(legacyTarget[:1]) + legacyTarget[1:]
		} else if c >= 'a' && c <= 'z' {
			legacyTarget = strings.ToUpper(legacyTarget[:1]) + legacyTarget[1:]
		}
	}
	gotResolved, err := ResolveScopedTargetPath(customClaudeDir, userHome, ".claude.json", FileBackupRecord{
		TargetPath: legacyTarget,
	})
	if err != nil {
		t.Fatalf("ResolveScopedTargetPath should allow sibling <userHome>/.claude.json across CLAUDE_CONFIG_DIR drift and deleted file: %v", err)
	}
	if !fsutil.SamePath(filepath.Dir(gotResolved), userHome) {
		t.Fatalf("resolved parent %q does not match userHome %q", filepath.Dir(gotResolved), userHome)
	}

	// 3. CFG-P0-1 containment: reject outside victim on BOTH Force: false (even with matching SHA!) and Force: true.
	victimNonForce := filepath.Join(outsideDir, "config.toml")
	victimForce := filepath.Join(outsideDir, "victim.txt")
	victimContent := []byte("PRECIOUS_OUTSIDE_FILE_DO_NOT_TOUCH\n")
	if err := os.WriteFile(victimNonForce, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimForce, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}

	tamperedHome := filepath.Join(root, "tampered-home")
	tamperedBackup := filepath.Join(tamperedHome, BackupDirName)
	if err := os.MkdirAll(tamperedBackup, 0o700); err != nil {
		t.Fatal(err)
	}
	evilManifest := &BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files: map[string]FileBackupRecord{
			"config.toml": {
				TargetPath:      victimNonForce,
				OriginalExisted: false,
				ManagedSHA256:   SHA256Hex(victimContent),
			},
		},
	}
	if err := WriteManifest(tamperedBackup, evilManifest); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanMultiFileRestore(MultiFileRestoreRequest{ConfigHome: tamperedHome, BackupDir: tamperedBackup, Force: false}); err == nil {
		t.Fatalf("expected PlanMultiFileRestore(Force:false) to reject outside target_path")
	}
	if _, err := PlanMultiFileRestore(MultiFileRestoreRequest{ConfigHome: tamperedHome, BackupDir: tamperedBackup, Force: true}); err == nil {
		t.Fatalf("expected PlanMultiFileRestore(Force:true) to reject outside target_path")
	}
	if string(mustReadBytes(t, victimNonForce)) != string(victimContent) {
		t.Fatalf("outside file was modified or deleted!")
	}

	if _, err := ResolveScopedTargetPath(claudeHome, userHome, "settings.json", FileBackupRecord{TargetScope: ScopeUserHome}); err == nil {
		t.Fatalf("expected ScopeUserHome on settings.json to be rejected")
	}
	if _, err := ResolveScopedTargetPath(claudeHome, userHome, ".claude.json", FileBackupRecord{TargetScope: "arbitrary_scope"}); err == nil {
		t.Fatalf("expected unknown TargetScope to be rejected")
	}

	symlinkTarget := filepath.Join(claudeHome, "settings.json")
	if symErr := os.Symlink(victimForce, symlinkTarget); symErr == nil {
		if _, err := ResolveScopedTargetPath(claudeHome, userHome, "settings.json", FileBackupRecord{TargetScope: ScopeConfigHome}); err == nil {
			t.Fatalf("expected symlink target file to be rejected by VerifySafeTargetFile")
		}
	}
}

// TestUCI3_SkipWriteHashCarryForwardAndCrashBackupGuard verifies untouched SkipWrite preservation
// and RT-NEW-8 crash-safe backup protection in EnsureFileBackup / CommitMultiFileTx.
func TestUCI3_SkipWriteHashCarryForwardAndCrashBackupGuard(t *testing.T) {
	root := t.TempDir()
	cfgHome := filepath.Join(root, ".claude")
	userHome := root
	backupDir := filepath.Join(cfgHome, BackupDirName)
	settingsPath := filepath.Join(cfgHome, "settings.json")
	statePath := filepath.Join(userHome, ".claude.json")

	s1, err := ApplyJSONPatch(nil, "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://gw1.example.com"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st1, err := ApplyJSONPatch(nil, ".claude.json", []JSONPatchOp{
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome: cfgHome,
		BackupDir:  backupDir,
		Files: []StagedFileWrite{
			{
				BackupKey:      "settings.json",
				TargetPath:     settingsPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				NewData:        s1.Data,
				ManagedEntries: s1.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      ".claude.json",
				TargetPath:     statePath,
				Scope:          ScopeUserHome,
				Private:        true,
				NewData:        st1.Data,
				ManagedEntries: st1.ManagedEntries,
				KeepInManifest: true,
			},
		},
	}); err != nil {
		t.Fatalf("Run 1 CommitMultiFileTx: %v", err)
	}

	m1, err := ReadManifest(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	wantStateSHA := m1.Files[".claude.json"].ManagedSHA256

	past := time.Now().Add(-15 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(statePath, past, past); err != nil {
		t.Fatal(err)
	}

	prevSettings := m1.Files["settings.json"]
	prevState := m1.Files[".claude.json"]
	origSettings2 := mustReadBytes(t, settingsPath)
	origState2 := mustReadBytes(t, statePath)
	s2, err := ApplyJSONPatch(origSettings2, "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://gw2.example.com"},
	}, &prevSettings)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := ApplyJSONPatch(origState2, ".claude.json", []JSONPatchOp{
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, &prevState)
	if err != nil {
		t.Fatal(err)
	}

	res2, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome:       cfgHome,
		BackupDir:        backupDir,
		ExistingManifest: m1,
		Files: []StagedFileWrite{
			{
				BackupKey:      "settings.json",
				TargetPath:     settingsPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				OrigData:       origSettings2,
				OrigExisted:    true,
				NewData:        s2.Data,
				ManagedEntries: s2.ManagedEntries,
				KeepInManifest: true,
			},
			{
				BackupKey:      ".claude.json",
				TargetPath:     statePath,
				Scope:          ScopeUserHome,
				Private:        true,
				OrigData:       origState2,
				OrigExisted:    true,
				NewData:        st2.Data,
				ManagedEntries: st2.ManagedEntries,
				SkipWrite:      true,
				KeepInManifest: len(st2.ManagedEntries) > 0,
			},
		},
	})
	if err != nil {
		t.Fatalf("Run 2 CommitMultiFileTx: %v", err)
	}
	if len(res2.WrittenPaths) != 1 || res2.WrittenPaths[0] != settingsPath {
		t.Fatalf("expected only settings.json written on SkipWrite, got %v", res2.WrittenPaths)
	}
	infoAfter, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !infoAfter.ModTime().Equal(past) {
		t.Fatalf(".claude.json mtime changed despite SkipWrite: got %v, want %v", infoAfter.ModTime(), past)
	}
	m2, err := ReadManifest(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Files[".claude.json"].ManagedSHA256 != wantStateSHA || m2.Files[".claude.json"].OriginalExisted {
		t.Fatalf("ManagedSHA256 or OriginalExisted drifted on SkipWrite: %+v", m2.Files[".claude.json"])
	}
}

// TestUCI4_PatchTOMLBOMCRLFTortureConstructsAndUTF16UserError exercises all 6 unstable.Parser AST quirks,
// CFG-P0-2/3 torture constructs, UTF-8 BOM + CRLF preservation, and UTF-16LE/BE Chinese UserErrors.
func TestUCI4_PatchTOMLBOMCRLFTortureConstructsAndUTF16UserError(t *testing.T) {
	tortureLines := []string{
		`# Top user header comment (must survive!)`,
		`model = "old-user-model" # user pinned inline comment with """ quotes`,
		"matrix = [",
		`  ["windows"],`,
		`  [1]`,
		"]",
		`prompts = ["""`,
		`[model_providers.custom]`,
		`fake_inside_multiline = "must stay intact"`,
		``,
		``,
		`after_double_blank = true`,
		`"""]`,
		``,
		`["model_providers.custom"] # quoted single-segment table (CFG-P0-3i)`,
		`my_unrelated_setting = true`,
		``,
		`[["model_providers.custom.top_quoted"]] # quoted-segment array table (CFG-P0-2b2)`,
		`top_arr_cmd = "echo keep-top-arr"`,
		``,
		`[[model_providers.custom.hooks]] # sub array-of-tables (CFG-P0-2a)`,
		`cmd = "echo keep-sub-hook"`,
		`timeout = 5`,
		``,
	}
	origBytes := append(append([]byte(nil), utf8BOM...), []byte(strings.Join(tortureLines, "\r\n"))...)
	dir := t.TempDir()
	backupDir := filepath.Join(dir, BackupDirName)
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	ops := []TOMLPatchOp{
		{Path: []string{"model"}, DotPath: "model", Policy: PolicyOverwrite, Value: "new-model"},
		{Path: []string{"model_provider"}, DotPath: "model_provider", Policy: PolicyOverwrite, Value: "custom"},
		{
			Path:      []string{"model_providers", "custom"},
			DotPath:   "model_providers.custom",
			Policy:    PolicyOverwrite,
			IsSection: true,
			SectionKV: []TOMLKV{
				{Key: "name", Value: "custom"},
				{Key: "base_url", Value: "https://api.example.com/v1"},
			},
		},
		{Path: []string{"windows", "sandbox"}, DotPath: "windows.sandbox", Policy: PolicySetIfAbsent, Value: "unelevated"},
	}
	patched, err := PatchTOML(origBytes, "config.toml", ops, nil)
	if err != nil {
		t.Fatalf("PatchTOML torture: %v", err)
	}
	if _, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome: dir,
		BackupDir:  backupDir,
		Files: []StagedFileWrite{
			{
				BackupKey:      "config.toml",
				TargetPath:     cfgPath,
				Scope:          ScopeConfigHome,
				Private:        true,
				OrigData:       origBytes,
				OrigExisted:    true,
				NewData:        patched.Data,
				ManagedEntries: patched.ManagedEntries,
				KeepInManifest: true,
			},
		},
	}); err != nil {
		t.Fatalf("CommitMultiFileTx: %v", err)
	}

	written := mustReadBytes(t, cfgPath)
	if !bytes.HasPrefix(written, utf8BOM) {
		t.Fatalf("expected leading UTF-8 BOM preserved")
	}
	appended := append(written, []byte("\r\n# Standalone comment\r\n[projects.\"D:\\\\work\"]\r\ntrust_level = \"trusted\"\r\n")...)
	if err := os.WriteFile(cfgPath, appended, 0o600); err != nil {
		t.Fatal(err)
	}

	commit, err := PlanMultiFileRestore(MultiFileRestoreRequest{ConfigHome: dir, BackupDir: backupDir})
	if err != nil {
		t.Fatalf("PlanMultiFileRestore: %v", err)
	}
	if err := commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	restored := mustReadBytes(t, cfgPath)
	if !bytes.HasPrefix(restored, utf8BOM) {
		t.Fatalf("expected leading UTF-8 BOM preserved after surgical Restore")
	}
	restoredStr := string(StripUTF8BOM(restored))
	for _, mustSurvive := range []string{
		`model = "old-user-model" # user pinned inline comment with """ quotes`,
		`my_unrelated_setting = true`,
		`top_arr_cmd = "echo keep-top-arr"`,
		`cmd = "echo keep-sub-hook"`,
		`# Standalone comment`,
		`[projects."D:\\work"]`,
	} {
		if !strings.Contains(restoredStr, mustSurvive) {
			t.Fatalf("surgical Restore lost %q:\n%s", mustSurvive, restoredStr)
		}
	}

	for _, tc := range []struct {
		name string
		bom  []byte
	}{
		{"UTF-16LE", []byte{0xFF, 0xFE, 'm', 0}},
		{"UTF-16BE", []byte{0xFE, 0xFF, 0, 'm'}},
	} {
		if _, err := ParseTOMLDoc(tc.bom, "config.toml"); err == nil {
			t.Fatalf("expected ParseTOMLDoc error on %s", tc.name)
		} else {
			var ue *ui.UserError
			if !errors.As(err, &ue) || !strings.Contains(ue.Error(), tc.name) {
				t.Fatalf("expected Chinese UserError mentioning %s, got %v", tc.name, err)
			}
		}
		if _, err := ParseJSONObject(tc.bom, "settings.json"); err == nil {
			t.Fatalf("expected ParseJSONObject error on %s", tc.name)
		}
	}
}

// TestUCI5AndCFGP04_PrivateWriterDegradationAndPhase2MultiFileRollback tests SetPrivateFileWriterForTest
// non-fatal ACL degradation deduplication and Phase-2 multi-file restore rollback.
func TestUCI5AndCFGP04_PrivateWriterDegradationAndPhase2MultiFileRollback(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(dir, BackupDirName)
	f1 := filepath.Join(dir, "a.json")
	f2 := filepath.Join(dir, "b.toml")
	orig1 := []byte("{\"k\":\"orig1\"}\n")
	orig2 := []byte("model = \"orig2\"\n")
	if err := os.WriteFile(f1, orig1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, orig2, 0o600); err != nil {
		t.Fatal(err)
	}

	var seen []string
	const warnMsg = "目标卷文件系统（9P/exFAT）不支持 NTFS 权限保护，已降级为常规写入"
	restoreHook := SetPrivateFileWriterForTest(func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		seen = append(seen, filepath.ToSlash(path))
		if err := fsutil.AtomicWriteFile(path, data, perm); err != nil {
			return false, "", err
		}
		return false, warnMsg, nil
	})
	defer restoreHook()

	r1, err := ApplyJSONPatch(orig1, "a.json", []JSONPatchOp{{Path: "k", Policy: PolicyOverwrite, Value: "new1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := PatchTOML(orig2, "b.toml", []TOMLPatchOp{{Path: []string{"model"}, DotPath: "model", Policy: PolicyOverwrite, Value: "new2"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	txRes, err := CommitMultiFileTx(MultiFileTxRequest{
		ConfigHome: dir,
		BackupDir:  backupDir,
		Files: []StagedFileWrite{
			{BackupKey: "a.json", TargetPath: f1, Scope: ScopeConfigHome, Private: true, OrigData: orig1, OrigExisted: true, NewData: r1.Data, ManagedEntries: r1.ManagedEntries, KeepInManifest: true},
			{BackupKey: "b.toml", TargetPath: f2, Scope: ScopeConfigHome, Private: true, OrigData: orig2, OrigExisted: true, NewData: r2.Data, ManagedEntries: r2.ManagedEntries, KeepInManifest: true},
		},
	})
	if err != nil {
		t.Fatalf("CommitMultiFileTx: %v", err)
	}
	if len(txRes.Warnings) != 1 || txRes.Warnings[0] != warnMsg || len(seen) != 5 {
		t.Fatalf("unexpected warnings=%v seen=%d", txRes.Warnings, len(seen))
	}

	// Inject transient failure on File 2 ("b.toml") during Phase 2 -> File 1 ("a.json") must roll back!
	failB := true
	restoreFailHook := SetPrivateFileWriterForTest(func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		if failB && filepath.Base(path) == "b.toml" {
			return false, "", errors.New("simulated transient AV lock")
		}
		return false, "", fsutil.AtomicWriteFile(path, data, perm)
	})
	defer restoreFailHook()

	commit1, err := PlanMultiFileRestore(MultiFileRestoreRequest{ConfigHome: dir, BackupDir: backupDir})
	if err != nil {
		t.Fatalf("PlanMultiFileRestore: %v", err)
	}
	if err := commit1(); err == nil {
		t.Fatalf("expected commit1 to fail on b.toml")
	}
	aAfterFail, _ := ParseJSONObject(mustReadBytes(t, f1), "a.json")
	if aAfterFail["k"] != "new1" {
		t.Fatalf("File 1 was not rolled back after File 2 failure: %+v", aAfterFail)
	}

	failB = false
	commit2, err := PlanMultiFileRestore(MultiFileRestoreRequest{ConfigHome: dir, BackupDir: backupDir})
	if err != nil {
		t.Fatalf("retry PlanMultiFileRestore: %v", err)
	}
	if err := commit2(); err != nil {
		t.Fatalf("retry commit2: %v", err)
	}
	if string(mustReadBytes(t, f1)) != string(orig1) || string(mustReadBytes(t, f2)) != string(orig2) {
		t.Fatalf("files not restored to original after retry")
	}
}

// TestCFGP11_MultiRunRecursiveEmptyJSONParentPruningAndDefaultRules verifies empty JSON parent pruning
// across multi-version runs plus DefaultRule helpers and DEL (0x7F) TOML escaping.
func TestCFGP11_MultiRunRecursiveEmptyJSONParentPruningAndDefaultRules(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "settings.json")

	r1, err := ApplyJSONPatch(nil, "settings.json", []JSONPatchOp{
		{Path: "env.A", Policy: PolicyOverwrite, Value: "1"},
		{Path: "a.b.c1", Policy: PolicyOverwrite, Value: "x"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prev1 := &FileBackupRecord{
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex(r1.Data),
		ManagedEntries:  r1.ManagedEntries,
	}
	r2, err := ApplyJSONPatch(r1.Data, "settings.json", []JSONPatchOp{
		{Path: "env.A", Policy: PolicyOverwrite, Value: "1"},
		{Path: "env.B", Policy: PolicyOverwrite, Value: "2"},
		{Path: "a.b.c1", Policy: PolicyOverwrite, Value: "x"},
		{Path: "a.d", Policy: PolicyOverwrite, Value: "y"},
	}, prev1)
	if err != nil {
		t.Fatal(err)
	}

	var obj map[string]any
	_ = json.Unmarshal(r2.Data, &obj)
	obj["permissions"] = map[string]any{"allow": []string{"Read"}}
	modBytes, _ := MarshalJSONObject(obj)
	if err := WriteFileAtomic(target, modBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	rec := FileBackupRecord{
		Private:         true,
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex(r2.Data),
		ManagedEntries:  r2.ManagedEntries,
	}
	plan, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore: %v", err)
	}
	if err := ExecuteJSONRestorePlan(plan); err != nil {
		t.Fatal(err)
	}
	after, err := ParseJSONObject(mustReadBytes(t, target), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, hasEnv := after["env"]; hasEnv {
		t.Fatalf("empty env object leaked: %+v", after)
	}
	if _, hasA := after["a"]; hasA {
		t.Fatalf("empty nested parent 'a' leaked: %+v", after)
	}

	// DefaultRule table helpers + multiline scalar with DEL (0x7F).
	rules := []DefaultRule{
		{Key: "r1", FileKey: "c.toml", Path: []string{"w", "s"}, Value: "v1", Tier: 2, TargetOS: "windows", ApplyLabel: "a1", KeptLabel: "k1", WrapUpNote: "note-1"},
		{Key: "r2", FileKey: "c.toml", Path: []string{"ap"}, Value: "v2", Tier: 1, TargetOS: "", ApplyLabel: "a2", KeptLabel: "k2", WrapUpNote: "note-2"},
	}
	notes := CollectWrapUpNotes(rules, []string{"r1", "r2"})
	if len(notes) != 2 || notes[0] != "note-1" || notes[1] != "note-2" {
		t.Fatalf("CollectWrapUpNotes = %v", notes)
	}
	delPatched, err := PatchTOML([]byte("model = \"\"\"\nold\n\"\"\" # keep\n"), "c.toml", []TOMLPatchOp{
		{Path: []string{"model"}, DotPath: "model", Policy: PolicyOverwrite, Value: "m\x7fx"},
	}, nil)
	if err != nil {
		t.Fatalf("PatchTOML DEL: %v", err)
	}
	var delDoc map[string]any
	if err := toml.Unmarshal(delPatched.Data, &delDoc); err != nil || delDoc["model"] != "m\x7fx" {
		t.Fatalf("DEL unmarshal mismatch: err=%v doc=%+v", err, delDoc)
	}
}
