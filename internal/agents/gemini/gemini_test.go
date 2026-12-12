package gemini_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/gemini"
	"github.com/dingjiai/agent-onboard/internal/cfgflow"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestGeminiWriterLosslessEnvSettingsAndOfficialDefaultVaultSwitch(t *testing.T) {
	home := t.TempDir()
	appHome := t.TempDir()

	// Seed existing settings.json with unrelated mcpServers/ui and .env with custom user keys & comments.
	initSettings := `{"ui":{"theme":"dark"},"mcpServers":{"fs":{"command":"npx"}}}` + "\n"
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(initSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	initEnv := "# user comment\r\nexport CUSTOM_FLAG='keep me'\r\nOTHER_VAR=hello\r\n"
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte(initEnv), 0o600); err != nil {
		t.Fatal(err)
	}

	w := gemini.NewGeminiWriter(home)
	w.LookupEnv = func(string) string { return "" }

	// Reject newline injection.
	if _, err := w.Write(config.WriteOptions{
		BaseURL: gemini.DefaultBaseURL,
		APIKey:  "AIzaSyTestKey1234567890123456789012345\nINJECTED=1",
		Model:   "gemini-2.5-pro",
	}); err == nil {
		t.Fatal("expected Write to reject newline injection")
	}

	// Write official AI Studio key: GOOGLE_GEMINI_BASE_URL omitted in .env, but ReadLiveProfile backfills DefaultBaseURL.
	apiKey := "AIzaSyOfficialKey0123456789012345678901"
	if _, err := w.Write(config.WriteOptions{
		BaseURL: gemini.DefaultBaseURL,
		APIKey:  apiKey,
		Model:   "gemini-2.5-pro",
	}); err != nil {
		t.Fatalf("Write official: %v", err)
	}

	rawEnv, err := os.ReadFile(filepath.Join(home, ".env"))
	if err != nil {
		t.Fatalf("read .env: %v", err)
	}
	envStr := string(rawEnv)
	if strings.Contains(envStr, "GOOGLE_GEMINI_BASE_URL") {
		t.Fatalf("official default URL should not write GOOGLE_GEMINI_BASE_URL to .env: %s", envStr)
	}
	if !strings.Contains(envStr, "# user comment") || !strings.Contains(envStr, "CUSTOM_FLAG='keep me'") || !strings.Contains(envStr, "OTHER_VAR=hello") {
		t.Fatalf("expected unrelated .env lines preserved, got:\n%s", envStr)
	}

	rawSet, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	var setObj map[string]any
	if err := json.Unmarshal(rawSet, &setObj); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if _, ok := setObj["mcpServers"]; !ok {
		t.Fatalf("expected mcpServers preserved in settings.json: %s", string(rawSet))
	}

	live := config.ReadLiveProfile(w)
	if live == nil || live.BaseURL != gemini.DefaultBaseURL || live.APIKey != apiKey || live.Model != "gemini-2.5-pro" {
		t.Fatalf("ReadLiveProfile = %+v, want backfilled DefaultBaseURL + key", live)
	}

	// Switch to official OAuth via cfgflow: must snapshot official key into 0600 vault, clear managed .env keys, preserve user keys.
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "")
	adapter := gemini.NewCLI()
	runner := &cfgflow.Runner{
		AppHome:    appHome,
		Registry:   agent.NewRegistry(adapter),
		AgentHomes: map[string]string{"gemini": home},
	}
	prepRes, err := runner.PrepareOfficialLoginWithOptions(adapter, false)
	if err != nil || !prepRes.SavedToVault || !prepRes.CleanedConflict {
		t.Fatalf("PrepareOfficialLogin = (%+v, %v), want SavedToVault=true CleanedConflict=true", prepRes, err)
	}
	savedProf, err := profile.Load(appHome, gemini.AuthScope)
	if err != nil || savedProf == nil || savedProf.APIKey != apiKey || savedProf.BaseURL != gemini.DefaultBaseURL {
		t.Fatalf("vault profile = (%+v, %v), want official APIKey + DefaultBaseURL saved", savedProf, err)
	}
	rawEnvAfter, _ := os.ReadFile(filepath.Join(home, ".env"))
	if strings.Contains(string(rawEnvAfter), "GEMINI_API_KEY") || !strings.Contains(string(rawEnvAfter), "OTHER_VAR=hello") {
		t.Fatalf("post-prepare .env = %q, want GEMINI_API_KEY stripped and OTHER_VAR preserved", string(rawEnvAfter))
	}

	// Switch back to API key from vault via ActivateSavedAPIKey.
	if _, err := runner.ActivateSavedAPIKey(context.Background(), adapter); err != nil {
		t.Fatalf("ActivateSavedAPIKey: %v", err)
	}
	if cur, err := w.ReadCurrent(); err != nil || cur == nil || cur.APIKey != apiKey || cur.BaseURL != gemini.DefaultBaseURL {
		t.Fatalf("ReadCurrent after switch back = (%+v, %v)", cur, err)
	}
}

