package codex

import (
	"os"
	"path/filepath"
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
	if len(res1.AppliedDefaults) != 1 || res1.AppliedDefaults[0] != WindowsSandboxDefaultKey {
		t.Fatalf("AppliedDefaults = %v", res1.AppliedDefaults)
	}

	gotTOMLBytes, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotTOMLBytes), "experimental_bearer_token") || strings.Contains(string(gotTOMLBytes), "sk-first-key") {
		t.Fatalf("config.toml must not contain bearer token or API key:\n%s", string(gotTOMLBytes))
	}
	doc, err := config.ParseTOMLDoc(gotTOMLBytes, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc written: %v", err)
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
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore fresh: %v", err)
	}
	for _, f := range []string{"config.toml", "auth.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Fatalf("expected newly created %s removed on Restore", f)
		}
	}

	// Corrupt auth.json fails closed without mutating config.toml.
	dir2 := t.TempDir()
	origCfg := "approval_policy = \"on-request\"\n"
	if err := os.WriteFile(filepath.Join(dir2, "config.toml"), []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "auth.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCodexWriter(dir2).Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-test",
		Model:   "gpt-5-codex",
	}); err == nil {
		t.Fatalf("expected corrupt auth.json to fail closed")
	}
	afterCfg, _ := os.ReadFile(filepath.Join(dir2, "config.toml"))
	if string(afterCfg) != origCfg {
		t.Fatalf("config.toml mutated despite auth.json parse failure")
	}
}
