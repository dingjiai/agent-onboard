package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTOMLAndJSONMapMergeAndValidation(t *testing.T) {
	// Reject UTF-16 BOM on both JSON and TOML.
	utf16 := []byte{0xFF, 0xFE, 'm', 0x00}
	if _, err := ParseTOMLDoc(utf16, "config.toml"); err == nil {
		t.Fatalf("expected UTF-16 TOML rejected")
	}
	if _, err := ParseJSONObject(utf16, "settings.json"); err == nil {
		t.Fatalf("expected UTF-16 JSON rejected")
	}

	// Corrupt syntax fails closed.
	if _, err := ParseTOMLDoc([]byte("model = [broken\n"), "config.toml"); err == nil {
		t.Fatalf("expected broken TOML rejected")
	}
	if _, err := ParseJSONObject([]byte(`["not-an-object"]`), "settings.json"); err == nil {
		t.Fatalf("expected non-object JSON rejected")
	}

	// Preserve unrelated TOML tables while setting managed paths and defaults.
	origTOML := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`
approval_policy = "on-request"

[mcp_servers.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]

[projects."D:\\work\\demo"]
trust_level = "trusted"
`)...)
	doc, err := ParseTOMLDoc(origTOML, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc: %v", err)
	}
	if err := SetMapPath(doc, []string{"model"}, "gpt-5.4"); err != nil {
		t.Fatal(err)
	}
	rules := []DefaultRule{
		{
			Key:      "windows.sandbox",
			FileKey:  "config.toml",
			Path:     []string{"windows", "sandbox"},
			Value:    "unelevated",
			TargetOS: "windows",
		},
	}
	syncRes, err := SyncPresetsInMap(doc, rules, "config.toml", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || len(syncRes.Applied) != 1 || syncRes.Applied[0] != "windows.sandbox" {
		t.Fatalf("SyncPresetsInMap = (%+v, %v)", syncRes, err)
	}

	out, err := MarshalTOMLDoc(doc)
	if err != nil {
		t.Fatalf("MarshalTOMLDoc: %v", err)
	}
	reparsed, err := ParseTOMLDoc(out, "config.toml")
	if err != nil {
		t.Fatalf("re-parse TOML: %v", err)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"mcp_servers", "github", "command"}); !ok || v != "npx" {
		t.Fatalf("lost mcp_servers.github: %+v", reparsed)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"projects", `D:\work\demo`, "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("lost projects table: %+v", reparsed)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"windows", "sandbox"}); !ok || v != "unelevated" {
		t.Fatalf("missing windows.sandbox: %+v", reparsed)
	}
}

func TestFirstTouchBakNeverOverwrittenAndRollbackOnWriteFailure(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	cfgPath := filepath.Join(home, "config.toml")
	authPath := filepath.Join(home, "auth.json")

	origCfg := []byte("approval_policy = \"never\"\n")
	if err := os.WriteFile(cfgPath, origCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// First commit backs up origCfg -> config.toml.bak and records auth.json as OriginalExisted=false.
	_, err := CommitFiles(CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         backupDir,
		Files: []StagedWrite{
			{Key: "config.toml", TargetPath: cfgPath, OrigData: origCfg, OrigExisted: true, NewData: []byte("model = \"v1\"\n")},
			{Key: "auth.json", TargetPath: authPath, OrigExisted: false, NewData: []byte("{\"OPENAI_API_KEY\":\"k1\"}\n")},
		},
	})
	if err != nil {
		t.Fatalf("first CommitFiles: %v", err)
	}

	// Second commit MUST NOT overwrite config.toml.bak or mark auth.json as pre-existing!
	curCfg, _ := os.ReadFile(cfgPath)
	curAuth, _ := os.ReadFile(authPath)
	_, err = CommitFiles(CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         backupDir,
		Files: []StagedWrite{
			{Key: "config.toml", TargetPath: cfgPath, OrigData: curCfg, OrigExisted: true, NewData: []byte("model = \"v2\"\n")},
			{Key: "auth.json", TargetPath: authPath, OrigData: curAuth, OrigExisted: true, NewData: []byte("{\"OPENAI_API_KEY\":\"k2\"}\n")},
		},
	})
	if err != nil {
		t.Fatalf("second CommitFiles: %v", err)
	}

	bakBytes, err := os.ReadFile(filepath.Join(backupDir, "config.toml.bak"))
	if err != nil || string(bakBytes) != string(origCfg) {
		t.Fatalf("config.toml.bak overwritten! got=%q want=%q (err=%v)", string(bakBytes), string(origCfg), err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "auth.json.bak")); !os.IsNotExist(err) {
		t.Fatalf("auth.json.bak should not exist for newly created file")
	}

	// Inject fault on second file during a third commit -> config.toml rolls back to v2!
	prevWriter := writeAtomicFn
	writeAtomicFn = func(path string, data []byte, mode os.FileMode) error {
		if path == authPath {
			return errors.New("disk full")
		}
		return prevWriter(path, data, mode)
	}
	_, err = CommitFiles(CommitRequest{
		ClientDisplayName: "Codex",
		BackupDir:         backupDir,
		Files: []StagedWrite{
			{Key: "config.toml", TargetPath: cfgPath, OrigData: []byte("model = \"v2\"\n"), OrigExisted: true, NewData: []byte("model = \"v3\"\n")},
			{Key: "auth.json", TargetPath: authPath, OrigData: []byte("{\"OPENAI_API_KEY\":\"k2\"}\n"), OrigExisted: true, NewData: []byte("{\"OPENAI_API_KEY\":\"k3\"}\n")},
		},
	})
	writeAtomicFn = prevWriter
	if err == nil {
		t.Fatalf("expected CommitFiles to fail on injected fault")
	}
	afterRollback, _ := os.ReadFile(cfgPath)
	if string(afterRollback) != "model = \"v2\"\n" {
		t.Fatalf("expected config.toml rolled back to v2, got %q", string(afterRollback))
	}

	// Even if user subsequently edited config.toml directly, Restore succeeds without tamper-blocking!
	if err := os.WriteFile(cfgPath, []byte("model = \"user-edited\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreFiles(RestoreRequest{
		ClientDisplayName: "Codex",
		ConfigHome:        home,
		BackupDir:         backupDir,
	}); err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	restoredCfg, err := os.ReadFile(cfgPath)
	if err != nil || string(restoredCfg) != string(origCfg) {
		t.Fatalf("restored config.toml = %q, want %q (err=%v)", string(restoredCfg), string(origCfg), err)
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("expected newly created auth.json removed on restore")
	}
	if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
		t.Fatalf("expected backupDir removed after restore")
	}
}

