package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestCodexInspectAuthStates(t *testing.T) {
	t.Run("unconfigured", func(t *testing.T) {
		st, err := NewCodexWriter(t.TempDir()).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredUnconfigured || st.OAuthPresent || st.KeyConfigured {
			t.Fatalf("got %+v, want unconfigured", st)
		}
	})

	t.Run("official_oauth_chatgpt_no_secret_leak", func(t *testing.T) {
		dir := t.TempDir()
		secretAcc := "eyJhbGciOiJSUzI1NiJ9.secret-access"
		secretRef := "rt_secret_refresh_token"
		auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"` + secretAcc + `","refresh_token":"` + secretRef + `"}}`
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(auth), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewCodexWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredOfficialOAuth || !st.OAuthPresent || st.KeyConfigured {
			t.Fatalf("got %+v, want official_oauth", st)
		}
		raw, _ := json.Marshal(st)
		if strings.Contains(string(raw), secretAcc) || strings.Contains(string(raw), secretRef) {
			t.Fatalf("AuthStatus leaked OAuth secret: %s", string(raw))
		}
	})

	t.Run("write_isolates_apikey_preserving_oauth_in_auth_json", func(t *testing.T) {
		dir := t.TempDir()
		auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"live-oauth-token"}}`
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(auth), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://relay.example.com/v1",
			APIKey:   "sk-codex-test-key",
			Model:    "gpt-5-codex",
			TargetOS: "linux",
		}); err != nil {
			t.Fatalf("Write() error = %v", err)
		}
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredAPIKey || !st.OAuthPresent || !st.KeyConfigured {
			t.Fatalf("got %+v, want api_key with oauth_present=true (physically isolated)", st)
		}
		gotAuth, _ := os.ReadFile(filepath.Join(dir, authFileName))
		if string(gotAuth) != auth {
			t.Fatalf("auth.json must remain untouched by Write()")
		}
	})

	t.Run("auth_json_openai_api_key_ignored_no_legacy_fallback", func(t *testing.T) {
		dir := t.TempDir()
		auth := `{"auth_mode":"chatgpt","OPENAI_API_KEY":"sk-legacy-ignored","tokens":{"access_token":"oauth-tok"}}`
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(auth), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewCodexWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredOfficialOAuth || !st.OAuthPresent || st.KeyConfigured {
			t.Fatalf("got %+v, want official_oauth (zero legacy auth.json key fallback)", st)
		}
	})

	t.Run("conflict_oauth_with_custom_provider_or_api_openai_base_url", func(t *testing.T) {
		cases := []struct {
			name string
			toml string
		}{
			{
				name: "custom_provider",
				toml: "model_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\n",
			},
			{
				name: "api_openai_base_url_not_exempt",
				toml: "model_provider = \"openai\"\n[model_providers.openai]\nbase_url = \"https://api.openai.com/v1\"\n",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(tc.toml), 0o600); err != nil {
					t.Fatal(err)
				}
				st, err := NewCodexWriter(dir).InspectAuth()
				if err != nil {
					t.Fatalf("InspectAuth() error = %v", err)
				}
				if st.State != config.CredConflict || st.ConflictReason == "" {
					t.Fatalf("got %+v, want conflict", st)
				}
			})
		}
	})

	t.Run("chatgpt_base_url_exempt_from_conflict", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := "model_provider = \"openai\"\n[model_providers.openai]\nbase_url = \"https://chatgpt.com/backend-api/codex\"\n"
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewCodexWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredOfficialOAuth {
			t.Fatalf("got %+v, want official_oauth", st)
		}
	})

	t.Run("adapter_detect_official_oauth_sets_configured", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		a := New()
		det, err := a.Detect(context.Background(), agent.RuntimeDeps{
			ConfigHomeOverride: dir,
			LookToolFn:         func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}, nil)
		if err != nil {
			t.Fatalf("Detect() error = %v", err)
		}
		if !det.Configured {
			t.Fatalf("expected Detect().Configured = true for official_oauth")
		}
	})

	t.Run("top_level_openai_base_url_and_unreferenced_custom_and_direct_api_key", func(t *testing.T) {
		// 1. Top-level openai_base_url with OAuth -> CredConflict
		dir1 := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir1, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir1, configFileName), []byte("openai_base_url = \"https://relay.example.com/v1\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, err := NewCodexWriter(dir1).InspectAuth(); err != nil || st.State != config.CredConflict {
			t.Fatalf("top-level openai_base_url + OAuth: got %+v err=%v, want conflict", st, err)
		}

		// 2. Unreferenced [model_providers.custom] (no model_provider set) + OAuth -> CredOfficialOAuth (no false conflict)
		dir2 := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir2, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir2, configFileName), []byte("[model_providers.custom]\nbase_url = \"https://old-relay.example.com/v1\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, err := NewCodexWriter(dir2).InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
			t.Fatalf("unreferenced [model_providers.custom] + OAuth: got %+v err=%v, want official_oauth", st, err)
		}

		// 3. auth.json OPENAI_API_KEY without config.toml is read-only compatible -> CredAPIKey
		dir3 := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir3, authFileName), []byte(`{"OPENAI_API_KEY":"sk-direct-openai"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, err := NewCodexWriter(dir3).InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.KeyConfigured {
			t.Fatalf("direct auth.json OPENAI_API_KEY: got %+v err=%v, want api_key", st, err)
		}
	})

	t.Run("manual_config_toml_plus_auth_json_key_empty_model", func(t *testing.T) {
		dir := t.TempDir()
		toml := "model_provider = \"dingji\"\n[model_providers.dingji]\nbase_url = \"https://dingjiai.com/v1\"\nwire_api = \"responses\"\n"
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(`{"OPENAI_API_KEY":"sk-manual-dingji"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		w.LookupEnv = func(string) string { return "" }
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredAPIKey || !st.KeyConfigured || st.BaseURL != "https://dingjiai.com/v1" || st.Model != "" {
			t.Fatalf("got %+v, want CredAPIKey with BaseURL and empty Model", st)
		}
		live, err := w.ReadLiveProfile()
		if err != nil || live == nil || live.APIKey != "sk-manual-dingji" || live.BaseURL != "https://dingjiai.com/v1" {
			t.Fatalf("ReadLiveProfile() = %+v, err=%v", live, err)
		}
		cur, err := w.ReadCurrent()
		if err != nil || cur == nil || cur.APIKey != "sk-manual-dingji" || cur.BaseURL != "https://dingjiai.com/v1" || cur.Model != "" {
			t.Fatalf("ReadCurrent() with empty model = %+v, err=%v", cur, err)
		}
	})

	t.Run("isolated_env_key_with_requires_openai_auth_false_and_oauth", func(t *testing.T) {
		dir := t.TempDir()
		toml := "model_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\nenv_key = \"MY_CUSTOM_CODEX_KEY\"\nrequires_openai_auth = false\n"
		if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, authFileName), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(dir)
		w.LookupEnv = func(k string) string {
			if k == "MY_CUSTOM_CODEX_KEY" {
				return "sk-from-env-key"
			}
			return ""
		}
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredAPIKey || !st.KeyConfigured || !st.OAuthPresent {
			t.Fatalf("got %+v, want physically isolated CredAPIKey with OAuthPresent=true", st)
		}
		live, err := w.ReadLiveProfile()
		if err != nil || live == nil || live.APIKey != "sk-from-env-key" {
			t.Fatalf("ReadLiveProfile() = %+v, err=%v", live, err)
		}
	})
}
