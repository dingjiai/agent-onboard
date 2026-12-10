package codex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestCodexPrepareOfficialLoginConflictToOAuthAndIdempotent(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com/v1",
		APIKey:   "sk-third-party-key",
		Model:    "gpt-5.4",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if _, err := w.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("WriteNetwork failed: %v", err)
	}

	// Add unrelated user mcp_servers to config.toml and implant OAuth tokens into auth.json (CredConflict).
	cfgPath := filepath.Join(home, configFileName)
	rawCfg, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(rawCfg, configFileName)
	doc["mcp_servers"] = map[string]any{"demo": map[string]any{"command": "npx"}}
	mergedCfg, _ := config.MarshalTOMLDoc(doc)
	if err := os.WriteFile(cfgPath, mergedCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(home, authFileName)
	if err := os.WriteFile(authPath, []byte(`{"OPENAI_API_KEY":"sk-third-party-key","auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok-123"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredConflict {
		t.Fatalf("expected CredConflict, got st=%+v err=%v", st, err)
	}

	res, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(res.WrittenPaths) != 2 || len(res.Warnings) == 0 {
		t.Fatalf("expected 2 written paths and warning, got %+v", res)
	}

	// Verify config.toml cleaned while preserving windows.sandbox and mcp_servers.
	rawCfg2, _ := os.ReadFile(cfgPath)
	doc2, _ := config.ParseTOMLDoc(rawCfg2, configFileName)
	for _, k := range []string{"model", "model_provider", "model_providers"} {
		if _, exists := doc2[k]; exists {
			t.Fatalf("expected %s to be removed from config.toml: %v", k, doc2)
		}
	}
	if sb, ok, _ := config.GetMapPath(doc2, []string{"windows", "sandbox"}); !ok || sb != "unelevated" {
		t.Fatalf("windows.sandbox lost: %v", doc2)
	}
	if _, ok := doc2["mcp_servers"].(map[string]any); !ok {
		t.Fatalf("mcp_servers lost: %v", doc2)
	}

	// Verify agent-onboard-network.json untouched.
	if netSt, err := w.ReadNetwork(); err != nil || netSt.Mode != config.NetworkModeProxy || netSt.ProxyURL != "http://127.0.0.1:7897" {
		t.Fatalf("network config lost: st=%+v err=%v", netSt, err)
	}

	// Verify auth.json cleaned, tokens preserved, auth_mode restored to chatgpt, InspectAuth -> CredOfficialOAuth.
	rawAuth2, _ := os.ReadFile(authPath)
	authObj, _ := config.ParseJSONObject(rawAuth2, authFileName)
	if _, exists := authObj[codexEnvKey]; exists {
		t.Fatalf("OPENAI_API_KEY should be removed: %v", authObj)
	}
	if authObj["auth_mode"] != "chatgpt" {
		t.Fatalf("auth_mode should be chatgpt, got %v", authObj["auth_mode"])
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth, got st=%+v err=%v", st, err)
	}

	// Repeated PrepareOfficialLogin must be an idempotent zero-write no-op.
	if res2, err := w.PrepareOfficialLogin(); err != nil || len(res2.WrittenPaths) != 0 {
		t.Fatalf("second PrepareOfficialLogin should no-op: res=%+v err=%v", res2, err)
	}
}

func TestCodexPrepareOfficialLoginAPIKeyOnlyAndCaseInsensitiveOpenAI(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	cfg := "model = \"gpt-5.4\"\nmodel_provider = \"OpenAI\"\n[model_providers.OpenAI]\nbase_url = \"https://relay.example.com/v1\"\nexperimental_bearer_token = \"tok-secret\"\n"
	if err := os.WriteFile(filepath.Join(home, configFileName), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, authFileName), []byte(`{"OPENAI_API_KEY":"sk-only","auth_mode":"apikey"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey {
		t.Fatalf("expected CredAPIKey before prepare, got st=%+v err=%v", st, err)
	}
	if _, err := w.PrepareOfficialLogin(); err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredUnconfigured {
		t.Fatalf("expected CredUnconfigured after prepare, got st=%+v err=%v", st, err)
	}
}
