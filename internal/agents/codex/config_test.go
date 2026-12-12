package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestCodexWriterMergePreservesUserTablesAndRestoresFirstTouchBak(t *testing.T) {
	dir := t.TempDir()
	origTOML := `approval_policy = "on-request"

[mcp_servers.filesystem]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "D:/code"]

[projects."D:/code"]
trust_level = "trusted"

[model_providers.custom]
name = "custom"
base_url = "https://old.example.com/v1"
experimental_bearer_token = "sk-legacy-plaintext"
`
	origAuth := `{"extra_token":"keep-me"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	previews, err := w.PreviewDefaults("windows")
	if err != nil || len(previews) != 1 || previews[0].AlreadySet {
		t.Fatalf("PreviewDefaults(windows) = (%+v, %v)", previews, err)
	}

	res1, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.first.com/v1",
		APIKey:   "sk-first-key",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if !slices.Contains(res1.AppliedDefaults, WindowsSandboxDefaultKey) {
		t.Fatalf("AppliedDefaults = %v, want %s included", res1.AppliedDefaults, WindowsSandboxDefaultKey)
	}

	gotTOMLBytes, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(gotTOMLBytes, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc written: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "experimental_bearer_token"}); !ok || v != "sk-first-key" {
		t.Fatalf("expected experimental_bearer_token=sk-first-key in config.toml: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "requires_openai_auth"}); !ok || v != false {
		t.Fatalf("expected requires_openai_auth=false in config.toml: %+v", doc)
	}
	// auth.json must remain byte-for-byte untouched by Write().
	gotAuthBytes, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(gotAuthBytes) != origAuth {
		t.Fatalf("Write() must not modify auth.json:\ngot:\n%s\nwant:\n%s", string(gotAuthBytes), origAuth)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"mcp_servers", "filesystem", "command"}); !ok || v != "npx" {
		t.Fatalf("lost mcp_servers.filesystem: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"projects", "D:/code", "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("lost projects table: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"windows", "sandbox"}); !ok || v != "unelevated" {
		t.Fatalf("missing windows.sandbox default: %+v", doc)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.first.com/v1" || cur.APIKey != "sk-first-key" || cur.Model != "gpt-5.4-codex" {
		t.Fatalf("ReadCurrent = %+v", cur)
	}

	// Second Write updates live config without overwriting initial .bak snapshots!
	res2, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.second.com/v1",
		APIKey:   "sk-second-key",
		Model:    "gpt-5.5-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(res2.AppliedDefaults) != 0 {
		t.Fatalf("expected windows.sandbox already set on second Write, got %v", res2.AppliedDefaults)
	}

	// User edits config.toml after Write -> Restore still restores initial .bak cleanly!
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(gotTOMLBytes, []byte("\n# user tweak\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	restoredTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if string(restoredTOML) != origTOML {
		t.Fatalf("restored config.toml mismatch:\ngot:\n%s\nwant:\n%s", string(restoredTOML), origTOML)
	}
	restoredAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(restoredAuth) != origAuth {
		t.Fatalf("restored auth.json mismatch:\ngot:\n%s\nwant:\n%s", string(restoredAuth), origAuth)
	}
	if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected backup dir removed after restore")
	}
}

func TestCodexWriterFreshInstallAndFailClosedValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh-codex")
	w := NewCodexWriter(dir)

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.fresh.com/v1",
		APIKey:   "sk-fresh",
		Model:    "gpt-5-codex",
		TargetOS: "linux",
	}); err != nil {
		t.Fatalf("Write fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("Write() must not create auth.json")
	}
	if paths := w.TargetPaths(); len(paths) != 1 || filepath.Base(paths[0]) != "config.toml" {
		t.Fatalf("TargetPaths() = %v, want only [config.toml]", paths)
	}
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml removed on Restore")
	}

	// Corrupt config.toml fails closed; AllowEmptyModel clears stale model without writing empty string.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "config.toml"), []byte("[broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCodexWriter(dir2).Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-test",
		Model:   "gpt-5-codex",
	}); err == nil {
		t.Fatalf("expected corrupt config.toml to fail closed")
	}

	dir3 := t.TempDir()
	w3 := NewCodexWriter(dir3)
	if _, err := w3.Write(config.WriteOptions{BaseURL: "https://api.example.com/v1", APIKey: "sk-1", Model: "gpt-5-codex"}); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	if _, err := w3.Write(config.WriteOptions{BaseURL: "https://api.example.com/v1", APIKey: "sk-2", Model: "", AllowEmptyModel: true}); err != nil {
		t.Fatalf("AllowEmptyModel write: %v", err)
	}
	raw3, _ := os.ReadFile(filepath.Join(dir3, "config.toml"))
	doc3, _ := config.ParseTOMLDoc(raw3, "config.toml")
	if _, hasModel := doc3["model"]; hasModel {
		t.Fatalf("expected stale model key removed when AllowEmptyModel with empty Model, got %+v", doc3)
	}
	live3, err := w3.ReadLiveProfile()
	if err != nil || live3 == nil || live3.APIKey != "sk-2" || live3.Model != "" {
		t.Fatalf("ReadLiveProfile() = (%+v, %v), want sk-2 with empty model", live3, err)
	}
}

func TestCodexMergePreservesProviderExtrasSwitchesChatGPTAuthAndReportsCorruptAuth(t *testing.T) {
	dir := t.TempDir()
	origTOML := `model = "old"
model_provider = "custom"

[model_providers.custom]
name = "custom"
base_url = "https://old.example.com/v1"
env_key = "LEGACY_KEY"
experimental_bearer_token = "sk-old-bearer"
query_params = { api-version = "2025-01" }

[model_providers.custom.http_headers]
X-Custom-Header = "keep-me"
`
	origAuth := `{"auth_mode":"chatgpt","OPENAI_API_KEY":"old","tokens":{"access_token":"oauth-tok"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://new.example.com/v1",
		APIKey:  "sk-new-key",
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	gotTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	doc, err := config.ParseTOMLDoc(gotTOML, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "http_headers", "X-Custom-Header"}); !ok || v != "keep-me" {
		t.Fatalf("lost custom provider http_headers: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "query_params", "api-version"}); !ok || v != "2025-01" {
		t.Fatalf("lost custom provider query_params: %+v", doc)
	}
	if _, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "env_key"}); ok {
		t.Fatalf("expected conflicting env_key removed")
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "experimental_bearer_token"}); !ok || v != "sk-new-key" {
		t.Fatalf("expected experimental_bearer_token=sk-new-key, got %v (ok=%v)", v, ok)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "requires_openai_auth"}); !ok || v != false {
		t.Fatalf("expected requires_openai_auth=false, got %v (ok=%v)", v, ok)
	}

	// auth.json must remain completely untouched by CodexWriter.Write().
	gotAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(gotAuth) != origAuth {
		t.Fatalf("auth.json must not be modified by Write():\ngot:  %s\nwant: %s", string(gotAuth), origAuth)
	}

	// ReadCurrent reads strictly from config.toml and is unaffected by corrupt auth.json.
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cur, err := w.ReadCurrent()
	if err != nil || cur.APIKey != "sk-new-key" {
		t.Fatalf("ReadCurrent must read strictly from config.toml without touching auth.json, got cur=%+v err=%v", cur, err)
	}

	// Meta().ConflictEnvVars must include OPENAI_API_KEY and OPENAI_BASE_URL.
	meta := New().Meta()
	joined := strings.Join(meta.ConflictEnvVars, ",")
	if !strings.Contains(joined, "OPENAI_API_KEY") || !strings.Contains(joined, "OPENAI_BASE_URL") {
		t.Fatalf("ConflictEnvVars = %v, want OPENAI_API_KEY and OPENAI_BASE_URL", meta.ConflictEnvVars)
	}
}