func TestGeminiReloginClearsOAuthAndRollbackRestores(t *testing.T) {
	home := t.TempDir()
	appHome := t.TempDir()
	credsPath := filepath.Join(home, "oauth_creds.json")
	acctsPath := filepath.Join(home, "google_accounts.json")
	credsData := []byte(`{"access_token":"ya29.test-token","refresh_token":"1//test-refresh"}`)
	acctsData := []byte(`{"active":"user@example.com"}`)
	if err := os.WriteFile(credsPath, credsData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acctsPath, acctsData, 0o600); err != nil {
		t.Fatal(err)
	}

	w := gemini.NewGeminiWriter(home)
	w.LookupEnv = func(string) string { return "" }
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
		t.Fatalf("initial InspectAuth = (%+v, %v), want official_oauth", st, err)
	}

	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "")
	adapter := gemini.NewCLI()
	runner := &cfgflow.Runner{
		AppHome:    appHome,
		Registry:   agent.NewRegistry(adapter),
		AgentHomes: map[string]string{"gemini": home},
	}
	prepRes, err := runner.PrepareOfficialLoginWithOptions(adapter, true)
	if err != nil || !prepRes.CleanedConflict || prepRes.Snapshot == nil {
		t.Fatalf("Relogin PrepareOfficialLoginWithOptions = (%+v, %v)", prepRes, err)
	}
	if _, statErr := os.Stat(credsPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected oauth_creds.json removed on relogin")
	}
	if _, statErr := os.Stat(acctsPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected google_accounts.json removed on relogin")
	}
	if _, statErr := os.Stat(filepath.Join(w.BackupDir(), "oauth_creds.json.bak")); !os.IsNotExist(statErr) {
		t.Fatalf("ClearOAuthSession must not write orphan oauth_creds.json.bak into BackupDir")
	}

	// Simulate aborted login -> RollbackOfficialLogin must restore old OAuth files atomically.
	runner.RollbackOfficialLogin(adapter, prepRes.Snapshot)
	gotCreds, err := os.ReadFile(credsPath)
	if err != nil || string(gotCreds) != string(credsData) {
		t.Fatalf("expected oauth_creds.json restored after rollback, got %q err=%v", string(gotCreds), err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("post-rollback InspectAuth = (%+v, %v), want official_oauth", st, err)
	}
}

func TestGeminiModelRanking(t *testing.T) {
	ranked := gemini.RankGeminiModels([]string{
		"models/gemini-2.0-flash",
		"models/gemini-2.5-flash",
		"models/gemini-2.5-pro",
		"models/gemini-2.5-flash-lite",
	})
	if len(ranked) != 4 || ranked[0] != "gemini-2.5-pro" || ranked[1] != "gemini-2.5-flash" {
		t.Fatalf("unexpected RankGeminiModels order: %v", ranked)
	}
	if sel := gemini.SelectDefaultGeminiModel(ranked); sel != "gemini-2.5-pro" {
		t.Fatalf("SelectDefaultGeminiModel = %q, want gemini-2.5-pro", sel)
	}
}

func TestGeminiReadCurrentUnconfiguredReturnsUserError(t *testing.T) {
	w := gemini.NewGeminiWriter(t.TempDir())
	if live, err := w.ReadLiveProfile(); err != nil || live != nil {
		t.Fatalf("ReadLiveProfile on empty dir = (%+v, %v), want (nil, nil)", live, err)
	}
	var ue *ui.UserError
	if _, err := w.ReadCurrent(); !errors.As(err, &ue) {
		t.Fatalf("ReadCurrent on empty dir err = %v, want *ui.UserError", err)
	}
}
