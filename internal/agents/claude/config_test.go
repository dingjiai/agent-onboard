package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/provider"
)

func withFakeUserHome(t *testing.T, fakeHome string) {
	t.Helper()
	orig := userHomeDirFn
	userHomeDirFn = func() (string, error) {
		return fakeHome, nil
	}
	t.Cleanup(func() {
		userHomeDirFn = orig
	})
}

func TestClaudeConfigDirAndStateFileResolution(t *testing.T) {
	fakeHome := t.TempDir()
	withFakeUserHome(t, fakeHome)

	// Case 1: CLAUDE_CONFIG_DIR unset -> ~/.claude and sibling ~/.claude.json
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir, err := ClaudeConfigDir()
	if err != nil {
		t.Fatalf("ClaudeConfigDir() default: %v", err)
	}
	wantDefaultDir := filepath.Join(fakeHome, ".claude")
	if dir != wantDefaultDir {
		t.Fatalf("ClaudeConfigDir() = %q, want %q", dir, wantDefaultDir)
	}
	gotState := ResolveClaudeStateFile(dir)
	wantDefaultState := filepath.Join(fakeHome, ".claude.json")
	if gotState != wantDefaultState {
		t.Fatalf("ResolveClaudeStateFile(default) = %q, want %q", gotState, wantDefaultState)
	}

	// Verify sibling-layout Write + Restore end-to-end against fakeHome (zero host touch).
	wSibling := NewClaudeWriter(dir)
	if _, err := wSibling.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com/v1",
		APIKey:  "sk-sibling-layout-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("sibling Write: %v", err)
	}
	if _, err := os.Stat(wantDefaultState); err != nil {
		t.Fatalf("expected sibling state file created at %s: %v", wantDefaultState, err)
	}
	if err := wSibling.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("sibling Restore: %v", err)
	}
	if _, err := os.Stat(wantDefaultState); !os.IsNotExist(err) {
		t.Fatalf("expected sibling state file removed on restore")
	}

	// Case 2: Isolated directory passed directly (e.g. t.TempDir() without CLAUDE_CONFIG_DIR)
	// MUST keep .claude.json inside the isolated dir and NEVER touch fakeHome/.claude.json.
	isolated := t.TempDir()
	wIsolated := NewClaudeWriter(isolated)
	wantIsolatedState := filepath.Join(isolated, ".claude.json")
	if got := wIsolated.TargetPaths()[1]; got != wantIsolatedState {
		t.Fatalf("isolated TargetPaths()[1] = %q, want %q", got, wantIsolatedState)
	}

	// Case 3: CLAUDE_CONFIG_DIR set -> <CLAUDE_CONFIG_DIR>/.claude.json
	customDir := filepath.Join(t.TempDir(), "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", customDir)
	dir2, err := ClaudeConfigDir()
	if err != nil {
		t.Fatalf("ClaudeConfigDir() custom: %v", err)
	}
	if dir2 != customDir {
		t.Fatalf("ClaudeConfigDir() = %q, want %q", dir2, customDir)
	}
	wantCustomState := filepath.Join(customDir, ".claude.json")
	if got := ResolveClaudeStateFile(dir2); got != wantCustomState {
		t.Fatalf("ResolveClaudeStateFile(custom) = %q, want %q", got, wantCustomState)
	}
}

