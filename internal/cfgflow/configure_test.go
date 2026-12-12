package cfgflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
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

func TestActivateSavedAPIKeyRespectsPresetPrefsAndManaged(t *testing.T) {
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
	ws := `C:\Users\a.b\my.repo`

	// 1. Configure API Key with default presets, then uncheck features.memories.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent: "codex", BaseURL: "https://relay.example.com/v1", APIKey: "sk-switch-test", WorkspaceDir: ws,
	}); err != nil {
		t.Fatalf("ConfigureDirect: %v", err)
	}
	if _, err := r.ApplyPresets(adapter, ws, map[string]bool{"features.memories": false}, true); err != nil {
		t.Fatalf("ApplyPresets uncheck: %v", err)
	}

	// 2. Seed OAuth session, switch to Official Auth, then switch back via ActivateSavedAPIKeyWithWorkspace.
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateOfficialAuth(context.Background(), adapter); err != nil {
		t.Fatalf("ActivateOfficialAuth: %v", err)
	}
	if _, err := r.ActivateSavedAPIKeyWithWorkspace(context.Background(), adapter, ws); err != nil {
		t.Fatalf("ActivateSavedAPIKeyWithWorkspace: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(raw, "config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := config.GetMapPath(doc, []string{"features", "memories"}); exists {
		t.Fatalf("unchecked features.memories was resurrected by ActivateSavedAPIKey: %s", string(raw))
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"projects", `c:\users\a.b\my.repo`, "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("expected workspace trust preserved after ActivateSavedAPIKey, got (%v, %v): %s", v, ok, string(raw))
	}
	st, err := state.LoadReadOnly(appHome, "0.2.0-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ScopeManagedPresets(agent.AuthScope(adapter))) == 0 {
		t.Fatalf("expected ManagedPresets persisted after ActivateSavedAPIKeyWithWorkspace")
	}
}

func TestValidateAndRestoreBackupsClearsManagedPresets(t *testing.T) {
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
	if _, err := r.ApplyPresets(adapter, `C:\Users\a.b\proj`, nil, false); err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	st, err := state.LoadReadOnly(appHome, "0.2.0-test")
	if err != nil {
		t.Fatal(err)
	}
	scope := agent.AuthScope(adapter)
	if len(st.ScopeManagedPresets(scope)) == 0 {
		t.Fatalf("expected non-empty ManagedPresets before ValidateAndRestoreBackups")
	}
	if err := r.ValidateAndRestoreBackups([]agent.Adapter{adapter}, st, config.RestoreOptions{}, true); err != nil {
		t.Fatalf("ValidateAndRestoreBackups: %v", err)
	}
	if len(st.ScopeManagedPresets(scope)) != 0 {
		t.Fatalf("expected in-memory ManagedPresets cleared, got %v", st.ScopeManagedPresets(scope))
	}
	reloaded, err := state.LoadReadOnly(appHome, "0.2.0-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ScopeManagedPresets(scope)) != 0 {
		t.Fatalf("expected on-disk state.json ManagedPresets cleared, got %v", reloaded.ScopeManagedPresets(scope))
	}
}

func TestRollbackOfficialLoginRestoresManagedPresetsWhenNoConflict(t *testing.T) {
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
	scope := agent.AuthScope(adapter)

	prep, err := r.PrepareOfficialLoginWithWorkspace(adapter, `C:\Users\a.b\proj`)
	if err != nil {
		t.Fatalf("PrepareOfficialLoginWithWorkspace: %v", err)
	}
	if prep.CleanedConflict || !prep.PresetsApplied || prep.Snapshot == nil {
		t.Fatalf("expected PresetsApplied=true with Snapshot and no conflict, got %+v", prep)
	}
	stBefore, _ := state.LoadReadOnly(appHome, "0.2.0-test")
	if len(stBefore.ScopeManagedPresets(scope)) == 0 {
		t.Fatalf("expected ManagedPresets populated before rollback")
	}

	r.RollbackOfficialLogin(adapter, prep.Snapshot)
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml removed on rollback, err=%v", err)
	}
	stAfter, _ := state.LoadReadOnly(appHome, "0.2.0-test")
	if len(stAfter.ScopeManagedPresets(scope)) != 0 {
		t.Fatalf("expected ManagedPresets restored to empty on rollback, got %v", stAfter.ScopeManagedPresets(scope))
	}
}

