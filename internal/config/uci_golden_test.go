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

// TestUCI1_GoldenV014WrittenSHA256AndV1DualFileUpgrade freezes the exact v0.1.2-v0.1.4
// on-disk Manifest v1/v2 SHA-256 ABI so live user installations upgrade and uninstall cleanly.
func TestUCI1_GoldenV014WrittenSHA256AndV1DualFileUpgrade(t *testing.T) {
	// Golden v0.1.4 WrittenSHA256 for "model_providers.custom" with:
	//   name = "custom", base_url = "https://api.example.com/v1",
	//   wire_api = "responses", requires_openai_auth = true
	const goldenV014CustomProviderSHA256 = "32e125bde415b685a89b36de43a6c713964adf88ad1997fbb365e20c00e1a53c"

	t.Run("v0_1_4_exact_WrittenSHA256_and_surgical_restore_after_Codex_appends_projects", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-uci1-golden-key-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}

		m, err := ReadManifest(w.BackupDir())
		if err != nil {
			t.Fatalf("ReadManifest: %v", err)
		}
		cfgRec, ok := m.Files["config.toml"]
		if !ok {
			t.Fatalf("manifest missing config.toml")
		}
		gotProviderHash := ""
		for _, e := range cfgRec.ManagedEntries {
			if e.Path == "model_providers.custom" {
				gotProviderHash = e.WrittenSHA256
			}
		}
		if gotProviderHash != goldenV014CustomProviderSHA256 {
			t.Fatalf("UCI-1 ABI BREAK: model_providers.custom WrittenSHA256 = %s, want frozen v0.1.4 %s",
				gotProviderHash, goldenV014CustomProviderSHA256)
		}

		// Now seed a frozen v0.1.4 manifest (with legacy last_written_file_sha256 alias and omitted target_scope)
		// plus Codex-appended [projects."D:\\work"] section, and verify Restore(Force: false) succeeds cleanly.
		modelHash, _ := CanonicalJSONSHA256("model", "gpt-5.4-codex")
		mpKeyHash, _ := CanonicalJSONSHA256("model_provider", "custom")
		sandboxHash, _ := CanonicalJSONSHA256("windows.sandbox", "unelevated")
		apiKeyHash, _ := CanonicalJSONSHA256("OPENAI_API_KEY", "sk-uci1-golden-key-123456")

		frozenV014Manifest := `{
  "schema_version": 2,
  "files": {
    "config.toml": {
      "original_existed": false,
      "last_written_file_sha256": "0000000000000000000000000000000000000000000000000000000000000000",
      "managed_entries": [
        {"path": "model", "policy": "overwrite", "pre_existed": false, "written_sha256": "` + modelHash + `"},
        {"path": "model_provider", "policy": "overwrite", "pre_existed": false, "written_sha256": "` + mpKeyHash + `"},
        {"path": "model_providers.custom", "policy": "overwrite", "pre_existed": false, "section_created": true, "written_sha256": "` + goldenV014CustomProviderSHA256 + `"},
        {"path": "windows.sandbox", "policy": "set_if_absent", "pre_existed": false, "section_created": true, "written_sha256": "` + sandboxHash + `"}
      ]
    },
    "auth.json": {
      "private": true,
      "original_existed": false,
      "last_written_file_sha256": "` + m.Files["auth.json"].ManagedSHA256 + `",
      "managed_entries": [
        {"path": "OPENAI_API_KEY", "policy": "overwrite", "pre_existed": false, "written_sha256": "` + apiKeyHash + `"}
      ]
    }
  }
}
`
		if err := os.WriteFile(filepath.Join(w.BackupDir(), ManifestFile), []byte(frozenV014Manifest), 0o600); err != nil {
			t.Fatal(err)
		}

		cfgPath := filepath.Join(dir, "config.toml")
		liveCfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		codexAppended := string(liveCfg) + "\n[projects.\"D:\\\\work\"]\ntrust_level = \"trusted\"\n"
		if err := os.WriteFile(cfgPath, []byte(codexAppended), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore(Force:false) against frozen v0.1.4 manifest failed: %v", err)
		}

		afterBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("expected config.toml preserved with [projects]: %v", err)
		}
		after := string(afterBytes)
		if strings.Contains(after, "model_providers") || strings.Contains(after, "[windows]") || strings.Contains(after, "gpt-5.4-codex") {
			t.Fatalf("expected all managed entries removed:\n%s", after)
		}
		if !strings.Contains(after, `[projects."D:\\work"]`) || !strings.Contains(after, `trust_level = "trusted"`) {
			t.Fatalf("expected Codex-appended [projects.\"D:\\\\work\"] preserved:\n%s", after)
		}
		if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("expected newly created auth.json removed")
		}
	})

	t.Run("v1_manifest_drifted_lockout_and_dual_file_v1_to_v2_synthesis", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		backupDir := w.BackupDir()
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}

		origTOML := "# v0.1.0 user config\nmodel = \"o3-mini\"\napproval_policy = \"on-request\"\n"
		origAuth := "{\n  \"OPENAI_API_KEY\": \"sk-v1-original-user-key\",\n  \"org\": \"org-keep\"\n}\n"
		if err := os.WriteFile(filepath.Join(backupDir, "config.toml"), []byte(origTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backupDir, "auth.json"), []byte(origAuth), 0o600); err != nil {
			t.Fatal(err)
		}

		v1WrittenTOML := "# v0.1.0 user config\nmodel = \"gpt-5-codex\"\nmodel_provider = \"custom\"\napproval_policy = \"on-request\"\n\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"https://v1.example.com/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = true\n"
		v1WrittenAuth := "{\n  \"OPENAI_API_KEY\": \"sk-v1-managed\",\n  \"org\": \"org-keep\"\n}\n"
		// Simulate post-v1 drift in auth.json (e.g. OAuth tokens added) while config.toml also got [projects].
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(v1WrittenTOML+"\n[projects.\"D:\\\\work\"]\ntrust_level = \"trusted\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{\n  \"OPENAI_API_KEY\": \"sk-v1-managed\",\n  \"org\": \"org-keep\",\n  \"tokens\": {\"access_token\": \"oauth-1\"}\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		v1Manifest := `{
  "schema_version": 1,
  "files": {
    "config.toml": {
      "original_existed": true,
      "last_written_file_sha256": "` + SHA256Hex([]byte(v1WrittenTOML)) + `"
    },
    "auth.json": {
      "private": true,
      "original_existed": true,
      "last_written_file_sha256": "` + SHA256Hex([]byte(v1WrittenAuth)) + `"
    }
  }
}
`
		if err := os.WriteFile(filepath.Join(backupDir, ManifestFile), []byte(v1Manifest), 0o600); err != nil {
			t.Fatal(err)
		}

		// v1 fail-closed lockout on drifted non-force Restore.
		if err := w.Restore(RestoreOptions{Force: false}); err == nil || !strings.Contains(err.Error(), "v1") {
			t.Fatalf("expected v1 fail-closed lockout on drifted Restore, got: %v", err)
		}

		// Re-running Write synthesizes dual-file v1->v2 PreExisted/SectionCreated from true v1 backups.
		if _, err := w.Write(WriteOptions{
			BaseURL: "https://v2.example.com/v1",
			APIKey:  "sk-v2-upgraded-key",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatalf("Write v1->v2 upgrade: %v", err)
		}

		// Append post-upgrade Codex mutations to BOTH config.toml and auth.json and run non-force surgical Restore.
		curTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(curTOML, []byte("\n# post-v2-upgrade comment\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		curAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
		var authObj map[string]any
		_ = json.Unmarshal(curAuth, &authObj)
		authObj["refresh"] = "keep-refresh"
		modAuth, _ := MarshalJSONObject(authObj)
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), modAuth, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore after dual-file v1->v2 synthesis: %v", err)
		}

		restoredTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		var doc map[string]any
		if err := toml.Unmarshal(restoredTOML, &doc); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, string(restoredTOML))
		}
		if doc["model"] != "o3-mini" {
			t.Fatalf("expected original v1 model o3-mini restored, got %v", doc["model"])
		}
		if _, hasMP := doc["model_provider"]; hasMP {
			t.Fatalf("expected non-preexisting model_provider deleted:\n%s", string(restoredTOML))
		}
		if _, hasProviders := doc["model_providers"]; hasProviders {
			t.Fatalf("expected non-preexisting [model_providers.custom] deleted:\n%s", string(restoredTOML))
		}
		if !strings.Contains(string(restoredTOML), `[projects."D:\\work"]`) {
			t.Fatalf("expected [projects] preserved:\n%s", string(restoredTOML))
		}

		restoredAuth, _ := ParseJSONObject(mustRead(t, filepath.Join(dir, "auth.json")), "auth.json")
		if restoredAuth["OPENAI_API_KEY"] != "sk-v1-original-user-key" || restoredAuth["org"] != "org-keep" || restoredAuth["refresh"] != "keep-refresh" {
			t.Fatalf("unexpected restored auth.json after v1->v2 synthesis: %+v", restoredAuth)
		}
	})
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
	cw := NewCodexWriter(filepath.Join(root, "codex-home"))
	if _, err := cw.Write(WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-scoped-v2-test",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	rawManifestBytes := mustRead(t, filepath.Join(cw.BackupDir(), ManifestFile))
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
		// Flip drive-letter case to test case-folded canonical equivalence.
		c := legacyTarget[0]
		if c >= 'A' && c <= 'Z' {
			legacyTarget = strings.ToLower(legacyTarget[:1]) + legacyTarget[1:]
		} else if c >= 'a' && c <= 'z' {
			legacyTarget = strings.ToUpper(legacyTarget[:1]) + legacyTarget[1:]
		}
	}
	// Target does NOT exist on disk yet (simulating already-deleted target file on retry uninstall).
	gotResolved, err := ResolveScopedTargetPath(customClaudeDir, userHome, ".claude.json", FileBackupRecord{
		TargetPath: legacyTarget,
	})
	if err != nil {
		t.Fatalf("ResolveScopedTargetPath should allow sibling <userHome>/.claude.json across CLAUDE_CONFIG_DIR drift and deleted file: %v", err)
	}
	if !fsutil.SamePath(filepath.Dir(gotResolved), userHome) {
		t.Fatalf("resolved parent %q does not match userHome %q", filepath.Dir(gotResolved), userHome)
	}

	// 3. CFG-P0-1 containment: reject outside victim on BOTH Restore(Force: false) (even with matching SHA!) and Restore(Force: true).
	victimNonForce := filepath.Join(outsideDir, "config.toml")
	victimForce := filepath.Join(outsideDir, "victim.txt")
	victimContent := []byte("PRECIOUS_OUTSIDE_FILE_DO_NOT_TOUCH\n")
	if err := os.WriteFile(victimNonForce, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victimForce, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}

	tamperedHome := filepath.Join(root, "tampered-codex")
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
	tw := NewCodexWriter(tamperedHome)
	if err := tw.Restore(RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected Restore(Force:false) to reject outside target_path")
	}
	if err := tw.Restore(RestoreOptions{Force: true}); err == nil {
		t.Fatalf("expected Restore(Force:true) to reject outside target_path")
	}
	if string(mustRead(t, victimNonForce)) != string(victimContent) {
		t.Fatalf("outside file was modified or deleted!")
	}

	// Also reject ScopeUserHome on non-.claude.json keys and unknown TargetScope values.
	if _, err := ResolveScopedTargetPath(claudeHome, userHome, "settings.json", FileBackupRecord{TargetScope: ScopeUserHome}); err == nil {
		t.Fatalf("expected ScopeUserHome on settings.json to be rejected")
	}
	if _, err := ResolveScopedTargetPath(claudeHome, userHome, ".claude.json", FileBackupRecord{TargetScope: "arbitrary_scope"}); err == nil {
		t.Fatalf("expected unknown TargetScope to be rejected")
	}

	// 4. Reject symlink at target file path (os.Lstat ModeSymlink check).
	symlinkTarget := filepath.Join(claudeHome, "settings.json")
	if symErr := os.Symlink(victimForce, symlinkTarget); symErr == nil {
		if _, err := ResolveScopedTargetPath(claudeHome, userHome, "settings.json", FileBackupRecord{TargetScope: ScopeConfigHome}); err == nil {
			t.Fatalf("expected symlink target file to be rejected by VerifySafeTargetFile")
		}
	}
}

// TestUCI3_SkipWriteHashCarryForwardAndMidWriteCrashBackupGuard verifies untouched SkipWrite
// preservation and RT-NEW-8 crash-safe backup protection when manifest.json is missing.
func TestUCI3_SkipWriteHashCarryForwardAndMidWriteCrashBackupGuard(t *testing.T) {
	t.Run("SkipWrite_does_not_touch_file_or_backup_and_carries_forward_ManagedSHA256", func(t *testing.T) {
		root := t.TempDir()
		cfgHome := filepath.Join(root, ".claude")
		userHome := root
		backupDir := filepath.Join(cfgHome, BackupDirName)
		settingsPath := filepath.Join(cfgHome, "settings.json")
		statePath := filepath.Join(userHome, ".claude.json")

		// Run 1 creates both settings.json and sibling .claude.json.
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

		// Run 2: .claude.json already has hasCompletedOnboarding=true -> SkipWrite=true.
		prevSettings := m1.Files["settings.json"]
		prevState := m1.Files[".claude.json"]
		origSettings2 := mustRead(t, settingsPath)
		origState2 := mustRead(t, statePath)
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
		if len(st2.AppliedPaths) != 0 {
			t.Fatalf("expected 0 applied paths on repeat SetIfAbsent, got %v", st2.AppliedPaths)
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
	})

	t.Run("RT_NEW_8_mid_write_crash_missing_manifest_never_clobbers_existing_backup", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		backupDir := w.BackupDir()
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}

		// True user original before crashed Run 1 (no model, no model_provider, no [model_providers.custom]).
		trueOrigTOML := "# user true original before crash\napproval_policy = \"never\"\n"
		if err := os.WriteFile(filepath.Join(backupDir, "config.toml"), []byte(trueOrigTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		// Live config.toml was already mutated by Run 1 right before 2nd Ctrl+C / crash (manifest.json absent!).
		mutatedByCrashedRun := "# user true original before crash\napproval_policy = \"never\"\nmodel = \"crashed-half-written\"\nmodel_provider = \"custom\"\n\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"https://crashed.example.com/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = true\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(mutatedByCrashedRun), 0o600); err != nil {
			t.Fatal(err)
		}

		// Run 2 executes with existingManifest == nil.
		if _, err := w.Write(WriteOptions{
			BaseURL: "https://recovered.example.com/v1",
			APIKey:  "sk-recovered-after-crash",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatalf("Run 2 Write after crash: %v", err)
		}

		// Backup snapshot MUST still equal trueOrigTOML!
		if gotBackup := string(mustRead(t, filepath.Join(backupDir, "config.toml"))); gotBackup != trueOrigTOML {
			t.Fatalf("RT-NEW-8 regression: backup config.toml was overwritten!\ngot:\n%s\nwant:\n%s", gotBackup, trueOrigTOML)
		}

		// Even after Codex appends [projects.*] (forcing surgical Restore instead of whole-file snapshot!),
		// surgical Restore must delete model/model_provider/[model_providers.custom] rather than restoring "crashed-half-written"!
		cfgPath := filepath.Join(dir, "config.toml")
		curCfg := string(mustRead(t, cfgPath))
		if err := os.WriteFile(cfgPath, []byte(curCfg+"\n[projects.\"D:\\\\work\"]\ntrust_level = \"trusted\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore after crash recovery: %v", err)
		}
		restored := string(mustRead(t, cfgPath))
		if strings.Contains(restored, "crashed-half-written") || strings.Contains(restored, "gpt-5.4-codex") || strings.Contains(restored, "model_providers") {
			t.Fatalf("crash-recovered surgical Restore leaked managed keys:\n%s", restored)
		}
		if !strings.Contains(restored, "# user true original before crash") || !strings.Contains(restored, `approval_policy = "never"`) || !strings.Contains(restored, `[projects."D:\\work"]`) {
			t.Fatalf("crash-recovered surgical Restore lost user content:\n%s", restored)
		}
	})
}

// TestUCI4_BOMCRLFTortureConstructsAndUTF16UserError exercises all 6 unstable.Parser AST quirks,
// CFG-P0-2/3 torture constructs, UTF-8 BOM + CRLF preservation, and UTF-16LE/BE Chinese UserErrors.
func TestUCI4_BOMCRLFTortureConstructsAndUTF16UserError(t *testing.T) {
	t.Run("UTF8_BOM_CRLF_and_all_CFG_P0_2_P0_3_torture_constructs_roundtrip", func(t *testing.T) {
		dir := t.TempDir()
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
		cfgPath := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(cfgPath, origBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		w := NewCodexWriter(dir)
		if _, err := w.Write(WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-torture-12345678",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write torture TOML: %v", err)
		}

		written := mustRead(t, cfgPath)
		if !bytes.HasPrefix(written, utf8BOM) {
			t.Fatalf("expected leading UTF-8 BOM preserved after Write")
		}
		writtenStr := string(StripUTF8BOM(written))
		if !strings.Contains(writtenStr, "\r\n") || strings.Contains(strings.ReplaceAll(writtenStr, "\r\n", ""), "\n") {
			t.Fatalf("expected pure CRLF line endings preserved after Write:\n%q", writtenStr)
		}
		if !strings.Contains(writtenStr, `model = "gpt-5.4-codex" # user pinned inline comment with """ quotes`) {
			t.Fatalf("expected inline comment on model preserved after Write:\n%s", writtenStr)
		}
		for _, mustHave := range []string{
			`cmd = "echo keep-sub-hook"`,
			`timeout = 5`,
			`my_unrelated_setting = true`,
			`top_arr_cmd = "echo keep-top-arr"`,
			"fake_inside_multiline = \"must stay intact\"\r\n\r\n\r\nafter_double_blank = true",
		} {
			if !strings.Contains(writtenStr, mustHave) {
				t.Fatalf("Write corrupted torture construct %q:\n%s", mustHave, writtenStr)
			}
		}

		// Simulate Codex adding standalone comment + [projects."D:\\work"] right after managed sections.
		appended := append(written, []byte("\r\n# Standalone comment right above projects (must survive!)\r\n[projects.\"D:\\\\work\"]\r\ntrust_level = \"trusted\"\r\n")...)
		if err := os.WriteFile(cfgPath, appended, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore on torture TOML failed: %v", err)
		}

		restored := mustRead(t, cfgPath)
		if !bytes.HasPrefix(restored, utf8BOM) {
			t.Fatalf("expected leading UTF-8 BOM preserved after surgical Restore")
		}
		restoredStr := string(StripUTF8BOM(restored))
		if !strings.Contains(restoredStr, "\r\n") || strings.Contains(strings.ReplaceAll(restoredStr, "\r\n", ""), "\n") {
			t.Fatalf("expected pure CRLF line endings preserved after surgical Restore:\n%q", restoredStr)
		}
		for _, mustSurvive := range []string{
			`# Top user header comment (must survive!)`,
			`model = "old-user-model" # user pinned inline comment with """ quotes`,
			`my_unrelated_setting = true`,
			`top_arr_cmd = "echo keep-top-arr"`,
			`cmd = "echo keep-sub-hook"`,
			`timeout = 5`,
			`# Standalone comment right above projects (must survive!)`,
			`[projects."D:\\work"]`,
			`trust_level = "trusted"`,
			"fake_inside_multiline = \"must stay intact\"\r\n\r\n\r\nafter_double_blank = true",
		} {
			if !strings.Contains(restoredStr, mustSurvive) {
				t.Fatalf("surgical Restore lost %q:\n%s", mustSurvive, restoredStr)
			}
		}
		if strings.Contains(restoredStr, "gpt-5.4-codex") || strings.Contains(restoredStr, "requires_openai_auth") || strings.Contains(restoredStr, "[windows]") {
			t.Fatalf("surgical Restore left managed Codex entries behind:\n%s", restoredStr)
		}
	})

	t.Run("CFG_P0_2b2_top_level_quoted_array_table_survives_Write_and_surgical_Restore", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(WriteOptions{
			BaseURL: "https://api.example.com/v1",
			APIKey:  "sk-top-quoted-arr-1234",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		cfgPath := filepath.Join(dir, "config.toml")
		appended := string(mustRead(t, cfgPath)) + "\n[[\"model_providers.custom\"]]\ncmd = \"echo top-level-quoted-arr\"\n"
		if err := os.WriteFile(cfgPath, []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore with top-level quoted [[\"model_providers.custom\"]] failed: %v", err)
		}
		restored := string(mustRead(t, cfgPath))
		if !strings.Contains(restored, `[["model_providers.custom"]]`) || !strings.Contains(restored, `cmd = "echo top-level-quoted-arr"`) {
			t.Fatalf("CFG-P0-2b2 regression: top-level quoted array-of-tables keys wiped!\n%s", restored)
		}
		if strings.Contains(restored, "gpt-5.4-codex") || strings.Contains(restored, "requires_openai_auth") {
			t.Fatalf("expected managed keys removed:\n%s", restored)
		}
	})

	t.Run("RT_NEW_10_UTF16LE_and_UTF16BE_BOM_return_clear_Chinese_UserError", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			bom  []byte
		}{
			{"UTF-16LE", []byte{0xFF, 0xFE, 'm', 0, 'o', 0}},
			{"UTF-16BE", []byte{0xFE, 0xFF, 0, 'm', 0, 'o'}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), tc.bom, 0o600); err != nil {
					t.Fatal(err)
				}
				w := NewCodexWriter(dir)

				checkErr := func(op string, err error) {
					t.Helper()
					if err == nil {
						t.Fatalf("%s: expected error on %s BOM", op, tc.name)
					}
					var ue *ui.UserError
					if !errors.As(err, &ue) {
						t.Fatalf("%s: expected *ui.UserError, got %T: %v", op, err, err)
					}
					if !strings.Contains(ue.Error(), tc.name) || !strings.Contains(ue.Error(), "UTF-8") {
						t.Fatalf("%s: expected Chinese %s -> UTF-8 guidance, got: %v", op, tc.name, ue.Error())
					}
				}

				_, err := w.PreviewDefaults("windows")
				checkErr("PreviewDefaults", err)
				_, err = w.Write(WriteOptions{BaseURL: "https://api.example.com/v1", APIKey: "sk-1", Model: "gpt-5.4-codex"})
				checkErr("Write", err)
				_, err = w.ReadCurrent()
				checkErr("ReadCurrent", err)

				// Also verify ParseJSONObject rejects UTF-16 BOM with clear Chinese UserError.
				_, err = ParseJSONObject(tc.bom, "settings.json")
				checkErr("ParseJSONObject", err)
			})
		}
	})
}

