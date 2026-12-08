package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONPatchApplyAndSurgicalRestoreLifecycle(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "claude-home")
	backupDir := filepath.Join(home, BackupDirName)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}

	settingsPath := filepath.Join(home, "settings.json")
	claudeJSONPath := filepath.Join(root, ".claude.json")

	// Pre-existing .claude.json with large integer ID and UTF-8 BOM.
	origClaude := append([]byte{0xEF, 0xBB, 0xBF}, []byte("{\n  \"userID\": 9007199254740993,\n  \"theme\": \"dark\"\n}\n")...)
	if err := os.WriteFile(claudeJSONPath, origClaude, 0o600); err != nil {
		t.Fatal(err)
	}

	// Fresh settings.json (does not exist yet).
	resSettings, err := ApplyJSONPatch(nil, "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://gw.example.com"},
		{Path: "env.ANTHROPIC_AUTH_TOKEN", Policy: PolicyOverwrite, Value: "sk-secret-token-123456"},
		{Path: "env.ANTHROPIC_MODEL", Policy: PolicyOverwrite, Value: "claude-sonnet-4-5"},
	}, nil)
	if err != nil {
		t.Fatalf("ApplyJSONPatch settings.json: %v", err)
	}
	if len(resSettings.ManagedEntries) != 3 {
		t.Fatalf("ManagedEntries len = %d, want 3", len(resSettings.ManagedEntries))
	}
	for _, e := range resSettings.ManagedEntries {
		if !e.SectionCreated || e.PreExisted {
			t.Fatalf("expected SectionCreated=true PreExisted=false for %+v", e)
		}
	}

	resClaude, err := ApplyJSONPatch(origClaude, ".claude.json", []JSONPatchOp{
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, nil)
	if err != nil {
		t.Fatalf("ApplyJSONPatch .claude.json: %v", err)
	}
	if len(resClaude.AppliedPaths) != 1 || resClaude.AppliedPaths[0] != "hasCompletedOnboarding" {
		t.Fatalf("AppliedPaths = %v", resClaude.AppliedPaths)
	}
	// Verify large integer preserved without float64 precision loss.
	if !strings.Contains(string(resClaude.Data), "9007199254740993") {
		t.Fatalf("large integer lost precision in %s", string(resClaude.Data))
	}

	// Backup & write files + manifest v2.
	if _, err := EnsureFileBackup(backupDir, nil, "settings.json", nil, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureFileBackup(backupDir, nil, ".claude.json", origClaude, true, true); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(settingsPath, resSettings.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(claudeJSONPath, resClaude.Data, 0o600); err != nil {
		t.Fatal(err)
	}

	manifest := &BackupManifest{
		SchemaVersion: ManifestSchemaV2,
		Files: map[string]FileBackupRecord{
			"settings.json": {
				Private:         true,
				OriginalExisted: false,
				ManagedSHA256:   SHA256Hex(resSettings.Data),
				ManagedEntries:  resSettings.ManagedEntries,
			},
			".claude.json": {
				TargetPath:      claudeJSONPath,
				Private:         true,
				OriginalExisted: true,
				ManagedSHA256:   SHA256Hex(resClaude.Data),
				ManagedEntries:  resClaude.ManagedEntries,
			},
		},
	}
	if err := WriteManifest(backupDir, manifest); err != nil {
		t.Fatal(err)
	}

	// Simulate Claude Code first launch mutating BOTH files with non-managed fields:
	// - settings.json gets a user-added "permissions" block
	// - .claude.json gets "numStartups": 1 and "projects": {}
	var sObj map[string]any
	if err := json.Unmarshal(resSettings.Data, &sObj); err != nil {
		t.Fatal(err)
	}
	sObj["permissions"] = map[string]any{"allow": []string{"Read"}}
	sMod, _ := MarshalJSONObject(sObj)
	if err := WriteFileAtomic(settingsPath, sMod, 0o600); err != nil {
		t.Fatal(err)
	}

	var cObj map[string]any
	if err := json.Unmarshal(resClaude.Data, &cObj); err != nil {
		t.Fatal(err)
	}
	cObj["numStartups"] = 1
	cMod, _ := MarshalJSONObject(cObj)
	if err := WriteFileAtomic(claudeJSONPath, cMod, 0o600); err != nil {
		t.Fatal(err)
	}

	// Non-force surgical restore must succeed, remove managed keys + empty env, and preserve CLI/user additions.
	pSettings, err := PlanJSONRestore(backupDir, home, "settings.json", manifest.Files["settings.json"], ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore settings.json: %v", err)
	}
	if pSettings.Action != JSONRestoreSurgical {
		t.Fatalf("settings action = %s, want surgical", pSettings.Action)
	}
	pClaude, err := PlanJSONRestore(backupDir, home, ".claude.json", manifest.Files[".claude.json"], ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore .claude.json: %v", err)
	}
	if pClaude.Action != JSONRestoreSurgical {
		t.Fatalf("claude action = %s, want surgical", pClaude.Action)
	}

	if err := ExecuteJSONRestorePlan(pSettings); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteJSONRestorePlan(pClaude); err != nil {
		t.Fatal(err)
	}

	afterSettings, _ := ParseJSONObject(mustRead(t, settingsPath), "settings.json")
	if _, hasEnv := afterSettings["env"]; hasEnv {
		t.Fatalf("expected empty newly-created env section to be pruned, got %+v", afterSettings)
	}
	if _, hasPerm := afterSettings["permissions"]; !hasPerm {
		t.Fatalf("expected user-added permissions preserved, got %+v", afterSettings)
	}

	afterClaude, _ := ParseJSONObject(mustRead(t, claudeJSONPath), ".claude.json")
	if _, hasOnboard := afterClaude["hasCompletedOnboarding"]; hasOnboard {
		t.Fatalf("expected managed hasCompletedOnboarding removed, got %+v", afterClaude)
	}
	if afterClaude["numStartups"] == nil || afterClaude["theme"] != "dark" {
		t.Fatalf("expected CLI numStartups and original theme preserved, got %+v", afterClaude)
	}
}

func TestJSONPatchBlocksOverwriteEditAndPreservesSetIfAbsentEdit(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "settings.json")

	res, err := ApplyJSONPatch(nil, "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://gw.example.com"},
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(target, res.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := FileBackupRecord{
		Private:         true,
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex(res.Data),
		ManagedEntries:  res.ManagedEntries,
	}

	// Case 1: User modifies set_if_absent entry to false -> non-force restore skips reverting it and preserves false.
	mod1 := []byte("{\n  \"env\": {\"ANTHROPIC_BASE_URL\": \"https://gw.example.com\"},\n  \"hasCompletedOnboarding\": false\n}\n")
	if err := WriteFileAtomic(target, mod1, 0o600); err != nil {
		t.Fatal(err)
	}
	plan1, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("expected set_if_absent user edit to succeed, got: %v", err)
	}
	if len(plan1.SkippedEntries) != 1 || plan1.SkippedEntries[0] != "hasCompletedOnboarding" {
		t.Fatalf("SkippedEntries = %v, want [hasCompletedOnboarding]", plan1.SkippedEntries)
	}
	if err := ExecuteJSONRestorePlan(plan1); err != nil {
		t.Fatal(err)
	}
	after1, _ := ParseJSONObject(mustRead(t, target), "settings.json")
	if after1["hasCompletedOnboarding"] != false {
		t.Fatalf("expected user-modified set_if_absent value false preserved, got %+v", after1)
	}
	if _, hasEnv := after1["env"]; hasEnv {
		t.Fatalf("expected untouched overwrite entry and empty env removed, got %+v", after1)
	}

	// Case 2: User modifies overwrite entry -> non-force restore MUST fail closed!
	mod2 := []byte("{\n  \"env\": {\"ANTHROPIC_BASE_URL\": \"https://manual-override.example.com\"},\n  \"hasCompletedOnboarding\": true\n}\n")
	if err := WriteFileAtomic(target, mod2, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, false); err == nil {
		t.Fatalf("expected non-force PlanJSONRestore to block modified overwrite entry")
	}

	// Force restore succeeds and deletes newly created file.
	planForce, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, true)
	if err != nil {
		t.Fatalf("force PlanJSONRestore: %v", err)
	}
	if planForce.Action != JSONRestoreDelete {
		t.Fatalf("force action = %s, want delete", planForce.Action)
	}
	if err := ExecuteJSONRestorePlan(planForce); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected target deleted on force restore")
	}
}