func TestCatalogModelsPipelineAcrossGUI_CLI_AuthSwitchAndClear(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	t.Setenv("AGENT_ONBOARD_BASE_URL", "")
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
	catPath := filepath.Join(codexHome, "onboard-models.json")

	// 1. GUI ConfigureDirect with CatalogModels writes onboard-models.json & persists to profile vault.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:         "codex",
		BaseURL:       "https://relay-a.example.com/v1",
		APIKey:        "sk-relay-a-key",
		Model:         "deepseek-chat",
		CatalogModels: []string{"deepseek-chat", "qwen3-coder"},
	}); err != nil {
		t.Fatalf("ConfigureDirect with catalog: %v", err)
	}
	if _, err := os.Stat(catPath); err != nil {
		t.Fatalf("expected onboard-models.json created: %v", err)
	}
	prof, err := profile.Load(appHome, "codex")
	if err != nil || prof == nil || len(prof.CatalogModels) != 2 {
		t.Fatalf("expected 2 catalog models in vault, got prof=%+v err=%v", prof, err)
	}

	// 2. CLI RunConfigure on same BaseURL (without explicit catalog) must preserve CatalogModels & onboard-models.json.
	if err := r.RunConfigure(context.Background(), adapter, ConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://relay-a.example.com/v1",
		Model:   "qwen3-coder",
		Yes:     true,
	}); err != nil {
		t.Fatalf("RunConfigure same BaseURL: %v", err)
	}
	if _, err := os.Stat(catPath); err != nil {
		t.Fatalf("CLI RunConfigure must preserve onboard-models.json: %v", err)
	}
	prof2, _ := profile.Load(appHome, "codex")
	if prof2 == nil || len(prof2.CatalogModels) != 2 {
		t.Fatalf("CLI RunConfigure wiped CatalogModels in vault: %+v", prof2)
	}

	// 3. ActivateOfficialAuth removes onboard-models.json while keeping vault CatalogModels;
	// ActivateSavedAPIKeyWithWorkspace restores onboard-models.json offline.
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateOfficialAuth(context.Background(), adapter); err != nil {
		t.Fatalf("ActivateOfficialAuth: %v", err)
	}
	if _, err := os.Stat(catPath); !os.IsNotExist(err) {
		t.Fatalf("ActivateOfficialAuth must remove onboard-models.json")
	}
	prof3, _ := profile.Load(appHome, "codex")
	if prof3 == nil || len(prof3.CatalogModels) != 2 {
		t.Fatalf("ActivateOfficialAuth wiped CatalogModels from vault: %+v", prof3)
	}
	if _, err := r.ActivateSavedAPIKeyWithWorkspace(context.Background(), adapter, ""); err != nil {
		t.Fatalf("ActivateSavedAPIKeyWithWorkspace: %v", err)
	}
	if _, err := os.Stat(catPath); err != nil {
		t.Fatalf("ActivateSavedAPIKeyWithWorkspace must restore onboard-models.json: %v", err)
	}

	// 4. Explicit non-nil empty CatalogModels ([]string{}) removes onboard-models.json and clears vault CatalogModels.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:         "codex",
		BaseURL:       "https://relay-a.example.com/v1",
		APIKey:        "sk-relay-a-key",
		Model:         "qwen3-coder",
		CatalogModels: []string{},
	}); err != nil {
		t.Fatalf("ConfigureDirect explicit empty catalog: %v", err)
	}
	if _, err := os.Stat(catPath); !os.IsNotExist(err) {
		t.Fatalf("expected onboard-models.json removed on ClearCatalog")
	}
	prof4, _ := profile.Load(appHome, "codex")
	if prof4 == nil || len(prof4.CatalogModels) != 0 {
		t.Fatalf("expected empty CatalogModels in vault after ClearCatalog, got %+v", prof4)
	}

	// 5. Re-seed catalog, then switch BaseURL without CatalogModels -> clears stale catalog.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:         "codex",
		BaseURL:       "https://relay-a.example.com/v1",
		APIKey:        "sk-relay-a-key",
		Model:         "deepseek-chat",
		CatalogModels: []string{"deepseek-chat"},
	}); err != nil {
		t.Fatalf("re-seed catalog: %v", err)
	}
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:   "codex",
		BaseURL: "https://relay-b.example.com/v1",
		APIKey:  "sk-relay-b-key",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatalf("ConfigureDirect new BaseURL: %v", err)
	}
	if _, err := os.Stat(catPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale onboard-models.json removed on BaseURL change")
	}
	prof5, _ := profile.Load(appHome, "codex")
	if prof5 == nil || len(prof5.CatalogModels) != 0 {
		t.Fatalf("expected stale CatalogModels cleared on BaseURL change, got %+v", prof5)
	}
}