// TestUCI5_PrivateConfigAndManifestNonFatalDegradation verifies RT-NEW-7 & CFG-P1-5 across all platforms:
// config.toml, backup/config.toml, auth.json, backup/auth.json, and manifest.json all use Private: true,
// and Hardened==false (e.g. WSL 9P / exFAT) degrades non-fatally with deduplicated warnings.
func TestUCI5_PrivateConfigAndManifestNonFatalDegradation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("approval_policy = \"on-request\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{\"keep\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origHook := writePrivateFileWithReport
	t.Cleanup(func() { writePrivateFileWithReport = origHook })

	var seen []string
	const warnMsg = "目标卷文件系统（9P/exFAT）不支持 NTFS 权限保护，已降级为常规写入"
	writePrivateFileWithReport = func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		seen = append(seen, filepath.ToSlash(path))
		if err := fsutil.AtomicWriteFile(path, data, perm); err != nil {
			return false, "", err
		}
		return false, warnMsg, nil
	}

	w := NewCodexWriter(dir)
	res, err := w.Write(WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-uci5-private-key",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("Write should succeed non-fatally when Hardened==false: %v", err)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != warnMsg {
		t.Fatalf("expected 1 deduplicated warning %q, got %v", warnMsg, res.Warnings)
	}
	if len(seen) != 5 {
		t.Fatalf("expected all 5 files (backup config.toml, backup auth.json, live config.toml, live auth.json, manifest.json) written via WritePrivateFile, got %d: %v", len(seen), seen)
	}

	m, err := ReadManifest(w.BackupDir())
	if err != nil {
		t.Fatal(err)
	}
	if !m.Files["config.toml"].Private || !m.Files["auth.json"].Private {
		t.Fatalf("expected Private=true on both config.toml and auth.json in manifest: %+v", m.Files)
	}
}