func TestJSONPatchFailClosedOnCorruptAndTypeConflictAndRepeatWrite(t *testing.T) {
	// Corrupt JSON fails closed.
	if _, err := ApplyJSONPatch([]byte(`{"broken":`), "settings.json", []JSONPatchOp{
		{Path: "env.A", Policy: PolicyOverwrite, Value: "1"},
	}, nil); err == nil {
		t.Fatalf("expected corrupt JSON to fail")
	}

	// Non-object parent ("env": "not-an-object") fails closed.
	if _, err := ApplyJSONPatch([]byte(`{"env":"string"}`), "settings.json", []JSONPatchOp{
		{Path: "env.A", Policy: PolicyOverwrite, Value: "1"},
	}, nil); err == nil {
		t.Fatalf("expected type conflict on env to fail closed")
	}

	// Repeat write: preserves PreExisted/SectionCreated, and releases set_if_absent if user modified it.
	first, err := ApplyJSONPatch([]byte(`{"env":{"ANTHROPIC_BASE_URL":"https://old.example.com"}}`), "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://first.example.com"},
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	prevRec := &FileBackupRecord{ManagedEntries: first.ManagedEntries}

	// User changes hasCompletedOnboarding to false before second configure.
	edited := strings.ReplaceAll(string(first.Data), `"hasCompletedOnboarding": true`, `"hasCompletedOnboarding": false`)
	second, err := ApplyJSONPatch([]byte(edited), "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://second.example.com"},
		{Path: "hasCompletedOnboarding", Policy: PolicySetIfAbsent, Value: true},
	}, prevRec)
	if err != nil {
		t.Fatal(err)
	}
	// hasCompletedOnboarding should no longer be managed and must stay false.
	if len(second.ManagedEntries) != 1 || second.ManagedEntries[0].Path != "env.ANTHROPIC_BASE_URL" {
		t.Fatalf("expected hasCompletedOnboarding released from management, got %+v", second.ManagedEntries)
	}
	if !second.ManagedEntries[0].PreExisted || second.ManagedEntries[0].SectionCreated {
		t.Fatalf("expected original PreExisted=true SectionCreated=false preserved, got %+v", second.ManagedEntries[0])
	}
	obj, _ := ParseJSONObject(second.Data, "settings.json")
	if obj["hasCompletedOnboarding"] != false {
		t.Fatalf("expected user-modified set_if_absent kept false, got %+v", obj)
	}
}

