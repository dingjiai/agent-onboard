package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestAntigravityWriterFourStateAuthAndContracts(t *testing.T) {
	t.Run("unconfigured_and_contracts", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))
		w := NewWriter(t.TempDir())
		if st, err := w.InspectAuth(); err != nil || st.State != config.CredUnconfigured {
			t.Fatalf("InspectAuth = (%+v, %v), want unconfigured", st, err)
		}
		if lp, err := w.ReadLiveProfile(); err != nil || lp != nil {
			t.Fatalf("ReadLiveProfile = (%+v, %v), want (nil, nil)", lp, err)
		}
		var ue *ui.UserError
		if _, err := w.ReadCurrent(); !errors.As(err, &ue) {
			t.Fatalf("ReadCurrent want *ui.UserError, got %T (%v)", err, err)
		}
	})

	t.Run("official_oauth_ignores_stray_key", func(t *testing.T) {
		t.Cleanup(SetTestHooks(
			func(string) bool { return true },
			func(k string) (string, bool) { return "AIzaSyStrayEnvKey012345678901234567890", k == envKeyAPIKey },
		))
		dir := t.TempDir()
		st, err := NewWriter(dir).InspectAuth()
		if err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("InspectAuth = (%+v, %v), want official_oauth", st, err)
		}
		// Adapter.Detect must also mark OAuth-configured state as Configured=true.
		det, err := NewCLI().Detect(context.Background(), agent.RuntimeDeps{
			ConfigHomeOverride: dir,
			LookToolFn:         func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}, nil)
		if err != nil || !det.Configured || det.ConfigSnapshot == nil || !det.ConfigSnapshot.Configured {
			t.Fatalf("expected Detect Configured=true for CredOfficialOAuth, got det=%+v err=%v", det, err)
		}
	})

	t.Run("conflict_provider_without_key", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return true }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"modelProvider":"gemini"}`), 0o600)
		st, err := NewWriter(dir).InspectAuth()
		if err != nil || st.State != config.CredConflict || !st.OAuthPresent || st.ConflictReason == "" {
			t.Fatalf("InspectAuth = (%+v, %v), want conflict", st, err)
		}
	})

	t.Run("write_prepare_launch_env_and_restore_roundtrip", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return true }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		settingsFile := filepath.Join(dir, settingsFileName)
		orig := `{"$schema":"https://antigravity.google/schemas/v1/settings.json","colorScheme":"dark"}`
		_ = os.WriteFile(settingsFile, []byte(orig), 0o600)

		w := NewWriter(dir)
		if _, err := w.Write(config.WriteOptions{APIKey: "AIzaSyTestAntigravityKey01234567890123", BaseURL: "https://gw.example.com", Model: "gemini-2.5-pro"}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.OAuthPresent || !st.KeyConfigured || st.AuthMode != config.AuthModeXAPIKey {
			t.Fatalf("InspectAuth after Write = (%+v, %v)", st, err)
		}
		if cur, err := w.ReadCurrent(); err != nil || cur.BaseURL != "https://gw.example.com" || cur.Model != "gemini-2.5-pro" || cur.AuthMode != config.AuthModeXAPIKey {
			t.Fatalf("ReadCurrent = (%+v, %v)", cur, err)
		}
		// Native gateway mode writes ~/.gemini/config/config.json (or isolated <dir>/config/config.json)
		// with apiKey omitted and x-goog-api-key in customHeaders; LaunchEnv returns empty (restoring wt.exe).
		gwRaw, err := os.ReadFile(w.gatewayConfigPath())
		if err != nil {
			t.Fatalf("expected gateway config.json written: %v", err)
		}
		var gwDoc map[string]any
		if err := json.Unmarshal(gwRaw, &gwDoc); err != nil {
			t.Fatalf("unmarshal config.json: %v", err)
		}
		gwObj := gwDoc["gateway"].(map[string]any)
		if _, hasAPIKey := gwObj["apiKey"]; hasAPIKey {
			t.Fatalf("x_api_key mode must omit gateway.apiKey, got %+v", gwObj)
		}
		hdrs := gwObj["customHeaders"].(map[string]any)
		if hdrs[headerGoogAPIKey] != "AIzaSyTestAntigravityKey01234567890123" || gwObj["wireProtocol"] != wireProtocolGenAI {
			t.Fatalf("unexpected gateway object: %+v", gwObj)
		}
		envProv, ok := NewCLI().(agent.LaunchEnvProvider)
		if !ok {
			t.Fatal("expected cliAdapter to implement agent.LaunchEnvProvider")
		}
		if extra, unset := envProv.LaunchEnv(agent.RuntimeDeps{ConfigHomeOverride: dir}); len(extra) != 0 || len(unset) != 0 {
			t.Fatalf("expected empty LaunchEnv in native gateway mode, got (extra=%+v, unset=%v)", extra, unset)
		}
		// Empty model omits models key entirely, and DefaultBaseURL is preserved verbatim.
		if _, err := w.Write(config.WriteOptions{APIKey: "AIzaSyTestAntigravityKey01234567890123", BaseURL: DefaultBaseURL}); err != nil {
			t.Fatalf("Write(default URL, empty model): %v", err)
		}
		gwRaw2, _ := os.ReadFile(w.gatewayConfigPath())
		var gwDoc2 map[string]any
		_ = json.Unmarshal(gwRaw2, &gwDoc2)
		if _, hasModels := gwDoc2["models"]; hasModels {
			t.Fatalf("expected models omitted when Model is empty, got %+v", gwDoc2["models"])
		}
		if gwDoc2["gateway"].(map[string]any)["url"] != DefaultBaseURL {
			t.Fatalf("expected DefaultBaseURL saved verbatim in config.json, got %+v", gwDoc2["gateway"])
		}
		if prep, err := w.PrepareOfficialLogin(); err != nil || len(prep.WrittenPaths) == 0 {
			t.Fatalf("PrepareOfficialLogin = (%+v, %v)", prep, err)
		}
		if _, err := os.Stat(w.gatewayConfigPath()); !os.IsNotExist(err) {
			t.Fatalf("expected empty config.json removed after PrepareOfficialLogin, err=%v", err)
		}
		var m map[string]any
		raw, _ := os.ReadFile(settingsFile)
		_ = json.Unmarshal(raw, &m)
		if _, has := m["modelProvider"]; has || m["colorScheme"] != "dark" {
			t.Fatalf("unexpected settings after PrepareOfficialLogin: %+v", m)
		}
	})
}

func TestSelectModel(t *testing.T) {
	got, isFallback := SelectModel([]string{
		"models/imagen-3.0-generate-002", "models/gemini-2.0-flash",
		"models/gemini-2.5-flash", "models/gemini-2.5-pro",
		"models/gemini-3.0-pro-preview", "models/veo-2.0",
	})
	if isFallback || got != "gemini-3.0-pro-preview" {
		t.Fatalf("SelectModel = (%q, %v), want (gemini-3.0-pro-preview, false)", got, isFallback)
	}
	if fbModel, fb := SelectModel(nil); !fb || fbModel != DefaultModel {
		t.Fatalf("SelectModel(nil) = (%q, %v), want (%q, true)", fbModel, fb, DefaultModel)
	}
	if want := provider.ProtocolMeta[provider.ProtocolGeminiGenerateContent].DefaultModel; DefaultModel != want {
		t.Fatalf("DefaultModel = %q, want sync with provider.ProtocolMeta (%q)", DefaultModel, want)
	}
}

func TestGemini4ModelRankingAndTokenBoundary(t *testing.T) {
	ranked := RankModels([]string{
		"models/gemini-3.1-pro-preview",
		"models/gemini-3-bicarbonate-flash",
		"models/gemini-4-argon",
		"models/gemini-4-hydrogen",
		"models/gemini-helium",
		"models/gemini-4-carbon",
		"models/gemini-4-neon-preview",
		"models/gemini-4-neon",
	})
	want := []string{
		"gemini-4-neon",
		"gemini-4-carbon",
		"gemini-4-neon-preview",
		"gemini-helium",
		"gemini-4-hydrogen",
		"gemini-4-argon",
		"gemini-3.1-pro-preview",
		"gemini-3-bicarbonate-flash",
	}
	if !reflect.DeepEqual(ranked, want) {
		t.Fatalf("RankModels(Gemini 4) = %v, want %v", ranked, want)
	}
	if got, fb := SelectModel([]string{"models/gemini-3.1-pro-preview", "models/gemini-4-argon"}); fb || got != "gemini-4-argon" {
		t.Fatalf("SelectModel(gemini-4-argon vs 3.1-pro) = (%q, %v), want (gemini-4-argon, false)", got, fb)
	}
	// Non-token substring "carbon" inside "bicarbonate" must NOT be promoted above Gemini 3 Pro.
	if got, fb := SelectModel([]string{"models/gemini-3.1-pro-preview", "models/gemini-3-bicarbonate"}); fb || got != "gemini-3.1-pro-preview" {
		t.Fatalf("SelectModel(bicarbonate substring trap) = (%q, %v), want (gemini-3.1-pro-preview, false)", got, fb)
	}
}

func TestAntigravityGatewayEnvVarsMetaInspectAndPrepareOfficialLogin(t *testing.T) {
	meta := NewCLI().Meta()
	for _, want := range agyGatewayEnvVars {
		if !slices.Contains(meta.ConflictEnvVars, want) {
			t.Fatalf("ConflictEnvVars missing %q: %v", want, meta.ConflictEnvVars)
		}
	}
	if !slices.Contains(meta.SecretEnvVars, envKeyGatewayAPIKey) {
		t.Fatalf("SecretEnvVars missing %q: %v", envKeyGatewayAPIKey, meta.SecretEnvVars)
	}

	// OAuth + AGY_LLM_GATEWAY_* env var -> CredConflict; PrepareOfficialLogin emits warning even with zero writes.
	dir := t.TempDir()
	t.Cleanup(SetTestHooks(func(string) bool { return true }, nil))
	w := NewWriter(dir)
	w.LookupEnv = func(k string) string {
		switch k {
		case "AGY_LLM_GATEWAY_URL":
			return "https://corp-gw.example.com"
		case "AGY_LLM_GATEWAY_HEADERS":
			return "X-Team: core"
		default:
			return ""
		}
	}
	st, err := w.InspectAuth()
	if err != nil || st.State != config.CredConflict || !st.OAuthPresent ||
		!strings.Contains(st.ConflictReason, "AGY_LLM_GATEWAY_URL") ||
		!strings.Contains(st.ConflictReason, "AGY_LLM_GATEWAY_HEADERS") {
		t.Fatalf("InspectAuth(OAuth + AGY_LLM_GATEWAY_*) = (%+v, %v), want CredConflict mentioning both vars", st, err)
	}
	prep, err := w.PrepareOfficialLogin()
	if err != nil || len(prep.WrittenPaths) != 0 || len(prep.Warnings) == 0 ||
		!strings.Contains(prep.Warnings[0], "AGY_LLM_GATEWAY_URL") ||
		!strings.Contains(prep.Warnings[0], "AGY_LLM_GATEWAY_HEADERS") {
		t.Fatalf("PrepareOfficialLogin(AGY_LLM_GATEWAY_*) = (%+v, %v), want warning mentioning both vars", prep, err)
	}

	// Without OAuth or gateway config, AGY_LLM_GATEWAY_* alone stays CredUnconfigured (matches Codex/Claude boundary).
	t.Cleanup(SetTestHooks(func(string) bool { return false }, nil))
	if st2, err := w.InspectAuth(); err != nil || st2.State != config.CredUnconfigured {
		t.Fatalf("InspectAuth(no OAuth + AGY_LLM_GATEWAY_*) = (%+v, %v), want CredUnconfigured", st2, err)
	}
}

func TestAntigravityPresetsAndOnboardingSync(t *testing.T) {
	restore := SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false })
	defer restore()

	cfgDir := t.TempDir()
	w := NewWriter(cfgDir)
	ws := `C:\Users\a.b\my.repo`

	// Seed pre-existing user trustedWorkspaces entry.
	if err := os.WriteFile(filepath.Join(cfgDir, settingsFileName), []byte("{\n  \"trustedWorkspaces\": [\"D:\\\\keep.dir\"]\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws})
	if err != nil {
		t.Fatalf("ApplyPresets enable: %v", err)
	}
	onbRaw, err := os.ReadFile(filepath.Join(cfgDir, "cache", onboardingFileName))
	if err != nil {
		t.Fatalf("expected cache/onboarding.json created: %v", err)
	}
	if !strings.Contains(string(onbRaw), `"onboardingComplete": true`) || !strings.Contains(string(onbRaw), `"consumerOnboardingComplete": true`) {
		t.Fatalf("unexpected cache/onboarding.json: %s", string(onbRaw))
	}
	setRaw, _ := os.ReadFile(filepath.Join(cfgDir, settingsFileName))
	if !strings.Contains(string(setRaw), `C:\\Users\\a.b\\my.repo`) || !strings.Contains(string(setRaw), `"notifications": true`) {
		t.Fatalf("unexpected settings.json: %s", string(setRaw))
	}

	// Uncheck onboardingComplete & trustedWorkspaces -> onboarding.json deleted, user D:\keep.dir preserved.
	res2, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"onboardingComplete": false, "trustedWorkspaces": false},
		Managed: res.ManagedPresets,
	})
	if err != nil {
		t.Fatalf("ApplyPresets retract: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "cache", onboardingFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected cache/onboarding.json removed on uncheck, err=%v", err)
	}
	setAfter, _ := os.ReadFile(filepath.Join(cfgDir, settingsFileName))
	if strings.Contains(string(setAfter), `my.repo`) || !strings.Contains(string(setAfter), `keep.dir`) {
		t.Fatalf("expected managed workspace removed and user workspace kept: %s (managed=%v)", string(setAfter), res2.ManagedPresets)
	}
}

func TestAntigravityAdapterLookupEnv(t *testing.T) {
	adapter := NewCLI()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"modelProvider":"gemini"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := adapter.Config(agent.RuntimeDeps{
		ConfigHomeOverride: dir,
		LookupEnv: func(k string) string {
			if k == envKeyAPIKey {
				return "AIzaSy-from-lookup-env"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("Config(): %v", err)
	}
	st, err := w.InspectAuth()
	if err != nil {
		t.Fatalf("InspectAuth(): %v", err)
	}
	if st.State != config.CredAPIKey || !st.KeyConfigured || st.OAuthPresent {
		t.Fatalf("expected isolated CredAPIKey from LookupEnv without host keyring leak, got %+v", st)
	}
}

func TestAntigravityDetectEmitsCheckItem(t *testing.T) {
	adapter := NewCLI()

	missing, err := adapter.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:        t.TempDir(),
		TargetOS:       "windows",
		SkipConfigRead: true,
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	}, nil)
	if err != nil {
		t.Fatalf("Detect(missing): %v", err)
	}
	if len(missing.CheckItems) != 1 || missing.CheckItems[0].ID != "target_cli:"+TargetID || missing.CheckItems[0].Name != "Antigravity CLI" || missing.CheckItems[0].Status != detect.StatusWarn {
		t.Fatalf("unexpected missing CheckItems: %+v", missing.CheckItems)
	}

	installed, err := adapter.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:        t.TempDir(),
		TargetOS:       "windows",
		SkipConfigRead: true,
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
			return `C:\agy\agy.exe`, "0.5.0", true
		},
	}, nil)
	if err != nil {
		t.Fatalf("Detect(installed): %v", err)
	}
	if len(installed.CheckItems) != 1 || installed.CheckItems[0].ID != "target_cli:"+TargetID || installed.CheckItems[0].Status != detect.StatusPass {
		t.Fatalf("unexpected installed CheckItems: %+v", installed.CheckItems)
	}
}

func TestAntigravityWriterRepairsCorruptSettingsAfterBackup(t *testing.T) {
	dir := t.TempDir()
	broken := []byte("{broken json")
	if err := os.WriteFile(filepath.Join(dir, settingsFileName), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewWriter(dir)
	res, err := w.Write(config.WriteOptions{
		BaseURL: "https://generativelanguage.googleapis.com",
		APIKey:  "AIzaRepairTestKey",
		Model:   "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("Write should back up and repair corrupt Antigravity settings.json: %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected warning when repairing corrupt settings.json")
	}
	gotBak, err := os.ReadFile(filepath.Join(dir, settingsFileName+".corrupt"))
	if err != nil || string(gotBak) != string(broken) {
		t.Fatalf("settings.json.corrupt mismatch: (%q, %v)", string(gotBak), err)
	}
	repaired, err := os.ReadFile(filepath.Join(dir, settingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.ParseJSONObject(repaired, settingsFileName); err != nil {
		t.Fatalf("repaired settings.json invalid: %v", err)
	}
}

func TestAntigravityPresetControlsAndDiskReflection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agy")
	w := NewWriter(dir)
	for _, r := range DefaultRules() {
		if r.Control == config.PresetControlSelect && len(r.Options) > config.MaxSelectPresetOptions {
			t.Fatalf("antigravity select preset %q exceeds MaxSelectPresetOptions (%d)", r.Key, len(r.Options))
		}
	}
	if _, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"usageIndicators": true},
		Values:   map[string]string{"usageIndicators": "context, reset"},
		Explicit: true,
	}); err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	items := w.PresetItems("windows", "zh-CN", nil)
	if len(items) != 8 {
		t.Fatalf("expected 8 Antigravity presets, got %d", len(items))
	}
	byKey := map[string]config.PresetItem{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	if byKey["usageIndicators"].Control != config.PresetControlText || byKey["usageIndicators"].Value != "context, reset" {
		t.Fatalf("expected usageIndicators reflected as 'context, reset', got %+v", byKey["usageIndicators"])
	}
	if byKey["colorScheme"].Control != config.PresetControlSelect || len(byKey["colorScheme"].Options) != 9 || byKey["colorScheme"].DefaultValue != "adaptive" {
		t.Fatalf("unexpected colorScheme preset: %+v", byKey["colorScheme"])
	}
	if byKey["showThinking"].DefaultOn || byKey["showThinking"].Enabled {
		t.Fatalf("expected showThinking default-off and not written automatically: %+v", byKey["showThinking"])
	}
}

func TestAntigravityGatewayResolutionAuthModesModelsMigrationAndConflicts(t *testing.T) {
	t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))

	t.Run("resolve_gateway_config_file_isolation_and_sibling", func(t *testing.T) {
		if got := ResolveGatewayConfigFile(""); got != "" {
			t.Fatalf("ResolveGatewayConfigFile(\"\") = %q, want empty", got)
		}
		fakeHome := t.TempDir()
		origHomeFn := userHomeDirFn
		userHomeDirFn = func() (string, error) { return fakeHome, nil }
		t.Cleanup(func() { userHomeDirFn = origHomeFn })

		prodDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
		wantProd := filepath.Join(fakeHome, ".gemini", "config", "config.json")
		if got := ResolveGatewayConfigFile(prodDir); got != wantProd {
			t.Fatalf("production ResolveGatewayConfigFile = %q, want %q", got, wantProd)
		}
		isolatedDir := t.TempDir()
		wantIso := filepath.Join(isolatedDir, "config", "config.json")
		if got := ResolveGatewayConfigFile(isolatedDir); got != wantIso {
			t.Fatalf("isolated ResolveGatewayConfigFile = %q, want %q", got, wantIso)
		}
	})

	t.Run("bearer_vs_x_goog_api_key_preserves_custom_headers_and_unrelated_keys", func(t *testing.T) {
		dir := t.TempDir()
		w := NewWriter(dir)
		if err := os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		seed := `{
  "plugins": ["keep-me"],
  "gateway": {
    "customHeaders": {
      "X-Goog-Api-Key": "old-variant",
      "X-Custom-Tenant": "acme"
    }
  }
}`
		if err := os.WriteFile(w.gatewayConfigPath(), []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		// 1. x_api_key mode replaces case-variant header, omits apiKey, preserves X-Custom-Tenant & plugins.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com",
			APIKey:   "AIzaNewKey1234567890",
			AuthMode: config.AuthModeXAPIKey,
			Model:    "gemini-2.5-pro",
		}); err != nil {
			t.Fatalf("Write(x_api_key): %v", err)
		}
		raw, _ := os.ReadFile(w.gatewayConfigPath())
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		gw := doc["gateway"].(map[string]any)
		hdrs := gw["customHeaders"].(map[string]any)
		if _, hasOld := hdrs["X-Goog-Api-Key"]; hasOld || hdrs["x-goog-api-key"] != "AIzaNewKey1234567890" || hdrs["X-Custom-Tenant"] != "acme" {
			t.Fatalf("unexpected customHeaders in x_api_key mode: %+v", hdrs)
		}
		if _, hasAPIKey := gw["apiKey"]; hasAPIKey {
			t.Fatalf("expected gateway.apiKey omitted in x_api_key mode: %+v", gw)
		}
		// Built-in gemini model omits maxTokens/maxOutputTokens.
		mEntry := doc["models"].(map[string]any)["list"].([]any)[0].(map[string]any)
		if _, hasMax := mEntry["maxTokens"]; hasMax {
			t.Fatalf("builtin gemini model should not force maxTokens: %+v", mEntry)
		}

		// 2. Switching to bearer sets apiKey, deletes x-goog-api-key, preserves X-Custom-Tenant.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com",
			APIKey:   "sk-bearer-token-12345",
			AuthMode: config.AuthModeBearer,
			Model:    "deepseek-r1",
		}); err != nil {
			t.Fatalf("Write(bearer + non-builtin model): %v", err)
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredAPIKey || st.AuthMode != config.AuthModeBearer || st.Model != "deepseek-r1" {
			t.Fatalf("InspectAuth(bearer) = (%+v, %v)", st, err)
		}
		raw2, _ := os.ReadFile(w.gatewayConfigPath())
		var doc2 map[string]any
		_ = json.Unmarshal(raw2, &doc2)
		gw2 := doc2["gateway"].(map[string]any)
		if gw2["apiKey"] != "sk-bearer-token-12345" {
			t.Fatalf("expected gateway.apiKey set in bearer mode: %+v", gw2)
		}
		hdrs2 := gw2["customHeaders"].(map[string]any)
		if _, hasKey := hdrs2["x-goog-api-key"]; hasKey || hdrs2["X-Custom-Tenant"] != "acme" {
			t.Fatalf("expected x-goog-api-key removed and X-Custom-Tenant preserved: %+v", hdrs2)
		}
		// Non-builtin model auto-populates maxTokens=131072, maxOutputTokens=16384.
		mEntry2 := doc2["models"].(map[string]any)["list"].([]any)[0].(map[string]any)
		if mEntry2["maxTokens"] != float64(defaultNonBuiltinMaxTokens) || mEntry2["maxOutputTokens"] != float64(defaultNonBuiltinMaxOutputTokens) {
			t.Fatalf("expected non-builtin model defaults, got %+v", mEntry2)
		}

		// 3. Preserves valid user-edited limits (including exact 2:1 boundary 64000/32000),
		// clamps invalid maxOutputTokens > maxTokens/2, and replaces invalid maxTokens < 2.
		for _, tc := range []struct {
			name       string
			inMax      any
			inMaxOut   any
			wantMax    float64
			wantMaxOut float64
		}{
			{"valid_ratio_preserved", 64000, 32000, 64000, 32000},
			{"invalid_ratio_clamped", 48000, 32000, 48000, 24000},
			{"tiny_max_tokens_fallback", 1, nil, float64(defaultNonBuiltinMaxTokens), float64(defaultNonBuiltinMaxOutputTokens)},
		} {
			mEntry2["maxTokens"] = tc.inMax
			if tc.inMaxOut == nil {
				delete(mEntry2, "maxOutputTokens")
			} else {
				mEntry2["maxOutputTokens"] = tc.inMaxOut
			}
			patched, _ := json.Marshal(doc2)
			_ = os.WriteFile(w.gatewayConfigPath(), patched, 0o600)
			if _, err := w.Write(config.WriteOptions{
				BaseURL:  "https://relay.example.com",
				APIKey:   "sk-bearer-token-12345",
				AuthMode: config.AuthModeBearer,
				Model:    "deepseek-r1",
			}); err != nil {
				t.Fatalf("Write(%s): %v", tc.name, err)
			}
			raw3, _ := os.ReadFile(w.gatewayConfigPath())
			var doc3 map[string]any
			_ = json.Unmarshal(raw3, &doc3)
			mEntry3 := doc3["models"].(map[string]any)["list"].([]any)[0].(map[string]any)
			if mEntry3["maxTokens"] != tc.wantMax || mEntry3["maxOutputTokens"] != tc.wantMaxOut {
				t.Fatalf("%s: got maxTokens=%v maxOutputTokens=%v, want %v/%v",
					tc.name, mEntry3["maxTokens"], mEntry3["maxOutputTokens"], tc.wantMax, tc.wantMaxOut)
			}
		}

		// 4. PrepareOfficialLogin deletes gateway + models while preserving unrelated plugins key.
		if _, err := w.PrepareOfficialLogin(); err != nil {
			t.Fatalf("PrepareOfficialLogin: %v", err)
		}
		raw4, err := os.ReadFile(w.gatewayConfigPath())
		if err != nil {
			t.Fatalf("expected config.json kept for unrelated keys: %v", err)
		}
		var doc4 map[string]any
		_ = json.Unmarshal(raw4, &doc4)
		if _, hasGW := doc4["gateway"]; hasGW {
			t.Fatalf("expected gateway deleted: %+v", doc4)
		}
		if _, hasModels := doc4["models"]; hasModels {
			t.Fatalf("expected models deleted: %+v", doc4)
		}
		if _, hasPlugins := doc4["plugins"]; !hasPlugins {
			t.Fatalf("expected unrelated plugins key preserved: %+v", doc4)
		}
	})

	t.Run("legacy_migration_and_conflicts_and_admin_settings_warning", func(t *testing.T) {
		dir := t.TempDir()
		w := NewWriter(dir)
		// Seed legacy modelProvider="gemini" + .agent-onboard.env.
		_ = os.WriteFile(w.settingsPath(), []byte(`{"modelProvider":"gemini","model":"legacy-model"}`), 0o600)
		_ = os.WriteFile(w.envPath(), []byte("export GEMINI_API_KEY=\"AIzaLegacyKey0123456789\"\nexport GOOGLE_GEMINI_BASE_URL=\"https://legacy.example.com\"\n"), 0o600)

		// Read-only legacy fallback works for InspectAuth and LaunchEnv before migration.
		if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || st.BaseURL != "https://legacy.example.com" || st.Model != "legacy-model" {
			t.Fatalf("legacy InspectAuth = (%+v, %v)", st, err)
		}
		if extra, _ := NewCLI().(agent.LaunchEnvProvider).LaunchEnv(agent.RuntimeDeps{ConfigHomeOverride: dir}); extra[envKeyAPIKey] != "AIzaLegacyKey0123456789" {
			t.Fatalf("expected legacy LaunchEnv fallback, got %+v", extra)
		}

		// Admin policy file warning hook.
		adminFile := filepath.Join(t.TempDir(), "admin_settings.json")
		_ = os.WriteFile(adminFile, []byte(`{"gateway":{"enabled":true,"url":"https://corp.example.com"}}`), 0o600)
		t.Cleanup(SetAdminSettingsPathForTest(func() string { return adminFile }))

		// Write migrates cleanly: removes modelProvider, deletes .agent-onboard.env, emits admin warning, does NOT read legacy settings.model.
		res, err := w.Write(config.WriteOptions{
			BaseURL: "https://gw.example.com",
			APIKey:  "AIzaMigratedKey0123456789",
			Model:   "",
		})
		if err != nil {
			t.Fatalf("migration Write: %v", err)
		}
		if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "admin_settings.json") {
			t.Fatalf("expected admin_settings.json warning, got %v", res.Warnings)
		}
		if _, err := os.Stat(w.envPath()); !os.IsNotExist(err) {
			t.Fatalf("expected legacy .agent-onboard.env deleted on migration, err=%v", err)
		}
		stAfter, err := w.InspectAuth()
		if err != nil || stAfter.State != config.CredAPIKey || stAfter.Model != "" {
			t.Fatalf("expected empty model (no settings.model fallback) after migration, got (%+v, %v)", stAfter, err)
		}

		// Dual conflict: gateway.enabled=true + modelProvider="gemini".
		_ = os.WriteFile(w.settingsPath(), []byte(`{"modelProvider":"gemini"}`), 0o600)
		if stDual, err := w.InspectAuth(); err != nil || stDual.State != config.CredConflict {
			t.Fatalf("expected CredConflict for dual gateway+modelProvider, got (%+v, %v)", stDual, err)
		}

		// Non-genai wireProtocol -> CredConflict.
		_ = os.WriteFile(w.settingsPath(), []byte(`{}`), 0o600)
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"gateway":{"enabled":true,"url":"https://gw.example.com","wireProtocol":"openai","apiKey":"sk-12345678"}}`), 0o600)
		if stOpenAI, err := w.InspectAuth(); err != nil || stOpenAI.State != config.CredConflict {
			t.Fatalf("expected CredConflict for wireProtocol=openai, got (%+v, %v)", stOpenAI, err)
		}
		if lp, err := w.ReadLiveProfile(); err != nil || lp != nil {
			t.Fatalf("expected ReadLiveProfile nil for wireProtocol=openai, got (%+v, %v)", lp, err)
		}

		// Auth precedence: non-empty apiKey wins over x-goog-api-key (matching agy runtime).
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"gateway":{"enabled":true,"url":"https://gw.example.com","wireProtocol":"genai","apiKey":"sk-bearer-wins","customHeaders":{"x-goog-api-key":"AIzaLoser"}}}`), 0o600)
		if lp, err := w.ReadLiveProfile(); err != nil || lp == nil || lp.AuthMode != config.AuthModeBearer || lp.APIKey != "sk-bearer-wins" {
			t.Fatalf("expected apiKey precedence over x-goog-api-key, got (%+v, %v)", lp, err)
		}

		// Non-object gateway fails closed with UserError.
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"gateway":"broken"}`), 0o600)
		var ue *ui.UserError
		if _, err := w.Write(config.WriteOptions{BaseURL: "https://gw.example.com", APIKey: "AIzaKey123456789"}); !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError for non-object gateway, got %T (%v)", err, err)
		}

		// Corrupt config.json is backed up and repaired.
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{corrupt`), 0o600)
		repRes, err := w.Write(config.WriteOptions{BaseURL: "https://gw.example.com", APIKey: "AIzaKey123456789"})
		if err != nil {
			t.Fatalf("corrupt config.json repair failed: %v", err)
		}
		if _, err := os.Stat(w.gatewayConfigPath() + ".corrupt"); err != nil {
			t.Fatalf("expected config.json.corrupt created, err=%v", err)
		}
		if len(repRes.Warnings) < 2 {
			t.Fatalf("expected corrupt backup + admin_settings warnings, got %v", repRes.Warnings)
		}

		// Legacy modelProvider="gemini" with custom GOOGLE_GEMINI_BASE_URL must not bind OS env GEMINI_API_KEY;
		// without custom file base URL, pure env GEMINI_API_KEY returns FromEnv=true.
		legDir := t.TempDir()
		wl := NewWriter(legDir)
		_ = os.MkdirAll(filepath.Dir(wl.settingsPath()), 0o700)
		_ = os.WriteFile(wl.settingsPath(), []byte(`{"modelProvider":"gemini"}`), 0o600)
		_ = os.WriteFile(wl.envPath(), []byte("export GOOGLE_GEMINI_BASE_URL=\"https://relay.example.com\"\n"), 0o600)
		restoreHooks := SetTestHooks(
			func(string) bool { return false },
			func(k string) (string, bool) {
				if k == envKeyAPIKey {
					return "AIzaEnvOnlySecret012345", true
				}
				return "", false
			},
		)
		defer restoreHooks()
		if lp, err := wl.ReadLiveProfile(); err != nil || lp != nil {
			t.Fatalf("legacy custom GOOGLE_GEMINI_BASE_URL must not bind OS env GEMINI_API_KEY, got (%+v, %v)", lp, err)
		}
		for _, tc := range []struct {
			url     string
			wantNil bool
		}{
			{"https://generativelanguage.googleapis.com:8443/v1beta", true},
			{"https://user@generativelanguage.googleapis.com/v1beta", true},
			{"http://generativelanguage.googleapis.com/v1beta", true},
			{"https://generativelanguage.googleapis.com/v1beta", false},
		} {
			_ = os.WriteFile(wl.envPath(), []byte("export GOOGLE_GEMINI_BASE_URL=\""+tc.url+"\"\n"), 0o600)
			got, err := wl.ReadLiveProfile()
			if err != nil || (got == nil) != tc.wantNil || (!tc.wantNil && !got.FromEnv) {
				t.Fatalf("GOOGLE_GEMINI_BASE_URL=%q: got (%+v, %v), wantNil=%v", tc.url, got, err, tc.wantNil)
			}
		}
		_ = os.Remove(wl.envPath())
		lpEnv, err := wl.ReadLiveProfile()
		if err != nil || lpEnv == nil || lpEnv.APIKey != "AIzaEnvOnlySecret012345" || !lpEnv.FromEnv {
			t.Fatalf("expected legacy pure env GEMINI_API_KEY with FromEnv=true, got (%+v, %v)", lpEnv, err)
		}
	})
}

func TestAntigravityWriteMergesModelsListAndGuardsLegacyLaunchEnv(t *testing.T) {
	t.Run("preserves_other_models_deduplicates_and_keeps_default_valid", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(k string) (string, bool) {
			if k == "AGY_LLM_GATEWAY_URL" {
				return "https://env-override.example.com", true
			}
			return "", false
		}))
		dir := t.TempDir()
		w := NewWriter(dir)
		if err := os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		seed := `{
  "plugins": {"custom": true},
  "models": {
    "extraSetting": "keep-me",
    "defaultModelId": "claude-sonnet-4-5",
    "list": [
      {"modelId": "claude-sonnet-4-5", "displayName": "Claude"},
      {"modelId": "DEEPSEEK-R1", "displayName": "My DeepSeek", "maxTokens": 64000, "maxOutputTokens": 16000},
      {"modelId": "deepseek-r1", "displayName": "Duplicate Copy"},
      {"modelId": "o3-mini", "maxTokens": 100000}
    ]
  }
}`
		if err := os.WriteFile(w.gatewayConfigPath(), []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}

		res, err := w.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com",
			APIKey:   "sk-merge-key-12345",
			AuthMode: config.AuthModeBearer,
			Model:    "deepseek-r1",
		})
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		if !slices.ContainsFunc(res.Warnings, func(s string) bool { return strings.Contains(s, "AGY_LLM_GATEWAY_URL") }) {
			t.Fatalf("expected AGY_LLM_GATEWAY_URL conflict warning, got %v", res.Warnings)
		}

		raw, err := os.ReadFile(w.gatewayConfigPath())
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		modelsObj := doc["models"].(map[string]any)
		if modelsObj["defaultModelId"] != "deepseek-r1" || modelsObj["extraSetting"] != "keep-me" {
			t.Fatalf("unexpected models object metadata: %+v", modelsObj)
		}
		list := modelsObj["list"].([]any)
		if len(list) != 3 {
			t.Fatalf("expected 3 deduplicated models (deepseek-r1, claude-sonnet-4-5, o3-mini), got %d: %+v", len(list), list)
		}
		gotIDs := make([]string, 0, len(list))
		for _, item := range list {
			m := item.(map[string]any)
			gotIDs = append(gotIDs, m["modelId"].(string))
		}
		if !reflect.DeepEqual(gotIDs, []string{"deepseek-r1", "claude-sonnet-4-5", "o3-mini"}) {
			t.Fatalf("merged model IDs = %v, want [deepseek-r1 claude-sonnet-4-5 o3-mini]", gotIDs)
		}
		first := list[0].(map[string]any)
		if first["displayName"] != "My DeepSeek" || first["maxTokens"] != float64(64000) || first["maxOutputTokens"] != float64(16000) {
			t.Fatalf("expected existing attributes on deepseek-r1 preserved, got %+v", first)
		}
	})

	t.Run("rejects_non_array_models_list_type_conflict", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		w := NewWriter(dir)
		_ = os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700)
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"models":{"list":"not-an-array"}}`), 0o600)

		var ue *ui.UserError
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://relay.example.com",
			APIKey:  "sk-conflict-12345",
			Model:   "gemini-2.5-pro",
		}); !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError on non-array models.list, got %T (%v)", err, err)
		}
	})

	t.Run("empty_model_removes_only_defaultModelId_and_preserves_models_list", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		w := NewWriter(dir)
		if err := os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		seed := `{
  "models": {
    "extraSetting": "keep-me",
    "defaultModelId": "deepseek-r1",
    "list": [
      {"modelId": "deepseek-r1", "displayName": "My DeepSeek"},
      {"modelId": "claude-sonnet-4-5", "displayName": "Claude"}
    ]
  }
}`
		if err := os.WriteFile(w.gatewayConfigPath(), []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com",
			APIKey:   "sk-rotate-key-12345",
			AuthMode: config.AuthModeBearer,
			Model:    "",
		}); err != nil {
			t.Fatalf("Write with empty model: %v", err)
		}
		raw, err := os.ReadFile(w.gatewayConfigPath())
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		modelsObj, ok := doc["models"].(map[string]any)
		if !ok {
			t.Fatalf("expected models object preserved when rotating key with empty model, got %+v", doc["models"])
		}
		if _, hasDefault := modelsObj["defaultModelId"]; hasDefault {
			t.Fatalf("expected defaultModelId removed when Model is empty, got %+v", modelsObj)
		}
		if modelsObj["extraSetting"] != "keep-me" {
			t.Fatalf("expected extraSetting preserved, got %+v", modelsObj)
		}
		list, _ := modelsObj["list"].([]any)
		if len(list) != 2 {
			t.Fatalf("expected both custom models.list entries preserved, got %+v", modelsObj["list"])
		}
	})

	t.Run("empty_model_rejects_non_object_models_type_conflict", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		w := NewWriter(dir)
		_ = os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700)
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"models":"invalid"}`), 0o600)

		var ue *ui.UserError
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://relay.example.com",
			APIKey:  "sk-conflict-empty-model",
			Model:   "",
		}); !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError on non-object models with empty Model, got %T (%v)", err, err)
		}
	})

	t.Run("launch_env_ignores_stale_legacy_env_when_gateway_enabled", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))
		dir := t.TempDir()
		w := NewWriter(dir)
		_ = os.MkdirAll(filepath.Dir(w.gatewayConfigPath()), 0o700)
		_ = os.WriteFile(w.gatewayConfigPath(), []byte(`{"gateway":{"enabled":true,"url":"https://gw.example.com","apiKey":"sk-gw"}}`), 0o600)
		_ = os.WriteFile(w.settingsPath(), []byte(`{"modelProvider":"gemini"}`), 0o600)
		_ = os.WriteFile(w.envPath(), []byte("export GEMINI_API_KEY=\"AIzaStaleLegacyKey012345\"\n"), 0o600)

		envProv := NewCLI().(agent.LaunchEnvProvider)
		extra, unset := envProv.LaunchEnv(agent.RuntimeDeps{ConfigHomeOverride: dir})
		if len(extra) != 0 || len(unset) != 0 {
			t.Fatalf("LaunchEnv must return empty when native gateway.enabled=true, got extra=%v unset=%v", extra, unset)
		}
	})
}