// TestCFGP04_Phase2MultiFileRestoreRollbackPreventsRetryDeadlock verifies that if File 2 fails
// during Phase-2 restore execution after File 1 was already mutated, File 1 is rolled back so
// a subsequent Restore(Force: false) retry succeeds without false-positive tamper lockout.
func TestCFGP04_Phase2MultiFileRestoreRollbackPreventsRetryDeadlock(t *testing.T) {
	dir := t.TempDir()
	origTOML := "model = \"orig-user-model\"\n"
	origAuth := "{\"OPENAI_API_KEY\":\"sk-orig-user\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-managed-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Note sorted key order in PlanMultiFileRestore: "auth.json" (File 1), then "config.toml" (File 2).
	// Inject a transient Phase-2 write failure on File 2 ("config.toml") AFTER File 1 ("auth.json") succeeds!
	origHook := writePrivateFileWithReport
	t.Cleanup(func() { writePrivateFileWithReport = origHook })

	failSecondFile := true
	writePrivateFileWithReport = func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		if failSecondFile && filepath.Base(path) == "config.toml" {
			return false, "", errors.New("simulated transient AV lock on config.toml during Phase 2")
		}
		return origHook(path, data, perm)
	}

	if err := w.Restore(RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected Restore to fail on injected Phase-2 config.toml error")
	}

	// File 1 ("auth.json") MUST have been rolled back to its managed state ("sk-managed-123456"),
	// NOT left at "sk-orig-user" (which would trigger a false tamper block on retry!).
	authAfterFail, _ := ParseJSONObject(mustRead(t, filepath.Join(dir, "auth.json")), "auth.json")
	if authAfterFail["OPENAI_API_KEY"] != "sk-managed-123456" {
		t.Fatalf("Phase-2 failed to roll back File 1 auth.json: got %v", authAfterFail["OPENAI_API_KEY"])
	}

	// Clear transient fault and retry Restore(Force: false) -> MUST succeed without --force!
	failSecondFile = false
	if err := w.Restore(RestoreOptions{Force: false}); err != nil {
		t.Fatalf("retry Restore(Force:false) after Phase-2 rollback failed: %v", err)
	}
	if string(mustRead(t, filepath.Join(dir, "config.toml"))) != origTOML {
		t.Fatalf("config.toml not restored to original after retry")
	}
	if string(mustRead(t, filepath.Join(dir, "auth.json"))) != origAuth {
		t.Fatalf("auth.json not restored to original after retry")
	}
}

