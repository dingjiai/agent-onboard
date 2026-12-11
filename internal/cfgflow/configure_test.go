package cfgflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestConfigureDirectOfflineVerbatimAndProfileVault(t *testing.T) {
	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"codex": codexHome},
		TargetOS:   "windows",
	}
	adapter := codex.New()

	// Intentionally pass URL without /v1 and plaintext http:// -> cfgflow must write verbatim offline.
	res, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:   "codex",
		BaseURL: "http://relay.example.com/custom",
		APIKey:  "sk-offline-verbatim-key-1234",
		Model:   "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if res.BaseURL != "http://relay.example.com/custom" {
		t.Fatalf("BaseURL rewritten: got %q, want verbatim", res.BaseURL)
	}
	if !r.IsConfigured(adapter) {
		t.Fatal("expected IsConfigured=true after ConfigureDirect")
	}
	if _, ok := r.HasBackupOnDisk(adapter, nil); !ok {
		t.Fatal("expected backup manifest on disk after ConfigureDirect")
	}
	if _, err := os.Stat(filepath.Join(appHome, "profiles", "codex.json")); err != nil {
		t.Fatalf("expected 0600 profile vault written: %v", err)
	}
}

func TestActivateOfficialAuthSnapshotsAuthJSONAndRollbackRestoresAuthJSON(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(codexHome, "auth.json")
	cfgPath := filepath.Join(codexHome, "config.toml")
	origAuth := `{"auth_mode":"chatgpt","OPENAI_API_KEY":"sk-relay-in-auth-json","tokens":{"access_token":"oauth-acc","refresh_token":"oauth-ref"}}`
	origCfg := "preferred_auth_method = \"apikey\"\nmodel_provider = \"dingji\"\n[model_providers.dingji]\nbase_url = \"https://relay.example.com/v1\"\n"
	if err := os.WriteFile(authPath, []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"codex-cli": codexHome},
		TargetOS:   "windows",
	}
	adapter := codex.New()

	// 1. PrepareOfficialLogin + RollbackOfficialLogin must restore BOTH config.toml and auth.json byte-for-byte.
	prep, err := r.PrepareOfficialLogin(adapter)
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if !prep.SavedToVault || !prep.CleanedConflict || prep.Snapshot == nil {
		t.Fatalf("expected SavedToVault + CleanedConflict + Snapshot, got %+v", prep)
	}
	prof, err := profile.Load(appHome, "codex")
	if err != nil || prof == nil || prof.APIKey != "sk-relay-in-auth-json" || prof.BaseURL != "https://relay.example.com/v1" {
		t.Fatalf("vault snapshot mismatch: prof=%+v err=%v", prof, err)
	}
	r.RollbackOfficialLogin(adapter, prep.Snapshot)
	gotAuth, _ := os.ReadFile(authPath)
	gotCfg, _ := os.ReadFile(cfgPath)
	if string(gotAuth) != origAuth {
		t.Fatalf("RollbackOfficialLogin did not restore auth.json:\ngot:  %s\nwant: %s", string(gotAuth), origAuth)
	}
	if string(gotCfg) != origCfg {
		t.Fatalf("RollbackOfficialLogin did not restore config.toml:\ngot:  %s\nwant: %s", string(gotCfg), origCfg)
	}

	// 2. ActivateOfficialAuth snapshots key to vault, cleans auth.json + config.toml, leaves auth.json out of manifest.json, and reaches CredOfficialOAuth.
	swRes, err := r.ActivateOfficialAuth(context.Background(), adapter)
	if err != nil {
		t.Fatalf("ActivateOfficialAuth failed: %v", err)
	}
	if !swRes.SavedToVault || !swRes.CleanedConflict || swRes.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("unexpected ActivateOfficialAuth result: %+v", swRes)
	}
	idx, err := config.ReadBackupIndex(filepath.Join(codexHome, config.BackupDirName))
	if err != nil {
		t.Fatalf("ReadBackupIndex failed: %v", err)
	}
	if _, indexed := idx.Files["auth.json"]; indexed {
		t.Fatalf("auth.json must NOT be indexed in manifest.json: %+v", idx.Files)
	}
}
