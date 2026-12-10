package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudePrepareOfficialLoginLosslessAndIdempotent(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	w.StatePath = filepath.Join(home, ".claude.json")

	// Missing settings.json must be a pure no-op without creating files or backups.
	if res, err := w.PrepareOfficialLogin(); err != nil || len(res.WrittenPaths) != 0 {
		t.Fatalf("missing settings.json should no-op: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(home, settingsFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no settings.json created on no-op")
	}

	// Seed pre-existing user settings with custom mcpServers so Restore() can be verified.
	settingsPath := filepath.Join(home, settingsFileName)
	origUser := `{"mcpServers":{"demo":{"command":"npx"}}}` + "\n"
	if err := os.WriteFile(settingsPath, []byte(origUser), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL:     "https://relay.example.com",
		APIKey:      "sk-ant-third-party-1234567890",
		Model:       "deepseek-chat",
		TargetOS:    "windows",
		GitBashPath: `C:\PortableGit\bin\bash.exe`,
	}); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if _, err := w.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("WriteNetwork failed: %v", err)
	}
	// Implant OAuth credentials to create CredConflict.
	if err := os.WriteFile(filepath.Join(home, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"tok-official"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredConflict {
		t.Fatalf("expected CredConflict before prepare, got st=%+v err=%v", st, err)
	}

	res, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(res.WrittenPaths) != 1 || len(res.Warnings) == 0 {
		t.Fatalf("expected 1 written path and warning, got %+v", res)
	}

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := config.ParseJSONObject(raw, settingsFileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := obj["model"]; exists {
		t.Fatalf("top-level third-party model should be cleared: %v", obj)
	}
	if _, ok := obj["mcpServers"].(map[string]any); !ok {
		t.Fatalf("mcpServers should be preserved: %v", obj)
	}
	env, _ := obj["env"].(map[string]any)
	for _, removed := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL"} {
		if _, exists := env[removed]; exists {
			t.Fatalf("conflict key %s should be removed", removed)
		}
	}
	if env["CLAUDE_CODE_GIT_BASH_PATH"] != `C:\PortableGit\bin\bash.exe` || env["HTTPS_PROXY"] != "http://127.0.0.1:7897" {
		t.Fatalf("baseline/proxy env lost: %v", env)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after prepare, got st=%+v err=%v", st, err)
	}

	// Official user sets top-level model="opus"; repeated PrepareOfficialLogin must be a zero-write no-op.
	obj["model"] = "opus"
	updated, err := config.MarshalJSONObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	if res2, err := w.PrepareOfficialLogin(); err != nil || len(res2.WrittenPaths) != 0 {
		t.Fatalf("second PrepareOfficialLogin should no-op: res=%+v err=%v", res2, err)
	}
	raw2, _ := os.ReadFile(settingsPath)
	obj2, _ := config.ParseJSONObject(raw2, settingsFileName)
	if obj2["model"] != "opus" {
		t.Fatalf("official user model should be preserved, got %v", obj2["model"])
	}

	// Restore must revert to the original pre-first-touch settings.json.
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	restored, err := os.ReadFile(settingsPath)
	if err != nil || string(restored) != origUser {
		t.Fatalf("Restore mismatch: got %q, want %q (err=%v)", string(restored), origUser, err)
	}
}
