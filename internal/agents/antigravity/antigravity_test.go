package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func isolateAntigravityHooks(t *testing.T, oauthPresent bool, envMap map[string]string) {
	t.Helper()
	origKeyring := checkKeyringFn
	origLookup := lookupEnvFn
	origProject := projectPlatformEnvHook
	t.Cleanup(func() {
		checkKeyringFn = origKeyring
		lookupEnvFn = origLookup
		projectPlatformEnvHook = origProject
	})
	checkKeyringFn = func(string) bool { return oauthPresent }
	lookupEnvFn = func(key string) (string, bool) {
		if envMap == nil {
			return "", false
		}
		v, ok := envMap[key]
		return v, ok
	}
	projectPlatformEnvHook = func(_, _, _ string, _ bool) error { return nil }
}

func TestAntigravityWriterFourStateInspectAuth(t *testing.T) {
	t.Run("unconfigured", func(t *testing.T) {
		isolateAntigravityHooks(t, false, nil)
		w := NewWriter(t.TempDir())
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredUnconfigured || st.OAuthPresent || st.KeyConfigured {
			t.Fatalf("InspectAuth = (%+v, %v), want unconfigured", st, err)
		}
	})

	t.Run("official_oauth_ignores_stray_api_key", func(t *testing.T) {
		isolateAntigravityHooks(t, true, map[string]string{envKeyAPIKey: "AIzaSyStrayEnvKey012345678901234567890"})
		w := NewWriter(t.TempDir())
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("InspectAuth = (%+v, %v), want official_oauth", st, err)
		}
	})

	t.Run("conflict_provider_without_key", func(t *testing.T) {
		isolateAntigravityHooks(t, true, nil)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"modelProvider":"gemini"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewWriter(dir)
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredConflict || !st.OAuthPresent || st.ConflictReason == "" {
			t.Fatalf("InspectAuth = (%+v, %v), want conflict with OAuthPresent=true", st, err)
		}
	})

	t.Run("api_key_with_oauth_present_for_instant_switch", func(t *testing.T) {
		isolateAntigravityHooks(t, true, nil)
		dir := t.TempDir()
		w := NewWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			APIKey:  "AIzaSyTestAntigravityKey01234567890123",
			BaseURL: "https://gw.example.com",
			Model:   "gemini-2.5-pro",
		}); err != nil {
			t.Fatalf("Write: %v", err)
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredAPIKey || !st.OAuthPresent || !st.KeyConfigured {
			t.Fatalf("InspectAuth = (%+v, %v), want api_key with OAuthPresent=true", st, err)
		}
	})
}

func TestAntigravityWriterPreservesSettingsAndRoundTripsOfficialLogin(t *testing.T) {
	var syncCalls []bool
	isolateAntigravityHooks(t, true, nil)
	projectPlatformEnvHook = func(_, _, _ string, isRestore bool) error {
		syncCalls = append(syncCalls, isRestore)
		return nil
	}

	dir := t.TempDir()
	settingsFile := filepath.Join(dir, settingsFileName)
	origSettings := `{"$schema":"https://antigravity.google/schemas/v1/settings.json","colorScheme":"dark"}`
	if err := os.WriteFile(settingsFile, []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		APIKey:  "AIzaSyTestAntigravityKey01234567890123",
		BaseURL: "https://gw.example.com/custom",
		Model:   "gemini-2.5-pro",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Verify settings.json preserves existing keys and adds modelProvider + model.
	raw, err := os.ReadFile(settingsFile)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["colorScheme"] != "dark" || m["modelProvider"] != "gemini" || m["model"] != "gemini-2.5-pro" {
		t.Fatalf("unexpected settings.json after Write: %+v", m)
	}

	// PrepareOfficialLogin removes modelProvider and .agent-onboard.env, keeping colorScheme.
	prepRes, err := w.PrepareOfficialLogin()
	if err != nil || len(prepRes.WrittenPaths) == 0 {
		t.Fatalf("PrepareOfficialLogin = (%+v, %v)", prepRes, err)
	}
	if _, statErr := os.Stat(w.envPath()); !os.IsNotExist(statErr) {
		t.Fatalf("expected .agent-onboard.env removed after PrepareOfficialLogin, statErr=%v", statErr)
	}
	rawAfter, _ := os.ReadFile(settingsFile)
	m = nil
	_ = json.Unmarshal(rawAfter, &m)
	if _, hasProvider := m["modelProvider"]; hasProvider || m["colorScheme"] != "dark" {
		t.Fatalf("unexpected settings.json after PrepareOfficialLogin: %+v", m)
	}

	// Restore brings back original settings.json and calls platform sync with isRestore=true.
	if err := w.Restore(config.RestoreOptions{Force: true}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, _ := os.ReadFile(settingsFile)
	if strings.TrimSpace(string(restored)) != origSettings {
		t.Fatalf("settings.json after Restore = %q, want %q", string(restored), origSettings)
	}
	if len(syncCalls) < 3 || !syncCalls[len(syncCalls)-1] {
		t.Fatalf("expected platform sync calls ending with isRestore=true, got %v", syncCalls)
	}
}

func TestSyncUnixAntigravityRCFenceSecretFreeRoundTrip(t *testing.T) {
	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	initial := "export EDITOR=vim\n"
	if err := os.WriteFile(zshrc, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(home, ".gemini", "antigravity-cli", envFileName)
	if err := syncUnixAntigravityRCFence(home, "darwin", "/bin/zsh", envPath, true); err != nil {
		t.Fatalf("add fence: %v", err)
	}
	got, _ := os.ReadFile(zshrc)
	text := string(got)
	if !strings.Contains(text, unixRCFenceBegin) || !strings.Contains(text, `.agent-onboard.env`) {
		t.Fatalf("missing fence in .zshrc: %q", text)
	}
	if strings.Contains(text, "AIza") {
		t.Fatalf("RC fence must never contain secrets: %q", text)
	}
	if err := syncUnixAntigravityRCFence(home, "darwin", "/bin/zsh", envPath, false); err != nil {
		t.Fatalf("strip fence: %v", err)
	}
	after, _ := os.ReadFile(zshrc)
	if string(after) != initial {
		t.Fatalf(".zshrc after strip = %q, want %q", string(after), initial)
	}
}

func TestSelectModel(t *testing.T) {
	got, isFallback := SelectModel([]string{
		"models/imagen-3.0-generate-002",
		"models/gemini-2.0-flash",
		"models/gemini-2.5-flash",
		"models/gemini-2.5-pro",
		"models/gemini-3.0-pro-preview",
		"models/veo-2.0",
	})
	if isFallback || got != "gemini-3.0-pro-preview" {
		t.Fatalf("SelectModel = (%q, %v), want (gemini-3.0-pro-preview, false)", got, isFallback)
	}
}
