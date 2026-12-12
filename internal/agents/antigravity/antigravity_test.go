package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestAntigravityWriterFourStateAuthAndContracts(t *testing.T) {
	t.Run("unconfigured_and_contracts", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }, func(_, _, _ string, _ bool) error { return nil }))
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
			func(_, _, _ string, _ bool) error { return nil },
		))
		st, err := NewWriter(t.TempDir()).InspectAuth()
		if err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("InspectAuth = (%+v, %v), want official_oauth", st, err)
		}
	})

	t.Run("conflict_provider_without_key", func(t *testing.T) {
		t.Cleanup(SetTestHooks(func(string) bool { return true }, func(string) (string, bool) { return "", false }, func(_, _, _ string, _ bool) error { return nil }))
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"modelProvider":"gemini"}`), 0o600)
		st, err := NewWriter(dir).InspectAuth()
		if err != nil || st.State != config.CredConflict || !st.OAuthPresent || st.ConflictReason == "" {
			t.Fatalf("InspectAuth = (%+v, %v), want conflict", st, err)
		}
	})

	t.Run("write_prepare_and_restore_roundtrip", func(t *testing.T) {
		var syncCalls []bool
		t.Cleanup(SetTestHooks(func(string) bool { return true }, func(string) (string, bool) { return "", false }, func(_, _, _ string, isRestore bool) error {
			syncCalls = append(syncCalls, isRestore)
			return nil
		}))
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
		if prep, err := w.PrepareOfficialLogin(); err != nil || len(prep.WrittenPaths) == 0 {
			t.Fatalf("PrepareOfficialLogin = (%+v, %v)", prep, err)
		}
		if _, err := os.Stat(w.envPath()); !os.IsNotExist(err) {
			t.Fatalf("expected .agent-onboard.env removed, err=%v", err)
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
		if strings.TrimSpace(string(restored)) != orig || len(syncCalls) < 3 || !syncCalls[len(syncCalls)-1] {
			t.Fatalf("Restore mismatch: content=%q syncCalls=%v", string(restored), syncCalls)
		}
	})
}

func TestSyncBaselineEnvAndUnixRCFence(t *testing.T) {
	// 1. End-to-end Write -> CommitFiles -> Restore -> RestoreFiles (deletes backupDir) -> baseline env restore.
	dir := filepath.Join(t.TempDir(), "antigravity-cli")
	reg, proc, broadcasts := map[string]string{envKeyAPIKey: "AIzaSyOrigUserKey01234567890123456789"}, map[string]string{}, 0
	ops := envOps{
		get:       func(k string) (string, bool, error) { v, ok := reg[k]; return v, ok, nil },
		set:       func(k, v string) error { reg[k] = v; return nil },
		del:       func(k string) error { delete(reg, k); return nil },
		setProc:   func(k, v string) { proc[k] = v },
		unsetProc: func(k string) { delete(proc, k) },
		broadcast: func() { broadcasts++ },
	}
	origOps := syncEnvOpsHook
	t.Cleanup(func() { syncEnvOpsHook = origOps })
	t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }, nil))
	syncEnvOpsHook = &ops

	w := NewWriter(dir)
	if _, err := w.Write(config.WriteOptions{APIKey: "AIzaSyManagedNewKey0123456789012345678", BaseURL: "https://gw.example.com"}); err != nil {
		t.Fatalf("Write(custom): %v", err)
	}
	if reg[envKeyAPIKey] != "AIzaSyManagedNewKey0123456789012345678" || reg[envKeyBaseURL] != "https://gw.example.com" || proc[envKeyAPIKey] == "" || broadcasts != 1 {
		t.Fatalf("active Write env sync failed: reg=%+v proc=%+v broadcasts=%d", reg, proc, broadcasts)
	}
	if _, err := os.Stat(filepath.Join(w.BackupDir(), baselineFileName)); err != nil {
		t.Fatalf("expected env_baseline.json persisted in backupDir, err=%v", err)
	}

	// Switching to official default URL clears GOOGLE_GEMINI_BASE_URL.
	if _, err := w.Write(config.WriteOptions{APIKey: "AIzaSyManagedNewKey0123456789012345678", BaseURL: DefaultBaseURL}); err != nil {
		t.Fatalf("Write(default): %v", err)
	}
	if _, hasURL := reg[envKeyBaseURL]; hasURL {
		t.Fatalf("default URL should clear GOOGLE_GEMINI_BASE_URL: reg=%+v", reg)
	}

	// Restore deletes backupDir via config.RestoreFiles AND still restores pre-takeover env vars from preloaded baseline.
	if err := w.Restore(config.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected backupDir removed by RestoreFiles, err=%v", err)
	}
	if reg[envKeyAPIKey] != "AIzaSyOrigUserKey01234567890123456789" {
		t.Fatalf("expected original GEMINI_API_KEY restored after RestoreFiles deleted backupDir, got reg=%+v", reg)
	}
	if _, hasURL := reg[envKeyBaseURL]; hasURL {
		t.Fatalf("expected GOOGLE_GEMINI_BASE_URL absent after Restore, got reg=%+v", reg)
	}

	// 2. Unix shell RC secret-free fence round-trip via shared install.SyncUnixRCFence.
	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	_ = os.WriteFile(zshrc, []byte("export EDITOR=vim\n"), 0o644)
	body := `[ -f "$HOME/.gemini/antigravity-cli/.agent-onboard.env" ] && . "$HOME/.gemini/antigravity-cli/.agent-onboard.env"`
	if err := install.SyncUnixRCFence(home, "darwin", "/bin/zsh", unixRCFenceBegin, unixRCFenceEnd, body); err != nil {
		t.Fatalf("add RC fence: %v", err)
	}
	got, _ := os.ReadFile(zshrc)
	if !strings.Contains(string(got), unixRCFenceBegin) || strings.Contains(string(got), "AIza") {
		t.Fatalf("unexpected .zshrc with fence: %q", string(got))
	}
	if err := install.SyncUnixRCFence(home, "darwin", "/bin/zsh", unixRCFenceBegin, unixRCFenceEnd, ""); err != nil {
		t.Fatalf("strip RC fence: %v", err)
	}
	if after, _ := os.ReadFile(zshrc); string(after) != "export EDITOR=vim\n" {
		t.Fatalf(".zshrc after strip = %q", string(after))
	}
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
	restore := SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }, func(string, string, string, bool) error { return nil })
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
		reg, proc := map[string]string{}, map[string]string{}
		ops := envOps{
			get:       func(k string) (string, bool, error) { v, ok := reg[k]; return v, ok, nil },
			set:       func(k, v string) error { reg[k] = v; return nil },
			del:       func(k string) error { delete(reg, k); return nil },
			setProc:   func(k, v string) { proc[k] = v },
			unsetProc: func(k string) { delete(proc, k) },
			broadcast: func() {},
		}
		origOps := syncEnvOpsHook
		t.Cleanup(func() { syncEnvOpsHook = origOps })
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(k string) (string, bool) { v, ok := proc[k]; return v, ok }, nil))
		syncEnvOpsHook = &ops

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
		reg, proc := map[string]string{}, map[string]string{}
		ops := envOps{
			get:       func(k string) (string, bool, error) { v, ok := reg[k]; return v, ok, nil },
			set:       func(k, v string) error { reg[k] = v; return nil },
			del:       func(k string) error { delete(reg, k); return nil },
			setProc:   func(k, v string) { proc[k] = v },
			unsetProc: func(k string) { delete(proc, k) },
			broadcast: func() {},
		}
		origOps := syncEnvOpsHook
		t.Cleanup(func() { syncEnvOpsHook = origOps })
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(k string) (string, bool) { v, ok := proc[k]; return v, ok }, nil))
		syncEnvOpsHook = &ops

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
		t.Cleanup(SetTestHooks(func(string) bool { return false }, func(string) (string, bool) { return "", false }, func(string, string, string, bool) error { return nil }))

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
