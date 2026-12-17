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
}

func TestCodexPrepareOfficialLoginPreservesUserCustomProviders(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	w.LookupEnv = func(string) string { return "" }

	cfgPath := filepath.Join(home, configFileName)
	authPath := filepath.Join(home, authFileName)
	rawCfg := "preferred_auth_method = \"apikey\"\nmodel = \"gpt-5.4\"\nmodel_provider = \"dingji\"\n[model_providers.custom]\nbase_url = \"https://managed.example.com/v1\"\n[model_providers.dingji]\nbase_url = \"https://relay.example.com/v1\"\n[model_providers.legacy_relay]\nbase_url = \"https://old.example.com/v1\"\n[mcp_servers.demo]\ncommand = \"npx\"\n"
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

	// Verify config.toml cleaned preferred_auth_method, model_provider, model, and managed custom provider,
	// while PRESERVING user-authored [model_providers.dingji], [model_providers.legacy_relay], and mcp_servers.
	afterCfg, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(afterCfg, configFileName)
	for _, removed := range []string{"preferred_auth_method", "model_provider", "model"} {
		if _, exists := doc[removed]; exists {
			t.Fatalf("expected %s removed from config.toml, got %v", removed, doc)
		}
	}
	providers, ok := doc["model_providers"].(map[string]any)
	if !ok {
		t.Fatalf("expected model_providers table preserved for user-authored providers, got %v", doc)
	}
	if _, exists := providers[CodexProviderID]; exists {
		t.Fatalf("expected managed custom provider removed, got %v", providers)
	}
	if _, exists := providers["dingji"]; !exists {
		t.Fatalf("user-authored dingji provider must be preserved, got %v", providers)
	}
	if _, exists := providers["legacy_relay"]; !exists {
		t.Fatalf("user-authored legacy_relay provider must be preserved, got %v", providers)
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

func TestCodexPrepareOfficialLoginCleansTopLevelOpenAIBaseURL(t *testing.T) {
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

func TestCodexPrepareOfficialLoginCorruptAuthJSONLeavesConfigTOMLUntouched(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	cfgPath := filepath.Join(home, configFileName)
	authPath := filepath.Join(home, authFileName)
	origCfg := "model = \"gpt-5.4\"\nmodel_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\nexperimental_bearer_token = \"sk-test-123\"\n"
	if err := os.WriteFile(cfgPath, []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := w.PrepareOfficialLogin(); err == nil {
		t.Fatal("expected PrepareOfficialLogin error when auth.json is corrupt")
	}
	afterCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if string(afterCfg) != origCfg {
		t.Fatalf("config.toml must remain untouched when auth.json parse fails:\ngot:\n%s\nwant:\n%s", string(afterCfg), origCfg)
	}
}

func TestCodexPrepareOfficialLoginCleansSubagentModelAndLegacyStorage(t *testing.T) {
	// 1. Third-party routing + agents.default_subagent_model + deprecated disable_response_storage:
	//    all three (and empty [agents] table) must be removed while unrelated settings stay intact.
	home := t.TempDir()
	w := NewCodexWriter(home)
	cfgPath := filepath.Join(home, configFileName)
	thirdPartyCfg := "model = \"deepseek-chat\"\nmodel_provider = \"custom\"\ndisable_response_storage = true\napproval_policy = \"on-request\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\nexperimental_bearer_token = \"sk-test-123\"\n[agents]\ndefault_subagent_model = \"deepseek-chat\"\n"
	if err := os.WriteFile(cfgPath, []byte(thirdPartyCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := w.PrepareOfficialLogin()
	if err != nil || len(res.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin = (%+v, %v), want 1 written path", res, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(raw, configFileName)
	for _, removed := range []string{"model", "model_provider", "model_providers", "disable_response_storage", "agents"} {
		if _, exists := doc[removed]; exists {
			t.Fatalf("expected %s removed from config.toml, got %+v", removed, doc)
		}
	}
	if doc["approval_policy"] != "on-request" {
		t.Fatalf("approval_policy lost: %+v", doc)
	}

	// 2. Official config with only deprecated disable_response_storage:
	//    only disable_response_storage is removed; official model & agents.default_subagent_model stay intact.
	home2 := t.TempDir()
	w2 := NewCodexWriter(home2)
	cfgPath2 := filepath.Join(home2, configFileName)
	officialCfg := "model = \"o3\"\ndisable_response_storage = true\n[agents]\nenabled = true\ndefault_subagent_model = \"o4-mini\"\n"
	if err := os.WriteFile(cfgPath2, []byte(officialCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err := w2.PrepareOfficialLogin()
	if err != nil || len(res2.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin(official legacy key) = (%+v, %v), want 1 written path", res2, err)
	}
	raw2, _ := os.ReadFile(cfgPath2)
	doc2, _ := config.ParseTOMLDoc(raw2, configFileName)
	if _, exists := doc2["disable_response_storage"]; exists {
		t.Fatalf("expected disable_response_storage removed, got %+v", doc2)
	}
	if doc2["model"] != "o3" {
		t.Fatalf("official model must be preserved, got %+v", doc2)
	}
	if sub, ok, _ := config.GetMapPath(doc2, []string{"agents", "default_subagent_model"}); !ok || sub != "o4-mini" {
		t.Fatalf("official agents.default_subagent_model must be preserved, got %+v", doc2)
	}
}

func TestCodexPrepareOfficialLoginCleansReservedOpenAIAndExtendedThirdPartyKeys(t *testing.T) {
	// 1. Third-party config with reserved [model_providers.openai], top-level experimental_bearer_token,
	//    review_model, memories.{extract_model,consolidation_model,max_rollouts}, and model_catalog_json.
	home := t.TempDir()
	w := NewCodexWriter(home)
	w.LookupEnv = func(string) string { return "" }
	cfgPath := filepath.Join(home, configFileName)
	seed := `model = "deepseek-chat"
review_model = "deepseek-reasoner"
model_catalog_json = "/tmp/cc-switch-model-catalog.json"
experimental_bearer_token = "sk-top-level-stray"
approval_policy = "on-request"

[model_providers.openai]
name = "OpenAI"
base_url = "https://relay.example.com/v1"
wire_api = "responses"

[memories]
extract_model = "deepseek-chat"
consolidation_model = "deepseek-reasoner"
max_rollouts_per_startup = 4
`
	if err := os.WriteFile(cfgPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := w.PrepareOfficialLogin()
	if err != nil || len(res.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin = (%+v, %v), want 1 written path", res, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(raw, configFileName)
	for _, removed := range []string{"model", "review_model", "model_catalog_json", "experimental_bearer_token", "model_providers"} {
		if _, exists := doc[removed]; exists {
			t.Fatalf("expected %s removed, got %+v", removed, doc)
		}
	}
	if _, ok, _ := config.GetMapPath(doc, []string{"memories", "extract_model"}); ok {
		t.Fatalf("expected memories.extract_model removed, got %+v", doc)
	}
	if _, ok, _ := config.GetMapPath(doc, []string{"memories", "consolidation_model"}); ok {
		t.Fatalf("expected memories.consolidation_model removed, got %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"memories", "max_rollouts_per_startup"}); !ok || v != int64(4) {
		t.Fatalf("expected unrelated memories.max_rollouts_per_startup preserved, got (%#v, %v)", v, ok)
	}

	// 2. Empty [memories] table is pruned when only model keys existed.
	homePrune := t.TempDir()
	wPrune := NewCodexWriter(homePrune)
	cfgPrune := filepath.Join(homePrune, configFileName)
	if err := os.WriteFile(cfgPrune, []byte("experimental_bearer_token = \"sk-only\"\n[memories]\nextract_model = \"m1\"\nconsolidation_model = \"m2\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wPrune.PrepareOfficialLogin(); err != nil {
		t.Fatalf("PrepareOfficialLogin(prune memories) error = %v", err)
	}
	rawPrune, _ := os.ReadFile(cfgPrune)
	docPrune, _ := config.ParseTOMLDoc(rawPrune, configFileName)
	if _, exists := docPrune["memories"]; exists {
		t.Fatalf("expected empty [memories] table pruned, got %+v", docPrune)
	}

	// 3. Reserved [model_providers.openai] with only chatgpt.com base_url (no third-party fields):
	//    table is still deleted (Codex >= 0.148 rejects it), while official model/review_model/memories stay intact.
	homeOfficial := t.TempDir()
	wOfficial := NewCodexWriter(homeOfficial)
	cfgOfficial := filepath.Join(homeOfficial, configFileName)
	officialSeed := `model = "o3"
review_model = "gpt-5.1-codex-max"

[model_providers.openai]
name = "OpenAI"
base_url = "https://chatgpt.com/backend-api/codex"
wire_api = "responses"

[memories]
extract_model = "o4-mini"
`
	if err := os.WriteFile(cfgOfficial, []byte(officialSeed), 0o600); err != nil {
		t.Fatal(err)
	}
	resOff, err := wOfficial.PrepareOfficialLogin()
	if err != nil || len(resOff.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin(reserved openai chatgpt) = (%+v, %v), want 1 written path", resOff, err)
	}
	rawOff, _ := os.ReadFile(cfgOfficial)
	docOff, _ := config.ParseTOMLDoc(rawOff, configFileName)
	if _, exists := docOff["model_providers"]; exists {
		t.Fatalf("expected reserved [model_providers.openai] deleted, got %+v", docOff)
	}
	if docOff["model"] != "o3" || docOff["review_model"] != "gpt-5.1-codex-max" {
		t.Fatalf("official model/review_model must be preserved, got %+v", docOff)
	}
	if v, ok, _ := config.GetMapPath(docOff, []string{"memories", "extract_model"}); !ok || v != "o4-mini" {
		t.Fatalf("official memories.extract_model must be preserved, got %+v", docOff)
	}
}

func TestCodexPrepareOfficialLoginNoOAuthWithUserProviderTableIsUnconfigured(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)
	cfgPath := filepath.Join(home, configFileName)
	seed := `model = "gpt-5.4"
model_provider = "dingji"

[model_providers.dingji]
name = "dingji"
base_url = "https://relay.example.com/v1"
experimental_bearer_token = "sk-dingji-relay-123456"
requires_openai_auth = false
`
	if err := os.WriteFile(cfgPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := w.PrepareOfficialLogin()
	if err != nil || len(res.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin = (%+v, %v), want 1 written path", res, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	doc, _ := config.ParseTOMLDoc(raw, configFileName)
	if _, hasProvider := doc["model_provider"]; hasProvider {
		t.Fatalf("expected model_provider cleared, got %+v", doc)
	}
	if _, hasModel := doc["model"]; hasModel {
		t.Fatalf("expected model cleared, got %+v", doc)
	}
	providers, _ := doc["model_providers"].(map[string]any)
	if _, exists := providers["dingji"]; !exists {
		t.Fatalf("user-authored [model_providers.dingji] must be preserved, got %+v", doc)
	}
	// With no OAuth session and model_provider unset, InspectAuth must NOT treat the unreferenced
	// [model_providers.dingji] table as active API-key routing.
	st, err := w.InspectAuth()
	if err != nil || st.State != config.CredUnconfigured || st.KeyConfigured {
		t.Fatalf("InspectAuth after PrepareOfficialLogin (no OAuth) = (%+v, %v), want CredUnconfigured", st, err)
	}
}
