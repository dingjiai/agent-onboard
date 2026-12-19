package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudeInspectAuthStates(t *testing.T) {
	t.Run("unconfigured", func(t *testing.T) {
		w := NewClaudeWriter(t.TempDir())
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredUnconfigured || st.OAuthPresent || st.KeyConfigured {
			t.Fatalf("got %+v, want unconfigured", st)
		}
	})

	t.Run("official_oauth_credentials_file_no_secret_leak", func(t *testing.T) {
		dir := t.TempDir()
		secretAcc := "sk-ant-oat01-super-secret-access-token"
		secretRef := "sk-ant-ort01-super-secret-refresh-token"
		cred := `{"claudeAiOauth":{"accessToken":"` + secretAcc + `","refreshToken":"` + secretRef + `","expiresAt":1893456000000}}`
		if err := os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(cred), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewClaudeWriter(dir)
		st, err := w.InspectAuth()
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

	t.Run("logout_hollow_credentials_file", func(t *testing.T) {
		dir := t.TempDir()
		cred := `{"claudeAiOauth":{"accessToken":"","refreshToken":"   ","expiresAt":0}}`
		if err := os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(cred), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewClaudeWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredUnconfigured || st.OAuthPresent {
			t.Fatalf("got %+v, want unconfigured for hollow credentials", st)
		}
	})

	t.Run("official_oauth_env_setup_token", func(t *testing.T) {
		dir := t.TempDir()
		settings := `{"env":{"CLAUDE_CODE_OAUTH_TOKEN":"oat-setup-token-secret"}}`
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewClaudeWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("got %+v, want official_oauth", st)
		}
	})

	t.Run("cross_platform_oauth_account_fallback", func(t *testing.T) {
		dir := t.TempDir()
		w := NewClaudeWriter(dir)
		w.StatePath = filepath.Join(dir, stateFileName)
		for _, emptyPayload := range []string{
			`{"oauthAccount":{}}`,
			`{"oauthAccount":{"emailAddress":"   ","accountUuid":""}}`,
			`{"oauthAccount":null}`,
		} {
			if err := os.WriteFile(w.StatePath, []byte(emptyPayload), 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := w.InspectAuth()
			if err != nil || st.State != config.CredUnconfigured || st.OAuthPresent {
				t.Fatalf("payload %s: got %+v, err=%v, want unconfigured", emptyPayload, st, err)
			}
		}
		if err := os.WriteFile(w.StatePath, []byte(`{"oauthAccount":{"emailAddress":"user@example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("non-empty oauthAccount: got %+v, err=%v, want official_oauth", st, err)
		}
	})

	t.Run("direct_anthropic_api_key_without_base_url_or_model", func(t *testing.T) {
		dir := t.TempDir()
		w := NewClaudeWriter(dir)
		w.StatePath = filepath.Join(dir, stateFileName)
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"env":{"ANTHROPIC_API_KEY":"sk-ant-direct-123"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredAPIKey || !st.KeyConfigured {
			t.Fatalf("direct API key: got %+v, err=%v, want api_key", st, err)
		}
	})

	t.Run("api_key_complete", func(t *testing.T) {
		dir := t.TempDir()
		settings := `{"model":"claude-sonnet-4-5","env":{"ANTHROPIC_BASE_URL":"https://relay.example.com","ANTHROPIC_API_KEY":"sk-ant-test-key"}}`
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := NewClaudeWriter(dir).InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth() error = %v", err)
		}
		if st.State != config.CredAPIKey || !st.KeyConfigured || st.OAuthPresent || st.BaseURL != "https://relay.example.com" || st.Model != "claude-sonnet-4-5" {
			t.Fatalf("got %+v, want api_key", st)
		}
	})

	t.Run("conflict_oauth_with_base_url_or_auth_token", func(t *testing.T) {
		for _, settings := range []string{
			`{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com"}}`,
			`{"env":{"ANTHROPIC_AUTH_TOKEN":"bearer-secret"}}`,
		} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"oat-valid"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(settings), 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := NewClaudeWriter(dir).InspectAuth()
			if err != nil {
				t.Fatalf("InspectAuth() error = %v", err)
			}
			if st.State != config.CredConflict || !st.OAuthPresent || st.ConflictReason == "" {
				t.Fatalf("settings=%s: got %+v, want conflict", settings, st)
			}
		}
	})

	t.Run("adapter_detect_and_conflict_env_vars", func(t *testing.T) {
		a := New()
		meta := a.Meta()
		for _, want := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
			if !slices.Contains(meta.ConflictEnvVars, want) {
				t.Fatalf("ConflictEnvVars = %v, missing %s", meta.ConflictEnvVars, want)
			}
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"oat-valid"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		deps := agent.RuntimeDeps{
			ConfigHomeOverride: dir,
			TargetOS:           "linux",
			LookToolFn:         func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
		det, err := a.Detect(context.Background(), deps, nil)
		if err != nil {
			t.Fatalf("Detect() error = %v", err)
		}
		if !det.Configured {
			t.Fatalf("expected Detect().Configured = true for official_oauth")
		}
	})

	t.Run("env_and_primary_api_key_read_only_compat_and_empty_model", func(t *testing.T) {
		dir := t.TempDir()
		w := NewClaudeWriter(dir)
		w.StatePath = filepath.Join(dir, stateFileName)
		w.LookupEnv = func(k string) string {
			switch k {
			case "ANTHROPIC_AUTH_TOKEN":
				return "sk-bearer-env"
			case "ANTHROPIC_BASE_URL":
				return "https://relay.anthropic.test"
			default:
				return ""
			}
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredAPIKey || !st.KeyConfigured || st.BaseURL != "https://relay.anthropic.test" {
			t.Fatalf("env fallback InspectAuth() = %+v, err=%v", st, err)
		}
		cur, err := w.ReadCurrent()
		if err != nil || cur == nil || cur.APIKey != "sk-bearer-env" || cur.AuthMode != config.AuthModeBearer || cur.Model != "" {
			t.Fatalf("env fallback ReadCurrent() = %+v, err=%v", cur, err)
		}

		// .claude.json primaryApiKey fallback with default official Anthropic Base URL
		dir2 := t.TempDir()
		w2 := NewClaudeWriter(dir2)
		w2.StatePath = filepath.Join(dir2, stateFileName)
		w2.LookupEnv = func(string) string { return "" }
		if err := os.WriteFile(w2.StatePath, []byte(`{"primaryApiKey":"sk-ant-primary-json"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st2, err := w2.InspectAuth()
		if err != nil || st2.State != config.CredAPIKey || !st2.KeyConfigured {
			t.Fatalf("primaryApiKey InspectAuth() = %+v, err=%v", st2, err)
		}
		live2, err := w2.ReadLiveProfile()
		if err != nil || live2 == nil || live2.APIKey != "sk-ant-primary-json" || live2.BaseURL != "https://api.anthropic.com" {
			t.Fatalf("primaryApiKey ReadLiveProfile() = %+v, err=%v", live2, err)
		}
	})

	t.Run("conflict_oauth_with_env_vars_and_primary_api_key_guard", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			env  map[string]string
			want string
		}{
			{"api_key_only", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-env"}, "ANTHROPIC_API_KEY"},
			{"auth_token_only", map[string]string{"ANTHROPIC_AUTH_TOKEN": "tok-env"}, "ANTHROPIC_AUTH_TOKEN"},
			{"base_url_only", map[string]string{"ANTHROPIC_BASE_URL": "https://relay.example.com"}, "ANTHROPIC_BASE_URL"},
			{"both_key_and_base_url", map[string]string{"ANTHROPIC_API_KEY": "sk-ant-env", "ANTHROPIC_BASE_URL": "https://relay.example.com"}, "ANTHROPIC_API_KEY"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"oat-valid"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				w := NewClaudeWriter(dir)
				w.StatePath = filepath.Join(dir, stateFileName)
				w.LookupEnv = func(k string) string { return tc.env[k] }
				st, err := w.InspectAuth()
				if err != nil || st.State != config.CredConflict || !st.OAuthPresent || !strings.Contains(st.ConflictReason, tc.want) {
					t.Fatalf("%s: got %+v err=%v, want CredConflict mentioning %s", tc.name, st, err, tc.want)
				}
			})
		}

		// .claude.json primaryApiKey with fileOAuth (no settings.json, no env vars) must NOT trigger unresolvable CredConflict.
		dirPK := t.TempDir()
		wPK := NewClaudeWriter(dirPK)
		wPK.StatePath = filepath.Join(dirPK, stateFileName)
		wPK.LookupEnv = func(string) string { return "" }
		if err := os.WriteFile(wPK.StatePath, []byte(`{"oauthAccount":{"emailAddress":"user@example.com"},"primaryApiKey":"sk-ant-stale"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if st, err := wPK.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth || !st.OAuthPresent {
			t.Fatalf("oauthAccount + primaryApiKey: got %+v err=%v, want CredOfficialOAuth", st, err)
		}
	})

	t.Run("keychain_hook_and_env_model_and_prepare_official_env_warning", func(t *testing.T) {
		defer SetKeychainTestHook(func(string) bool { return true })()
		dir := t.TempDir()
		w := NewClaudeWriter(dir)
		w.StatePath = filepath.Join(dir, stateFileName)
		w.LookupEnv = func(k string) string {
			switch k {
			case "ANTHROPIC_MODEL":
				return "claude-sonnet-4-6"
			case "ANTHROPIC_API_KEY":
				return "sk-env-conflict"
			}
			return ""
		}
		st, err := w.InspectAuth()
		if err != nil || st.State != config.CredConflict || !st.OAuthPresent || st.Model != "claude-sonnet-4-6" {
			t.Fatalf("expected keychain OAuth + env conflict + OS ANTHROPIC_MODEL, got st=%+v err=%v", st, err)
		}
		prep, err := w.PrepareOfficialLogin()
		if err != nil || len(prep.Warnings) == 0 || !strings.Contains(prep.Warnings[0], "ANTHROPIC_API_KEY") {
			t.Fatalf("expected PrepareOfficialLogin env conflict warning even without settings.json, got prep=%+v err=%v", prep, err)
		}
	})

	t.Run("symmetric_floor_conflicts_for_cloud_switches_skip_auth_and_top_keys", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			settings string
			wantKey  string
		}{
			{"api_key_helper", `{"apiKeyHelper":"/usr/bin/key.sh"}`, "apiKeyHelper"},
			{"api_base_url", `{"apiBaseUrl":"https://legacy.example.com"}`, "apiBaseUrl"},
			{"use_gateway", `{"env":{"CLAUDE_CODE_USE_GATEWAY":"1"}}`, "CLAUDE_CODE_USE_GATEWAY"},
			{"use_mantle", `{"env":{"CLAUDE_CODE_USE_MANTLE":"true"}}`, "CLAUDE_CODE_USE_MANTLE"},
			{"skip_bedrock_auth", `{"env":{"CLAUDE_CODE_SKIP_BEDROCK_AUTH":"1"}}`, "CLAUDE_CODE_SKIP_BEDROCK_AUTH"},
		} {
			t.Run("oauth_with_"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				_ = os.WriteFile(filepath.Join(dir, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"oat-valid"}}`), 0o600)
				_ = os.WriteFile(filepath.Join(dir, settingsFileName), []byte(tc.settings), 0o600)
				w := NewClaudeWriter(dir)
				w.StatePath = filepath.Join(dir, stateFileName)
				w.LookupEnv = func(string) string { return "" }
				st, err := w.InspectAuth()
				if err != nil || st.State != config.CredConflict || !strings.Contains(st.ConflictReason, tc.wantKey) {
					t.Fatalf("InspectAuth(%s + OAuth) = (%+v, %v), want CredConflict mentioning %s", tc.name, st, err, tc.wantKey)
				}
				if _, err := w.PrepareOfficialLogin(); err != nil {
					t.Fatalf("PrepareOfficialLogin(%s): %v", tc.name, err)
				}
				if stAfter, err := w.InspectAuth(); err != nil || stAfter.State != config.CredOfficialOAuth {
					t.Fatalf("InspectAuth after PrepareOfficialLogin(%s) = (%+v, %v), want CredOfficialOAuth", tc.name, stAfter, err)
				}
			})
		}

		// Complete API Key + CLAUDE_CODE_USE_GATEWAY -> CredConflict before Write, CredAPIKey after Write.
		dirAPI := t.TempDir()
		_ = os.WriteFile(filepath.Join(dirAPI, settingsFileName), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com","ANTHROPIC_AUTH_TOKEN":"tok-1","CLAUDE_CODE_USE_GATEWAY":"1"}}`), 0o600)
		wAPI := NewClaudeWriter(dirAPI)
		wAPI.StatePath = filepath.Join(dirAPI, stateFileName)
		wAPI.LookupEnv = func(string) string { return "" }
		if st, err := wAPI.InspectAuth(); err != nil || st.State != config.CredConflict || !strings.Contains(st.ConflictReason, "CLAUDE_CODE_USE_GATEWAY") {
			t.Fatalf("InspectAuth(API key + USE_GATEWAY) = (%+v, %v), want CredConflict", st, err)
		}
		if _, err := wAPI.Write(config.WriteOptions{BaseURL: "https://relay.example.com", APIKey: "tok-1", Model: "claude-sonnet-4-5"}); err != nil {
			t.Fatalf("Write(clean USE_GATEWAY): %v", err)
		}
		if stAfter, err := wAPI.InspectAuth(); err != nil || stAfter.State != config.CredAPIKey {
			t.Fatalf("InspectAuth after Write = (%+v, %v), want CredAPIKey", stAfter, err)
		}

		// Inactive switch values ("0" / "false") and non-routing feature switches must NOT trigger false conflicts.
		dirBenign := t.TempDir()
		_ = os.WriteFile(filepath.Join(dirBenign, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"oat-valid"}}`), 0o600)
		_ = os.WriteFile(filepath.Join(dirBenign, settingsFileName), []byte(`{"env":{"CLAUDE_CODE_USE_BEDROCK":"0","CLAUDE_CODE_SKIP_BEDROCK_AUTH":"false","CLAUDE_CODE_USE_POWERSHELL_TOOL":"1","CLAUDE_CODE_SKIP_PROMPT_HISTORY":"1"}}`), 0o600)
		wBenign := NewClaudeWriter(dirBenign)
		wBenign.StatePath = filepath.Join(dirBenign, stateFileName)
		wBenign.LookupEnv = func(string) string { return "" }
		if st, err := wBenign.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
			t.Fatalf("benign switches must not trigger CredConflict, got (%+v, %v)", st, err)
		}
	})

	t.Run("custom_base_url_never_binds_env_or_primary_api_key_and_pure_env_sets_from_env", func(t *testing.T) {
		dir := t.TempDir()
		w := NewClaudeWriter(dir)
		w.StatePath = filepath.Join(dir, stateFileName)
		if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(w.StatePath, []byte(`{"primaryApiKey":"sk-primary-official"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w.LookupEnv = func(k string) string {
			if k == "ANTHROPIC_API_KEY" || k == "ANTHROPIC_AUTH_TOKEN" {
				return "sk-env-official"
			}
			return ""
		}
		if live, err := w.ReadLiveProfile(); err != nil || live != nil {
			t.Fatalf("custom settings ANTHROPIC_BASE_URL must not bind env/primaryApiKey, got live=%+v err=%v", live, err)
		}

		// Non-canonical official hostnames (custom port, userinfo, plaintext http://) must be rejected;
		// canonical https://api.anthropic.com/v1 still matches SameOrigin (with FromEnv=true for env key).
		for _, tc := range []struct {
			url     string
			wantNil bool
		}{
			{"https://api.anthropic.com:8443/v1", true},
			{"https://user@api.anthropic.com/v1", true},
			{"http://api.anthropic.com", true},
			{"https://api.anthropic.com/v1", false},
		} {
			d := t.TempDir()
			wc := NewClaudeWriter(d)
			wc.StatePath = filepath.Join(d, stateFileName)
			if err := os.WriteFile(filepath.Join(d, settingsFileName), []byte(`{"env":{"ANTHROPIC_BASE_URL":"`+tc.url+`"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			wc.LookupEnv = func(k string) string {
				if k == "ANTHROPIC_API_KEY" {
					return "sk-env-official"
				}
				return ""
			}
			got, err := wc.ReadLiveProfile()
			if err != nil || (got == nil) != tc.wantNil || (!tc.wantNil && !got.FromEnv) {
				t.Fatalf("ANTHROPIC_BASE_URL=%q: got (%+v, %v), wantNil=%v", tc.url, got, err, tc.wantNil)
			}
		}

		// Custom env ANTHROPIC_BASE_URL must not bind .claude.json primaryApiKey either.
		dir2 := t.TempDir()
		w2 := NewClaudeWriter(dir2)
		w2.StatePath = filepath.Join(dir2, stateFileName)
		if err := os.WriteFile(w2.StatePath, []byte(`{"primaryApiKey":"sk-primary-official"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		w2.LookupEnv = func(k string) string {
			if k == "ANTHROPIC_BASE_URL" {
				return "https://relay.example.com"
			}
			return ""
		}
		if live2, err := w2.ReadLiveProfile(); err != nil || live2 != nil {
			t.Fatalf("custom env ANTHROPIC_BASE_URL must not bind primaryApiKey, got live=%+v err=%v", live2, err)
		}

		// Pure OS env key sets FromEnv=true so vault snapshot skips it.
		wEnv := NewClaudeWriter(t.TempDir())
		wEnv.StatePath = filepath.Join(wEnv.Home, stateFileName)
		wEnv.LookupEnv = func(k string) string {
			if k == "ANTHROPIC_AUTH_TOKEN" {
				return "sk-pure-env"
			}
			return ""
		}
		liveEnv, err := wEnv.ReadLiveProfile()
		if err != nil || liveEnv == nil || liveEnv.APIKey != "sk-pure-env" || !liveEnv.FromEnv {
			t.Fatalf("expected pure OS env profile with FromEnv=true, got live=%+v err=%v", liveEnv, err)
		}
	})
}