func TestCodexPresetsDottedWorkspaceAndSandboxPreservation(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)

	// Pre-existing user windows.sandbox = "elevated" must never be overwritten or deleted.
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte("[windows]\nsandbox = 'elevated'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := `C:\Users\a.b\my.repo`
	res, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws})
	if err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, configFileName))
	doc, err := config.ParseTOMLDoc(raw, configFileName)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"windows", "sandbox"}); !ok || v != "elevated" {
		t.Fatalf("pre-existing elevated sandbox overwritten: %v", v)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"projects", `c:\users\a.b\my.repo`, "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("expected lowercase backslash dotted workspace trust_level=trusted, got (%v, %v): %s", v, ok, string(raw))
	}

	// Uncheck windows.sandbox & features.memories: user sandbox stays, managed memories is retracted.
	if _, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"windows.sandbox": false, "features.memories": false},
		Managed: res.ManagedPresets,
	}); err != nil {
		t.Fatalf("ApplyPresets retract: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(dir, configFileName))
	doc2, _ := config.ParseTOMLDoc(raw2, configFileName)
	if v, ok, _ := config.GetMapPath(doc2, []string{"windows", "sandbox"}); !ok || v != "elevated" {
		t.Fatalf("unchecking must not delete user elevated sandbox: %v", v)
	}
	if _, ok, _ := config.GetMapPath(doc2, []string{"features", "memories"}); ok {
		t.Fatalf("expected managed features.memories retracted: %s", string(raw2))
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, _ := os.ReadFile(filepath.Join(dir, configFileName))
	rDoc, _ := config.ParseTOMLDoc(restored, configFileName)
	if _, ok, _ := config.GetMapPath(rDoc, []string{"projects", `c:\users\a.b\my.repo`, "trust_level"}); ok {
		t.Fatalf("expected dotted workspace project removed on Restore: %s", string(restored))
	}
	if v, ok, _ := config.GetMapPath(rDoc, []string{"windows", "sandbox"}); !ok || v != "elevated" {
		t.Fatalf("expected user elevated sandbox intact after Restore: %s", string(restored))
	}
}

func TestCodexRetiredPresetsSelfHealingAndRestoreIdempotency(t *testing.T) {
	rules := DefaultRules()
	if len(rules) != 5 {
		t.Fatalf("expected 5 Codex DefaultRules after retiring windows_wsl_setup_acknowledged and features.prefer_mxc, got %d", len(rules))
	}
	for _, r := range rules {
		if r.Key == retiredWSLSetupPresetKey || r.Key == retiredPreferMXCPresetKey {
			t.Fatalf("DefaultRules must not contain retired key %q", r.Key)
		}
	}

	const legacyBothTOML = "windows_wsl_setup_acknowledged = true\n\n[features]\nprefer_mxc = true\nmemories = true\n"
	const legacyOnlyRetiredTOML = "windows_wsl_setup_acknowledged = true\n\n[features]\nprefer_mxc = true\n"

	t.Run("apply_presets_retires_managed_keys_prunes_empty_and_preserves_user_authored", func(t *testing.T) {
		// 1. Managed legacy keys from <= v0.2.11 are removed, sibling features.memories stays intact,
		// and both retired tokens are stripped from ManagedPresets.
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(legacyBothTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := w.ApplyPresets(config.PresetSyncOptions{
			TargetOS: "windows",
			Locale:   "zh-CN",
			Managed:  []string{retiredWSLSetupPresetKey, retiredPreferMXCPresetKey, "features.memories"},
		})
		if err != nil {
			t.Fatalf("ApplyPresets: %v", err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, configFileName))
		doc, _ := config.ParseTOMLDoc(raw, configFileName)
		if _, exists, _ := config.GetMapPath(doc, []string{retiredWSLSetupPresetKey}); exists {
			t.Fatalf("expected managed %s deleted, got:\n%s", retiredWSLSetupPresetKey, string(raw))
		}
		if _, exists, _ := config.GetMapPath(doc, []string{"features", "prefer_mxc"}); exists {
			t.Fatalf("expected managed %s deleted, got:\n%s", retiredPreferMXCPresetKey, string(raw))
		}
		if v, exists, _ := config.GetMapPath(doc, []string{"features", "memories"}); !exists || v != true {
			t.Fatalf("expected sibling features.memories preserved, got (%v, %v):\n%s", v, exists, string(raw))
		}
		if slices.Contains(res.ManagedPresets, retiredWSLSetupPresetKey) || slices.Contains(res.ManagedPresets, retiredPreferMXCPresetKey) {
			t.Fatalf("expected retired keys stripped from ManagedPresets, got %v", res.ManagedPresets)
		}

		// 2. When features.memories is disabled and features.prefer_mxc is retired, empty [features] parent map is pruned cleanly.
		pruneDir := t.TempDir()
		pw := NewCodexWriter(pruneDir)
		if err := os.WriteFile(filepath.Join(pruneDir, configFileName), []byte(legacyOnlyRetiredTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		pRes, err := pw.ApplyPresets(config.PresetSyncOptions{
			TargetOS: "windows",
			Locale:   "zh-CN",
			Prefs:    map[string]bool{"features.memories": false},
			Managed:  []string{retiredWSLSetupPresetKey, retiredPreferMXCPresetKey},
		})
		if err != nil {
			t.Fatalf("ApplyPresets prune empty [features]: %v", err)
		}
		pRaw, _ := os.ReadFile(filepath.Join(pruneDir, configFileName))
		pDoc, _ := config.ParseTOMLDoc(pRaw, configFileName)
		if _, exists := pDoc["features"]; exists {
			t.Fatalf("expected empty [features] parent map pruned, got:\n%s", string(pRaw))
		}
		if strings.Contains(string(pRaw), "[features]") {
			t.Fatalf("expected no empty [features] header in TOML, got:\n%s", string(pRaw))
		}
		if slices.Contains(pRes.ManagedPresets, retiredPreferMXCPresetKey) {
			t.Fatalf("expected %s stripped from ManagedPresets, got %v", retiredPreferMXCPresetKey, pRes.ManagedPresets)
		}

		// 3. Stale token in Managed when disk already has all active presets and no prefer_mxc:
		// silently strips token without rewriting config.toml.
		staleRes, err := w.ApplyPresets(config.PresetSyncOptions{
			TargetOS: "windows",
			Locale:   "zh-CN",
			Managed:  append(slices.Clone(res.ManagedPresets), retiredPreferMXCPresetKey),
		})
		if err != nil {
			t.Fatalf("ApplyPresets stale token cleanup: %v", err)
		}
		if len(staleRes.WrittenPaths) != 0 {
			t.Fatalf("expected zero file rewrites for stale token cleanup, got WrittenPaths=%v", staleRes.WrittenPaths)
		}
		if slices.Contains(staleRes.ManagedPresets, retiredPreferMXCPresetKey) {
			t.Fatalf("expected stale %s stripped from ManagedPresets, got %v", retiredPreferMXCPresetKey, staleRes.ManagedPresets)
		}

		// 4. User-authored keys (not in Managed) are preserved untouched.
		userDir := t.TempDir()
		uw := NewCodexWriter(userDir)
		if err := os.WriteFile(filepath.Join(userDir, configFileName), []byte(legacyOnlyRetiredTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := uw.ApplyPresets(config.PresetSyncOptions{
			TargetOS: "windows",
			Locale:   "zh-CN",
		}); err != nil {
			t.Fatalf("ApplyPresets user-authored: %v", err)
		}
		uRaw, _ := os.ReadFile(filepath.Join(userDir, configFileName))
		uDoc, _ := config.ParseTOMLDoc(uRaw, configFileName)
		if v, exists, _ := config.GetMapPath(uDoc, []string{retiredWSLSetupPresetKey}); !exists || v != true {
			t.Fatalf("user-authored %s must be preserved, got (%v, %v):\n%s", retiredWSLSetupPresetKey, v, exists, string(uRaw))
		}
		if v, exists, _ := config.GetMapPath(uDoc, []string{"features", "prefer_mxc"}); !exists || v != true {
			t.Fatalf("user-authored %s must be preserved, got (%v, %v):\n%s", retiredPreferMXCPresetKey, v, exists, string(uRaw))
		}
	})

	t.Run("write_retires_managed_keys_and_preserves_user_authored", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(legacyBothTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := w.Write(config.WriteOptions{
			BaseURL:        "https://relay.example.com/v1",
			APIKey:         "sk-retire-test",
			Model:          "gpt-5.4",
			TargetOS:       "windows",
			ManagedPresets: []string{retiredWSLSetupPresetKey, retiredPreferMXCPresetKey, "features.memories"},
		})
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, configFileName))
		doc, _ := config.ParseTOMLDoc(raw, configFileName)
		if _, exists, _ := config.GetMapPath(doc, []string{retiredWSLSetupPresetKey}); exists {
			t.Fatalf("expected Write to delete managed %s:\n%s", retiredWSLSetupPresetKey, string(raw))
		}
		if _, exists, _ := config.GetMapPath(doc, []string{"features", "prefer_mxc"}); exists {
			t.Fatalf("expected Write to delete managed %s:\n%s", retiredPreferMXCPresetKey, string(raw))
		}
		if v, exists, _ := config.GetMapPath(doc, []string{"features", "memories"}); !exists || v != true {
			t.Fatalf("expected Write to preserve features.memories, got (%v, %v):\n%s", v, exists, string(raw))
		}
		if slices.Contains(res.ManagedPresets, retiredWSLSetupPresetKey) || slices.Contains(res.ManagedPresets, retiredPreferMXCPresetKey) {
			t.Fatalf("expected Write to strip retired keys from ManagedPresets, got %v", res.ManagedPresets)
		}

		// User-authored keys not in ManagedPresets stay intact on Write.
		userDir := t.TempDir()
		uw := NewCodexWriter(userDir)
		if err := os.WriteFile(filepath.Join(userDir, configFileName), []byte(legacyOnlyRetiredTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := uw.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com/v1",
			APIKey:   "sk-keep-user-test",
			Model:    "gpt-5.4",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write user-authored: %v", err)
		}
		uRaw, _ := os.ReadFile(filepath.Join(userDir, configFileName))
		uDoc, _ := config.ParseTOMLDoc(uRaw, configFileName)
		if v, exists, _ := config.GetMapPath(uDoc, []string{retiredWSLSetupPresetKey}); !exists || v != true {
			t.Fatalf("Write must preserve user-authored %s, got (%v, %v):\n%s", retiredWSLSetupPresetKey, v, exists, string(uRaw))
		}
		if v, exists, _ := config.GetMapPath(uDoc, []string{"features", "prefer_mxc"}); !exists || v != true {
			t.Fatalf("Write must preserve user-authored %s, got (%v, %v):\n%s", retiredPreferMXCPresetKey, v, exists, string(uRaw))
		}
	})

	t.Run("restore_idempotent_after_self_healing_existing_and_newly_created_files", func(t *testing.T) {
		for _, origExisted := range []bool{true, false} {
			dir := t.TempDir()
			w := NewCodexWriter(dir)
			cfgPath := filepath.Join(dir, configFileName)
			var origBytes []byte
			if origExisted {
				origBytes = []byte("approval_policy = \"on-request\"\n")
				if err := os.WriteFile(cfgPath, origBytes, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate <= v0.2.11 first-touch commit recording CreatedPaths with both retired keys.
			legacyContent := legacyOnlyRetiredTOML
			if origExisted {
				legacyContent = string(origBytes) + legacyContent
			}
			if _, err := config.CommitFiles(config.CommitRequest{
				ClientDisplayName: "Codex",
				BackupDir:         filepath.Join(dir, config.BackupDirName),
				Files: []config.StagedWrite{{
					Key:          configFileName,
					TargetPath:   cfgPath,
					Scope:        config.ScopeConfigHome,
					OrigData:     origBytes,
					OrigExisted:  origExisted,
					NewData:      []byte(legacyContent),
					CreatedPaths: [][]string{{retiredWSLSetupPresetKey}, {"features", "prefer_mxc"}},
				}},
			}); err != nil {
				t.Fatalf("simulate legacy CommitFiles (origExisted=%v): %v", origExisted, err)
			}

			// New version self-heals and deletes both retired keys.
			if _, err := w.ApplyPresets(config.PresetSyncOptions{
				TargetOS: "windows",
				Locale:   "zh-CN",
				Managed:  []string{retiredWSLSetupPresetKey, retiredPreferMXCPresetKey},
			}); err != nil {
				t.Fatalf("ApplyPresets self-heal (origExisted=%v): %v", origExisted, err)
			}

			// Restore must succeed cleanly and restore exact pre-onboard state.
			if err := w.Restore(config.RestoreOptions{}); err != nil {
				t.Fatalf("Restore after self-heal (origExisted=%v) failed: %v", origExisted, err)
			}
			if origExisted {
				got, err := os.ReadFile(cfgPath)
				if err != nil {
					t.Fatalf("expected original config.toml restored: %v", err)
				}
				if string(got) != string(origBytes) {
					t.Fatalf("restored config.toml = %q, want %q", string(got), string(origBytes))
				}
			} else {
				if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
					t.Fatalf("expected newly created config.toml removed on Restore, stat err=%v", err)
				}
			}
		}
	})
}

func TestCodexWriterCatalogAtomicDualWriteClearAndExternalProtection(t *testing.T) {
	t.Run("dual_write_clear_and_restore", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)

		// 1. Write with CatalogModels -> atomically writes config.toml (abs path) + onboard-models.json.
		res, err := w.Write(config.WriteOptions{
			BaseURL:       "https://relay.example.com/v1",
			APIKey:        "sk-catalog-1",
			Model:         "deepseek-chat",
			CatalogModels: []string{"deepseek-chat", "gpt-5.4"},
			TargetOS:      "windows",
		})
		if err != nil {
			t.Fatalf("Write with catalog: %v", err)
		}
		if len(res.WrittenPaths) != 2 {
			t.Fatalf("expected 2 written paths, got %v", res.WrittenPaths)
		}
		catPath := filepath.Join(dir, catalogFileName)
		if _, err := os.Stat(catPath); err != nil {
			t.Fatalf("expected %s written: %v", catalogFileName, err)
		}
		rawCfg, _ := os.ReadFile(filepath.Join(dir, configFileName))
		doc, _ := config.ParseTOMLDoc(rawCfg, configFileName)
		gotCatPath := mapStr(doc, "model_catalog_json")
		if !filepath.IsAbs(gotCatPath) || filepath.Base(gotCatPath) != catalogFileName {
			t.Fatalf("model_catalog_json = %q, want abs path ending with %s", gotCatPath, catalogFileName)
		}

		// 2. ClearCatalog removes model_catalog_json and deletes onboard-models.json.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:       "https://relay.example.com/v1",
			APIKey:        "sk-catalog-1",
			Model:         "deepseek-chat",
			CatalogModels: []string{"deepseek-chat"},
			ClearCatalog:  true,
			TargetOS:      "windows",
		}); err != nil {
			t.Fatalf("Write ClearCatalog: %v", err)
		}
		if _, err := os.Stat(catPath); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted on ClearCatalog, stat err=%v", catalogFileName, err)
		}
		rawCfg2, _ := os.ReadFile(filepath.Join(dir, configFileName))
		doc2, _ := config.ParseTOMLDoc(rawCfg2, configFileName)
		if _, exists := doc2["model_catalog_json"]; exists {
			t.Fatalf("expected model_catalog_json removed on ClearCatalog: %+v", doc2)
		}

		// 3. Re-write catalog then Restore -> zero trace on disk.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:       "https://relay.example.com/v1",
			APIKey:        "sk-catalog-1",
			Model:         "deepseek-chat",
			CatalogModels: []string{"deepseek-chat"},
			TargetOS:      "windows",
		}); err != nil {
			t.Fatalf("re-write catalog: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if _, err := os.Stat(catPath); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed on Restore", catalogFileName)
		}
		if _, err := os.Stat(filepath.Join(dir, configFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed on Restore", configFileName)
		}
	})

	t.Run("user_custom_external_catalog_preserved", func(t *testing.T) {
		dir := t.TempDir()
		customPath := `/custom/user-models.json`
		orig := "model_catalog_json = \"" + customPath + "\"\n"
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:       "https://relay.example.com/v1",
			APIKey:        "sk-custom-ext",
			Model:         "deepseek-chat",
			CatalogModels: []string{"deepseek-chat"},
		}); err != nil {
			t.Fatalf("Write with external catalog: %v", err)
		}
		rawCfg, _ := os.ReadFile(filepath.Join(dir, configFileName))
		doc, _ := config.ParseTOMLDoc(rawCfg, configFileName)
		if got := mapStr(doc, "model_catalog_json"); got != customPath {
			t.Fatalf("user external model_catalog_json overwritten: got %q, want %q", got, customPath)
		}
		if _, err := os.Stat(filepath.Join(dir, catalogFileName)); !os.IsNotExist(err) {
			t.Fatalf("must not create %s when user has external custom catalog", catalogFileName)
		}
	})
}
