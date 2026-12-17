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

	seed := `{"language":"chinese","model":"arn:aws:bedrock:us-east-1:123:inference-profile/claude","env":{"CLAUDE_CODE_USE_BEDROCK":"1","CLAUDE_CODE_USE_VERTEX":"1","CLAUDE_CODE_USE_FOUNDRY":"1","ANTHROPIC_CUSTOM_HEADERS":"X-Org: acme"}}` + "\n"
	if err := os.WriteFile(settingsPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write must strip cloud routing switches with a warning while preserving ANTHROPIC_CUSTOM_HEADERS.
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
	raw, _ := os.ReadFile(settingsPath)
	obj, _ := config.ParseJSONObject(raw, settingsFileName)
	env, _ := obj["env"].(map[string]any)
	for _, k := range claudeCloudRoutingEnvKeys {
		if _, exists := env[k]; exists {
			t.Fatalf("Write must clear cloud routing switch %s, got %v", k, env)
		}
	}
	if env["ANTHROPIC_CUSTOM_HEADERS"] != "X-Org: acme" {
		t.Fatalf("Write must preserve user ANTHROPIC_CUSTOM_HEADERS, got %v", env["ANTHROPIC_CUSTOM_HEADERS"])
	}

	// PrepareOfficialLogin must clear cloud routing switches, ANTHROPIC_CUSTOM_HEADERS, and top-level model.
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
	if _, hasModel := obj2["model"]; hasModel {
		t.Fatalf("expected top-level model cleared when cloud switches are removed, got %+v", obj2)
	}
	if _, hasEnv := obj2["env"]; hasEnv {
		t.Fatalf("expected empty env map pruned after clearing all conflicting keys, got %+v", obj2)
	}
	if obj2["language"] != "chinese" {
		t.Fatalf("unrelated language key lost: %+v", obj2)
	}
}
