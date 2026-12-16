package cfgflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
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
	if !r.HasAPIKey(adapter) {
		t.Fatal("expected HasAPIKey=true after ConfigureDirect")
	}
	if _, err := os.Stat(filepath.Join(codexHome, config.BackupDirName, config.ManifestFile)); err != nil {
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
	if err := r.RollbackOfficialLogin(adapter, prep.Snapshot); err != nil {
		t.Fatal(err)
	}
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

	// 1. Configure API Key with default presets, then uncheck project_doc_fallback_filenames.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent: "codex", BaseURL: "https://relay.example.com/v1", APIKey: "sk-switch-test", WorkspaceDir: ws,
	}); err != nil {
		t.Fatalf("ConfigureDirect: %v", err)
	}
	if _, err := r.ApplyPresets(adapter, ws, map[string]bool{"project_doc_fallback_filenames": false}, true); err != nil {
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
	if _, exists, _ := config.GetMapPath(doc, []string{"project_doc_fallback_filenames"}); exists {
		t.Fatalf("unchecked project_doc_fallback_filenames was resurrected by ActivateSavedAPIKey: %s", string(raw))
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

func TestExplicitRestoreClearsManagedPresets(t *testing.T) {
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
		t.Fatal("expected non-empty ManagedPresets before restore")
	}
	if err := r.RunConfigure(context.Background(), adapter, ConfigureOptions{Restore: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	st, err = state.LoadReadOnly(appHome, r.Version)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ScopeManagedPresets(scope)) != 0 {
		t.Fatalf("expected stored ManagedPresets cleared, got %v", st.ScopeManagedPresets(scope))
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

	if err := r.RollbackOfficialLogin(adapter, prep.Snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml removed on rollback, err=%v", err)
	}
	stAfter, _ := state.LoadReadOnly(appHome, "0.2.0-test")
	if len(stAfter.ScopeManagedPresets(scope)) != 0 {
		t.Fatalf("expected ManagedPresets restored to empty on rollback, got %v", stAfter.ScopeManagedPresets(scope))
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
	if err != nil || profAfterOAuth == nil || profAfterOAuth.OpusModel != "gpt-6-luna" || profAfterOAuth.SonnetModel != "gpt-6-luna" || profAfterOAuth.HaikuModel != "glm-4-flash" {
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

	// 3. CLI RunConfigure on same BaseURL changing --model -> preserves persisted slot mappings verbatim.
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
	if objSameBase["model"] != "glm-5" || envSameBase["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "gpt-6-luna" ||
		envSameBase["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "gpt-6-luna" || envSameBase["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4-flash" {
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

func TestResolveEffectiveAuthModeRequiresSameOrigin(t *testing.T) {
	meta := claude.New().Meta()
	savedOfficial := &config.CurrentConfig{BaseURL: "https://api.anthropic.com", AuthMode: config.AuthModeXAPIKey}
	if got := resolveEffectiveAuthMode(meta, "", "https://api.anthropic.com/v1", savedOfficial); got != config.AuthModeXAPIKey {
		t.Fatalf("same origin should preserve saved AuthMode, got %q", got)
	}
	if got := resolveEffectiveAuthMode(meta, "", "https://relay.example.com/v1", savedOfficial); got != config.AuthModeBearer {
		t.Fatalf("cross-origin switch to relay must not stick x_api_key, got %q", got)
	}
	savedRelay := &config.CurrentConfig{BaseURL: "https://relay.example.com/v1", AuthMode: config.AuthModeBearer}
	if got := resolveEffectiveAuthMode(meta, "", "https://api.anthropic.com", savedRelay); got != config.AuthModeXAPIKey {
		t.Fatalf("cross-origin switch to official must default to x_api_key, got %q", got)
	}
}

func TestRollbackOfficialLoginRetainsRecoveryFilesOnFailure(t *testing.T) {
	for _, fault := range []string{"lock", "target", "manifest", "state"} {
		t.Run(fault, func(t *testing.T) {
			runner := &Runner{AppHome: t.TempDir()}
			backup := t.TempDir()
			snapshot := &PreLoginSnapshot{
				backupDir:       backup,
				hadBackupDir:    fault == "manifest",
				manifestPath:    filepath.Join(backup, config.ManifestFile),
				manifestExisted: fault == "manifest",
				manifestData:    []byte(`{}`),
				scope:           "codex",
			}
			recovery := filepath.Join(backup, "config.toml.bak")
			if err := os.WriteFile(recovery, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			lockErr := errors.New("lock unavailable")
			switch fault {
			case "lock":
				runner.WithLock = func(func() error) error { return lockErr }
			case "target":
				snapshot.targets = []fileSnap{{path: t.TempDir(), existed: true, data: []byte("private-value")}}
			case "manifest":
				if err := os.Mkdir(snapshot.manifestPath, 0o700); err != nil {
					t.Fatal(err)
				}
			case "state":
				if err := os.Mkdir(filepath.Join(runner.AppHome, "state.json"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := runner.RollbackOfficialLogin(codex.New(), snapshot)
			if err == nil || strings.Contains(err.Error(), "private-value") || (fault == "lock" && !errors.Is(err, lockErr)) {
				t.Fatalf("unexpected rollback result: %v", err)
			}
			if data, err := os.ReadFile(recovery); err != nil || string(data) != "original" {
				t.Fatalf("recovery material lost: %v", err)
			}
		})
	}
}

func TestPrepareAndRollbackOfficialLoginCleansNewClaudeJSON(t *testing.T) {
	appHome := t.TempDir()
	claudeHome := filepath.Join(t.TempDir(), "claude-custom")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"claude-cli": claudeHome},
		TargetOS:   "windows",
	}
	adapter := claude.New()
	claudeJSON := filepath.Join(claudeHome, ".claude.json")
	if _, err := os.Stat(claudeJSON); !os.IsNotExist(err) {
		t.Fatalf("precondition failed: %s already exists", claudeJSON)
	}
	prepRes, err := r.PrepareOfficialLoginWithWorkspace(adapter, "")
	if err != nil {
		t.Fatalf("PrepareOfficialLoginWithWorkspace: %v", err)
	}
	if _, err := os.Stat(claudeJSON); err != nil {
		t.Fatalf("expected ApplyPresets to create %s: %v", claudeJSON, err)
	}
	if err := r.RollbackOfficialLogin(adapter, prepRes.Snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claudeJSON); !os.IsNotExist(err) {
		t.Fatalf("expected newly created orphan %s removed on rollback, err=%v", claudeJSON, err)
	}
	prepRes, err = r.PrepareOfficialLoginWithWorkspace(adapter, "")
	if err != nil {
		t.Fatal(err)
	}
	changed := `{"projects":{"new":{}}}`
	if err := os.WriteFile(claudeJSON, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.RollbackOfficialLogin(adapter, prepRes.Snapshot); err == nil {
		t.Fatal("expected rollback to stop when the runtime state changed")
	}
	if data, err := os.ReadFile(claudeJSON); err != nil || string(data) != changed {
		t.Fatalf("lost runtime changes: %v", err)
	}
}

func TestReadSavedAPIKeyLiveAndVaultFallback(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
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

	if k, ok := r.ReadSavedAPIKey(nil); ok || k != "" {
		t.Fatalf("nil adapter should return empty, got (%q, %v)", k, ok)
	}
	if k, ok := r.ReadSavedAPIKey(adapter); ok || k != "" {
		t.Fatalf("empty state should return false, got (%q, %v)", k, ok)
	}

	// Vault-only fallback
	if err := profile.Save(appHome, profile.SavedProfile{
		AgentID: agent.AuthScope(adapter),
		BaseURL: "https://vault.example.com/v1",
		APIKey:  "sk-vault-only-key",
	}); err != nil {
		t.Fatalf("profile.Save: %v", err)
	}
	if k, ok := r.ReadSavedAPIKey(adapter); !ok || k != "sk-vault-only-key" {
		t.Fatalf("expected vault fallback key, got (%q, %v)", k, ok)
	}

	// Live config takes precedence over vault
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:   "codex",
		BaseURL: "https://live.example.com/v1",
		APIKey:  "sk-live-key-override",
	}); err != nil {
		t.Fatalf("ConfigureDirect: %v", err)
	}
	if k, ok := r.ReadSavedAPIKey(adapter); !ok || k != "sk-live-key-override" {
		t.Fatalf("expected live key, got (%q, %v)", k, ok)
	}
}

func TestConfigureDirectVerbatimCustomPathsAndClaudeNoGitBash(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	urls := []string{
		"https://relay.example.com/custom",
		"https://relay.example.com/custom/v1",
	}
	for _, rawURL := range urls {
		t.Run(rawURL, func(t *testing.T) {
			appHome := t.TempDir()
			codexHome := filepath.Join(t.TempDir(), "codex")
			claudeHome := filepath.Join(t.TempDir(), "claude")
			agyHome := filepath.Join(t.TempDir(), "antigravity")
			r := &Runner{
				Version: "0.2.0-test",
				UI:      ui.NewPrinter(nil, nil, nil),
				AppHome: appHome,
				AgentHomes: map[string]string{
					"codex-cli":       codexHome,
					"claude-cli":      claudeHome,
					"antigravity-cli": agyHome,
				},
				TargetOS: "windows",
			}

			for _, tc := range []struct {
				adapter agent.Adapter
				id      string
				model   string
			}{
				{codex.NewCLI(), "codex-cli", "gpt-5.4"},
				{claude.NewCLI(), "claude-cli", "claude-sonnet-4-5"},
				{antigravity.NewCLI(), "antigravity-cli", "gemini-2.5-pro"},
			} {
				res, err := r.ConfigureDirect(context.Background(), tc.adapter, DirectConfigureInput{
					Agent:   tc.id,
					BaseURL: rawURL,
					APIKey:  "sk-verbatim-5a-test-key",
					Model:   tc.model,
				})
				if err != nil {
					t.Fatalf("%s ConfigureDirect(%q): %v", tc.id, rawURL, err)
				}
				if res.BaseURL != rawURL {
					t.Fatalf("%s BaseURL rewritten: got %q, want %q", tc.id, res.BaseURL, rawURL)
				}
				w, err := tc.adapter.Config(r.offlineDeps(tc.adapter))
				if err != nil {
					t.Fatalf("%s Config: %v", tc.id, err)
				}
				cur, err := w.ReadCurrent()
				if err != nil || cur == nil || cur.BaseURL != rawURL {
					t.Fatalf("%s ReadCurrent BaseURL mismatch: cur=%+v err=%v", tc.id, cur, err)
				}
			}

			rawClaude, err := os.ReadFile(filepath.Join(claudeHome, "settings.json"))
			if err != nil {
				t.Fatalf("read claude settings.json: %v", err)
			}
			if strings.Contains(string(rawClaude), "CLAUDE_CODE_GIT_BASH_PATH") {
				t.Fatalf("ClaudeWriter.Write must never persist CLAUDE_CODE_GIT_BASH_PATH: %s", string(rawClaude))
			}
		})
	}
}

func TestSharedScopeRestorePreservesUserFieldsAndProtectsCorruptBackup(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")

	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(codexHome, "config.toml")
	origUserTOML := "approval_policy = \"on-request\"\n\n[mcp_servers.orig]\ncommand = \"npx\"\n"
	if err := os.WriteFile(cfgPath, []byte(origUserTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	cliAdapter := codex.NewCLI()
	appAdapter := codex.NewApp()
	r := &Runner{
		Version:  "0.2.0-test",
		UI:       ui.NewPrinter(nil, nil, nil),
		Registry: agent.NewRegistry(cliAdapter, appAdapter),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex-cli": codexHome,
			"codex-app": codexHome,
		},
		TargetOS: "windows",
	}

	// 1. Configure via codex-cli -> shared scope is immediately visible to codex-app.
	if _, err := r.ConfigureDirect(context.Background(), cliAdapter, DirectConfigureInput{
		Agent:   "codex-cli",
		BaseURL: "https://relay.example.com/custom",
		APIKey:  "sk-shared-scope-5b",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatalf("ConfigureDirect(codex-cli): %v", err)
	}
	if st, ok := r.InspectAuth(appAdapter); !ok || st.State != config.CredAPIKey || st.BaseURL != "https://relay.example.com/custom" {
		t.Fatalf("expected codex-app to share codex-cli config, got ok=%v st=%+v", ok, st)
	}

	// User adds a new custom TOML table after onboarding.
	curRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	withLaterUser := string(curRaw) + "\n[mcp_servers.later]\ncommand = \"uvx\"\n"
	if err := os.WriteFile(cfgPath, []byte(withLaterUser), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Corrupt backup manifest -> Restore must fail closed, keeping current config, .bak, and vault intact.
	manifestPath := filepath.Join(codexHome, config.BackupDirName, config.ManifestFile)
	origManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, []byte("{corrupt-manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.RunConfigure(context.Background(), appAdapter, ConfigureOptions{Restore: true, Yes: true}); err == nil {
		t.Fatal("expected Restore to fail on corrupt manifest.json")
	}
	if got, _ := os.ReadFile(cfgPath); string(got) != withLaterUser {
		t.Fatalf("corrupt backup restore mutated live config.toml:\n%s", string(got))
	}
	if prof, err := profile.Load(appHome, "codex"); err != nil || prof == nil {
		t.Fatalf("corrupt backup restore deleted vault profile: prof=%+v err=%v", prof, err)
	}

	// 3. Valid manifest restored via codex-app cleans managed keys + vault while preserving both original and later user fields.
	if err := os.WriteFile(manifestPath, origManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.RunConfigure(context.Background(), appAdapter, ConfigureOptions{Restore: true, Yes: true}); err != nil {
		t.Fatalf("RunConfigure(codex-app, Restore): %v", err)
	}
	restoredRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(restoredRaw, "config.toml")
	if err != nil {
		t.Fatalf("parse restored config.toml: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"mcp_servers", "orig", "command"}); !ok || v != "npx" {
		t.Fatalf("original user mcp_servers.orig lost after restore: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"mcp_servers", "later", "command"}); !ok || v != "uvx" {
		t.Fatalf("post-write user mcp_servers.later lost after restore: %+v", doc)
	}
	if _, exists := doc["model_provider"]; exists {
		t.Fatalf("managed model_provider not removed on restore: %+v", doc)
	}
	if prof, err := profile.Load(appHome, "codex"); err != nil || prof != nil {
		t.Fatalf("expected shared vault deleted on restore, got prof=%+v err=%v", prof, err)
	}

	// 4. If profile.Delete fails after config restore, RunConfigure must report the error honestly
	// while still clearing managed state metadata.
	if _, err := r.ConfigureDirect(context.Background(), cliAdapter, DirectConfigureInput{
		Agent:   "codex-cli",
		BaseURL: "https://relay.example.com/custom",
		APIKey:  "sk-vault-delete-fail-5b",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatalf("re-configure for vault failure test: %v", err)
	}
	prevDel := deleteProfileFn
	vaultDelErr := errors.New("vault permission denied")
	deleteProfileFn = func(string, string) error { return vaultDelErr }
	t.Cleanup(func() { deleteProfileFn = prevDel })
	err = r.RunConfigure(context.Background(), cliAdapter, ConfigureOptions{Restore: true, Yes: true})
	if !errors.Is(err, vaultDelErr) {
		t.Fatalf("expected vault deletion failure surfaced honestly, got %v", err)
	}
	if stAfter, sErr := state.LoadReadOnly(appHome, r.Version); sErr != nil || len(stAfter.ScopeManagedPresets("codex")) != 0 {
		t.Fatalf("expected managed presets still cleared in state.json after config restore, err=%v presets=%v", sErr, stAfter.ScopeManagedPresets("codex"))
	}
}

type permDeniedWriter struct{ config.Writer }

func (w permDeniedWriter) Write(config.WriteOptions) (*config.WriteResult, error) {
	return nil, &os.PathError{Op: "open", Path: filepath.Join(w.BackupDir(), ".agent-onboard-123456"), Err: os.ErrPermission}
}

func TestConfigureDirectPermissionErrorWrappedAsUserError(t *testing.T) {
	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex-readonly")
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"codex-cli": codexHome},
		TargetOS:   "windows",
		ConfigWriterFn: func(home string) config.Writer {
			return permDeniedWriter{Writer: codex.NewCodexWriter(home)}
		},
	}

	_, err := r.ConfigureDirect(context.Background(), codex.NewCLI(), DirectConfigureInput{
		Agent:   "codex-cli",
		BaseURL: "https://relay.example.com/v1",
		APIKey:  "sk-perm-test-1234",
		Model:   "gpt-5.4",
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError on permission denied, got %T: %v", err, err)
	}
	if !strings.Contains(ue.Cause, codexHome) {
		t.Fatalf("expected Cause to mention config dir %q, got %q", codexHome, ue.Cause)
	}
	if strings.Contains(ue.Cause, ".agent-onboard-") {
		t.Fatalf("Cause must not leak internal temp filename: %q", ue.Cause)
	}
	if len(ue.Fix) == 0 {
		t.Fatalf("expected actionable Fix steps for permission error, got none")
	}
}

func TestApplyPresetsWithValuesMergesSharedScopePrefsWithoutClobber(t *testing.T) {
	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	cliAdapter := codex.NewCLI()
	appAdapter := codex.NewApp()
	r := &Runner{
		Version:  "0.2.0-test",
		UI:       ui.NewPrinter(nil, nil, nil),
		Registry: agent.NewRegistry(cliAdapter, appAdapter),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex-cli": codexHome,
			"codex-app": codexHome,
		},
		TargetOS: "windows",
	}

	// 1. Disable a CLI-only preset via codex-cli.
	if _, err := r.ApplyPresetsWithValues(cliAdapter, `C:\work\demo`, map[string]bool{
		"projects.trust": false,
	}, nil, true); err != nil {
		t.Fatalf("CLI ApplyPresetsWithValues: %v", err)
	}

	// 2. Save codex-app presets with custom values: must NOT wipe CLI's projects.trust=false.
	if _, err := r.ApplyPresetsWithValues(appAdapter, "", map[string]bool{
		codex.WindowsSandboxDefaultKey:   true,
		"project_doc_fallback_filenames": true,
	}, map[string]string{
		codex.WindowsSandboxDefaultKey:   "elevated",
		"project_doc_fallback_filenames": "CLAUDE.md, CURSOR.md",
	}, true); err != nil {
		t.Fatalf("App ApplyPresetsWithValues: %v", err)
	}

	st, err := state.LoadReadOnly(appHome, r.Version)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	prefs := st.ScopePresetPrefs("codex")
	if v, ok := prefs["projects.trust"]; !ok || v {
		t.Fatalf("expected codex-cli pref projects.trust=false preserved after codex-app save, got %+v", prefs)
	}

	// 3. Clearing a text preset via empty string retracts the key and records pref=false.
	if _, err := r.ApplyPresetsWithValues(appAdapter, "", map[string]bool{
		"project_doc_fallback_filenames": false,
	}, map[string]string{
		"project_doc_fallback_filenames": "",
	}, true); err != nil {
		t.Fatalf("App clear ApplyPresetsWithValues: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if strings.Contains(string(raw), "project_doc_fallback_filenames") {
		t.Fatalf("expected project_doc_fallback_filenames retracted on empty value:\n%s", string(raw))
	}
}
