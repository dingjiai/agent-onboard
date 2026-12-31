package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudePrepareOfficialLoginLosslessAndIdempotent(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	w.StatePath = filepath.Join(home, ".claude.json")

	// Missing settings.json must be a pure no-op without creating files or backups.
	if res, err := w.PrepareOfficialLogin(); err != nil || len(res.WrittenPaths) != 0 {
		t.Fatalf("missing settings.json should no-op: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(home, settingsFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no settings.json created on no-op")
	}

	// Seed pre-existing user settings with custom mcpServers and extra legacy model env vars so PrepareOfficialLogin cleans all 10 env keys.
	settingsPath := filepath.Join(home, settingsFileName)
	origUser := `{"mcpServers":{"demo":{"command":"npx"}},"env":{"CLAUDE_CODE_GIT_BASH_PATH":"C:\\PortableGit\\bin\\bash.exe","ANTHROPIC_DEFAULT_FABLE_MODEL":"fable-3p","ANTHROPIC_SMALL_FAST_MODEL":"fast-3p","CLAUDE_CODE_SUBAGENT_MODEL":"sub-3p"}}` + "\n"
	if err := os.WriteFile(settingsPath, []byte(origUser), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com",
		APIKey:   "sk-ant-third-party-1234567890",
		Model:    "deepseek-chat",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	// Implant OAuth credentials alongside complete third-party config -> CredAPIKey with OAuthPresent=true.
	if err := os.WriteFile(filepath.Join(home, credentialsFileName), []byte(`{"claudeAiOauth":{"accessToken":"tok-official"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.OAuthPresent {
		t.Fatalf("expected CredAPIKey with OAuthPresent=true before prepare, got st=%+v err=%v", st, err)
	}

	res, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(res.WrittenPaths) != 1 || len(res.Warnings) == 0 {
		t.Fatalf("expected 1 written path and warning, got %+v", res)
	}

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := config.ParseJSONObject(raw, settingsFileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := obj["model"]; exists {
		t.Fatalf("top-level third-party model should be cleared: %v", obj)
	}
	if _, ok := obj["mcpServers"].(map[string]any); !ok {
		t.Fatalf("mcpServers should be preserved: %v", obj)
	}
	env, _ := obj["env"].(map[string]any)
	for _, removed := range []string{
		"ANTHROPIC_BASE_URL",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"ANTHROPIC_DEFAULT_FABLE_MODEL",
		"ANTHROPIC_SMALL_FAST_MODEL",
		"CLAUDE_CODE_SUBAGENT_MODEL",
	} {
		if _, exists := env[removed]; exists {
			t.Fatalf("conflict key %s should be removed", removed)
		}
	}
	if env["CLAUDE_CODE_GIT_BASH_PATH"] != `C:\PortableGit\bin\bash.exe` {
		t.Fatalf("baseline env lost: %v", env)
	}
	if env["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"] != "1" {
		t.Fatalf("expected gatewayModelDiscovery preset preserved after prepare, got %v", env)
	}
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after prepare, got st=%+v err=%v", st, err)
	}

	// Official user sets top-level model="opus"; repeated PrepareOfficialLogin must be a zero-write no-op.
	obj["model"] = "opus"
	updated, err := config.MarshalJSONObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	if res2, err := w.PrepareOfficialLogin(); err != nil || len(res2.WrittenPaths) != 0 {
		t.Fatalf("second PrepareOfficialLogin should no-op: res=%+v err=%v", res2, err)
	}
	raw2, _ := os.ReadFile(settingsPath)
	obj2, _ := config.ParseJSONObject(raw2, settingsFileName)
	if obj2["model"] != "opus" {
		t.Fatalf("official user model should be preserved, got %v", obj2["model"])
	}

	// AllowEmptyModel clears stale model & env.ANTHROPIC_MODEL without writing empty strings.
	homeEmpty := t.TempDir()
	we := NewClaudeWriter(homeEmpty)
	we.StatePath = filepath.Join(homeEmpty, ".claude.json")
	if _, err := we.Write(config.WriteOptions{BaseURL: "https://api.anthropic.com", APIKey: "sk-ant-1", Model: "claude-sonnet-4-5"}); err != nil {
		t.Fatal(err)
	}
	if _, err := we.Write(config.WriteOptions{BaseURL: "https://api.anthropic.com", APIKey: "sk-ant-2", Model: "", AllowEmptyModel: true}); err != nil {
		t.Fatalf("Write(AllowEmptyModel) failed: %v", err)
	}
	rawE, _ := os.ReadFile(filepath.Join(homeEmpty, settingsFileName))
	objE, _ := config.ParseJSONObject(rawE, settingsFileName)
	if _, hasModel := objE["model"]; hasModel {
		t.Fatalf("expected top-level model removed when empty, got %v", objE)
	}
	envE, _ := objE["env"].(map[string]any)
	if _, hasEnvModel := envE["ANTHROPIC_MODEL"]; hasEnvModel {
		t.Fatalf("expected env.ANTHROPIC_MODEL removed when empty, got %v", envE)
	}
	if envE["ANTHROPIC_BASE_URL"] != "https://api.anthropic.com" {
		t.Fatalf("expected ANTHROPIC_BASE_URL always persisted, got %v", envE["ANTHROPIC_BASE_URL"])
	}
	liveE, err := we.ReadLiveProfile()
	if err != nil || liveE == nil || liveE.APIKey != "sk-ant-2" || liveE.Model != "" {
		t.Fatalf("ReadLiveProfile() = (%+v, %v)", liveE, err)
	}

	// Orphan third-party top-level "model" (with zero conflicting env vars) must be cleared by PrepareOfficialLogin,
	// while official Claude models/aliases remain untouched no-op.
	homeOrphan := t.TempDir()
	wo := NewClaudeWriter(homeOrphan)
	wo.StatePath = filepath.Join(homeOrphan, ".claude.json")
	orphanPath := filepath.Join(homeOrphan, settingsFileName)
	if err := os.WriteFile(orphanPath, []byte(`{"model":"deepseek-chat","language":"chinese"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resOrphan, err := wo.PrepareOfficialLogin()
	if err != nil || len(resOrphan.WrittenPaths) != 1 {
		t.Fatalf("PrepareOfficialLogin on orphan third-party model = (%+v, %v), want 1 written path", resOrphan, err)
	}
	rawOrphan, _ := os.ReadFile(orphanPath)
	objOrphan, _ := config.ParseJSONObject(rawOrphan, settingsFileName)
	if _, hasModel := objOrphan["model"]; hasModel || objOrphan["language"] != "chinese" {
		t.Fatalf("expected orphan third-party model cleared and language preserved, got %+v", objOrphan)
	}
}

func TestClaudeCloudRoutingSwitchesAndCustomHeadersCleanup(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	w.StatePath = filepath.Join(home, ".claude.json")
	settingsPath := filepath.Join(home, settingsFileName)

	seed := `{
  "language": "chinese",
  "model": "arn:aws:bedrock:us-east-1:123:inference-profile/claude",
  "apiKeyHelper": "/usr/local/bin/get-key.sh",
  "apiBaseUrl": "https://legacy-top-level.example.com",
  "modelPicker": {"replaceBuiltInOptions": true},
  "modelOverrides": {"opus": "custom-opus"},
  "fallbackModel": "claude-sonnet-4-5",
  "env": {
    "CLAUDE_CODE_USE_BEDROCK": "1",
    "CLAUDE_CODE_USE_VERTEX": "1",
    "CLAUDE_CODE_USE_FOUNDRY": "1",
    "CLAUDE_CODE_USE_GATEWAY": "1",
    "CLAUDE_CODE_USE_MANTLE": "1",
    "CLAUDE_CODE_USE_ANTHROPIC_AWS": "1",
    "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD": "1",
    "CLAUDE_CODE_SKIP_VERTEX_AUTH": "1",
    "CLAUDE_CODE_SKIP_BEDROCK_AUTH": "1",
    "CLAUDE_CODE_USE_POWERSHELL_TOOL": "1",
    "CLAUDE_CODE_SKIP_PROMPT_HISTORY": "1",
    "CLAUDE_CODE_SUBAGENT_MODEL": "stale-subagent",
    "ANTHROPIC_SMALL_FAST_MODEL": "stale-fast",
    "ANTHROPIC_DEFAULT_OPUS_MODEL_NAME": "Custom Opus",
    "ANTHROPIC_DEFAULT_OPUS_MODEL_DESCRIPTION": "Keep me",
    "ANTHROPIC_CUSTOM_HEADERS": "X-Org: acme"
  }
}` + "\n"
	if err := os.WriteFile(settingsPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write must strip all 7 CLAUDE_CODE_USE_* switches, CLAUDE_CODE_SKIP_*_AUTH (sorted), apiKeyHelper/apiBaseUrl,
	// stale secondary model keys, and ANTHROPIC_CUSTOM_HEADERS (origin changed from default official -> relay)
	// while preserving feature switches and T4 advanced fields.
	writeRes, err := w.Write(config.WriteOptions{
		BaseURL: "https://relay.example.com",
		APIKey:  "sk-ant-relay-key",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	joinedWarnings := strings.Join(writeRes.Warnings, "\n")
	for _, k := range claudeCloudRoutingEnvKeys {
		if !strings.Contains(joinedWarnings, k) {
			t.Fatalf("expected warning mentioning %s, got %v", k, writeRes.Warnings)
		}
	}
	// Dynamically matched CLAUDE_CODE_SKIP_*_AUTH keys must appear in deterministic sorted order.
	bedIdx := strings.Index(joinedWarnings, "CLAUDE_CODE_SKIP_BEDROCK_AUTH")
	vtxIdx := strings.Index(joinedWarnings, "CLAUDE_CODE_SKIP_VERTEX_AUTH")
	if bedIdx < 0 || vtxIdx < 0 || bedIdx >= vtxIdx {
		t.Fatalf("expected deterministic sorted CLAUDE_CODE_SKIP_*_AUTH in warnings, got %v", writeRes.Warnings)
	}
	for _, topKey := range claudeTopConflictKeys {
		if !strings.Contains(joinedWarnings, topKey) {
			t.Fatalf("expected warning mentioning %s, got %v", topKey, writeRes.Warnings)
		}
	}
	if !strings.Contains(joinedWarnings, "ANTHROPIC_CUSTOM_HEADERS") || strings.Contains(joinedWarnings, "X-Org: acme") {
		t.Fatalf("expected warning mentioning ANTHROPIC_CUSTOM_HEADERS without leaking value, got %v", writeRes.Warnings)
	}
	raw, _ := os.ReadFile(settingsPath)
	obj, _ := config.ParseJSONObject(raw, settingsFileName)
	for _, topKey := range claudeTopConflictKeys {
		if _, exists := obj[topKey]; exists {
			t.Fatalf("Write must clear top-level %s, got %v", topKey, obj)
		}
	}
	// T4 boundary: cc-switch advanced fields must remain untouched.
	for _, preservedTop := range []string{"modelPicker", "modelOverrides", "fallbackModel"} {
		if _, exists := obj[preservedTop]; !exists {
			t.Fatalf("Write must preserve T4 advanced field %s, got %v", preservedTop, obj)
		}
	}
	env, _ := obj["env"].(map[string]any)
	for _, k := range append(append([]string(nil), claudeCloudRoutingEnvKeys...),
		"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "CLAUDE_CODE_SKIP_VERTEX_AUTH",
		"CLAUDE_CODE_SUBAGENT_MODEL", "ANTHROPIC_SMALL_FAST_MODEL",
		"ANTHROPIC_CUSTOM_HEADERS",
	) {
		if _, exists := env[k]; exists {
			t.Fatalf("Write must clear %s, got %v", k, env)
		}
	}
	for _, preservedEnv := range []string{
		"CLAUDE_CODE_USE_POWERSHELL_TOOL",
		"CLAUDE_CODE_SKIP_PROMPT_HISTORY",
		"ANTHROPIC_DEFAULT_OPUS_MODEL_NAME",
		"ANTHROPIC_DEFAULT_OPUS_MODEL_DESCRIPTION",
	} {
		if _, exists := env[preservedEnv]; !exists {
			t.Fatalf("Write must preserve %s, got %v", preservedEnv, env)
		}
	}

	// Same-origin Write preserves ANTHROPIC_CUSTOM_HEADERS; cross-origin Provider A -> Provider B clears it.
	if err := os.WriteFile(settingsPath, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://relay-a.example.com","ANTHROPIC_CUSTOM_HEADERS":"Authorization: Bearer old-a"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sameRes, err := w.Write(config.WriteOptions{BaseURL: "https://relay-a.example.com/v1", APIKey: "sk-a-2", Model: "claude-sonnet-4-5"})
	if err != nil {
		t.Fatalf("same-origin Write failed: %v", err)
	}
	rawSame, _ := os.ReadFile(settingsPath)
	objSame, _ := config.ParseJSONObject(rawSame, settingsFileName)
	envSame, _ := objSame["env"].(map[string]any)
	if envSame["ANTHROPIC_CUSTOM_HEADERS"] != "Authorization: Bearer old-a" || strings.Contains(strings.Join(sameRes.Warnings, "\n"), "ANTHROPIC_CUSTOM_HEADERS") {
		t.Fatalf("same-origin Write must preserve ANTHROPIC_CUSTOM_HEADERS without warning, got env=%v warnings=%v", envSame, sameRes.Warnings)
	}
	diffRes, err := w.Write(config.WriteOptions{BaseURL: "https://relay-b.example.com", APIKey: "sk-b", Model: "claude-sonnet-4-5"})
	if err != nil {
		t.Fatalf("cross-origin Write failed: %v", err)
	}
	rawDiff, _ := os.ReadFile(settingsPath)
	objDiff, _ := config.ParseJSONObject(rawDiff, settingsFileName)
	envDiff, _ := objDiff["env"].(map[string]any)
	if _, exists := envDiff["ANTHROPIC_CUSTOM_HEADERS"]; exists {
		t.Fatalf("cross-origin Write must clear ANTHROPIC_CUSTOM_HEADERS, got %v", envDiff)
	}
	diffWarn := strings.Join(diffRes.Warnings, "\n")
	if !strings.Contains(diffWarn, "ANTHROPIC_CUSTOM_HEADERS") || strings.Contains(diffWarn, "old-a") {
		t.Fatalf("cross-origin Write must warn about ANTHROPIC_CUSTOM_HEADERS without leaking value, got %v", diffRes.Warnings)
	}

	// Direct PrepareOfficialLogin (without Write running first) must clean all 7 CLAUDE_CODE_USE_*,
	// CLAUDE_CODE_SKIP_*_AUTH, apiKeyHelper/apiBaseUrl, ANTHROPIC_CUSTOM_HEADERS,
	// CLAUDE_CODE_SUBAGENT_MODEL, ANTHROPIC_SMALL_FAST_MODEL, and top-level model,
	// while preserving user feature switches and T4 advanced fields.
	if err := os.WriteFile(settingsPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	prepRes, err := w.PrepareOfficialLogin()
	if err != nil {
		t.Fatalf("PrepareOfficialLogin failed: %v", err)
	}
	if len(prepRes.WrittenPaths) != 1 {
		t.Fatalf("expected 1 written path, got %+v", prepRes)
	}
	raw2, _ := os.ReadFile(settingsPath)
	obj2, _ := config.ParseJSONObject(raw2, settingsFileName)
	for _, removedTop := range []string{"model", "apiKeyHelper", "apiBaseUrl"} {
		if _, exists := obj2[removedTop]; exists {
			t.Fatalf("expected top-level %s cleared by PrepareOfficialLogin, got %+v", removedTop, obj2)
		}
	}
	for _, preservedTop := range []string{"language", "modelPicker", "modelOverrides", "fallbackModel"} {
		if _, exists := obj2[preservedTop]; !exists {
			t.Fatalf("expected %s preserved by PrepareOfficialLogin, got %+v", preservedTop, obj2)
		}
	}
	env2, _ := obj2["env"].(map[string]any)
	for _, removedEnv := range append(append([]string(nil), claudeCloudRoutingEnvKeys...),
		"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "CLAUDE_CODE_SKIP_VERTEX_AUTH",
		"CLAUDE_CODE_SUBAGENT_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "ANTHROPIC_CUSTOM_HEADERS",
	) {
		if _, exists := env2[removedEnv]; exists {
			t.Fatalf("expected env.%s cleared by PrepareOfficialLogin, got %+v", removedEnv, env2)
		}
	}
	for _, preservedEnv := range []string{
		"CLAUDE_CODE_USE_POWERSHELL_TOOL",
		"CLAUDE_CODE_SKIP_PROMPT_HISTORY",
		"ANTHROPIC_DEFAULT_OPUS_MODEL_NAME",
		"ANTHROPIC_DEFAULT_OPUS_MODEL_DESCRIPTION",
	} {
		if _, exists := env2[preservedEnv]; !exists {
			t.Fatalf("expected env.%s preserved by PrepareOfficialLogin, got %+v", preservedEnv, env2)
		}
	}

	// JSON numeric switches decoded via ParseJSONObject (json.Number): 0 is inactive, 1 triggers CredConflict.
	for _, tc := range []struct {
		num  string
		want config.CredentialState
	}{
		{"0", config.CredAPIKey},
		{"1", config.CredConflict},
	} {
		rawNum := `{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com","ANTHROPIC_API_KEY":"sk-ant-num","CLAUDE_CODE_USE_BEDROCK":` + tc.num + `}}` + "\n"
		if err := os.WriteFile(settingsPath, []byte(rawNum), 0o600); err != nil {
			t.Fatal(err)
		}
		stNum, err := w.InspectAuth()
		if err != nil || stNum.State != tc.want {
			t.Fatalf("InspectAuth(CLAUDE_CODE_USE_BEDROCK=%s) = (%+v, %v), want state %s", tc.num, stNum, err, tc.want)
		}
	}
}
