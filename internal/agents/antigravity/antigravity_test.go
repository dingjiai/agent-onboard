package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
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
		if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.OAuthPresent || !st.KeyConfigured {
			t.Fatalf("InspectAuth after Write = (%+v, %v)", st, err)
		}
		if cur, err := w.ReadCurrent(); err != nil || cur.BaseURL != "https://gw.example.com" || cur.Model != "gemini-2.5-pro" {
			t.Fatalf("ReadCurrent = (%+v, %v)", cur, err)
		}
		// LaunchEnvProvider returns GEMINI_API_KEY + GOOGLE_GEMINI_BASE_URL when modelProvider=="gemini".
		envProv, ok := NewCLI().(agent.LaunchEnvProvider)
		if !ok {
			t.Fatal("expected cliAdapter to implement agent.LaunchEnvProvider")
		}
		extra, unset := envProv.LaunchEnv(agent.RuntimeDeps{ConfigHomeOverride: dir})
		if extra[envKeyAPIKey] != "AIzaSyTestAntigravityKey01234567890123" || extra[envKeyBaseURL] != "https://gw.example.com" || len(unset) != 0 {
			t.Fatalf("LaunchEnv = (extra=%+v, unset=%v)", extra, unset)
		}
		// Verbatim save: DefaultBaseURL is also preserved in .agent-onboard.env.
		if _, err := w.Write(config.WriteOptions{APIKey: "AIzaSyTestAntigravityKey01234567890123", BaseURL: DefaultBaseURL}); err != nil {
			t.Fatalf("Write(default URL): %v", err)
		}
		envRaw, _ := os.ReadFile(w.envPath())
		if !strings.Contains(string(envRaw), DefaultBaseURL) {
			t.Fatalf("expected DefaultBaseURL saved verbatim in .agent-onboard.env, got:\n%s", string(envRaw))
		}
		if prep, err := w.PrepareOfficialLogin(); err != nil || len(prep.WrittenPaths) == 0 {
			t.Fatalf("PrepareOfficialLogin = (%+v, %v)", prep, err)
		}
		if _, err := os.Stat(w.envPath()); !os.IsNotExist(err) {
			t.Fatalf("expected .agent-onboard.env removed, err=%v", err)
		}
		if extraAfter, _ := envProv.LaunchEnv(agent.RuntimeDeps{ConfigHomeOverride: dir}); len(extraAfter) != 0 {
			t.Fatalf("expected empty LaunchEnv after PrepareOfficialLogin, got %+v", extraAfter)
		}
		var m map[string]any
		raw, _ := os.ReadFile(settingsFile)
		_ = json.Unmarshal(raw, &m)
		if _, has := m["modelProvider"]; has || m["colorScheme"] != "dark" {
			t.Fatalf("unexpected settings after PrepareOfficialLogin: %+v", m)
		}
		if err := w.Restore(config.RestoreOptions{Force: true}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		restored, _ := os.ReadFile(settingsFile)
		if strings.TrimSpace(string(restored)) != orig {
			t.Fatalf("Restore mismatch: content=%q", string(restored))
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
}

func TestAntigravityPresetsAndOnboardingBackupRestore(t *testing.T) {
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

	// Re-apply then Restore -> backup-agent-onboard restores settings.json and deletes cache/onboarding.json.
	if _, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws, Managed: res2.ManagedPresets}); err != nil {
		t.Fatalf("re-apply presets: %v", err)
	}
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "cache", onboardingFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected cache/onboarding.json deleted on Restore, err=%v", err)
	}
	finalSet, _ := os.ReadFile(filepath.Join(cfgDir, settingsFileName))
	if strings.Contains(string(finalSet), `"notifications"`) || !strings.Contains(string(finalSet), `keep.dir`) {
		t.Fatalf("expected settings.json restored to original user state, got: %s", string(finalSet))
	}
}

func TestAntigravityNonForceRestoreClearsRoutingKeysAndPrepOfficialLogin(t *testing.T) {
	t.Run("NoInitialSettingsFile", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))

		dir := t.TempDir()
		w := NewWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			APIKey:  "AIzaSyRestoreNoInit01234567890123456",
			BaseURL: "https://gw.example.com",
			Model:   "gemini-2.5-pro",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore(Force=false): %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, settingsFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected settings.json removed on non-force restore, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, envFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected .agent-onboard.env removed on non-force restore, stat err=%v", err)
		}
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth: %v", err)
		}
		if st.State != config.CredUnconfigured {
			t.Fatalf("InspectAuth state = %q (conflict=%q), want %q", st.State, st.ConflictReason, config.CredUnconfigured)
		}
	})

	t.Run("ExistingSettingsPreservesUserKeys", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))

		dir := t.TempDir()
		initSettings := "{\n  \"trustedWorkspaces\": [\"D:\\\\keep\"]\n}\n"
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(initSettings), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			APIKey:  "AIzaSyRestoreKeepUser012345678901234",
			BaseURL: DefaultBaseURL,
			Model:   "gemini-2.5-pro",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore(Force=false): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, settingsFileName))
		if err != nil {
			t.Fatalf("read restored settings.json: %v", err)
		}
		got := string(raw)
		if strings.Contains(got, `"modelProvider"`) || strings.Contains(got, `"model"`) {
			t.Fatalf("expected modelProvider and model removed on non-force restore, got:\n%s", got)
		}
		if !strings.Contains(got, `D:\\keep`) {
			t.Fatalf("expected user trustedWorkspaces preserved, got:\n%s", got)
		}
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth: %v", err)
		}
		if st.State == config.CredConflict {
			t.Fatalf("InspectAuth must not report CredConflict after restore: %+v", st)
		}
	})

	t.Run("PrepareOfficialLoginRestoresInitialModelProvider", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }))

		dir := t.TempDir()
		initSettings := "{\n  \"modelProvider\": \"gemini\",\n  \"trustedWorkspaces\": [\"D:\\\\keep\"]\n}\n"
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(initSettings), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewWriter(dir)
		if _, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN"}); err != nil {
			t.Fatalf("ApplyPresets: %v", err)
		}
		if _, err := w.PrepareOfficialLogin(); err != nil {
			t.Fatalf("PrepareOfficialLogin: %v", err)
		}
		midRaw, _ := os.ReadFile(filepath.Join(dir, settingsFileName))
		if strings.Contains(string(midRaw), `"modelProvider"`) {
			t.Fatalf("expected PrepareOfficialLogin to clear modelProvider, got:\n%s", string(midRaw))
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore(Force=false): %v", err)
		}
		finalRaw, err := os.ReadFile(filepath.Join(dir, settingsFileName))
		if err != nil {
			t.Fatalf("read restored settings.json: %v", err)
		}
		got := string(finalRaw)
		if !strings.Contains(got, `"modelProvider": "gemini"`) || !strings.Contains(got, `D:\\keep`) {
			t.Fatalf("expected initial modelProvider and user key restored, got:\n%s", got)
		}
		if strings.Contains(got, `"notifications"`) {
			t.Fatalf("expected managed preset removed on restore, got:\n%s", got)
		}
	})
}

func TestAntigravityAdapterMetaAndLookupEnv(t *testing.T) {
	adapter := NewCLI()
	meta := adapter.Meta()
	foundBackup := false
	for _, d := range meta.ExcludedDirNames {
		if d == config.BackupDirName {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("Meta().ExcludedDirNames missing %q: %v", config.BackupDirName, meta.ExcludedDirNames)
	}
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
	gotBak, err := os.ReadFile(filepath.Join(dir, config.BackupDirName, settingsFileName+".corrupt"))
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