func TestClaudeModelSlotsAuthSwitchAndCLIBaseURLReset(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	t.Setenv("AGENT_ONBOARD_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")

	appHome := t.TempDir()
	claudeHome := filepath.Join(t.TempDir(), "claude")
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"claude": claudeHome},
		TargetOS:   "windows",
	}
	adapter := claude.NewCLI()
	settingsPath := filepath.Join(claudeHome, "settings.json")

	// 1. Non-Claude primary model with blank Opus/Sonnet and explicit Haiku -> vault stores zero dirty empty/fallback slots.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:      "claude-cli",
		BaseURL:    "https://relay-a.example.com",
		APIKey:     "sk-ant-relay-a",
		Model:      "gpt-6-luna",
		HaikuModel: "glm-4-flash",
	}); err != nil {
		t.Fatalf("ConfigureDirect non-Claude: %v", err)
	}
	rawProf, err := os.ReadFile(filepath.Join(appHome, "profiles", "claude-cli.json"))
	if err != nil {
		t.Fatalf("read claude-cli profile: %v", err)
	}
	if strings.Contains(string(rawProf), `"opus_model"`) || strings.Contains(string(rawProf), `"sonnet_model"`) {
		t.Fatalf("vault must omit empty/fallback opus/sonnet slots: %s", string(rawProf))
	}

	// 2. Round-trip ActivateOfficialAuth -> ActivateSavedAPIKeyWithWorkspace preserves explicit Haiku and re-applies fallback Opus/Sonnet.
	if err := os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"oat-tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ActivateOfficialAuth(context.Background(), adapter); err != nil {
		t.Fatalf("ActivateOfficialAuth: %v", err)
	}
	profAfterOAuth, err := profile.Load(appHome, "claude-cli")
	if err != nil || profAfterOAuth == nil || profAfterOAuth.OpusModel != "" || profAfterOAuth.SonnetModel != "" || profAfterOAuth.HaikuModel != "glm-4-flash" {
		t.Fatalf("vault snapshot after ActivateOfficialAuth mismatch: prof=%+v err=%v", profAfterOAuth, err)
	}
	if _, err := r.ActivateSavedAPIKeyWithWorkspace(context.Background(), adapter, ""); err != nil {
		t.Fatalf("ActivateSavedAPIKeyWithWorkspace: %v", err)
	}
	rawRestored, _ := os.ReadFile(settingsPath)
	objRestored, _ := config.ParseJSONObject(rawRestored, "settings.json")
	envRestored, _ := objRestored["env"].(map[string]any)
	if objRestored["model"] != "gpt-6-luna" || envRestored["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "gpt-6-luna" ||
		envRestored["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "gpt-6-luna" || envRestored["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4-flash" {
		t.Fatalf("ActivateSavedAPIKeyWithWorkspace did not restore 4-slot mapping: %+v", objRestored)
	}

	// 3. CLI RunConfigure on same BaseURL changing --model -> preserves explicit Haiku and re-follows Opus/Sonnet to glm-5.
	if err := r.RunConfigure(context.Background(), adapter, ConfigureOptions{
		Agent: "claude-cli",
		Model: "glm-5",
		Yes:   true,
	}); err != nil {
		t.Fatalf("RunConfigure same BaseURL new model: %v", err)
	}
	rawSameBase, _ := os.ReadFile(settingsPath)
	objSameBase, _ := config.ParseJSONObject(rawSameBase, "settings.json")
	envSameBase, _ := objSameBase["env"].(map[string]any)
	if objSameBase["model"] != "glm-5" || envSameBase["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "glm-5" ||
		envSameBase["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "glm-5" || envSameBase["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4-flash" {
		t.Fatalf("RunConfigure same BaseURL mismatch: %+v", objSameBase)
	}

	// 4. CLI RunConfigure changing BaseURL -> clears stale Haiku slot so it cannot leak across relays.
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-ant-relay-b")
	if err := r.RunConfigure(context.Background(), adapter, ConfigureOptions{
		Agent:   "claude-cli",
		BaseURL: "https://relay-b.example.com",
		Model:   "claude-sonnet-4-5",
		Yes:     true,
	}); err != nil {
		t.Fatalf("RunConfigure new BaseURL: %v", err)
	}
	rawNewBase, _ := os.ReadFile(settingsPath)
	objNewBase, _ := config.ParseJSONObject(rawNewBase, "settings.json")
	envNewBase, _ := objNewBase["env"].(map[string]any)
	for _, k := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		if _, exists := envNewBase[k]; exists {
			t.Fatalf("RunConfigure new BaseURL must clear stale %s, got %+v", k, envNewBase)
		}
	}
	profNewBase, _ := profile.Load(appHome, "claude-cli")
	if profNewBase == nil || profNewBase.HaikuModel != "" {
		t.Fatalf("expected vault HaikuModel cleared on BaseURL change, got %+v", profNewBase)
	}
}
