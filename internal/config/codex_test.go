package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexWriterAuthJSONPreservesCommentsAndRestores(t *testing.T) {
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
	res, err := w.Write(WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-test-secret-1234567890",
		Model:    "gpt-5.4-codex",
		AuthMode: AuthModeAuthJSON,
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(res.WrittenPaths) != 2 {
		t.Fatalf("expected 2 written paths, got %v", res.WrittenPaths)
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
		t.Fatalf("unexpected auth_json config.toml content:\n%s", sTOML)
	}

	gotAuth, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotAuth), "keep-me") || !strings.Contains(string(gotAuth), "sk-test-secret-1234567890") {
		t.Fatalf("unexpected auth.json:\n%s", string(gotAuth))
	}

	// Verify manifest never stores plaintext key.
	manifestBytes, err := os.ReadFile(filepath.Join(w.BackupDir(), manifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifestBytes), "sk-test-secret-1234567890") {
		t.Fatalf("manifest leaked API key!")
	}

	// Verify ReadCurrent reads back exact values.
	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.example.com/v1" || cur.Model != "gpt-5.4-codex" || cur.APIKey != "sk-test-secret-1234567890" || cur.AuthMode != AuthModeAuthJSON {
		t.Fatalf("unexpected ReadCurrent: %+v", cur)
	}

	// Tamper check: manual edit blocks non-forced Restore.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), append(gotTOML, []byte("# manual edit\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(RestoreOptions{Force: false}); err == nil {
		t.Fatalf("expected tamper protection error on Restore")
	}

	// Forced restore succeeds and reverts both files cleanly.
	if err := w.Restore(RestoreOptions{Force: true}); err != nil {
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

func TestCodexWriterBearerTokenFreshInstallAndRestoreDeletesCreated(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)

	_, err := w.Write(WriteOptions{
		BaseURL:  "https://gateway.example.com/v1",
		APIKey:   "sk-bearer-secret-987654321",
		Model:    "gpt-5-codex",
		AuthMode: AuthModeBearerToken,
	})
	if err != nil {
		t.Fatalf("Write bearer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("bearer_token mode must not touch auth.json")
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.AuthMode != AuthModeBearerToken || cur.APIKey != "sk-bearer-secret-987654321" {
		t.Fatalf("unexpected ReadCurrent: %+v", cur)
	}

	if err := w.Restore(RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml to be removed on restore")
	}
}

func TestCodexWriterRepeatWritePreservesOriginalBackupAndHandlesModeSwitch(t *testing.T) {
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

	// 1st write: auth_json mode
	if _, err := w.Write(WriteOptions{
		BaseURL:  "https://first.example.com/v1",
		APIKey:   "sk-first-secret-1234567890",
		Model:    "gpt-5.3-codex",
		AuthMode: AuthModeAuthJSON,
	}); err != nil {
		t.Fatalf("first Write: %v", err)
	}

	// 2nd write: switch to bearer_token mode and new model/URL without calling Restore in between.
	if _, err := w.Write(WriteOptions{
		BaseURL:  "https://second.example.com/v1",
		APIKey:   "sk-second-secret-9876543210",
		Model:    "gpt-5.4-codex",
		AuthMode: AuthModeBearerToken,
	}); err != nil {
		t.Fatalf("second Write: %v", err)
	}

	gotTOMLBytes, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	gotTOML := string(gotTOMLBytes)
	if !strings.Contains(gotTOML, "# 中文注释：我的原始 Codex 配置") || !strings.Contains(gotTOML, `trust_level = "trusted"`) {
		t.Fatalf("repeat write lost Chinese comment or custom section:\n%s", gotTOML)
	}
	if strings.Contains(gotTOML, "requires_openai_auth") || strings.Contains(gotTOML, "first.example.com") {
		t.Fatalf("repeat write left stale auth_json fields:\n%s", gotTOML)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent after switch: %v", err)
	}
	if cur.AuthMode != AuthModeBearerToken || cur.BaseURL != "https://second.example.com/v1" || cur.Model != "gpt-5.4-codex" {
		t.Fatalf("unexpected ReadCurrent after switch: %+v", cur)
	}

	// Restore must revert ALL THE WAY back to the true original files before 1st write.
	if err := w.Restore(RestoreOptions{}); err != nil {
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
	if _, err := w.Write(WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-secret-1234567890",
		Model:    "gpt-5.4-codex",
		AuthMode: AuthModeAuthJSON,
	}); err == nil {
		t.Fatalf("expected error on corrupt auth.json")
	}

	afterTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	if string(afterTOML) != origTOML {
		t.Fatalf("config.toml was mutated despite auth.json error:\n%s", string(afterTOML))
	}
}