// TestCFGP11_MultiRunRecursiveEmptyJSONParentPruning verifies that intermediate JSON objects
// (like {"env":{}}) created by agent-onboard across multiple runs/versions are pruned cleanly.
func TestCFGP11_MultiRunRecursiveEmptyJSONParentPruning(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "settings.json")

	// Run 1 creates "env" with env.A and deep "a.b.c1".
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

	// Run 2 (simulating tool upgrade adding env.B and a.d when "env" and "a" already exist on disk).
	r2, err := ApplyJSONPatch(r1.Data, "settings.json", []JSONPatchOp{
		{Path: "env.A", Policy: PolicyOverwrite, Value: "1"},
		{Path: "env.B", Policy: PolicyOverwrite, Value: "2"},
		{Path: "a.b.c1", Policy: PolicyOverwrite, Value: "x"},
		{Path: "a.d", Policy: PolicyOverwrite, Value: "y"},
	}, prev1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range r2.ManagedEntries {
		if !e.SectionCreated {
			t.Fatalf("expected SectionCreated=true propagated to %+v", e)
		}
	}

	// User also adds top-level "permissions" (triggering surgical restore) AND simulate a legacy v0.1.4
	// manifest where env.B had SectionCreated=false to prove post-loop pruning heals old manifests too!
	var obj map[string]any
	_ = json.Unmarshal(r2.Data, &obj)
	obj["permissions"] = map[string]any{"allow": []string{"Read"}}
	modBytes, _ := MarshalJSONObject(obj)
	if err := WriteFileAtomic(target, modBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	entriesWithLegacyGap := append([]ManagedEntry(nil), r2.ManagedEntries...)
	for i := range entriesWithLegacyGap {
		if entriesWithLegacyGap[i].Path == "env.B" {
			entriesWithLegacyGap[i].SectionCreated = false
		}
	}
	rec := FileBackupRecord{
		Private:         true,
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex(r2.Data),
		ManagedEntries:  entriesWithLegacyGap,
	}

	plan, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore: %v", err)
	}
	if err := ExecuteJSONRestorePlan(plan); err != nil {
		t.Fatal(err)
	}
	after, err := ParseJSONObject(mustRead(t, target), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, hasEnv := after["env"]; hasEnv {
		t.Fatalf("CFG-P1-1 regression: empty env object leaked after multi-run surgical restore: %+v", after)
	}
	if _, hasA := after["a"]; hasA {
		t.Fatalf("CFG-P1-1 regression: empty nested parent 'a' leaked after surgical restore: %+v", after)
	}
	if after["permissions"] == nil {
		t.Fatalf("expected user permissions preserved, got %+v", after)
	}
}

// TestCFGP12AndP17_TrimSpaceAndEmptyHomeFailClosed verifies that WriteOptions fields are trimmed
// consistently before writing/hashing and empty Home never touches CWD.
func TestCFGP12AndP17_TrimSpaceAndEmptyHomeFailClosed(t *testing.T) {
	// 1. Empty or whitespace-only Home fails closed on every CodexWriter method without touching CWD.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmpCWD := t.TempDir()
	if err := os.Chdir(tmpCWD); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	for _, empty := range []string{"", "   \t\n"} {
		w := NewCodexWriter(empty)
		if w.BackupDir() != "" || w.TargetPaths() != nil {
			t.Fatalf("expected empty BackupDir/TargetPaths for Home=%q", empty)
		}
		if _, err := w.PreviewDefaults("windows"); err == nil {
			t.Fatalf("expected PreviewDefaults error for empty Home=%q", empty)
		}
		if _, err := w.Write(WriteOptions{BaseURL: "https://a.com/v1", APIKey: "sk-1", Model: "m"}); err == nil {
			t.Fatalf("expected Write error for empty Home=%q", empty)
		}
		if _, err := w.PlanRestore(RestoreOptions{}); err == nil {
			t.Fatalf("expected PlanRestore error for empty Home=%q", empty)
		}
		if err := w.Restore(RestoreOptions{}); err == nil {
			t.Fatalf("expected Restore error for empty Home=%q", empty)
		}
		if _, err := w.ReadCurrent(); err == nil {
			t.Fatalf("expected ReadCurrent error for empty Home=%q", empty)
		}
	}
	entries, err := os.ReadDir(tmpCWD)
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty Home unexpectedly created files in CWD: %v (err=%v)", entries, err)
	}

	// 2. Leading/trailing spaces/newlines on WriteOptions are trimmed before writing and hashing.
	dir := t.TempDir()
	w := NewCodexWriter("  " + dir + "  ")
	if _, err := w.Write(WriteOptions{
		BaseURL:  "  https://api.example.com/v1 \r\n",
		APIKey:   " \tsk-trimmed-secret-12345\r\n ",
		Model:    "  gpt-5.4-codex  ",
		TargetOS: "  windows ",
	}); err != nil {
		t.Fatalf("Write with padded options: %v", err)
	}
	rawAuth, _ := ParseJSONObject(mustRead(t, filepath.Join(dir, "auth.json")), "auth.json")
	if rawAuth["OPENAI_API_KEY"] != "sk-trimmed-secret-12345" {
		t.Fatalf("APIKey was not trimmed before writing auth.json: %q", rawAuth["OPENAI_API_KEY"])
	}
	rawTOML, _ := ParseTOMLDoc(mustRead(t, filepath.Join(dir, "config.toml")), "config.toml")
	if rawTOML["model"] != "gpt-5.4-codex" {
		t.Fatalf("Model was not trimmed before writing config.toml: %q", rawTOML["model"])
	}
	// Append unmanaged section so surgical Restore validates WrittenSHA256 against trimmed values.
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, append(mustRead(t, cfgPath), []byte("\n[tui]\ntheme = \"dark\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(RestoreOptions{Force: false}); err != nil {
		t.Fatalf("Restore after trimmed Write failed: %v", err)
	}
}

func TestDefaultRuleHelpersAndDELAndMultilineScalarRoundTrip(t *testing.T) {
	// 1. PreviewDefaultRules, BuildDefaultOps, and CollectWrapUpNotes preserve multiple notes without truncation.
	rules := []DefaultRule{
		{
			Key:        "windows.sandbox",
			FileKey:    "config.toml",
			Path:       []string{"windows", "sandbox"},
			Value:      "unelevated",
			Tier:       2,
			TargetOS:   "windows",
			ApplyLabel: "apply-sandbox",
			KeptLabel:  "kept-sandbox",
			WrapUpNote: "note-1",
		},
		{
			Key:        "approval_policy",
			FileKey:    "config.toml",
			Path:       []string{"approval_policy"},
			Value:      "on-request",
			Tier:       1,
			TargetOS:   "",
			ApplyLabel: "apply-approval",
			KeptLabel:  "kept-approval",
			WrapUpNote: "note-2",
		},
	}

	previews, err := PreviewDefaultRules(rules, "windows", func(r DefaultRule) (bool, error) {
		return r.Key == "approval_policy", nil
	})
	if err != nil || len(previews) != 2 {
		t.Fatalf("PreviewDefaultRules(windows) = (%+v, %v)", previews, err)
	}
	if previews[0].AlreadySet || previews[0].Label != "apply-sandbox" || !previews[1].AlreadySet || previews[1].Label != "kept-approval" {
		t.Fatalf("unexpected previews: %+v", previews)
	}
	if linuxOps := BuildDefaultOps(rules, "config.toml", "linux"); len(linuxOps) != 1 || linuxOps[0].Key != "approval_policy" {
		t.Fatalf("BuildDefaultOps(linux) = %+v", linuxOps)
	}
	notes := CollectWrapUpNotes(rules, []string{"windows.sandbox", "approval_policy"})
	if len(notes) != 2 || notes[0] != "note-1" || notes[1] != "note-2" {
		t.Fatalf("CollectWrapUpNotes truncated notes: %v", notes)
	}

	// 2. Multiline scalar model = """...""" + DEL (0x7F) escaping merge and surgically restore cleanly.
	dir := t.TempDir()
	orig := "model = \"\"\"\ngpt-4-multiline\n\"\"\" # keep inline\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewCodexWriter(dir)
	if _, err := w.Write(WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-multiline-del-123",
		Model:   "gpt-5.4\x7fcodex",
	}); err != nil {
		t.Fatalf("Write with DEL (0x7F) in model: %v", err)
	}
	written := string(mustRead(t, filepath.Join(dir, "config.toml")))
	if !strings.Contains(written, `\u007f`) || !strings.Contains(written, "# keep inline") {
		t.Fatalf("expected 0x7F escaped as \\u007f and inline comment preserved:\n%s", written)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(written+"\n[tui]\ntheme = \"dark\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(RestoreOptions{Force: false}); err != nil {
		t.Fatalf("surgical Restore of multiline model: %v", err)
	}
	afterDoc, err := ParseTOMLDoc(mustRead(t, filepath.Join(dir, "config.toml")), "config.toml")
	if err != nil || afterDoc["model"] != "gpt-4-multiline\n" {
		t.Fatalf("multiline scalar model not restored: err=%v model=%q", err, afterDoc["model"])
	}
}