func TestRestoreScopeContainmentRejectsTraversal(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	evilManifest := `{"schema_version":1,"files":{"../evil.json":{"scope":"config_home","original_existed":false}}}`
	if err := os.WriteFile(filepath.Join(backupDir, ManifestFile), []byte(evilManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreFiles(RestoreRequest{ConfigHome: home, BackupDir: backupDir}); err == nil {
		t.Fatalf("expected path traversal key in manifest rejected")
	}

	nonClaudeUserScope := `{"schema_version":1,"files":{"settings.json":{"scope":"user_home","original_existed":false}}}`
	if err := os.WriteFile(filepath.Join(backupDir, ManifestFile), []byte(nonClaudeUserScope), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreFiles(RestoreRequest{ConfigHome: home, UserHome: t.TempDir(), BackupDir: backupDir}); err == nil || !strings.Contains(err.Error(), "校验未通过") {
		t.Fatalf("expected user_home scope on settings.json rejected, got %v", err)
	}
}

func TestSyncPresetsAndRestoreDottedWorkspacePath(t *testing.T) {
	home := t.TempDir()
	backupDir := filepath.Join(home, BackupDirName)
	rules := []DefaultRule{
		{Key: "theme", FileKey: "state.json", Path: []string{"theme"}, Value: "dark"},
		{Key: "projects.trust", FileKey: "state.json", Path: []string{"projects", "hasTrustDialogAccepted"}, Value: true, Kind: PresetKindWorkspaceMap, WorkspaceSlash: true},
		{Key: "trustedWorkspaces", FileKey: "state.json", Path: []string{"trustedWorkspaces"}, Kind: PresetKindWorkspaceArr},
	}

	// Pre-existing user theme="light" and user trustedWorkspaces entry must never be overwritten or deleted.
	orig := []byte("{\n  \"theme\": \"light\",\n  \"trustedWorkspaces\": [\"D:\\\\user.keep\"],\n  \"other\": 1\n}\n")
	statePath := filepath.Join(home, "state.json")
	if err := os.WriteFile(statePath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := ParseJSONObject(orig, "state.json")
	if err != nil {
		t.Fatal(err)
	}

	ws := `C:\Users\a.b\my.repo`
	sRes, err := SyncPresetsInMap(doc, rules, "state.json", PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
	})
	if err != nil {
		t.Fatalf("SyncPresetsInMap enable: %v", err)
	}
	if doc["theme"] != "light" {
		t.Fatalf("pre-existing user theme overwritten: %v", doc["theme"])
	}
	if v, ok, _ := GetMapPath(doc, []string{"projects", "C:/Users/a.b/my.repo", "hasTrustDialogAccepted"}); !ok || v != true {
		t.Fatalf("expected dotted workspace trust written with forward slashes, got (%v, %v)", v, ok)
	}

	newData, err := MarshalJSONObject(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CommitFiles(CommitRequest{
		ClientDisplayName: "Test",
		BackupDir:         backupDir,
		Files: []StagedWrite{{
			Key: "state.json", TargetPath: statePath, Scope: ScopeConfigHome,
			OrigData: orig, OrigExisted: true, NewData: newData, CreatedPaths: sRes.CreatedPaths,
		}},
	}); err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}

	// Unchecking all presets must retract ONLY managed items and preserve user's theme="light" & D:\user.keep.
	rRes, err := SyncPresetsInMap(doc, rules, "state.json", PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"theme": false, "projects.trust": false, "trustedWorkspaces": false},
		Managed: sRes.Managed,
	})
	if err != nil {
		t.Fatalf("SyncPresetsInMap disable: %v", err)
	}
	if !rRes.Modified || doc["theme"] != "light" {
		t.Fatalf("expected managed retracted and user theme kept, got mod=%v doc=%+v", rRes.Modified, doc)
	}
	if _, exists := doc["projects"]; exists {
		t.Fatalf("expected empty projects table pruned after retraction, got %+v", doc["projects"])
	}
	if tw, _ := doc["trustedWorkspaces"].([]string); len(tw) != 1 || tw[0] != `D:\user.keep` {
		t.Fatalf("expected user trustedWorkspaces preserved, got %#v", doc["trustedWorkspaces"])
	}

	// RestoreFiles must cleanly remove dotted-path CreatedPaths without splitting on '.' and preserve post-write user edits.
	if err := RestoreFiles(RestoreRequest{ClientDisplayName: "Test", ConfigHome: home, BackupDir: backupDir}); err != nil {
		t.Fatalf("RestoreFiles: %v", err)
	}
	restoredRaw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	restoredDoc, err := ParseJSONObject(restoredRaw, "state.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := restoredDoc["projects"]; exists {
		t.Fatalf("expected dotted workspace project removed on RestoreFiles, got %+v", restoredDoc)
	}
	if restoredDoc["theme"] != "light" {
		t.Fatalf("expected user theme preserved after restore, got %+v", restoredDoc)
	}
}

func TestSyncPresetsExtraFieldsIndependentManagedTokens(t *testing.T) {
	rules := []DefaultRule{
		{
			Key:         "onboardingComplete",
			FileKey:     "onboarding.json",
			Path:        []string{"onboardingComplete"},
			Value:       true,
			ExtraFields: map[string]any{"consumerOnboardingComplete": true},
		},
	}

	// Case 1: consumerOnboardingComplete pre-exists on disk, onboardingComplete does not.
	doc := map[string]any{"consumerOnboardingComplete": true}
	res1, err := SyncPresetsInMap(doc, rules, "onboarding.json", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || !res1.Modified || doc["onboardingComplete"] != true {
		t.Fatalf("enable failed: res=%+v err=%v doc=%+v", res1, err, doc)
	}
	res2, err := SyncPresetsInMap(doc, rules, "onboarding.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"onboardingComplete": false},
		Managed:  res1.Managed,
	})
	if err != nil || !res2.Modified {
		t.Fatalf("disable failed: res=%+v err=%v", res2, err)
	}
	if _, exists := doc["onboardingComplete"]; exists {
		t.Fatalf("expected managed onboardingComplete deleted, got %+v", doc)
	}
	if doc["consumerOnboardingComplete"] != true {
		t.Fatalf("pre-existing consumerOnboardingComplete must NOT be deleted: %+v", doc)
	}

	// Case 2: onboardingComplete pre-exists on disk, consumerOnboardingComplete does not.
	doc2 := map[string]any{"onboardingComplete": true}
	res3, err := SyncPresetsInMap(doc2, rules, "onboarding.json", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || !res3.Modified || doc2["consumerOnboardingComplete"] != true {
		t.Fatalf("enable case 2 failed: res=%+v err=%v doc=%+v", res3, err, doc2)
	}
	res4, err := SyncPresetsInMap(doc2, rules, "onboarding.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"onboardingComplete": false},
		Managed:  res3.Managed,
	})
	if err != nil || !res4.Modified {
		t.Fatalf("disable case 2 failed: res=%+v err=%v", res4, err)
	}
	if doc2["onboardingComplete"] != true {
		t.Fatalf("pre-existing onboardingComplete must NOT be deleted: %+v", doc2)
	}
	if _, exists := doc2["consumerOnboardingComplete"]; exists {
		t.Fatalf("expected managed consumerOnboardingComplete deleted, got %+v", doc2)
	}
}
