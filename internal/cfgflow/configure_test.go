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
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatal("expected config.toml on disk after ConfigureDirect")
	}
	if _, err := os.Stat(filepath.Join(appHome, "profiles", "codex.json")); err != nil {
		t.Fatalf("expected 0600 profile vault written: %v", err)
	}
	prof, err := profile.Load(appHome, "codex")
	if err != nil || prof == nil {
		t.Fatalf("expected profile vault readable after offline save, got prof=%+v err=%v", prof, err)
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

	// 2. ActivateOfficialAuth snapshots key to vault, cleans auth.json + config.toml, and reaches CredOfficialOAuth.
	swRes, err := r.ActivateOfficialAuth(context.Background(), adapter)
	if err != nil {
		t.Fatalf("ActivateOfficialAuth failed: %v", err)
	}
	if !swRes.SavedToVault || !swRes.CleanedConflict || swRes.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("unexpected ActivateOfficialAuth result: %+v", swRes)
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

func TestRollbackOfficialLoginSurfacesFailuresWithoutSecretLeak(t *testing.T) {
	for _, fault := range []string{"lock", "target", "state"} {
		t.Run(fault, func(t *testing.T) {
			runner := &Runner{AppHome: t.TempDir()}
			snapshot := &PreLoginSnapshot{scope: "codex"}
			lockErr := errors.New("lock unavailable")
			switch fault {
			case "lock":
				runner.WithLock = func(func() error) error { return lockErr }
			case "target":
				snapshot.targets = []fileSnap{{path: t.TempDir(), existed: true, data: []byte("private-value")}}
			case "state":
				if err := os.Mkdir(filepath.Join(runner.AppHome, "state.json"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := runner.RollbackOfficialLogin(codex.New(), snapshot)
			if err == nil || strings.Contains(err.Error(), "private-value") || (fault == "lock" && !errors.Is(err, lockErr)) {
				t.Fatalf("unexpected rollback result: %v", err)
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

func TestSharedScopeConfigVisibleAcrossTargetsAndPreservesUserFields(t *testing.T) {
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

	// Configure via codex-cli -> shared scope is immediately visible to codex-app and preserves user tables.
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
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(raw, "config.toml")
	if err != nil {
		t.Fatalf("parse config.toml: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"mcp_servers", "orig", "command"}); !ok || v != "npx" {
		t.Fatalf("original user mcp_servers.orig lost after write: %+v", doc)
	}
}

type permDeniedWriter struct{ config.Writer }

func (w permDeniedWriter) Write(config.WriteOptions) (*config.WriteResult, error) {
	return nil, &os.PathError{Op: "open", Path: filepath.Join(filepath.Dir(w.TargetPaths()[0]), ".agent-onboard-123456"), Err: os.ErrPermission}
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

func TestConfigureDirectAntigravityEmptyBaseURLPreservesWriterDefault(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")
	appHome := t.TempDir()
	agyHome := filepath.Join(t.TempDir(), "antigravity-cli")
	adapter := antigravity.NewCLI()
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		Registry:   agent.NewRegistry(adapter),
		AppHome:    appHome,
		AgentHomes: map[string]string{antigravity.TargetID: agyHome},
		TargetOS:   "windows",
	}

	res, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:   antigravity.TargetID,
		BaseURL: "",
		APIKey:  "AIzaSy-empty-base-url-test",
		Model:   "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if res.BaseURL != antigravity.DefaultBaseURL {
		t.Fatalf("WriteResult.BaseURL = %q, want %q", res.BaseURL, antigravity.DefaultBaseURL)
	}
	prof, err := profile.Load(appHome, antigravity.AuthScope)
	if err != nil || prof == nil {
		t.Fatalf("profile.Load failed: prof=%+v err=%v", prof, err)
	}
	if prof.BaseURL != antigravity.DefaultBaseURL {
		t.Fatalf("saved profile BaseURL = %q, want %q", prof.BaseURL, antigravity.DefaultBaseURL)
	}
	if prof.AuthMode != config.AuthModeXAPIKey {
		t.Fatalf("default Antigravity AuthMode = %q, want %q", prof.AuthMode, config.AuthModeXAPIKey)
	}
}

func TestAntigravityAuthModeAndPrepareWarningsWithoutWrittenPaths(t *testing.T) {
	t.Cleanup(antigravity.SetTestHooks(func(string) bool { return true }, func(string) (string, bool) { return "", false }))
	adminFile := filepath.Join(t.TempDir(), "admin_settings.json")
	if err := os.WriteFile(adminFile, []byte(`{"gateway":{"enabled":true,"url":"https://corp.example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(antigravity.SetAdminSettingsPathForTest(func() string { return adminFile }))

	appHome := t.TempDir()
	agyHome := filepath.Join(t.TempDir(), "antigravity-cli")
	adapter := antigravity.NewCLI()
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		Registry:   agent.NewRegistry(adapter),
		AppHome:    appHome,
		AgentHomes: map[string]string{antigravity.TargetID: agyHome},
		TargetOS:   "windows",
	}

	// 1. Explicit bearer auth mode persists in config.json and vault, and is preserved on same-origin update.
	if _, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:    antigravity.TargetID,
		BaseURL:  "https://relay.example.com",
		APIKey:   "sk-relay-bearer-123456",
		Model:    "gemini-2.5-pro",
		AuthMode: string(config.AuthModeBearer),
	}); err != nil {
		t.Fatalf("ConfigureDirect(bearer): %v", err)
	}
	if st, ok := r.InspectAuth(adapter); !ok || st.State != config.CredAPIKey || st.AuthMode != config.AuthModeBearer {
		t.Fatalf("InspectAuth = (%+v, %v), want bearer api_key", st, ok)
	}

	// 2. Switching to Official OAuth clears config.json, and a second ActivateOfficialAuth
	// (where WrittenPaths is empty) MUST still propagate PrepareOfficialLogin warnings.
	if _, err := r.ActivateOfficialAuth(context.Background(), adapter); err != nil {
		t.Fatalf("first ActivateOfficialAuth: %v", err)
	}
	sw2, err := r.ActivateOfficialAuth(context.Background(), adapter)
	if err != nil {
		t.Fatalf("second ActivateOfficialAuth: %v", err)
	}
	if sw2.CleanedConflict || len(sw2.Warnings) == 0 || !strings.Contains(sw2.Warnings[0], "admin_settings.json") {
		t.Fatalf("expected warnings propagated even when WrittenPaths is empty, got %+v", sw2)
	}
	prep2, err := r.PrepareOfficialLogin(adapter)
	if err != nil {
		t.Fatalf("PrepareOfficialLogin: %v", err)
	}
	if prep2.CleanedConflict || len(prep2.Warnings) == 0 || !strings.Contains(prep2.Warnings[0], "admin_settings.json") {
		t.Fatalf("expected PrepareOfficialLogin warnings propagated when WrittenPaths is empty, got %+v", prep2)
	}
}

func TestSnapshotSkipsPureEnvAndStateSaveFailureRestoresConfigs(t *testing.T) {
	// 1. Pure OS env key must NOT be auto-snapshotted into profiles/<scope>.json.
	t.Setenv("OPENAI_API_KEY", "sk-pure-env-do-not-persist")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	appHomeEnv := t.TempDir()
	codexEnvHome := filepath.Join(t.TempDir(), "codex")
	rEnv := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHomeEnv,
		AgentHomes: map[string]string{"codex": codexEnvHome},
		TargetOS:   "windows",
	}
	prepEnv, err := rEnv.PrepareOfficialLogin(codex.New())
	if err != nil {
		t.Fatalf("PrepareOfficialLogin(env): %v", err)
	}
	if prepEnv.SavedToVault {
		t.Fatalf("pure OS env key must not be snapshotted to vault, got %+v", prepEnv)
	}
	if prof, pErr := profile.Load(appHomeEnv, "codex"); pErr != nil || prof != nil {
		t.Fatalf("expected no vault profile created from pure OS env, got prof=%+v err=%v", prof, pErr)
	}

	// 2. PrepareOfficialLoginWithWorkspace restores live config if state.Save fails.
	t.Setenv("OPENAI_API_KEY", "")
	appHomePrep := t.TempDir()
	claudePrepHome := filepath.Join(t.TempDir(), "claude-prep")
	t.Setenv("CLAUDE_CONFIG_DIR", claudePrepHome)
	if err := os.MkdirAll(claudePrepHome, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPrep := filepath.Join(claudePrepHome, "settings.json")
	origSettings := `{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com","ANTHROPIC_AUTH_TOKEN":"sk-keep-on-state-fail"}}` + "\n"
	if err := os.WriteFile(settingsPrep, []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	breakStatePath := filepath.Join(appHomePrep, "state.json")
	rPrep := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		Registry:   agent.NewRegistry(claude.New()),
		AppHome:    appHomePrep,
		AgentHomes: map[string]string{"claude-cli": claudePrepHome},
		TargetOS:   "windows",
		ConfigWriterFn: func(home string) config.Writer {
			cw := claude.NewClaudeWriter(home)
			cw.StatePath = filepath.Join(home, ".claude.json")
			return &stateFailOnApplyWriter{Writer: cw, statePath: breakStatePath}
		},
	}
	if _, err := rPrep.PrepareOfficialLoginWithWorkspace(claude.New(), ""); err == nil {
		t.Fatal("expected PrepareOfficialLoginWithWorkspace to fail when state.Save fails")
	}
	gotPrep, _ := os.ReadFile(settingsPrep)
	if string(gotPrep) != origSettings {
		t.Fatalf("expected settings.json restored on state.Save failure:\ngot:  %s\nwant: %s", string(gotPrep), origSettings)
	}
	if _, err := os.Stat(filepath.Join(claudePrepHome, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created .claude.json removed on state.Save failure, err=%v", err)
	}

	// 3. ActivateOfficialAuthWithWorkspace also restores live config if state.Save fails.
	appHomeAct := t.TempDir()
	claudeActHome := filepath.Join(t.TempDir(), "claude-act")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeActHome)
	if err := os.MkdirAll(claudeActHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeActHome, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"oat-live"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsAct := filepath.Join(claudeActHome, "settings.json")
	if err := os.WriteFile(settingsAct, []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	actStatePath := filepath.Join(appHomeAct, "state.json")
	rAct := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		Registry:   agent.NewRegistry(claude.New()),
		AppHome:    appHomeAct,
		AgentHomes: map[string]string{"claude-cli": claudeActHome},
		TargetOS:   "windows",
		ConfigWriterFn: func(home string) config.Writer {
			cw := claude.NewClaudeWriter(home)
			cw.StatePath = filepath.Join(home, ".claude.json")
			return &stateFailOnApplyWriter{Writer: cw, statePath: actStatePath}
		},
	}
	if _, err := rAct.ActivateOfficialAuthWithWorkspace(context.Background(), claude.New(), ""); err == nil {
		t.Fatal("expected ActivateOfficialAuthWithWorkspace to fail when state.Save fails")
	}
	gotAct, _ := os.ReadFile(settingsAct)
	if string(gotAct) != origSettings {
		t.Fatalf("expected settings.json restored on ActivateOfficialAuth state.Save failure:\ngot:  %s\nwant: %s", string(gotAct), origSettings)
	}
	if _, err := os.Stat(filepath.Join(claudeActHome, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created .claude.json removed on ActivateOfficialAuth state.Save failure, err=%v", err)
	}
}

type stateFailOnApplyWriter struct {
	config.Writer
	statePath string
}

func (w *stateFailOnApplyWriter) ApplyPresets(opts config.PresetSyncOptions) (*config.WriteResult, error) {
	res, err := w.Writer.ApplyPresets(opts)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(w.statePath)
	_ = os.Mkdir(w.statePath, 0o700)
	return res, nil
}

func TestCfgflowLookupEnvSeparatesCredentialConflictsFromProcessControlEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	claudeHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"oat-live"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Runner{
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    t.TempDir(),
		AgentHomes: map[string]string{"claude-cli": claudeHome},
		Registry:   agent.NewRegistry(claude.New()),
		TargetOS:   "windows",
		LookupEnvFn: func(name string) string {
			switch name {
			case "ANTHROPIC_API_KEY":
				return "sk-registry-conflict"
			case "AGENT_ONBOARD_API_KEY":
				return "sk-must-not-come-from-registry"
			}
			return ""
		},
	}

	// 1. User credential conflict inspection honors LookupEnvFn (effective/registry env).
	st, ok := r.InspectAuth(claude.New())
	if !ok || st.State != config.CredConflict || !strings.Contains(st.ConflictReason, "ANTHROPIC_API_KEY") {
		t.Fatalf("expected InspectAuth to detect ANTHROPIC_API_KEY via LookupEnvFn, got (%+v, %v)", st, ok)
	}

	// 2. Process control variable AGENT_ONBOARD_API_KEY must NOT be read from LookupEnvFn.
	if err := r.RunConfigure(context.Background(), claude.New(), ConfigureOptions{
		Agent:   "claude-cli",
		BaseURL: "https://relay.example.com",
		Yes:     true,
	}); err == nil {
		t.Fatal("expected RunConfigure to reject missing process AGENT_ONBOARD_API_KEY rather than reading LookupEnvFn")
	}
}

func TestRunConfigureTTYAndNonTTYAPIKeyDecisionMatrix(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_BASE_URL", "")
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")

	newRunner := func(appHome, codexHome, input string, isTTY bool) (*Runner, *strings.Builder) {
		var out strings.Builder
		p := ui.NewPrinter(strings.NewReader(input), &out, &out)
		p.IsTTYFunc = func() bool { return isTTY }
		return &Runner{
			Version:    "0.2.0-test",
			UI:         p,
			Registry:   agent.NewRegistry(codex.NewCLI()),
			AppHome:    appHome,
			AgentHomes: map[string]string{"codex-cli": codexHome},
			TargetOS:   "windows",
		}, &out
	}

	// 1. TTY + Yes + no saved profile -> still prompts for API Key instead of failing non-interactive.
	app1, home1 := t.TempDir(), filepath.Join(t.TempDir(), "codex")
	r1, _ := newRunner(app1, home1, "sk-tty-yes-fresh-123456\n", true)
	if err := r1.RunConfigure(context.Background(), codex.NewCLI(), ConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: "https://relay-a.example.com/v1",
		Model:   "gpt-5.4",
		Yes:     true,
	}); err != nil {
		t.Fatalf("TTY+Yes without saved key failed: %v", err)
	}
	if got, ok := r1.ReadSavedAPIKey(codex.NewCLI()); !ok || got != "sk-tty-yes-fresh-123456" {
		t.Fatalf("saved key = (%q, %v), want sk-tty-yes-fresh-123456", got, ok)
	}

	// 2. TTY + sameBase + pressing Enter reuses saved key (Enter key, Enter model, y confirm).
	r2, _ := newRunner(app1, home1, "\n\ny\n", true)
	if err := r2.RunConfigure(context.Background(), codex.NewCLI(), ConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: "https://relay-a.example.com/v1",
	}); err != nil {
		t.Fatalf("TTY sameBase Enter reuse failed: %v", err)
	}

	// 3. TTY + changed BaseURL + pressing Enter rejects with interactive prompt fix.
	r3, _ := newRunner(app1, home1, "\n", true)
	err := r3.RunConfigure(context.Background(), codex.NewCLI(), ConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: "https://relay-b.example.com/v1",
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) || len(ue.Fix) == 0 || (!strings.Contains(ue.Fix[0], "请输入新接口地址") && !strings.Contains(ue.Fix[0], "Enter the API Key")) {
		t.Fatalf("expected interactive changedBaseURLErr, got %v", err)
	}

	// 4. Non-TTY + no saved profile -> rejects with non-interactive missing key error.
	r4, _ := newRunner(t.TempDir(), filepath.Join(t.TempDir(), "codex"), "", false)
	err = r4.RunConfigure(context.Background(), codex.NewCLI(), ConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: "https://relay-c.example.com/v1",
	})
	if !errors.As(err, &ue) || (!strings.Contains(ue.Title, "非交互") && !strings.Contains(ue.Title, "non-interactive")) {
		t.Fatalf("expected non-interactive missing key error, got %v", err)
	}
}
