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

	// Add unrelated user mcp_servers to config.toml and implant OAuth tokens into auth.json.
	// With isolated config.toml (requires_openai_auth=false), InspectAuth reports CredAPIKey + OAuthPresent=true.
	cfgPath := filepath.Join(home, configFileName)
	rawCfg, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(rawCfg, configFileName)
	doc["mcp_servers"] = map[string]any{"demo": map[string]any{"command": "npx"}}
	mergedCfg, _ := config.MarshalTOMLDoc(doc)
	if err := os.WriteFile(cfgPath, mergedCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(home, authFileName)
	origAuth := `{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok-123"}}`
	if err := os.WriteFile(authPath, []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.OAuthPresent {
		t.Fatalf("expected isolated CredAPIKey with OAuthPresent=true, got st=%+v err=%v", st, err)
	}

	res, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(res.WrittenPaths) != 1 || filepath.Base(res.WrittenPaths[0]) != configFileName || len(res.Warnings) == 0 {
		t.Fatalf("expected 1 written path (config.toml) and warning, got %+v", res)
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

	// Verify auth.json remained byte-for-byte untouched and InspectAuth -> CredOfficialOAuth.
	rawAuth2, _ := os.ReadFile(authPath)
	if string(rawAuth2) != origAuth {
		t.Fatalf("PrepareOfficialLogin must never touch auth.json:\ngot:  %s\nwant: %s", string(rawAuth2), origAuth)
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
	w.LookupEnv = func(string) string { return "" }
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
	prepRes, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	// Both config.toml third-party routing and auth.json OPENAI_API_KEY/auth_mode are cleaned.
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredUnconfigured || st.BaseURL != "" || st.KeyConfigured {
		t.Fatalf("expected clean CredUnconfigured after prepare, got st=%+v err=%v", st, err)
	}
	if len(prepRes.WrittenPaths) != 2 || len(prepRes.Warnings) < 2 {
		t.Fatalf("expected 2 written paths (config.toml + auth.json) and warnings, got %+v", prepRes)
	}
	// auth.json must NOT be recorded in backup-agent-onboard/manifest.json or .bak.
	idx, err := config.ReadBackupIndex(w.BackupDir())
	if err != nil {
		t.Fatalf("ReadBackupIndex failed: %v", err)
	}
	if _, indexed := idx.Files[authFileName]; indexed {
		t.Fatalf("auth.json must NOT be indexed in manifest.json: %+v", idx.Files)
	}
	if _, err := os.Stat(filepath.Join(w.BackupDir(), authFileName+".bak")); !os.IsNotExist(err) {
		t.Fatalf("auth.json.bak must NOT be created")
	}
}

func TestCodexPrepareOfficialLoginCleansAuthJSONPreferredAuthAndAllCustomProviders(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	w.LookupEnv = func(string) string { return "" }

	cfgPath := filepath.Join(home, configFileName)
	authPath := filepath.Join(home, authFileName)
	rawCfg := "preferred_auth_method = \"apikey\"\nmodel = \"gpt-5.4\"\nmodel_provider = \"dingji\"\n[model_providers.dingji]\nbase_url = \"https://relay.example.com/v1\"\n[model_providers.legacy_relay]\nbase_url = \"https://old.example.com/v1\"\n[mcp_servers.demo]\ncommand = \"npx\"\n"
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	rawAuth := `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-relay-xyz","last_refresh":"2026-01-01T00:00:00Z","tokens":{"access_token":"oauth-acc","refresh_token":"oauth-ref"}}`
	if err := os.WriteFile(authPath, []byte(rawAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	if st, err := w.InspectAuth(); err != nil || st.State != config.CredConflict || !st.OAuthPresent {
		t.Fatalf("expected CredConflict before prepare, got st=%+v err=%v", st, err)
	}
	res, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(res.WrittenPaths) != 2 {
		t.Fatalf("expected 2 written paths, got %v", res.WrittenPaths)
	}

	// Verify config.toml cleaned preferred_auth_method and ALL non-openai providers while preserving mcp_servers.
	afterCfg, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(afterCfg, configFileName)
	for _, removed := range []string{"preferred_auth_method", "model_provider", "model_providers", "model"} {
		if _, exists := doc[removed]; exists {
			t.Fatalf("expected %s removed from config.toml, got %v", removed, doc)
		}
	}
	if _, ok := doc["mcp_servers"].(map[string]any); !ok {
		t.Fatalf("mcp_servers lost: %v", doc)
	}

	// Verify auth.json cleaned to OPENAI_API_KEY: null + auth_mode: "chatgpt", preserving tokens & last_refresh.
	afterAuth, _ := os.ReadFile(authPath)
	authObj, err := config.ParseJSONObject(afterAuth, authFileName)
	if err != nil {
		t.Fatalf("parse cleaned auth.json: %v", err)
	}
	if val, exists := authObj["OPENAI_API_KEY"]; !exists || val != nil {
		t.Fatalf("expected OPENAI_API_KEY=null in auth.json, got exists=%v val=%#v", exists, val)
	}
	if authObj["auth_mode"] != "chatgpt" {
		t.Fatalf("expected auth_mode=chatgpt, got %#v", authObj["auth_mode"])
	}
	if authObj["last_refresh"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("last_refresh lost: %#v", authObj["last_refresh"])
	}
	tokens, _ := authObj["tokens"].(map[string]any)
	if tokens["access_token"] != "oauth-acc" || tokens["refresh_token"] != "oauth-ref" {
		t.Fatalf("tokens altered: %#v", tokens)
	}

	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth || st.KeyConfigured {
		t.Fatalf("expected clean CredOfficialOAuth after prepare, got st=%+v err=%v", st, err)
	}
	// Second PrepareOfficialLogin must be an idempotent zero-write no-op.
	if res2, err := w.PrepareOfficialLogin(); err != nil || len(res2.WrittenPaths) != 0 {
		t.Fatalf("second PrepareOfficialLogin should no-op: res=%+v err=%v", res2, err)
	}
}

func TestCodexTopLevelOpenAIBaseURLAndMultiStepRestorePreservesOAuth(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)

	// 1. Write -> PrepareOfficialLogin + OAuth login -> Write again -> Restore(!Force) must NOT leave auth_mode="apikey" locking out OAuth.
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com/v1",
		APIKey:   "sk-relay-1",
		Model:    "gpt-5.4",
		TargetOS: "linux",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PrepareOfficialLogin(); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(home, authFileName)
	if err := os.WriteFile(authPath, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-acc","refresh_token":"oauth-ref"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay2.example.com/v1",
		APIKey:   "sk-relay-2",
		Model:    "gpt-5.4",
		TargetOS: "linux",
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
		t.Fatalf("Restore(!Force) failed: %v", err)
	}
	st, err := w.InspectAuth()
	if err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
		t.Fatalf("expected OAuth preserved and unlocked after Restore(!Force), got st=%+v err=%v", st, err)
	}

	// 2. PrepareOfficialLogin must clean top-level openai_base_url.
	home2 := t.TempDir()
	w2 := NewCodexWriter(home2)
	cfgPath2 := filepath.Join(home2, configFileName)
	if err := os.WriteFile(cfgPath2, []byte("openai_base_url = \"https://relay.example.com/v1\"\napproval_policy = \"on-request\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home2, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-acc"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w2.PrepareOfficialLogin(); err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	raw2, _ := os.ReadFile(cfgPath2)
	doc2, _ := config.ParseTOMLDoc(raw2, configFileName)
	if _, exists := doc2["openai_base_url"]; exists {
		t.Fatalf("expected top-level openai_base_url removed, got %v", doc2)
	}
	if doc2["approval_policy"] != "on-request" {
		t.Fatalf("unrelated approval_policy lost: %v", doc2)
	}
	if st2, err := w2.InspectAuth(); err != nil || st2.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after cleaning openai_base_url, got st=%+v err=%v", st2, err)
	}
}

func TestCodexOrphanManagedCatalogConflictAndPrepareOfficialLoginCleanup(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	w.LookupEnv = func(string) string { return "" }

	absHome, err := filepath.Abs(home)
	if err != nil {
		t.Fatal(err)
	}
	catPath := filepath.Join(absHome, catalogFileName)
	cfgContent := "model_catalog_json = " + `'` + catPath + `'` + "\napproval_policy = \"on-request\"\n"
	if err := os.WriteFile(filepath.Join(home, configFileName), []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, []byte(`{"models":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-acc"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Orphan managed model_catalog_json alongside OAuth must be surfaced as CredConflict.
	st, err := w.InspectAuth()
	if err != nil || st.State != config.CredConflict {
		t.Fatalf("expected CredConflict for orphan managed model_catalog_json, got st=%+v err=%v", st, err)
	}

	// PrepareOfficialLogin must remove both model_catalog_json and onboard-models.json.
	prepRes, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(prepRes.WrittenPaths) != 2 {
		t.Fatalf("expected 2 written paths (config.toml + onboard-models.json), got %v", prepRes.WrittenPaths)
	}
	if _, err := os.Stat(catPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted by PrepareOfficialLogin", catalogFileName)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(home, configFileName))
	doc, _ := config.ParseTOMLDoc(rawCfg, configFileName)
	if _, exists := doc["model_catalog_json"]; exists {
		t.Fatalf("expected model_catalog_json removed: %+v", doc)
	}
	if doc["approval_policy"] != "on-request" {
		t.Fatalf("unrelated approval_policy lost: %+v", doc)
	}
	if st2, err := w.InspectAuth(); err != nil || st2.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after cleanup, got st=%+v err=%v", st2, err)
	}
}