func TestClaudeWriterFreshWriteReadAndRestoreZeroTrace(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	if w.ClientID() != "claude" {
		t.Fatalf("ClientID() = %q, want claude", w.ClientID())
	}

	// PreviewDefaults before first write: AlreadySet=false on all platforms.
	for _, targetOS := range []string{"windows", "linux", ""} {
		previews, err := w.PreviewDefaults(targetOS)
		if err != nil {
			t.Fatalf("PreviewDefaults(%q): %v", targetOS, err)
		}
		if len(previews) != 1 {
			t.Fatalf("PreviewDefaults(%q) len = %d, want 1", targetOS, len(previews))
		}
		if previews[0].Key != DefaultKeyOnboarding || previews[0].AlreadySet || previews[0].Tier != 1 {
			t.Fatalf("unexpected preview: %+v", previews[0])
		}
		if !strings.Contains(previews[0].Label, "hasCompletedOnboarding=true") {
			t.Fatalf("unexpected preview label: %q", previews[0].Label)
		}
	}

	const secret = "sk-ant-bearer-secret-9999"
	res, err := w.Write(config.WriteOptions{
		BaseURL:  "https://gw.example.com/v1/",
		APIKey:   secret,
		Model:    "claude-sonnet-4-5",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(res.WrittenPaths) != 2 {
		t.Fatalf("WrittenPaths = %v, want 2 files", res.WrittenPaths)
	}
	if len(res.AppliedDefaults) != 1 || res.AppliedDefaults[0] != DefaultKeyOnboarding {
		t.Fatalf("AppliedDefaults = %v, want [%s]", res.AppliedDefaults, DefaultKeyOnboarding)
	}

	// Verify settings.json stripped trailing /v1 and used ANTHROPIC_AUTH_TOKEN.
	settingsRaw, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	settingsObj, err := config.ParseJSONObject(settingsRaw, "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	envMap, ok := settingsObj["env"].(map[string]any)
	if !ok {
		t.Fatalf("expected env object in settings.json, got %+v", settingsObj)
	}
	if envMap["ANTHROPIC_BASE_URL"] != "https://gw.example.com" {
		t.Fatalf("ANTHROPIC_BASE_URL = %v, want https://gw.example.com", envMap["ANTHROPIC_BASE_URL"])
	}
	if envMap["ANTHROPIC_AUTH_TOKEN"] != secret {
		t.Fatalf("ANTHROPIC_AUTH_TOKEN mismatch")
	}
	if _, hasAPIKey := envMap["ANTHROPIC_API_KEY"]; hasAPIKey {
		t.Fatalf("did not expect ANTHROPIC_API_KEY on default Bearer scheme")
	}
	if envMap["ANTHROPIC_MODEL"] != "claude-sonnet-4-5" {
		t.Fatalf("ANTHROPIC_MODEL = %v, want claude-sonnet-4-5", envMap["ANTHROPIC_MODEL"])
	}

	// Verify .claude.json only has Tier 1 hasCompletedOnboarding=true and NO Tier 3 trust keys.
	stateRaw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatalf("read .claude.json: %v", err)
	}
	stateObj, err := config.ParseJSONObject(stateRaw, ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	if stateObj[DefaultKeyOnboarding] != true {
		t.Fatalf("hasCompletedOnboarding = %v, want true", stateObj[DefaultKeyOnboarding])
	}
	for _, forbidden := range []string{"hasTrustDialogAccepted", "permissions", "projects"} {
		if _, exists := stateObj[forbidden]; exists {
			t.Fatalf("forbidden Tier 3 key %q found in .claude.json", forbidden)
		}
	}

	// Verify manifest.json never stores plaintext credentials and marks private=true.
	manifestRaw, err := os.ReadFile(filepath.Join(w.BackupDir(), config.ManifestFile))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	if strings.Contains(string(manifestRaw), secret) {
		t.Fatalf("manifest.json leaked plaintext secret!")
	}
	m, err := config.ReadManifest(w.BackupDir())
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	if m.SchemaVersion != config.ManifestSchemaV2 {
		t.Fatalf("SchemaVersion = %d, want 2", m.SchemaVersion)
	}
	for _, key := range []string{"settings.json", ".claude.json"} {
		rec, ok := m.Files[key]
		if !ok {
			t.Fatalf("manifest missing %s", key)
		}
		if !rec.Private {
			t.Fatalf("manifest %s Private = false, want true", key)
		}
	}

	// ReadCurrent round-trip.
	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://gw.example.com" || cur.APIKey != secret || cur.Model != "claude-sonnet-4-5" || cur.AuthScheme != provider.AuthSchemeBearer {
		t.Fatalf("ReadCurrent = %+v", cur)
	}

	// PreviewDefaults after write reports AlreadySet=true.
	previewsAfter, err := w.PreviewDefaults("windows")
	if err != nil {
		t.Fatal(err)
	}
	if !previewsAfter[0].AlreadySet || !strings.Contains(previewsAfter[0].Label, "保持原样不修改") {
		t.Fatalf("PreviewDefaults after write = %+v", previewsAfter[0])
	}

	// Fresh install Restore deletes both created files and backup dir (zero trace).
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for _, p := range []string{
		filepath.Join(home, "settings.json"),
		filepath.Join(home, ".claude.json"),
		w.BackupDir(),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted after restore, stat err = %v", p, err)
		}
	}
}

func TestClaudeWriterAuthSchemeSwitchAndReadCurrentCompat(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)

	// First write: Bearer (env.ANTHROPIC_AUTH_TOKEN).
	if _, err := w.Write(config.WriteOptions{
		BaseURL:    "https://relay.example.com/v1",
		APIKey:     "sk-bearer-token-1111",
		Model:      "claude-sonnet-4-5",
		AuthScheme: provider.AuthSchemeBearer,
	}); err != nil {
		t.Fatalf("Write 1 (Bearer): %v", err)
	}

	// Second write: switch to x-api-key (env.ANTHROPIC_API_KEY); old ANTHROPIC_AUTH_TOKEN must be removed.
	if _, err := w.Write(config.WriteOptions{
		BaseURL:    "https://api.anthropic.com/v1",
		APIKey:     "sk-ant-api03-key-2222",
		Model:      "claude-opus-4-1-20250805",
		AuthScheme: provider.AuthSchemeXAPIKey,
	}); err != nil {
		t.Fatalf("Write 2 (x-api-key): %v", err)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent after switch: %v", err)
	}
	if cur.BaseURL != "https://api.anthropic.com" || cur.APIKey != "sk-ant-api03-key-2222" ||
		cur.Model != "claude-opus-4-1-20250805" || cur.AuthScheme != provider.AuthSchemeXAPIKey {
		t.Fatalf("ReadCurrent after switch = %+v", cur)
	}

	settingsObj, err := config.ParseJSONObject(mustReadFile(t, filepath.Join(home, "settings.json")), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	envMap := settingsObj["env"].(map[string]any)
	if _, hasOldToken := envMap["ANTHROPIC_AUTH_TOKEN"]; hasOldToken {
		t.Fatalf("stale ANTHROPIC_AUTH_TOKEN was not removed after switching to x-api-key")
	}

	// Simulate user adding a non-managed top-level field to settings.json, then surgical restore.
	// Because env was created on first write, switching auth scheme must still allow pruning empty env.
	settingsObj["permissions"] = map[string]any{"allow": []string{"Read"}}
	modBytes, err := config.MarshalJSONObject(settingsObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteFileAtomic(filepath.Join(home, "settings.json"), modBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("surgical Restore after auth switch: %v", err)
	}
	afterObj, err := config.ParseJSONObject(mustReadFile(t, filepath.Join(home, "settings.json")), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, hasEnv := afterObj["env"]; hasEnv {
		t.Fatalf("expected empty newly-created env pruned after auth switch restore, got %+v", afterObj)
	}
	if _, hasPerm := afterObj["permissions"]; !hasPerm {
		t.Fatalf("expected user-added permissions preserved, got %+v", afterObj)
	}

	// ReadCurrent compatibility: top-level "model" + env.ANTHROPIC_API_KEY.
	compatHome := t.TempDir()
	compatJSON := `{"model":"claude-3-7-sonnet-20250219","env":{"ANTHROPIC_BASE_URL":"https://api.anthropic.com","ANTHROPIC_API_KEY":"sk-ant-compat-3333"}}`
	if err := os.WriteFile(filepath.Join(compatHome, "settings.json"), []byte(compatJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	curCompat, err := NewClaudeWriter(compatHome).ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent compat: %v", err)
	}
	if curCompat.Model != "claude-3-7-sonnet-20250219" || curCompat.AuthScheme != provider.AuthSchemeXAPIKey || curCompat.APIKey != "sk-ant-compat-3333" {
		t.Fatalf("ReadCurrent compat = %+v", curCompat)
	}

	// Incomplete settings.json returns error.
	badHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(badHome, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://api.anthropic.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClaudeWriter(badHome).ReadCurrent(); err == nil {
		t.Fatalf("expected error for incomplete settings.json")
	}
}

func TestClaudeWriterSurgicalRestorePreservesCLIMutationsAndTamperProtection(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	settingsPath := filepath.Join(home, "settings.json")
	statePath := filepath.Join(home, ".claude.json")

	// Pre-existing files with UTF-8 BOM and unrelated user fields.
	origSettings := append([]byte{0xEF, 0xBB, 0xBF}, []byte("{\n  \"theme\": \"dark\",\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://original.example.com\",\n    \"CUSTOM_FLAG\": \"keep-me\"\n  }\n}\n")...)
	origState := append([]byte{0xEF, 0xBB, 0xBF}, []byte("{\n  \"userID\": 9007199254740993,\n  \"theme\": \"dark\"\n}\n")...)
	if err := os.WriteFile(settingsPath, origSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, origState, 0o600); err != nil {
		t.Fatal(err)
	}

	// Repeat Write twice: first-touch backup must remain the true original!
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://first.example.com/v1",
		APIKey:  "sk-first-key-1111",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Write 1: %v", err)
	}
	res2, err := w.Write(config.WriteOptions{
		BaseURL: "https://second.example.com/v1",
		APIKey:  "sk-second-key-2222",
		Model:   "claude-opus-4-1-20250805",
	})
	if err != nil {
		t.Fatalf("Write 2: %v", err)
	}
	// On second write, hasCompletedOnboarding was already set by first write, so AppliedDefaults is empty.
	if len(res2.AppliedDefaults) != 0 {
		t.Fatalf("Write 2 AppliedDefaults = %v, want empty", res2.AppliedDefaults)
	}

	// Simulate Claude Code first launch mutating .claude.json with numStartups/projects/mcpServers,
	// and user manually modifying hasCompletedOnboarding -> false.
	stObj, err := config.ParseJSONObject(mustReadFile(t, statePath), ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	stObj["numStartups"] = 3
	stObj["projects"] = map[string]any{"/workspace": map[string]any{"lastCost": 0.12}}
	stObj["mcpServers"] = map[string]any{"filesystem": map[string]any{"command": "npx"}}
	stObj[DefaultKeyOnboarding] = false
	stMod, err := config.MarshalJSONObject(stObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteFileAtomic(statePath, stMod, 0o600); err != nil {
		t.Fatal(err)
	}

	// Tamper with core managed overwrite entry env.ANTHROPIC_BASE_URL -> non-force Restore MUST block!
	sObj, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	sObj["hooks"] = map[string]any{"preTool": "echo hi"}
	sObj["env"].(map[string]any)["ANTHROPIC_BASE_URL"] = "https://manual-tamper.example.com"
	sTampered, err := config.MarshalJSONObject(sObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteFileAtomic(settingsPath, sTampered, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.Restore(config.RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected non-force Restore to block on manually edited env.ANTHROPIC_BASE_URL")
	}
	// Two-phase check: .claude.json must remain untouched after blocked Restore.
	stillSt, _ := config.ParseJSONObject(mustReadFile(t, statePath), ".claude.json")
	if stillSt["numStartups"] == nil {
		t.Fatalf("blocked Restore unexpectedly mutated .claude.json")
	}

	// Restore env.ANTHROPIC_BASE_URL back to managed value (keeping added "hooks") -> surgical Restore succeeds!
	sObj["env"].(map[string]any)["ANTHROPIC_BASE_URL"] = "https://second.example.com"
	sUntampered, _ := config.MarshalJSONObject(sObj)
	if err := config.WriteFileAtomic(settingsPath, sUntampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("surgical Restore: %v", err)
	}

	// Check settings.json: original ANTHROPIC_BASE_URL restored from first-touch backup,
	// added managed keys removed, user CUSTOM_FLAG & hooks preserved.
	afterSettings, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	afterEnv := afterSettings["env"].(map[string]any)
	if afterEnv["ANTHROPIC_BASE_URL"] != "https://original.example.com" {
		t.Fatalf("expected original ANTHROPIC_BASE_URL restored, got %v", afterEnv["ANTHROPIC_BASE_URL"])
	}
	if afterEnv["CUSTOM_FLAG"] != "keep-me" {
		t.Fatalf("expected CUSTOM_FLAG preserved, got %v", afterEnv["CUSTOM_FLAG"])
	}
	if _, exists := afterEnv["ANTHROPIC_AUTH_TOKEN"]; exists {
		t.Fatalf("expected managed ANTHROPIC_AUTH_TOKEN removed")
	}
	if _, exists := afterEnv["ANTHROPIC_MODEL"]; exists {
		t.Fatalf("expected managed ANTHROPIC_MODEL removed")
	}
	if afterSettings["hooks"] == nil || afterSettings["theme"] != "dark" {
		t.Fatalf("expected hooks and theme preserved, got %+v", afterSettings)
	}

	// Check .claude.json: CLI numStartups/projects/mcpServers preserved AND user-edited hasCompletedOnboarding=false preserved!
	afterState, err := config.ParseJSONObject(mustReadFile(t, statePath), ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	if afterState[DefaultKeyOnboarding] != false {
		t.Fatalf("expected user-modified hasCompletedOnboarding=false skipped/preserved, got %v", afterState[DefaultKeyOnboarding])
	}
	for _, k := range []string{"numStartups", "projects", "mcpServers", "userID"} {
		if afterState[k] == nil {
			t.Fatalf("expected %q preserved in .claude.json, got %+v", k, afterState)
		}
	}
}

func TestClaudeWriterForceRestoreRevertsSnapshotAfterTamper(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	settingsPath := filepath.Join(home, "settings.json")

	orig := []byte("{\n  \"theme\": \"light\"\n}\n")
	if err := os.WriteFile(settingsPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-force-test-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}

	// Tamper settings.json.
	if err := os.WriteFile(settingsPath, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://tampered.example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("Force Restore: %v", err)
	}
	got := mustReadFile(t, settingsPath)
	if string(got) != string(orig) {
		t.Fatalf("Force Restore settings.json = %q, want %q", string(got), string(orig))
	}
	if _, err := os.Stat(filepath.Join(home, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created .claude.json deleted on Force Restore")
	}
}

func TestClaudeWriterPreExistingOnboardingUntouchedAndCrossFileRollback(t *testing.T) {
	// Case A: Pre-existing hasCompletedOnboarding is never overwritten and does not block restore
	// even after Claude Code mutates .claude.json.
	home := t.TempDir()
	w := NewClaudeWriter(home)
	statePath := filepath.Join(home, ".claude.json")
	origState := []byte("{\n  \"hasCompletedOnboarding\": false,\n  \"theme\": \"dark\"\n}\n")
	if err := os.WriteFile(statePath, origState, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := w.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-preexisting-1234",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Write with pre-existing onboarding: %v", err)
	}
	if len(res.AppliedDefaults) != 0 {
		t.Fatalf("expected AppliedDefaults empty when hasCompletedOnboarding already exists, got %v", res.AppliedDefaults)
	}
	if string(mustReadFile(t, statePath)) != string(origState) {
		t.Fatalf("expected .claude.json byte-identical when onboarding already set")
	}

	// Claude Code mutates .claude.json; Restore(Force: false) must still succeed cleanly.
	if err := os.WriteFile(statePath, []byte(`{"hasCompletedOnboarding":false,"numStartups":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("Restore with untouched pre-existing .claude.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created settings.json deleted")
	}
	afterSt, _ := config.ParseJSONObject(mustReadFile(t, statePath), ".claude.json")
	if afterSt["hasCompletedOnboarding"] != false || afterSt["numStartups"] == nil {
		t.Fatalf("expected .claude.json preserved untouched, got %+v", afterSt)
	}

	// Case B: Corrupt .claude.json fails closed BEFORE mutating settings.json.
	corruptHome := t.TempDir()
	origSettings := []byte("{\"keep\":true}\n")
	if err := os.WriteFile(filepath.Join(corruptHome, "settings.json"), origSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptHome, ".claude.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClaudeWriter(corruptHome).Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-corrupt-test-1234",
		Model:   "claude-sonnet-4-5",
	}); err == nil {
		t.Fatalf("expected Write to fail closed on corrupt .claude.json")
	}
	if string(mustReadFile(t, filepath.Join(corruptHome, "settings.json"))) != string(origSettings) {
		t.Fatalf("settings.json was mutated despite corrupt .claude.json")
	}

	// Case C: Cross-file rollback when writing file 2 (.claude.json) fails at OS write time.
	rollbackHome := t.TempDir()
	origSettings2 := []byte("{\"pre\":1}\n")
	if err := os.WriteFile(filepath.Join(rollbackHome, "settings.json"), origSettings2, 0o600); err != nil {
		t.Fatal(err)
	}
	// Point StatePath at a non-writable path (a file's child path where parent is a regular file).
	blockerFile := filepath.Join(rollbackHome, "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wRollback := &ClaudeWriter{
		Home:      rollbackHome,
		StatePath: filepath.Join(blockerFile, ".claude.json"),
	}
	if _, err := wRollback.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-rollback-test-1234",
		Model:   "claude-sonnet-4-5",
	}); err == nil {
		t.Fatalf("expected Write to fail when StatePath parent is a file")
	}
	if string(mustReadFile(t, filepath.Join(rollbackHome, "settings.json"))) != string(origSettings2) {
		t.Fatalf("expected settings.json rolled back after file 2 failure")
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}

func TestClaudeWriterPlanRestoreTwoPhaseDoesNotMutateUntilExec(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com/v1",
		APIKey:  "sk-plan-restore-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	execFn, err := w.PlanRestore(config.RestoreOptions{Force: false})
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	// Disk MUST NOT be mutated before execFn is called.
	if _, err := os.Stat(filepath.Join(home, "settings.json")); err != nil {
		t.Fatalf("settings.json unexpectedly removed before execFn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude.json")); err != nil {
		t.Fatalf(".claude.json unexpectedly removed before execFn: %v", err)
	}
	if _, err := os.Stat(w.BackupDir()); err != nil {
		t.Fatalf("backup dir unexpectedly removed before execFn: %v", err)
	}

	if err := execFn(); err != nil {
		t.Fatalf("execFn: %v", err)
	}
	for _, p := range []string{
		filepath.Join(home, "settings.json"),
		filepath.Join(home, ".claude.json"),
		w.BackupDir(),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted after execFn, stat err = %v", p, err)
		}
	}
}

func TestClaudeWriterPreservesStateRecordWhenSetIfAbsentReleasedAndForceDeletes(t *testing.T) {
	runSetup := func(t *testing.T) (string, *ClaudeWriter, string) {
		t.Helper()
		home := t.TempDir()
		w := NewClaudeWriter(home)
		statePath := filepath.Join(home, ".claude.json")

		// Fresh write creates .claude.json (OriginalExisted=false, hasCompletedOnboarding=true).
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://first.example.com",
			APIKey:  "sk-release-1111",
			Model:   "claude-sonnet-4-5",
		}); err != nil {
			t.Fatalf("Write 1: %v", err)
		}

		// User customizes hasCompletedOnboarding=false and Claude writes numStartups.
		if err := os.WriteFile(statePath, []byte("{\n  \"hasCompletedOnboarding\": false,\n  \"numStartups\": 2\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Repeat Write releases set_if_absent management, but MUST keep .claude.json backup record in manifest v2.
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://second.example.com",
			APIKey:  "sk-release-2222",
			Model:   "claude-sonnet-4-5",
		}); err != nil {
			t.Fatalf("Write 2: %v", err)
		}

		m, err := config.ReadManifest(w.BackupDir())
		if err != nil {
			t.Fatalf("ReadManifest: %v", err)
		}
		rec, ok := m.Files[".claude.json"]
		if !ok {
			t.Fatalf("expected .claude.json backup record preserved in manifest v2 after release")
		}
		if rec.OriginalExisted {
			t.Fatalf("expected OriginalExisted=false preserved")
		}
		if len(rec.ManagedEntries) != 0 {
			t.Fatalf("expected empty ManagedEntries after release, got %+v", rec.ManagedEntries)
		}
		return home, w, statePath
	}

	// Non-force Restore: v2 empty ManagedEntries -> JSONRestoreNoop (preserves user's customized .claude.json).
	home1, w1, statePath1 := runSetup(t)
	if err := w1.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("non-force Restore after release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home1, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created settings.json deleted")
	}
	after1, err := config.ParseJSONObject(mustReadFile(t, statePath1), ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	if after1["hasCompletedOnboarding"] != false || after1["numStartups"] == nil {
		t.Fatalf("expected customized .claude.json preserved on non-force restore, got %+v", after1)
	}

	// Force Restore: OriginalExisted=false preserved -> completely deletes the originally created .claude.json!
	_, w2, statePath2 := runSetup(t)
	if err := w2.Restore(config.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("force Restore after release: %v", err)
	}
	if _, err := os.Stat(statePath2); !os.IsNotExist(err) {
		t.Fatalf("expected originally created .claude.json deleted on Force restore, stat err = %v", err)
	}
}

func TestClaudeWriterAuthSwitchPolicyDeletedBidirectionalSurgicalRestore(t *testing.T) {
	// Direction 1: User pre-existing ANTHROPIC_API_KEY -> switched to Bearer -> repeat Write Bearer ->
	// external edit adds permissions -> non-force surgical Restore must backfill original ANTHROPIC_API_KEY.
	t.Run("api-key to bearer backfills original api-key on surgical restore", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		settingsPath := filepath.Join(home, "settings.json")

		orig := "{\n  \"env\": {\n    \"ANTHROPIC_API_KEY\": \"sk-user-orig-xkey\",\n    \"ANTHROPIC_BASE_URL\": \"https://orig.anthropic.com\"\n  }\n}\n"
		if err := os.WriteFile(settingsPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay1.example.com/v1",
			APIKey:     "sk-managed-bearer-1",
			Model:      "claude-sonnet-4-5",
			AuthScheme: provider.AuthSchemeBearer,
		}); err != nil {
			t.Fatalf("Write 1: %v", err)
		}
		// Repeat Write with same Bearer scheme MUST keep PolicyDeleted entry for original ANTHROPIC_API_KEY.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay2.example.com/v1",
			APIKey:     "sk-managed-bearer-2",
			Model:      "claude-sonnet-4-5",
			AuthScheme: provider.AuthSchemeBearer,
		}); err != nil {
			t.Fatalf("Write 2: %v", err)
		}

		// Simulate Claude CLI/user adding non-managed field (exits whole-file fast path).
		obj, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		obj["permissions"] = map[string]any{"allow": []string{"Read"}}
		mod, _ := config.MarshalJSONObject(obj)
		if err := config.WriteFileAtomic(settingsPath, mod, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore: %v", err)
		}
		after, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		envMap := after["env"].(map[string]any)
		if envMap["ANTHROPIC_API_KEY"] != "sk-user-orig-xkey" {
			t.Fatalf("expected original ANTHROPIC_API_KEY backfilled, got %+v", envMap)
		}
		if envMap["ANTHROPIC_BASE_URL"] != "https://orig.anthropic.com" {
			t.Fatalf("expected original ANTHROPIC_BASE_URL restored, got %+v", envMap)
		}
		if _, hasBearer := envMap["ANTHROPIC_AUTH_TOKEN"]; hasBearer {
			t.Fatalf("expected managed ANTHROPIC_AUTH_TOKEN removed, got %+v", envMap)
		}
		if after["permissions"] == nil {
			t.Fatalf("expected permissions preserved")
		}
	})

	// Direction 2: User pre-existing ANTHROPIC_AUTH_TOKEN -> switched to x-api-key ->
	// external edit adds permissions -> non-force surgical Restore must backfill original ANTHROPIC_AUTH_TOKEN.
	t.Run("bearer to api-key backfills original auth token on surgical restore", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		settingsPath := filepath.Join(home, "settings.json")

		orig := "{\n  \"env\": {\n    \"ANTHROPIC_AUTH_TOKEN\": \"sk-user-orig-bearer\"\n  }\n}\n"
		if err := os.WriteFile(settingsPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://api.anthropic.com/v1",
			APIKey:     "sk-managed-xkey-1",
			Model:      "claude-sonnet-4-5",
			AuthScheme: provider.AuthSchemeXAPIKey,
		}); err != nil {
			t.Fatalf("Write x-api-key: %v", err)
		}

		obj, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		obj["permissions"] = map[string]any{"allow": []string{"Read"}}
		mod, _ := config.MarshalJSONObject(obj)
		if err := config.WriteFileAtomic(settingsPath, mod, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore: %v", err)
		}
		after, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		envMap := after["env"].(map[string]any)
		if envMap["ANTHROPIC_AUTH_TOKEN"] != "sk-user-orig-bearer" {
			t.Fatalf("expected original ANTHROPIC_AUTH_TOKEN backfilled, got %+v", envMap)
		}
		if _, hasXKey := envMap["ANTHROPIC_API_KEY"]; hasXKey {
			t.Fatalf("expected managed ANTHROPIC_API_KEY removed, got %+v", envMap)
		}
	})

	// Manual re-fill case: if user manually re-populated the deleted key before Restore, preserve user's new value.
	t.Run("preserves manually re-populated opposite auth key on surgical restore", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		settingsPath := filepath.Join(home, "settings.json")

		orig := "{\n  \"env\": {\n    \"ANTHROPIC_API_KEY\": \"sk-user-orig-xkey\"\n  }\n}\n"
		if err := os.WriteFile(settingsPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay.example.com",
			APIKey:     "sk-managed-bearer-1",
			Model:      "claude-sonnet-4-5",
			AuthScheme: provider.AuthSchemeBearer,
		}); err != nil {
			t.Fatal(err)
		}

		obj, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		obj["env"].(map[string]any)["ANTHROPIC_API_KEY"] = "sk-user-manual-refill"
		mod, _ := config.MarshalJSONObject(obj)
		if err := config.WriteFileAtomic(settingsPath, mod, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore with manual refill: %v", err)
		}
		after, err := config.ParseJSONObject(mustReadFile(t, settingsPath), "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		envMap := after["env"].(map[string]any)
		if envMap["ANTHROPIC_API_KEY"] != "sk-user-manual-refill" {
			t.Fatalf("expected user-refilled ANTHROPIC_API_KEY preserved, got %+v", envMap)
		}
	})
}

func TestClaudeWriterReadManifestCorruptFailsClosedWithoutOverwritingBackup(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	settingsPath := filepath.Join(home, "settings.json")

	origSettings := []byte("{\n  \"theme\": \"original\"\n}\n")
	if err := os.WriteFile(settingsPath, origSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://first.example.com",
		APIKey:  "sk-first-valid-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Write 1: %v", err)
	}

	backupSettingsPath := filepath.Join(w.BackupDir(), "settings.json")
	liveAfterFirst := mustReadFile(t, settingsPath)

	// Corrupt manifest.json (non-ErrNotExist error on ReadManifest).
	manifestPath := filepath.Join(w.BackupDir(), config.ManifestFile)
	if err := os.WriteFile(manifestPath, []byte("{corrupt-manifest"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Second Write MUST fail closed and MUST NOT overwrite original backup or live settings.json.
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://second.example.com",
		APIKey:  "sk-second-should-abort-5678",
		Model:   "claude-sonnet-4-5",
	}); err == nil {
		t.Fatalf("expected Write to fail closed when manifest.json is corrupt")
	}
	if string(mustReadFile(t, backupSettingsPath)) != string(origSettings) {
		t.Fatalf("original backup settings.json was overwritten!")
	}
	if string(mustReadFile(t, settingsPath)) != string(liveAfterFirst) {
		t.Fatalf("live settings.json was mutated despite corrupt manifest!")
	}
}