func TestJSONPatchSurgicalRestorePreExistedValueFromBackup(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "auth.json")

	orig := []byte("{\n  \"OPENAI_API_KEY\": \"sk-old-original\",\n  \"keep\": true\n}\n")
	if _, err := EnsureFileBackup(backupDir, nil, "auth.json", orig, true, true); err != nil {
		t.Fatal(err)
	}
	res, err := ApplyJSONPatch(orig, "auth.json", []JSONPatchOp{
		{Path: "OPENAI_API_KEY", Policy: PolicyOverwrite, Value: "sk-new-managed"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate Codex CLI writing an OAuth "tokens" block after onboarding.
	var obj map[string]any
	_ = json.Unmarshal(res.Data, &obj)
	obj["tokens"] = map[string]any{"access_token": "tok_123"}
	mod, _ := MarshalJSONObject(obj)
	if err := WriteFileAtomic(target, mod, 0o600); err != nil {
		t.Fatal(err)
	}

	rec := FileBackupRecord{
		Private:         true,
		OriginalExisted: true,
		ManagedSHA256:   SHA256Hex(res.Data),
		ManagedEntries:  res.ManagedEntries,
	}
	plan, err := PlanJSONRestore(backupDir, home, "auth.json", rec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore: %v", err)
	}
	if err := ExecuteJSONRestorePlan(plan); err != nil {
		t.Fatal(err)
	}
	after, _ := ParseJSONObject(mustRead(t, target), "auth.json")
	if after["OPENAI_API_KEY"] != "sk-old-original" {
		t.Fatalf("expected original OPENAI_API_KEY restored from backup, got %+v", after)
	}
	if after["tokens"] == nil || after["keep"] != true {
		t.Fatalf("expected CLI tokens and original keep preserved, got %+v", after)
	}
}

func TestJSONPatchEmptyNewlyCreatedFileDeletesZeroTrace(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "settings.json")

	res, err := ApplyJSONPatch(nil, "settings.json", []JSONPatchOp{
		{Path: "env.ANTHROPIC_BASE_URL", Policy: PolicyOverwrite, Value: "https://gw.example.com"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate formatting change (extra whitespace) so whole-file SHA differs, but still only managed key exists.
	if err := WriteFileAtomic(target, append(res.Data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := FileBackupRecord{
		Private:         true,
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex(res.Data),
		ManagedEntries:  res.ManagedEntries,
	}
	plan, err := PlanJSONRestore(backupDir, home, "settings.json", rec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore: %v", err)
	}
	if plan.Action != JSONRestoreDelete {
		t.Fatalf("expected delete when newly created file becomes empty {}, got %s", plan.Action)
	}
	if err := ExecuteJSONRestorePlan(plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected emptied new file deleted")
	}
}

func TestJSONPatchSchemaVersionEmptyManagedEntriesAndPolicyDeleted(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	target := filepath.Join(home, "settings.json")

	// 1. Empty ManagedEntries: v1 MUST block on modified file; v2 returns JSONRestoreNoop (preserving file) while --force still deletes/reverts.
	if err := WriteFileAtomic(target, []byte("{\"hasCompletedOnboarding\":false,\"numStartups\":2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyRec := FileBackupRecord{
		Private:         true,
		OriginalExisted: false,
		ManagedSHA256:   SHA256Hex([]byte("{\"hasCompletedOnboarding\":true}\n")),
		ManagedEntries:  nil,
	}
	if _, err := PlanJSONRestore(backupDir, home, "settings.json", emptyRec, ManifestSchemaV1, false); err == nil {
		t.Fatalf("expected legacy v1 empty ManagedEntries to block modified file")
	}
	planV2Noop, err := PlanJSONRestore(backupDir, home, "settings.json", emptyRec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("expected v2 empty ManagedEntries to succeed as noop, got: %v", err)
	}
	if planV2Noop.Action != JSONRestoreNoop {
		t.Fatalf("v2 empty ManagedEntries action = %s, want noop", planV2Noop.Action)
	}
	planForceDel, err := PlanJSONRestore(backupDir, home, "settings.json", emptyRec, ManifestSchemaV2, true)
	if err != nil || planForceDel.Action != JSONRestoreDelete {
		t.Fatalf("force restore on empty v2 rec = (%+v, %v), want delete", planForceDel, err)
	}

	// 2. PolicyDeleted: pre-existing env.ANTHROPIC_API_KEY was deleted during auth scheme switch to Bearer.
	origSettings := []byte("{\n  \"env\": {\n    \"ANTHROPIC_API_KEY\": \"sk-ant-original-user-key\"\n  }\n}\n")
	if _, err := EnsureFileBackup(backupDir, nil, "settings.json", origSettings, true, true); err != nil {
		t.Fatal(err)
	}
	tokenHash, err := CanonicalJSONSHA256("env.ANTHROPIC_AUTH_TOKEN", "sk-bearer-managed")
	if err != nil {
		t.Fatal(err)
	}
	delRec := FileBackupRecord{
		Private:         true,
		OriginalExisted: true,
		ManagedSHA256:   SHA256Hex([]byte("original-managed-snapshot")),
		ManagedEntries: []ManagedEntry{
			{Path: "env.ANTHROPIC_AUTH_TOKEN", Policy: PolicyOverwrite, PreExisted: false, WrittenSHA256: tokenHash},
			{Path: "env.ANTHROPIC_API_KEY", Policy: PolicyDeleted, PreExisted: true},
		},
	}

	// 2a. User added unrelated field -> surgical restore removes ANTHROPIC_AUTH_TOKEN AND restores original ANTHROPIC_API_KEY from backup!
	if err := WriteFileAtomic(target, []byte("{\n  \"env\": {\n    \"ANTHROPIC_AUTH_TOKEN\": \"sk-bearer-managed\"\n  },\n  \"permissions\": {\"allow\": [\"Read\"]}\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	planRestoreDeleted, err := PlanJSONRestore(backupDir, home, "settings.json", delRec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore PolicyDeleted (absent): %v", err)
	}
	if err := ExecuteJSONRestorePlan(planRestoreDeleted); err != nil {
		t.Fatal(err)
	}
	afterRestore, _ := ParseJSONObject(mustRead(t, target), "settings.json")
	gotKey, ok, _ := GetJSONPath(afterRestore, "env.ANTHROPIC_API_KEY")
	if !ok || gotKey != "sk-ant-original-user-key" {
		t.Fatalf("expected original ANTHROPIC_API_KEY restored from backup, got (%v, %v)", gotKey, ok)
	}
	if _, tokExists, _ := GetJSONPath(afterRestore, "env.ANTHROPIC_AUTH_TOKEN"); tokExists {
		t.Fatalf("expected managed ANTHROPIC_AUTH_TOKEN removed")
	}
	if afterRestore["permissions"] == nil {
		t.Fatalf("expected user-added permissions preserved")
	}

	// 2b. User manually re-populated ANTHROPIC_API_KEY with a new key -> surgical restore skips PolicyDeleted and keeps user's new key!
	if err := WriteFileAtomic(target, []byte("{\n  \"env\": {\n    \"ANTHROPIC_AUTH_TOKEN\": \"sk-bearer-managed\",\n    \"ANTHROPIC_API_KEY\": \"sk-ant-user-new-manual-key\"\n  }\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	planKeepManual, err := PlanJSONRestore(backupDir, home, "settings.json", delRec, ManifestSchemaV2, false)
	if err != nil {
		t.Fatalf("PlanJSONRestore PolicyDeleted (re-populated): %v", err)
	}
	if len(planKeepManual.SkippedEntries) != 1 || planKeepManual.SkippedEntries[0] != "env.ANTHROPIC_API_KEY" {
		t.Fatalf("SkippedEntries = %v, want [env.ANTHROPIC_API_KEY]", planKeepManual.SkippedEntries)
	}
	if err := ExecuteJSONRestorePlan(planKeepManual); err != nil {
		t.Fatal(err)
	}
	afterManual, _ := ParseJSONObject(mustRead(t, target), "settings.json")
	gotManualKey, ok, _ := GetJSONPath(afterManual, "env.ANTHROPIC_API_KEY")
	if !ok || gotManualKey != "sk-ant-user-new-manual-key" {
		t.Fatalf("expected user-repopulated ANTHROPIC_API_KEY preserved, got (%v, %v)", gotManualKey, ok)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}
