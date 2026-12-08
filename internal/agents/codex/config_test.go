package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	toml "github.com/pelletier/go-toml/v2"
)

func TestCodexWriterPreservesCommentsAndRestores(t *testing.T) {
	dir := t.TempDir()
	origTOML := "# My personal Codex config\napproval_policy = \"on-request\"\nmodel = \"old-model\"\n\n[tui]\ntheme = \"dark\"\n"
	origAuth := "{\n  \"other_field\": \"keep-me\"\n}\n"

	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	res, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-test-secret-1234567890",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(res.WrittenPaths) != 2 {
		t.Fatalf("expected 2 written paths, got %v", res.WrittenPaths)
	}
	if len(res.AppliedDefaults) != 0 {
		t.Fatalf("expected no platform defaults when TargetOS is empty, got %v", res.AppliedDefaults)
	}

	gotTOML, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	sTOML := string(gotTOML)
	if !strings.Contains(sTOML, "# My personal Codex config") || !strings.Contains(sTOML, `approval_policy = "on-request"`) || !strings.Contains(sTOML, `theme = "dark"`) {
		t.Fatalf("lost user comments or settings:\n%s", sTOML)
	}
	if !strings.Contains(sTOML, `requires_openai_auth = true`) || strings.Contains(sTOML, "sk-test-secret-1234567890") {
		t.Fatalf("unexpected config.toml content:\n%s", sTOML)
	}
	if strings.Contains(sTOML, "[windows]") {
		t.Fatalf("must not write [windows] when TargetOS is empty:\n%s", sTOML)
	}

	gotAuth, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotAuth), "keep-me") || !strings.Contains(string(gotAuth), "sk-test-secret-1234567890") {
		t.Fatalf("unexpected auth.json:\n%s", string(gotAuth))
	}

	manifestBytes, err := os.ReadFile(filepath.Join(w.BackupDir(), config.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifestBytes), "sk-test-secret-1234567890") {
		t.Fatalf("manifest leaked API key!")
	}
	m, err := config.ReadManifest(w.BackupDir())
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	if m.SchemaVersion != config.ManifestSchemaV2 {
		t.Fatalf("expected manifest schema v2, got %d", m.SchemaVersion)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.example.com/v1" || cur.Model != "gpt-5.4-codex" || cur.APIKey != "sk-test-secret-1234567890" {
		t.Fatalf("unexpected ReadCurrent: %+v", cur)
	}

	tamperedTOML := strings.Replace(sTOML, `model = "gpt-5.4-codex"`, `model = "my-custom-model"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tamperedTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected tamper protection error when managed key model was modified")
	}
	authAfterBlock, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if !strings.Contains(string(authAfterBlock), "sk-test-secret-1234567890") {
		t.Fatalf("auth.json was mutated despite blocked Restore:\n%s", string(authAfterBlock))
	}

	if err := w.Restore(config.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("Restore force: %v", err)
	}
	restoredTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	restoredAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(restoredTOML) != origTOML {
		t.Fatalf("restored config.toml mismatch:\n%s", string(restoredTOML))
	}
	if string(restoredAuth) != origAuth {
		t.Fatalf("restored auth.json mismatch:\n%s", string(restoredAuth))
	}
}

func TestCodexWriterDualContractSurgicalRestorePreservesUnmanagedEditsAndTokens(t *testing.T) {
	dir := t.TempDir()
	origTOML := "# My personal Codex config\napproval_policy = \"on-request\"\nmodel = \"old-model\"\n\n[tui]\ntheme = \"dark\"\n"
	origAuth := "{\n  \"other_field\": \"keep-me\"\n}\n"

	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-test-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	writtenTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	appendedTOML := string(writtenTOML) + "\n# manual edit\n[projects.\"D:/repo\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(appendedTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	writtenAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	var authObj map[string]any
	if err := json.Unmarshal(writtenAuth, &authObj); err != nil {
		t.Fatal(err)
	}
	authObj["tokens"] = map[string]any{"access_token": "oauth-tok-keep"}
	authWithTokens, _ := json.MarshalIndent(authObj, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), append(authWithTokens, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("surgical Restore failed: %v", err)
	}

	afterTOMLBytes, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	afterTOML := string(afterTOMLBytes)
	if err := config.ValidateTOML(afterTOMLBytes); err != nil {
		t.Fatalf("surgically restored config.toml is invalid TOML: %v\n%s", err, afterTOML)
	}
	if !strings.Contains(afterTOML, `model = "old-model"`) {
		t.Fatalf("expected original model restored:\n%s", afterTOML)
	}
	if strings.Contains(afterTOML, "model_provider") || strings.Contains(afterTOML, "[model_providers.custom]") {
		t.Fatalf("expected newly added managed provider entries removed:\n%s", afterTOML)
	}
	if !strings.Contains(afterTOML, "# manual edit") || !strings.Contains(afterTOML, `trust_level = "trusted"`) || !strings.Contains(afterTOML, `theme = "dark"`) {
		t.Fatalf("expected unmanaged comments/sections preserved:\n%s", afterTOML)
	}

	afterAuthBytes, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var afterAuth map[string]any
	if err := json.Unmarshal(afterAuthBytes, &afterAuth); err != nil {
		t.Fatalf("invalid restored auth.json: %v", err)
	}
	if _, hasKey := afterAuth["OPENAI_API_KEY"]; hasKey {
		t.Fatalf("expected newly added OPENAI_API_KEY removed, got %+v", afterAuth)
	}
	if afterAuth["other_field"] != "keep-me" {
		t.Fatalf("lost original auth.json field: %+v", afterAuth)
	}
	tokens, ok := afterAuth["tokens"].(map[string]any)
	if !ok || tokens["access_token"] != "oauth-tok-keep" {
		t.Fatalf("lost Codex-added tokens in auth.json: %+v", afterAuth)
	}
}

func TestCodexWriterTamperedAuthKeyBlocksRestoreWithoutMutatingTOML(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-orig-managed-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{\n  \"OPENAI_API_KEY\": \"sk-user-replaced-999999\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected tamper block when OPENAI_API_KEY was edited")
	}
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); err != nil {
		t.Fatalf("config.toml should remain intact when Restore is blocked: %v", err)
	}
}

func TestCodexWriterWindowsSandboxSixBoundaries(t *testing.T) {
	t.Run("1_FreshInstall_TargetOS_Windows_AppliesAndRestoresCleanly", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)

		previews, err := w.PreviewDefaults("windows")
		if err != nil {
			t.Fatalf("PreviewDefaults(windows): %v", err)
		}
		if len(previews) != 1 || previews[0].Key != WindowsSandboxDefaultKey || previews[0].AlreadySet || previews[0].Tier != 2 {
			t.Fatalf("unexpected PreviewDefaults: %+v", previews)
		}

		res, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-win-fresh-12345678",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		})
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		if len(res.AppliedDefaults) != 1 || res.AppliedDefaults[0] != WindowsSandboxDefaultKey {
			t.Fatalf("expected AppliedDefaults=[windows.sandbox], got %v", res.AppliedDefaults)
		}

		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		var doc map[string]any
		if err := toml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, string(raw))
		}
		winTbl, ok := doc["windows"].(map[string]any)
		if !ok || winTbl["sandbox"] != "unelevated" {
			t.Fatalf("expected [windows] sandbox=unelevated, got %+v\n%s", doc["windows"], string(raw))
		}

		appended := string(raw) + "\n[projects.\"C:/demo\"]\ntrust_level = \"trusted\"\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(appended), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(after), "[windows]") || strings.Contains(string(after), "sandbox") || strings.Contains(string(after), "model_provider") {
			t.Fatalf("expected managed [windows] and connection keys removed:\n%s", string(after))
		}
		if !strings.Contains(string(after), `trust_level = "trusted"`) {
			t.Fatalf("expected Codex-added [projects] preserved:\n%s", string(after))
		}
	})

	t.Run("2_EmptyOrNonWindows_TargetOS_NeverWritesWindowsSection", func(t *testing.T) {
		for _, targetOS := range []string{"", "linux", "darwin"} {
			dir := t.TempDir()
			w := NewCodexWriter(dir)
			previews, err := w.PreviewDefaults(targetOS)
			if err != nil {
				t.Fatalf("PreviewDefaults(%q): %v", targetOS, err)
			}
			if len(previews) != 0 {
				t.Fatalf("expected empty previews for TargetOS=%q, got %+v", targetOS, previews)
			}
			res, err := w.Write(config.WriteOptions{
				BaseURL:  "https://api.example.com/v1",
				APIKey:   "sk-nonwin-12345678",
				Model:    "gpt-5.4-codex",
				TargetOS: targetOS,
			})
			if err != nil {
				t.Fatalf("Write(%q): %v", targetOS, err)
			}
			if len(res.AppliedDefaults) != 0 {
				t.Fatalf("expected no AppliedDefaults for TargetOS=%q, got %v", targetOS, res.AppliedDefaults)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
			if strings.Contains(string(raw), "[windows]") || strings.Contains(string(raw), "sandbox") {
				t.Fatalf("TargetOS=%q unexpectedly wrote windows section:\n%s", targetOS, string(raw))
			}
		}
	})

	t.Run("3_ExistingWindowsSectionWithoutSandbox_InsertsInPlaceNoDuplicateHeader", func(t *testing.T) {
		dir := t.TempDir()
		orig := "# user header\n[windows]\n# keep comment\nfoo = \"bar\"\n\n[tui]\ntheme = \"dark\"\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		res, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-win-existing-sec-1234",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		})
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		if len(res.AppliedDefaults) != 1 || res.AppliedDefaults[0] != WindowsSandboxDefaultKey {
			t.Fatalf("expected windows.sandbox applied, got %v", res.AppliedDefaults)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		s := string(raw)
		if count := strings.Count(s, "[windows]"); count != 1 {
			t.Fatalf("expected exactly 1 [windows] header, got %d:\n%s", count, s)
		}
		var doc map[string]any
		if err := toml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, s)
		}
		winTbl := doc["windows"].(map[string]any)
		if winTbl["foo"] != "bar" || winTbl["sandbox"] != "unelevated" {
			t.Fatalf("unexpected [windows] map: %+v", winTbl)
		}

		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("\n# extra user comment\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore: %v", err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		afterStr := string(after)
		if !strings.Contains(afterStr, "[windows]") || !strings.Contains(afterStr, `foo = "bar"`) || !strings.Contains(afterStr, "# extra user comment") {
			t.Fatalf("expected existing [windows] and user settings preserved:\n%s", afterStr)
		}
		if strings.Contains(afterStr, "sandbox") {
			t.Fatalf("expected managed sandbox removed:\n%s", afterStr)
		}
	})

	t.Run("4_ExistingSandboxValues_NeverDowngradedOrManaged", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			wantVal string
		}{
			{"elevated_table", "[windows]\nsandbox = \"elevated\"\n", "elevated"},
			{"mxc_table", "[windows]\nsandbox = \"mxc\"\n", "mxc"},
			{"unelevated_table", "[windows]\nsandbox = \"unelevated\"\n", "unelevated"},
			{"dotted_key", "windows.sandbox = \"elevated\"\n", "elevated"},
			{"inline_table", "windows = { sandbox = \"mxc\" }\n", "mxc"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				w := NewCodexWriter(dir)
				previews, err := w.PreviewDefaults("windows")
				if err != nil {
					t.Fatalf("PreviewDefaults: %v", err)
				}
				if len(previews) != 1 || !previews[0].AlreadySet {
					t.Fatalf("expected AlreadySet=true, got %+v", previews)
				}

				res, err := w.Write(config.WriteOptions{
					BaseURL:  "https://api.example.com/v1",
					APIKey:   "sk-keep-sandbox-123456",
					Model:    "gpt-5.4-codex",
					TargetOS: "windows",
				})
				if err != nil {
					t.Fatalf("Write: %v", err)
				}
				if len(res.AppliedDefaults) != 0 {
					t.Fatalf("expected AppliedDefaults empty when sandbox already set, got %v", res.AppliedDefaults)
				}

				raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
				var doc map[string]any
				if err := toml.Unmarshal(raw, &doc); err != nil {
					t.Fatalf("invalid TOML: %v", err)
				}
				gotVal, found, err := config.GetTOMLPath(doc, WindowsSandboxDefaultKey)
				if err != nil || !found || gotVal != tc.wantVal {
					t.Fatalf("sandbox mutated: got=%v want=%s", gotVal, tc.wantVal)
				}

				m, err := config.ReadManifest(w.BackupDir())
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range m.Files["config.toml"].ManagedEntries {
					if e.Path == WindowsSandboxDefaultKey {
						t.Fatalf("pre-existing windows.sandbox must not be tracked as managed: %+v", e)
					}
				}
			})
		}
	})

	t.Run("5_UserUpgradesSandboxToElevated_PreservedOnRestoreAndRepeatWrite", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-upgrade-sandbox-1234",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatal(err)
		}

		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		upgraded := strings.Replace(string(raw), `sandbox = "unelevated"`, `sandbox = "elevated"`, 1)
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(upgraded), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore after user sandbox upgrade failed: %v", err)
		}
		after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err != nil {
			t.Fatalf("expected config.toml preserved with elevated sandbox: %v", err)
		}
		var doc map[string]any
		if err := toml.Unmarshal(after, &doc); err != nil {
			t.Fatalf("invalid restored TOML: %v\n%s", err, string(after))
		}
		if v, ok, _ := config.GetTOMLPath(doc, WindowsSandboxDefaultKey); !ok || v != "elevated" {
			t.Fatalf("expected upgraded sandbox=elevated preserved, got %v\n%s", v, string(after))
		}
		if _, found, _ := config.GetTOMLPath(doc, "model"); found {
			t.Fatalf("expected managed model removed:\n%s", string(after))
		}
		if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("expected fresh auth.json deleted on restore")
		}
	})

	t.Run("6_ComplexStructures_FailClosedWithoutMutation", func(t *testing.T) {
		badCases := []struct {
			name     string
			toml     string
			targetOS string
		}{
			{"inline_windows_missing_sandbox", "windows = { foo = \"bar\" }\n", "windows"},
			{"dotted_windows_missing_sandbox", "windows.foo = \"bar\"\n", "windows"},
			{"inline_table_model", "model = { id = \"gpt-4\" }\n", ""},
			{"inline_model_providers", "model_providers = { custom = { base_url = \"https://old\" } }\n", ""},
			{"corrupt_toml_syntax", "[broken\nmodel = \"x\"\n", "windows"},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				origAuth := "{\"keep\": true}\n"
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.toml), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
					t.Fatal(err)
				}

				w := NewCodexWriter(dir)
				if _, err := w.Write(config.WriteOptions{
					BaseURL:  "https://api.example.com/v1",
					APIKey:   "sk-failclosed-123456",
					Model:    "gpt-5.4-codex",
					TargetOS: tc.targetOS,
				}); err == nil {
					t.Fatalf("expected fail-closed error for case %s", tc.name)
				}

				gotTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
				gotAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
				if string(gotTOML) != tc.toml || string(gotAuth) != origAuth {
					t.Fatalf("files were mutated despite fail-closed error")
				}
			})
		}
	})
}

func TestCodexWriterLegacyManifestV1TamperBlockingAndUpgrade(t *testing.T) {
	dir := t.TempDir()
	origTOML := "# orig\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewCodexWriter(dir)
	backupDir := w.BackupDir()
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	writtenTOML := "# orig\n\nmodel = \"gpt-5-codex\"\nmodel_provider = \"custom\"\n\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"https://old.example.com/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = true\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(writtenTOML+"\n[projects.\"D:/a\"]\ntrust_level = \"trusted\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v1Manifest := map[string]any{
		"schema_version": 1,
		"files": map[string]any{
			"config.toml": map[string]any{
				"original_existed": true,
				"managed_sha256":   config.SHA256Hex([]byte(writtenTOML)),
			},
		},
	}
	mb, _ := json.MarshalIndent(v1Manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(backupDir, config.ManifestFile), mb, 0o600); err != nil {
		t.Fatal(err)
	}

	err := w.Restore(config.RestoreOptions{Force: false})
	if err == nil {
		t.Fatalf("expected legacy v1 tamper block")
	}
	if !strings.Contains(err.Error(), "v1") {
		t.Fatalf("expected legacy v1 guidance in error, got: %v", err)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://upgraded.example.com/v1",
		APIKey:  "sk-upgraded-v2-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write upgrade from v1: %v", err)
	}
	m, err := config.ReadManifest(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != config.ManifestSchemaV2 || len(m.Files["config.toml"].ManagedEntries) == 0 {
		t.Fatalf("expected upgraded manifest v2 with managed entries, got %+v", m)
	}

	curTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(curTOML, []byte("# post-upgrade note\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("Restore after v1->v2 upgrade: %v", err)
	}
	restored, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if !strings.Contains(string(restored), "# orig") || !strings.Contains(string(restored), "# post-upgrade note") || strings.Contains(string(restored), "model_provider") {
		t.Fatalf("unexpected restored TOML after v1->v2 upgrade:\n%s", string(restored))
	}
}

func TestCodexWriterFreshInstallRestoreDeletesCreatedFiles(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)

	_, err := w.Write(config.WriteOptions{
		BaseURL: "https://gateway.example.com/v1",
		APIKey:  "sk-fresh-secret-987654321",
		Model:   "gpt-5-codex",
	})
	if err != nil {
		t.Fatalf("Write fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); err != nil {
		t.Fatalf("expected auth.json created: %v", err)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml to be removed on restore")
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created auth.json to be removed on restore")
	}
}

func TestCodexWriterReadCurrentSupportsLegacyBearerTokenAndUpgrade(t *testing.T) {
	dir := t.TempDir()
	legacyTOML := "model = \"gpt-5-codex\"\nmodel_provider = \"custom\"\n\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"https://legacy.example.com/v1\"\nwire_api = \"responses\"\nexperimental_bearer_token = \"sk-legacy-bearer-1234567890\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacyTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent legacy bearer: %v", err)
	}
	if cur.BaseURL != "https://legacy.example.com/v1" || cur.APIKey != "sk-legacy-bearer-1234567890" {
		t.Fatalf("unexpected legacy ReadCurrent: %+v", cur)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://new.example.com/v1",
		APIKey:  "sk-new-standard-9876543210",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write migration: %v", err)
	}
	gotTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if strings.Contains(string(gotTOML), "experimental_bearer_token") || strings.Contains(string(gotTOML), "sk-new-standard-9876543210") {
		t.Fatalf("migrated config.toml must not contain plaintext key or experimental_bearer_token:\n%s", string(gotTOML))
	}
	if !strings.Contains(string(gotTOML), "requires_openai_auth = true") {
		t.Fatalf("migrated config.toml missing requires_openai_auth = true:\n%s", string(gotTOML))
	}
}

func TestCodexWriterRepeatWritePreservesOriginalBackup(t *testing.T) {
	dir := t.TempDir()
	origTOML := "# 中文注释：我的原始 Codex 配置\napproval_policy = \"never\"\n\n[projects.\"D:/demo\"]\ntrust_level = \"trusted\"\n"
	origAuth := "{\n  \"keep\": \"original-value\"\n}\n"

	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://first.example.com/v1",
		APIKey:  "sk-first-secret-1234567890",
		Model:   "gpt-5.3-codex",
	}); err != nil {
		t.Fatalf("first Write: %v", err)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://second.example.com/v1",
		APIKey:  "sk-second-secret-9876543210",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("second Write: %v", err)
	}

	gotTOMLBytes, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	gotTOML := string(gotTOMLBytes)
	if !strings.Contains(gotTOML, "# 中文注释：我的原始 Codex 配置") || !strings.Contains(gotTOML, `trust_level = "trusted"`) {
		t.Fatalf("repeat write lost Chinese comment or custom section:\n%s", gotTOML)
	}
	if strings.Contains(gotTOML, "first.example.com") {
		t.Fatalf("repeat write left stale base_url:\n%s", gotTOML)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent after repeat write: %v", err)
	}
	if cur.BaseURL != "https://second.example.com/v1" || cur.Model != "gpt-5.4-codex" || cur.APIKey != "sk-second-secret-9876543210" {
		t.Fatalf("unexpected ReadCurrent after repeat write: %+v", cur)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore after repeat writes: %v", err)
	}
	restoredTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	restoredAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(restoredTOML) != origTOML {
		t.Fatalf("restored config.toml did not match original:\ngot:\n%s\nwant:\n%s", string(restoredTOML), origTOML)
	}
	if string(restoredAuth) != origAuth {
		t.Fatalf("restored auth.json did not match original:\ngot:\n%s\nwant:\n%s", string(restoredAuth), origAuth)
	}
}

func TestCodexWriterRejectsCorruptAuthJSONWithoutMutatingConfigTOML(t *testing.T) {
	dir := t.TempDir()
	origTOML := "# untouched\nmodel = \"keep\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err == nil {
		t.Fatalf("expected error on corrupt auth.json")
	}

	afterTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if string(afterTOML) != origTOML {
		t.Fatalf("config.toml was mutated despite auth.json error:\n%s", string(afterTOML))
	}
}

func TestCodexConfigStripsUTF8BOMOnMergeAndRead(t *testing.T) {
	bom := []byte{0xEF, 0xBB, 0xBF}

	bomTOML := append(append([]byte(nil), bom...), []byte("model = \"old-model\"\r\nmodel_provider = \"legacy\"\r\napproval_policy = \"on-request\"\r\n\r\n[tui]\r\ntheme = \"light\"\r\n")...)
	merged, err := MergeConfigTOML(bomTOML, config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-bom-test-1234567890",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("MergeConfigTOML with BOM: %v", err)
	}
	if !bytes.HasPrefix([]byte(merged), bom) {
		t.Fatalf("merged BOM-prefixed config.toml must preserve leading UTF-8 BOM (UCI-4)")
	}
	if !strings.Contains(merged, "\r\n") {
		t.Fatalf("merged CRLF config.toml must preserve CRLF line endings (UCI-4)")
	}
	if err := config.ValidateTOML([]byte(merged)); err != nil {
		t.Fatalf("ValidateTOML on BOM+CRLF merged output: %v", err)
	}
	if count := strings.Count(merged, "model = "); count != 1 {
		t.Fatalf("expected exactly 1 top-level 'model = ', got %d:\n%s", count, merged)
	}
	if count := strings.Count(merged, "model_provider = "); count != 1 {
		t.Fatalf("expected exactly 1 top-level 'model_provider = ', got %d:\n%s", count, merged)
	}
	if !strings.Contains(merged, `approval_policy = "on-request"`) || !strings.Contains(merged, `theme = "light"`) {
		t.Fatalf("lost preserved settings during BOM merge:\n%s", merged)
	}

	bomAuth := append(append([]byte(nil), bom...), []byte("{\r\n  \"other_key\": \"keep-me\",\r\n  \"OPENAI_API_KEY\": \"sk-old\"\r\n}\r\n")...)
	mergedAuth, err := MergeAuthJSON(bomAuth, "sk-new-bom-9876543210")
	if err != nil {
		t.Fatalf("MergeAuthJSON with BOM: %v", err)
	}
	if bytes.HasPrefix(mergedAuth, bom) {
		t.Fatalf("written auth.json must not start with UTF-8 BOM")
	}
	var parsedAuth map[string]any
	if err := json.Unmarshal(mergedAuth, &parsedAuth); err != nil {
		t.Fatalf("unmarshal written auth.json: %v", err)
	}
	if parsedAuth["other_key"] != "keep-me" || parsedAuth["OPENAI_API_KEY"] != "sk-new-bom-9876543210" {
		t.Fatalf("unexpected merged auth.json: %+v", parsedAuth)
	}

	dir := t.TempDir()
	diskBOMTOML := append(append([]byte(nil), bom...), []byte("model = \"gpt-5-codex\"\r\nmodel_provider = \"custom\"\r\n\r\n[model_providers.custom]\r\nbase_url = \"https://bom-read.example.com/v1\"\r\n")...)
	diskBOMAuth := append(append([]byte(nil), bom...), []byte("{\"existing\": \"val\", \"OPENAI_API_KEY\": \"sk-bom-read-123456\"}\r\n")...)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), diskBOMTOML, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), diskBOMAuth, 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent on BOM-prefixed files: %v", err)
	}
	if cur.Model != "gpt-5-codex" || cur.BaseURL != "https://bom-read.example.com/v1" || cur.APIKey != "sk-bom-read-123456" {
		t.Fatalf("unexpected ReadCurrent from BOM files: %+v", cur)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://clean.example.com/v1",
		APIKey:  "sk-clean-9876543210",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("Write over BOM files: %v", err)
	}
	writtenTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	writtenAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if !bytes.HasPrefix(writtenTOML, bom) {
		t.Fatalf("written BOM-prefixed config.toml must preserve leading UTF-8 BOM (UCI-4)")
	}
	if bytes.HasPrefix(writtenAuth, bom) {
		t.Fatalf("written auth.json must never contain UTF-8 BOM")
	}
	if strings.Count(string(writtenTOML), "model = ") != 1 || strings.Count(string(writtenTOML), "model_provider = ") != 1 {
		t.Fatalf("duplicate keys after Write over BOM config.toml:\n%s", string(writtenTOML))
	}
	if !strings.Contains(string(writtenAuth), `"existing": "val"`) {
		t.Fatalf("lost existing key in auth.json:\n%s", string(writtenAuth))
	}
}

func TestCodexWriterSurgicalEdgeCases(t *testing.T) {
	t.Run("CreatedWindowsSectionKeepsHeaderIfCodexAddedSiblingKey", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-edge-sibling-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("wsl = true\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := toml.Unmarshal(after, &doc); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, string(after))
		}
		winTbl, ok := doc["windows"].(map[string]any)
		if !ok || winTbl["wsl"] != true {
			t.Fatalf("expected [windows] with wsl=true preserved, got %+v\n%s", doc, string(after))
		}
		if _, hasSandbox := winTbl["sandbox"]; hasSandbox {
			t.Fatalf("expected sandbox removed:\n%s", string(after))
		}
	})

	t.Run("PreExistingCustomProviderRestoredSurgicallyWhileKeepingAppendedSection", func(t *testing.T) {
		dir := t.TempDir()
		orig := "model = \"orig-m\"\nmodel_provider = \"custom\"\n\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"https://orig.example.com/v1\"\nwire_api = \"responses\"\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://new.example.com/v1",
			APIKey:  "sk-edge-precustom-1234",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("\n[projects.\"D:/keep\"]\ntrust_level = \"trusted\"\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		var doc map[string]any
		if err := toml.Unmarshal(after, &doc); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, string(after))
		}
		if doc["model"] != "orig-m" {
			t.Fatalf("model not restored: %v", doc["model"])
		}
		mp := doc["model_providers"].(map[string]any)["custom"].(map[string]any)
		if mp["base_url"] != "https://orig.example.com/v1" {
			t.Fatalf("original custom provider not restored: %+v", mp)
		}
		if !strings.Contains(string(after), `trust_level = "trusted"`) {
			t.Fatalf("appended project section lost:\n%s", string(after))
		}
	})

	t.Run("RepeatWriteWindowsKeepsSandboxManagedUntilUserUpgrades", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		res1, err := w.Write(config.WriteOptions{
			BaseURL:  "https://first.example.com/v1",
			APIKey:   "sk-repeat-win-1-123456",
			Model:    "gpt-5.3-codex",
			TargetOS: "windows",
		})
		if err != nil || len(res1.AppliedDefaults) != 1 {
			t.Fatalf("first Write: err=%v applied=%v", err, res1)
		}
		res2, err := w.Write(config.WriteOptions{
			BaseURL:  "https://second.example.com/v1",
			APIKey:   "sk-repeat-win-2-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		})
		if err != nil {
			t.Fatalf("second Write: %v", err)
		}
		if len(res2.AppliedDefaults) != 0 {
			t.Fatalf("expected empty AppliedDefaults on repeat write, got %v", res2.AppliedDefaults)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if strings.Count(string(raw), "[windows]") != 1 {
			t.Fatalf("duplicate [windows] after repeat write:\n%s", string(raw))
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("\n# keep-me\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore after repeat windows write: %v", err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if strings.Contains(string(after), "[windows]") || strings.Contains(string(after), "sandbox") || !strings.Contains(string(after), "# keep-me") {
			t.Fatalf("unexpected restored TOML:\n%s", string(after))
		}
	})

	t.Run("FreshInstallOnlyWhitespaceAddedDeletesEmptyTOML", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-ws-empty-12345678",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("\n\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
			t.Fatalf("expected empty freshly created config.toml deleted")
		}
	})

	t.Run("WindowsSubtableOnlyAllowsAppendingWindowsHeaderAndRestoresCleanly", func(t *testing.T) {
		dir := t.TempDir()
		orig := "[windows.extra]\nfoo = \"bar\"\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		res, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.example.com/v1",
			APIKey:   "sk-win-subtable-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		})
		if err != nil {
			t.Fatalf("Write with [windows.extra] sub-table failed: %v", err)
		}
		if len(res.AppliedDefaults) != 1 || res.AppliedDefaults[0] != WindowsSandboxDefaultKey {
			t.Fatalf("expected windows.sandbox applied, got %v", res.AppliedDefaults)
		}

		raw, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		var doc map[string]any
		if err := toml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, string(raw))
		}
		winTbl, ok := doc["windows"].(map[string]any)
		if !ok || winTbl["sandbox"] != "unelevated" {
			t.Fatalf("expected windows.sandbox=unelevated, got %+v\n%s", doc, string(raw))
		}
		extraTbl, ok := winTbl["extra"].(map[string]any)
		if !ok || extraTbl["foo"] != "bar" {
			t.Fatalf("lost [windows.extra] sub-table: %+v", winTbl)
		}

		if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(raw, []byte("\n# subtable-keep\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		after, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		afterStr := string(after)
		if strings.Contains(afterStr, "\n[windows]\n") || strings.Contains(afterStr, "sandbox") {
			t.Fatalf("expected created [windows] header and sandbox removed:\n%s", afterStr)
		}
		if !strings.Contains(afterStr, "[windows.extra]") || !strings.Contains(afterStr, `foo = "bar"`) || !strings.Contains(afterStr, "# subtable-keep") {
			t.Fatalf("expected [windows.extra] and comment preserved:\n%s", afterStr)
		}
	})

	t.Run("CorruptManifestFailsClosedWithoutOverwritingOriginalBackup", func(t *testing.T) {
		dir := t.TempDir()
		origTOML := "# true original\napproval_policy = \"on-request\"\n"
		origAuth := "{\"keep\": \"original-secret\"}\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
			t.Fatal(err)
		}

		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://first.example.com/v1",
			APIKey:  "sk-first-1234567890",
			Model:   "gpt-5.3-codex",
		}); err != nil {
			t.Fatalf("first Write: %v", err)
		}

		manifestPath := filepath.Join(w.BackupDir(), config.ManifestFile)
		if err := os.WriteFile(manifestPath, []byte("{corrupt-manifest-json"), 0o600); err != nil {
			t.Fatal(err)
		}

		liveTOMLBefore, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://second.example.com/v1",
			APIKey:  "sk-second-9876543210",
			Model:   "gpt-5.4-codex",
		}); err == nil {
			t.Fatalf("expected Write to fail closed on corrupt manifest.json")
		}

		backupTOML, _ := os.ReadFile(filepath.Join(w.BackupDir(), "config.toml"))
		backupAuth, _ := os.ReadFile(filepath.Join(w.BackupDir(), "auth.json"))
		if string(backupTOML) != origTOML {
			t.Fatalf("original backup config.toml was overwritten:\ngot:\n%s\nwant:\n%s", string(backupTOML), origTOML)
		}
		if string(backupAuth) != origAuth {
			t.Fatalf("original backup auth.json was overwritten:\ngot:\n%s\nwant:\n%s", string(backupAuth), origAuth)
		}
		liveTOMLAfter, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if string(liveTOMLAfter) != string(liveTOMLBefore) {
			t.Fatalf("live config.toml mutated despite corrupt manifest error")
		}
	})

	t.Run("PlanRestoreDefersMutationUntilCommit", func(t *testing.T) {
		dir := t.TempDir()
		origTOML := "# before\napproval_policy = \"on-request\"\n"
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://plan.example.com/v1",
			APIKey:  "sk-plan-restore-123456",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}

		commit, err := w.PlanRestore(config.RestoreOptions{})
		if err != nil {
			t.Fatalf("PlanRestore: %v", err)
		}
		midTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if !strings.Contains(string(midTOML), "https://plan.example.com/v1") {
			t.Fatalf("PlanRestore mutated config.toml before commit()")
		}
		if _, err := os.Stat(w.BackupDir()); err != nil {
			t.Fatalf("PlanRestore removed backupDir before commit(): %v", err)
		}

		if err := commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		restoredTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		if string(restoredTOML) != origTOML {
			t.Fatalf("restored config.toml mismatch:\ngot:\n%s\nwant:\n%s", string(restoredTOML), origTOML)
		}
		if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("expected newly created auth.json removed after commit()")
		}
		if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
			t.Fatalf("expected backupDir removed after commit()")
		}
	})

	t.Run("NonWindowsSurgicalRestorePreservesCommentsAfterManagedProviderSection", func(t *testing.T) {
		dir := t.TempDir()
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://linux.example.com/v1",
			APIKey:   "sk-linux-comment-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "linux",
		}); err != nil {
			t.Fatalf("Write (linux): %v", err)
		}
		cfgPath := filepath.Join(dir, "config.toml")
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "[windows]") {
			t.Fatalf("did not expect [windows] section on linux target:\n%s", string(raw))
		}
		tail := "\n# user edited\n[projects.\"/work\"]\ntrust_level = \"trusted\"\n"
		if err := os.WriteFile(cfgPath, append(raw, []byte(tail)...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore (linux): %v", err)
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("expected config.toml preserved with user comment and section: %v", err)
		}
		afterStr := string(after)
		if !strings.Contains(afterStr, "# user edited") || !strings.Contains(afterStr, `trust_level = "trusted"`) {
			t.Fatalf("expected comment and [projects] section preserved on linux surgical restore, got:\n%s", afterStr)
		}
		if strings.Contains(afterStr, "model_providers") || strings.Contains(string(after), "gpt-5.4-codex") {
			t.Fatalf("expected managed keys removed, got:\n%s", afterStr)
		}
	})
}

func TestCodexWriterFirstTouchFailureCleansUpOrphanBackupDir(t *testing.T) {
	dir := t.TempDir()
	origCfg := "model = \"orig\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	restoreFail1 := config.SetPrivateFileWriterForTest(func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		if filepath.Base(path) == "auth.json" {
			return false, "", errors.New("injected auth write failure")
		}
		return true, "", os.WriteFile(path, data, perm)
	})
	defer func() {
		if restoreFail1 != nil {
			restoreFail1()
		}
	}()

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-fail-first-touch-1234",
		Model:   "gpt-5.4-codex",
	}); err == nil {
		t.Fatalf("expected Write to fail on injected auth.json error")
	}
	gotCfg, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCfg) != origCfg {
		t.Fatalf("expected config.toml rolled back, got %q want %q", string(gotCfg), origCfg)
	}
	if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected newly created backupDir cleaned up on first-touch Write failure, stat err=%v", err)
	}

	// 2. Repeat Write failure (existingManifest != nil): existing backupDir & manifest MUST be preserved.
	restoreFail1()
	restoreFail1 = nil
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://first.example.com/v1",
		APIKey:  "sk-first-ok-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("first valid Write: %v", err)
	}
	restoreFail2 := config.SetPrivateFileWriterForTest(func(path string, data []byte, perm os.FileMode) (bool, string, error) {
		if filepath.Base(path) == "auth.json" {
			return false, "", errors.New("injected repeat auth write failure")
		}
		return false, "", os.WriteFile(path, data, perm)
	})
	defer restoreFail2()

	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://second.example.com/v1",
		APIKey:  "sk-repeat-fail-12345678",
		Model:   "gpt-5.4-codex",
	}); err == nil {
		t.Fatalf("expected repeat Write to fail on injected auth.json error")
	}
	if _, err := os.Stat(filepath.Join(w.BackupDir(), config.ManifestFile)); err != nil {
		t.Fatalf("repeat Write failure must preserve existing backup manifest: %v", err)
	}
}

func TestMergeConfigTOMLPreservesTrailingCommentsAfterManagedSection(t *testing.T) {
	t.Run("BetweenManagedAndNextSectionAndIdempotent", func(t *testing.T) {
		orig := strings.Join([]string{
			`model = "old-model"`,
			`model_provider = "custom"`,
			"",
			"[model_providers.custom]",
			`name = "custom"`,
			`base_url = "https://old.example.com/v1"`,
			`wire_api = "responses"`,
			"requires_openai_auth = true",
			"",
			"# 尾部中文注释",
			"[tui]",
			`theme = "dark"`,
			"",
		}, "\n")

		opts := config.WriteOptions{
			BaseURL:  "https://new.example.com/v1",
			APIKey:   "sk-trailing-comment-1234",
			Model:    "gpt-5.4-codex",
			TargetOS: "linux",
		}
		first, err := MergeConfigTOML([]byte(orig), opts)
		if err != nil {
			t.Fatalf("first MergeConfigTOML: %v", err)
		}
		if strings.Count(first, "# 尾部中文注释") != 1 {
			t.Fatalf("expected # 尾部中文注释 preserved once, got:\n%s", first)
		}
		if idxC, idxT := strings.Index(first, "# 尾部中文注释"), strings.Index(first, "[tui]"); idxC < 0 || idxT < 0 || idxC > idxT {
			t.Fatalf("expected # 尾部中文注释 immediately before [tui], got:\n%s", first)
		}

		second, err := MergeConfigTOML([]byte(first), opts)
		if err != nil {
			t.Fatalf("second MergeConfigTOML: %v", err)
		}
		if second != first {
			t.Fatalf("MergeConfigTOML not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
		}
	})

	t.Run("EOFTrailingCommentLinuxAndWindows", func(t *testing.T) {
		orig := strings.Join([]string{
			`model = "old-model"`,
			`model_provider = "custom"`,
			"",
			"[model_providers.custom]",
			`name = "custom"`,
			`base_url = "https://old.example.com/v1"`,
			"",
			"# 尾部中文注释",
			"",
		}, "\n")

		for _, targetOS := range []string{"linux", "windows"} {
			opts := config.WriteOptions{
				BaseURL:  "https://new.example.com/v1",
				APIKey:   "sk-eof-comment-123456",
				Model:    "gpt-5.4-codex",
				TargetOS: targetOS,
			}
			first, err := MergeConfigTOML([]byte(orig), opts)
			if err != nil {
				t.Fatalf("targetOS=%s first MergeConfigTOML: %v", targetOS, err)
			}
			if strings.Count(first, "# 尾部中文注释") != 1 {
				t.Fatalf("targetOS=%s expected # 尾部中文注释 preserved once, got:\n%s", targetOS, first)
			}
			if targetOS == "windows" && !strings.Contains(first, `sandbox = "unelevated"`) {
				t.Fatalf("targetOS=windows missing sandbox default:\n%s", first)
			}
			second, err := MergeConfigTOML([]byte(first), opts)
			if err != nil {
				t.Fatalf("targetOS=%s second MergeConfigTOML: %v", targetOS, err)
			}
			if second != first {
				t.Fatalf("targetOS=%s not idempotent:\nfirst:\n%s\nsecond:\n%s", targetOS, first, second)
			}
		}
	})

	t.Run("WindowsBeforeManagedSectionInsertsSandboxAboveTrailingComment", func(t *testing.T) {
		orig := strings.Join([]string{
			"[windows]",
			"wsl = true",
			"",
			"[model_providers.custom]",
			`name = "custom"`,
			`base_url = "https://old.example.com/v1"`,
			"",
			"# 尾部中文注释",
			"[tui]",
			`theme = "dark"`,
			"",
		}, "\n")

		merged, err := MergeConfigTOML([]byte(orig), config.WriteOptions{
			BaseURL:  "https://new.example.com/v1",
			APIKey:   "sk-win-before-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "windows",
		})
		if err != nil {
			t.Fatalf("MergeConfigTOML: %v", err)
		}
		if strings.Count(merged, "# 尾部中文注释") != 1 {
			t.Fatalf("expected # 尾部中文注释 preserved once, got:\n%s", merged)
		}
		idxSandbox := strings.Index(merged, `sandbox = "unelevated"`)
		idxComment := strings.Index(merged, "# 尾部中文注释")
		idxTui := strings.Index(merged, "[tui]")
		if idxSandbox < 0 || idxComment < 0 || idxTui < 0 || !(idxSandbox < idxComment && idxComment < idxTui) {
			t.Fatalf("expected sandbox before # 尾部中文注释 before [tui], got:\n%s", merged)
		}
	})

	t.Run("PreExistedSurgicalRestoreNoDuplicateCommentAndMultilineSafe", func(t *testing.T) {
		dir := t.TempDir()
		orig := strings.Join([]string{
			`model = "orig-model"`,
			`model_provider = "custom"`,
			"",
			"[model_providers.custom]",
			`name = "custom"`,
			`base_url = "https://orig.example.com/v1"`,
			`note = """`,
			"# not a trailing comment",
			`"""`,
			"",
			"# 尾部中文注释",
			"[tui]",
			`theme = "dark"`,
			"",
		}, "\n")
		cfgPath := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://new.example.com/v1",
			APIKey:   "sk-surgical-comment-1234",
			Model:    "gpt-5.4-codex",
			TargetOS: "linux",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		written, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(written), "# 尾部中文注释") != 1 {
			t.Fatalf("Write lost or duplicated # 尾部中文注释:\n%s", string(written))
		}

		unmanaged := "\n[projects.\"/repo\"]\ntrust_level = \"trusted\"\n"
		if err := os.WriteFile(cfgPath, append(written, []byte(unmanaged)...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore: %v", err)
		}
		afterBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		after := string(afterBytes)
		if count := strings.Count(after, "# 尾部中文注释"); count != 1 {
			t.Fatalf("expected # 尾部中文注释 count=1 after surgical Restore, got %d:\n%s", count, after)
		}
		if !strings.Contains(after, `base_url = "https://orig.example.com/v1"`) || !strings.Contains(after, "# not a trailing comment") {
			t.Fatalf("expected original custom section & multiline content restored:\n%s", after)
		}
		if !strings.Contains(after, `trust_level = "trusted"`) {
			t.Fatalf("expected unmanaged [projects] section preserved:\n%s", after)
		}
	})

	t.Run("MultilineArrayInManagedSectionMergeAndSurgicalRestore", func(t *testing.T) {
		orig := strings.Join([]string{
			`model = "orig-model"`,
			`model_provider = "custom"`,
			"",
			"[model_providers.custom]",
			`name = "custom"`,
			`base_url = "https://orig.example.com/v1"`,
			"extra_args = [",
			`  "a",`,
			`  "b",`,
			"]",
			"",
			"# 尾部中文注释",
			"[tui]",
			`theme = "dark"`,
			"",
		}, "\n")

		opts := config.WriteOptions{
			BaseURL:  "https://new.example.com/v1",
			APIKey:   "sk-multiline-array-123456",
			Model:    "gpt-5.4-codex",
			TargetOS: "linux",
		}
		merged, err := MergeConfigTOML([]byte(orig), opts)
		if err != nil {
			t.Fatalf("MergeConfigTOML: %v", err)
		}
		if err := config.ValidateTOML([]byte(merged)); err != nil {
			t.Fatalf("merged TOML invalid: %v\n%s", err, merged)
		}
		if strings.Contains(merged, `"a",`) || strings.Contains(merged, `"b",`) || strings.Contains(merged, "\n]\n") {
			t.Fatalf("expected no dangling multiline-array lines in merged TOML, got:\n%s", merged)
		}
		if count := strings.Count(merged, "# 尾部中文注释"); count != 1 {
			t.Fatalf("expected # 尾部中文注释 count=1 after MergeConfigTOML, got %d:\n%s", count, merged)
		}
		if idxC, idxT := strings.Index(merged, "# 尾部中文注释"), strings.Index(merged, "[tui]"); idxC < 0 || idxT < 0 || idxC > idxT {
			t.Fatalf("expected # 尾部中文注释 before [tui], got:\n%s", merged)
		}

		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		if _, err := w.Write(opts); err != nil {
			t.Fatalf("Write: %v", err)
		}
		written, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		unmanaged := "\n[projects.\"/repo\"]\ntrust_level = \"trusted\"\n"
		if err := os.WriteFile(cfgPath, append(written, []byte(unmanaged)...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("surgical Restore: %v", err)
		}
		afterBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.ValidateTOML(afterBytes); err != nil {
			t.Fatalf("restored TOML invalid: %v\n%s", err, string(afterBytes))
		}
		after := string(afterBytes)
		wantArray := "extra_args = [\n  \"a\",\n  \"b\",\n]"
		if !strings.Contains(after, wantArray) {
			t.Fatalf("expected multiline array intact after surgical Restore, got:\n%s", after)
		}
		if count := strings.Count(after, "# 尾部中文注释"); count != 1 {
			t.Fatalf("expected # 尾部中文注释 count=1 after surgical Restore, got %d:\n%s", count, after)
		}
		if !strings.Contains(after, `trust_level = "trusted"`) {
			t.Fatalf("expected unmanaged [projects] section preserved:\n%s", after)
		}
	})
}

func TestRTNEW8_PartialExistenceCrashRecoveryAndEmptyConfigHomeRemoval(t *testing.T) {
	// 1. Partial pre-existence crash recovery: config.toml pre-existed, auth.json did NOT.
	dir := filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	origToml := "# pre-existing user config\nmodel = \"orig-user-model\"\n"
	cfgPath := filepath.Join(dir, "config.toml")
	authPath := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(cfgPath, []byte(origToml), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://first.example.com/v1",
		APIKey:   "sk-run1-secret-12345678",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("Run 1 Write: %v", err)
	}

	// Simulate mid-commit crash where live config.toml & auth.json were written,
	// backup-agent-onboard/config.toml exists, and manifest.json was not written.
	if err := os.Remove(filepath.Join(w.BackupDir(), config.ManifestFile)); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://second.example.com/v1",
		APIKey:   "sk-run2-secret-87654321",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("Crash-recovery Run 2 Write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.BackupDir(), "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("Run 2 must NOT back up Run 1's newly-created auth.json as original, stat err=%v", err)
	}

	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("Restore after partial crash recovery: %v", err)
	}
	restoredToml, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile restored config.toml: %v", err)
	}
	if string(restoredToml) != origToml {
		t.Fatalf("restored config.toml = %q, want %q", string(restoredToml), origToml)
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("newly-created auth.json must be deleted on Restore after crash recovery, stat err=%v", err)
	}

	// 2. Newly-created ConfigHome (0 pre-existing files) is cleanly removed when empty after Restore.
	freshHome := filepath.Join(t.TempDir(), ".codex-fresh")
	wf := NewCodexWriter(freshHome)
	if _, err := wf.Write(config.WriteOptions{
		BaseURL: "https://fresh.example.com/v1",
		APIKey:  "sk-fresh-secret-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("fresh Write: %v", err)
	}
	if err := wf.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("fresh Restore: %v", err)
	}
	if _, err := os.Stat(freshHome); !os.IsNotExist(err) {
		t.Fatalf("expected newly-created empty ConfigHome removed on Restore, stat err=%v", err)
	}
}
