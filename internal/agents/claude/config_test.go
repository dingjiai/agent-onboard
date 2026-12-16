package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudeWriterSiblingStateAndFirstTouchBakRestore(t *testing.T) {
	fakeUserHome := t.TempDir()
	origHomeFn := userHomeDirFn
	userHomeDirFn = func() (string, error) { return fakeUserHome, nil }
	t.Cleanup(func() { userHomeDirFn = origHomeFn })
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	defaultDir, err := ClaudeConfigDir()
	if err != nil || defaultDir != filepath.Join(fakeUserHome, ".claude") {
		t.Fatalf("ClaudeConfigDir = (%q, %v)", defaultDir, err)
	}
	siblingStatePath := ResolveClaudeStateFile(defaultDir)
	if siblingStatePath != filepath.Join(fakeUserHome, ".claude.json") {
		t.Fatalf("ResolveClaudeStateFile = %q", siblingStatePath)
	}

	fullKey := "sk-ant-api03-1234567890ABCDEFGHIJ"
	wantTail20 := "1234567890ABCDEFGHIJ"

	w := NewClaudeWriter(defaultDir)
	res1, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic-relay.com/v1",
		APIKey:   fullKey,
		Model:    "claude-sonnet-4-5",
		AuthMode: config.AuthModeXAPIKey,
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if !slices.Contains(res1.AppliedDefaults, DefaultKeyOnboarding) {
		t.Fatalf("AppliedDefaults = %v, want %s included", res1.AppliedDefaults, DefaultKeyOnboarding)
	}

	// Verify settings.json persisted top-level "model" (without env.ANTHROPIC_MODEL),
	// and .claude.json persisted customApiKeyResponses.approved tail-20 fingerprint.
	rawSettings, err := os.ReadFile(filepath.Join(defaultDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	settingsObj, err := config.ParseJSONObject(rawSettings, "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if settingsObj["model"] != "claude-sonnet-4-5" {
		t.Fatalf("expected top-level model=claude-sonnet-4-5, got %v", settingsObj["model"])
	}
	envMap, _ := settingsObj["env"].(map[string]any)
	if envMap["ANTHROPIC_API_KEY"] != fullKey {
		t.Fatalf("unexpected settings.json env: %+v", envMap)
	}
	if _, hasEnvModel := envMap["ANTHROPIC_MODEL"]; hasEnvModel {
		t.Fatalf("Write must not persist env.ANTHROPIC_MODEL, got %+v", envMap)
	}
	if envMap["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"] != "1" {
		t.Fatalf("expected gatewayModelDiscovery preset applied, got %+v", envMap)
	}

	rawState, err := os.ReadFile(siblingStatePath)
	if err != nil {
		t.Fatal(err)
	}
	stateObj, err := config.ParseJSONObject(rawState, ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	approved, ok, err := config.GetMapPath(stateObj, []string{"customApiKeyResponses", "approved"})
	if err != nil || !ok {
		t.Fatalf("expected customApiKeyResponses.approved in .claude.json: %+v", stateObj)
	}
	if arr, _ := approved.([]any); len(arr) != 1 || arr[0] != wantTail20 {
		t.Fatalf("customApiKeyResponses.approved = %v, want [%q]", approved, wantTail20)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.anthropic-relay.com/v1" || cur.APIKey != fullKey || cur.Model != "claude-sonnet-4-5" || cur.AuthMode != config.AuthModeXAPIKey {
		t.Fatalf("ReadCurrent = %+v", cur)
	}

	// Simulate Claude Code subsequently writing runtime session data into newly created ~/.claude.json.
	if err := os.WriteFile(siblingStatePath, []byte(`{"hasCompletedOnboarding":true,"customApiKeyResponses":{"approved":["`+wantTail20+`"]},"numStartups":3,"userID":"u-1"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Restore removes both hasCompletedOnboarding and customApiKeyResponses while keeping userID/numStartups!
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defaultDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created settings.json removed on Restore")
	}
	afterStateRaw, err := os.ReadFile(siblingStatePath)
	if err != nil {
		t.Fatalf("expected ~/.claude.json preserved with runtime data: %v", err)
	}
	afterState, err := config.ParseJSONObject(afterStateRaw, ".claude.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := afterState[DefaultKeyOnboarding]; exists {
		t.Fatalf("expected hasCompletedOnboarding removed on Restore: %+v", afterState)
	}
	if _, exists := afterState["customApiKeyResponses"]; exists {
		t.Fatalf("expected customApiKeyResponses removed on Restore: %+v", afterState)
	}
	if afterState["userID"] != "u-1" {
		t.Fatalf("expected userID preserved: %+v", afterState)
	}
}

func TestClaudeWriterExistingConfigPreservationAndAuthTokenWarning(t *testing.T) {
	home := t.TempDir()
	origSettings := "{\n  \"permissions\": {\"allow\": [\"Read\"]},\n  \"env\": {\n    \"ANTHROPIC_AUTH_TOKEN\": \"old-bearer\",\n    \"EXTRA_VAR\": \"1\"\n  }\n}\n"
	origState := "{\n  \"hasCompletedOnboarding\": false,\n  \"projects\": {}\n}\n"
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(origState), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewClaudeWriter(home)
	previews, err := w.PreviewDefaults("windows")
	if err != nil || len(previews) != 1 || !previews[0].AlreadySet {
		t.Fatalf("expected hasCompletedOnboarding=false treated as AlreadySet, got (%+v, %v)", previews, err)
	}

	res, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com/v1",
		APIKey:   "sk-ant-new",
		Model:    "claude-sonnet-4-5",
		AuthMode: config.AuthModeXAPIKey,
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if slices.Contains(res.AppliedDefaults, DefaultKeyOnboarding) {
		t.Fatalf("must not overwrite pre-existing hasCompletedOnboarding=false: %v", res.AppliedDefaults)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("expected conflicting ANTHROPIC_AUTH_TOKEN cleanup warning, got %v", res.Warnings)
	}

	// Verify old ANTHROPIC_AUTH_TOKEN was deleted when writing ANTHROPIC_API_KEY.
	rawAfterXKey, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	objAfterXKey, _ := config.ParseJSONObject(rawAfterXKey, "settings.json")
	if _, hasOldBearer, _ := config.GetMapPath(objAfterXKey, []string{"env", "ANTHROPIC_AUTH_TOKEN"}); hasOldBearer {
		t.Fatalf("expected conflicting ANTHROPIC_AUTH_TOKEN removed from settings.json: %s", string(rawAfterXKey))
	}

	// Repeat Write in Bearer mode: must write ANTHROPIC_AUTH_TOKEN, delete ANTHROPIC_API_KEY,
	// and preserve initial settings.json.bak.
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://open.bigmodel.cn/api/anthropic",
		APIKey:   "zhipu-bearer-token-123456",
		Model:    "glm-4.7",
		AuthMode: config.AuthModeBearer,
	}); err != nil {
		t.Fatalf("second Write (Bearer): %v", err)
	}
	curBearer, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent after Bearer write: %v", err)
	}
	if curBearer.AuthMode != config.AuthModeBearer || curBearer.APIKey != "zhipu-bearer-token-123456" || curBearer.Model != "glm-4.7" {
		t.Fatalf("ReadCurrent Bearer = %+v", curBearer)
	}
	rawAfterBearer, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	objAfterBearer, _ := config.ParseJSONObject(rawAfterBearer, "settings.json")
	if _, hasXKey, _ := config.GetMapPath(objAfterBearer, []string{"env", "ANTHROPIC_API_KEY"}); hasXKey {
		t.Fatalf("expected ANTHROPIC_API_KEY removed in AuthModeBearer: %s", string(rawAfterBearer))
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restoredSettings, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	if string(restoredSettings) != origSettings {
		t.Fatalf("restored settings.json = %q, want %q", string(restoredSettings), origSettings)
	}
}

func TestDomesticCodingModelRankingAndOpenAIExclusion(t *testing.T) {
	ranked := RankClaudeModels([]string{
		"gpt-5.4-codex",
		"o3-mini",
		"text-embedding-3-large",
		"minimax-m1",
		"qwen3-coder-plus",
		"kimi-k2-0711-preview",
		"deepseek-chat",
		"glm-4.7",
	})
	want := []string{
		"glm-4.7",
		"deepseek-chat",
		"kimi-k2-0711-preview",
		"qwen3-coder-plus",
		"minimax-m1",
		"gpt-5.4-codex",
		"o3-mini",
	}
	if !reflect.DeepEqual(ranked, want) {
		t.Fatalf("RankClaudeModels domestic ranking = %v, want %v", ranked, want)
	}

	// Default selection must still exclude OpenAI-family and non-coding models on mixed relays.
	if got := SelectDefaultClaudeModel([]string{"gpt-5.4-codex", "o3-mini", "text-embedding-3-large"}); got != "" {
		t.Fatalf("SelectDefaultClaudeModel(OpenAI + embedding) = %q, want empty", got)
	}

	// Native Claude coding models always outrank domestic models on mixed relays.
	best := SelectDefaultClaudeModel([]string{"glm-5", "deepseek-chat", "claude-sonnet-4-5-20250929"})
	if best != "claude-sonnet-4-5-20250929" {
		t.Fatalf("SelectDefaultClaudeModel mixed relay = %q, want claude-sonnet-4-5-20250929", best)
	}
}

func TestClaudeRelayGeminiAndGPTCatalogRanking(t *testing.T) {
	relayModels := []string{
		"gemini-3.1-flash-lite",
		"gemini-3.1-pro-preview",
		"gemini-nano-banana-3",
		"gpt-image-2.6",
		"gpt-6-base",
		"gpt-6.1-preview",
		"gpt-6.2-turbo",
		"gpt-6.3-astra",
		"gpt-6.3-mini",
		"gpt-6.2-nano",
		"gpt-6.1-lite",
		"gpt-6-mini",
	}

	if got := SelectDefaultClaudeModel(relayModels); got != "gemini-3.1-pro-preview" {
		t.Fatalf("SelectDefaultClaudeModel(dingjiai relay) = %q, want gemini-3.1-pro-preview", got)
	}

	wantRanked := []string{
		"gemini-3.1-pro-preview",
		"gemini-3.1-flash-lite",
		"gpt-6.3-astra",
		"gpt-6.2-turbo",
		"gpt-6.1-preview",
		"gpt-6-base",
		"gpt-6.3-mini",
		"gpt-6.2-nano",
		"gpt-6.1-lite",
		"gpt-6-mini",
	}
	if got := RankClaudeModels(relayModels); !reflect.DeepEqual(got, wantRanked) {
		t.Fatalf("RankClaudeModels(dingjiai relay) = %v, want %v", got, wantRanked)
	}

	// Haiku is retained at tier 52 in catalog ranking (above domestic/Gemini) but never auto-selected as default.
	withHaiku := append([]string{"claude-haiku-4-5"}, relayModels...)
	if got := SelectDefaultClaudeModel(withHaiku); got != "gemini-3.1-pro-preview" {
		t.Fatalf("SelectDefaultClaudeModel(with haiku) = %q, want gemini-3.1-pro-preview", got)
	}
	rankedWithHaiku := RankClaudeModels(withHaiku)
	if len(rankedWithHaiku) != len(wantRanked)+1 || rankedWithHaiku[0] != "claude-haiku-4-5" || rankedWithHaiku[1] != "gemini-3.1-pro-preview" {
		t.Fatalf("RankClaudeModels(with haiku) = %v, want claude-haiku-4-5 first then gemini-3.1-pro-preview", rankedWithHaiku)
	}
}

func TestClaudeSecondaryWriteMergesCreatedKeysAndClearsRejectedFingerprint(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, ".claude")
	statePath := filepath.Join(root, ".claude.json")
	w := NewClaudeWriter(home)
	w.StatePath = statePath

	// First write with Bearer creates .claude.json with only hasCompletedOnboarding.
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://open.bigmodel.cn/api/anthropic",
		APIKey:   "zhipu-bearer-token-1234567890",
		Model:    "glm-4.7",
		AuthMode: config.AuthModeBearer,
	}); err != nil {
		t.Fatalf("first Write (Bearer): %v", err)
	}

	// Second write switches to x-api-key and adds customApiKeyResponses.
	xKey := "sk-ant-second-write-fingerprint-9876543210"
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic.com",
		APIKey:   xKey,
		Model:    "claude-sonnet-4-5",
		AuthMode: config.AuthModeXAPIKey,
	}); err != nil {
		t.Fatalf("second Write (x-api-key): %v", err)
	}

	// Simulate user/Claude runtime adding another key to .claude.json so Restore performs key-level cleanup.
	rawState, _ := os.ReadFile(statePath)
	stateObj, err := config.ParseJSONObject(rawState, ".claude.json")
	if err != nil {
		t.Fatalf("ParseJSONObject: %v", err)
	}
	stateObj["userCustomPref"] = "keep"
	patched, _ := config.MarshalJSONObject(stateObj)
	if err := os.WriteFile(statePath, patched, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	afterRaw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("expected .claude.json kept for userCustomPref: %v", err)
	}
	afterObj, err := config.ParseJSONObject(afterRaw, ".claude.json")
	if err != nil {
		t.Fatalf("ParseJSONObject after restore: %v", err)
	}
	if _, exists := afterObj[customAPIKeyResponsesKey]; exists {
		t.Fatalf("expected customApiKeyResponses removed on Restore, got %+v", afterObj)
	}
	if afterObj["userCustomPref"] != "keep" {
		t.Fatalf("expected userCustomPref preserved, got %+v", afterObj)
	}

	// approveCustomAPIKeyTail20 must remove matching fingerprint from rejected slice.
	fp := apiKeyTail20(xKey)
	obj := map[string]any{
		customAPIKeyResponsesKey: map[string]any{
			"approved": []any{fp},
			"rejected": []any{fp, "other-fp"},
		},
	}
	_, modified := approveCustomAPIKeyTail20(obj, xKey)
	if !modified {
		t.Fatalf("expected modified=true when removing fingerprint from rejected")
	}
	container := obj[customAPIKeyResponsesKey].(map[string]any)
	rejected := container["rejected"].([]string)
	if len(rejected) != 1 || rejected[0] != "other-fp" {
		t.Fatalf("rejected = %v, want [other-fp]", rejected)
	}
}

func TestClaudePresetsDottedWorkspaceAndLocaleDefault(t *testing.T) {
	home := t.TempDir()
	statePath := filepath.Join(t.TempDir(), ".claude.json")
	w := NewClaudeWriter(home)
	w.StatePath = statePath

	// DefaultRules has 10 curated presets (9 default/locale-gated + 1 default-off permissions.defaultMode).
	items := w.PresetItems("windows", "zh-CN", nil)
	if len(items) != 10 {
		t.Fatalf("expected 10 Claude presets, got %d", len(items))
	}
	byKey := map[string]config.PresetItem{}
	for _, it := range items {
		if it.Key == "autoCompactWindow" {
			t.Fatalf("removed preset %q must not appear in DefaultRules", it.Key)
		}
		byKey[it.Key] = it
	}
	if byKey["language"].Value != "简体中文" || !byKey["language"].DefaultOn {
		t.Fatalf("expected zh-CN language default '简体中文', got %+v", byKey["language"])
	}
	if byKey["permissions.defaultMode"].DefaultOn || byKey["permissions.defaultMode"].Value != "" {
		t.Fatalf("expected permissions.defaultMode default-off, got %+v", byKey["permissions.defaultMode"])
	}
	if len(byKey["theme"].Options) != 7 {
		t.Fatalf("expected 7 official Claude theme options, got %d", len(byKey["theme"].Options))
	}
	enItems := w.PresetItems("windows", "en", nil)
	for _, it := range enItems {
		if it.Key == "language" && (it.DefaultOn || it.Value != "") {
			t.Fatalf("expected en locale language unset by default, got %+v", it)
		}
	}

	// Pre-existing user showThinkingSummaries=false must not be overwritten or deleted on uncheck.
	if err := os.WriteFile(filepath.Join(home, settingsFileName), []byte("{\"showThinkingSummaries\":false}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := `C:\Users\a.b\my.repo`
	res, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws})
	if err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	rawState, _ := os.ReadFile(statePath)
	stObj, _ := config.ParseJSONObject(rawState, stateFileName)
	if v, ok, _ := config.GetMapPath(stObj, []string{"projects", "C:/Users/a.b/my.repo", "hasTrustDialogAccepted"}); !ok || v != true {
		t.Fatalf("expected forward-slash dotted workspace key in .claude.json, got (%v, %v): %s", v, ok, string(rawState))
	}
	rawSet, _ := os.ReadFile(filepath.Join(home, settingsFileName))
	setObj, _ := config.ParseJSONObject(rawSet, settingsFileName)
	if setObj["showThinkingSummaries"] != false {
		t.Fatalf("expected user showThinkingSummaries=false preserved, got %v", setObj["showThinkingSummaries"])
	}
	if v, ok, _ := config.GetMapPath(setObj, []string{"attribution", "commit"}); !ok || v != "" {
		t.Fatalf("expected attribution.commit=\"\" applied by default, got (%#v, %v)", v, ok)
	}
	if _, ok, _ := config.GetMapPath(setObj, []string{"permissions", "defaultMode"}); ok {
		t.Fatalf("DefaultOff permissions.defaultMode must not be written by default: %+v", setObj)
	}

	// Uncheck showThinkingSummaries and feedbackSurveyRate: user setting stays, managed feedbackSurveyRate is retracted.
	if _, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"showThinkingSummaries": false, "feedbackSurveyRate": false},
		Managed: res.ManagedPresets,
	}); err != nil {
		t.Fatalf("ApplyPresets retract: %v", err)
	}
	rawSet2, _ := os.ReadFile(filepath.Join(home, settingsFileName))
	setObj2, _ := config.ParseJSONObject(rawSet2, settingsFileName)
	if setObj2["showThinkingSummaries"] != false {
		t.Fatalf("unchecking must not delete user-authored showThinkingSummaries, got %+v", setObj2)
	}
	if _, exists := setObj2["feedbackSurveyRate"]; exists {
		t.Fatalf("expected managed feedbackSurveyRate retracted, got %+v", setObj2)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected newly created .claude.json deleted on Restore, err=%v", err)
	}
}

func TestClaudeFourSlotModelMappingFallbackCollapseAndRestore(t *testing.T) {
	t.Run("isNonClaudePrimaryModel classification", func(t *testing.T) {
		for _, claudeLike := range []string{
			"", "   ", "default", "best", "opus", "sonnet", "haiku", "fable", "opusplan", "inherit",
			"opus[1m]", "Opus [1M]", "sonnet[1m]", "claude-sonnet-4-5", "anthropic/claude-opus-4-6",
		} {
			if isNonClaudePrimaryModel(claudeLike) {
				t.Fatalf("expected %q treated as Claude/alias, got non-Claude", claudeLike)
			}
		}
		for _, thirdParty := range []string{"gpt-6-luna", "glm-5", "deepseek-chat", "gemini-3.1-pro-preview", "qwen3-coder"} {
			if !isNonClaudePrimaryModel(thirdParty) {
				t.Fatalf("expected %q treated as non-Claude primary model", thirdParty)
			}
		}
	})

	t.Run("non-Claude auto-fallback, partial override, collapse on read, and clean Claude switch", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		w.StatePath = filepath.Join(home, ".claude.json")

		// Reject control chars in model slot fields.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay.example.com",
			APIKey:     "sk-ant-ctrl-123",
			Model:      "gpt-6-luna",
			HaikuModel: "bad\nmodel",
		}); err == nil {
			t.Fatal("expected control character in HaikuModel rejected")
		}

		// 1. Non-Claude primary model with blank Opus/Sonnet and explicit Haiku.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay.example.com",
			APIKey:     "sk-ant-slots-123",
			Model:      "gpt-6-luna",
			HaikuModel: "glm-4-flash",
		}); err != nil {
			t.Fatalf("Write non-Claude: %v", err)
		}
		raw, _ := os.ReadFile(filepath.Join(home, settingsFileName))
		obj, _ := config.ParseJSONObject(raw, settingsFileName)
		env, _ := obj["env"].(map[string]any)
		if obj["model"] != "gpt-6-luna" {
			t.Fatalf("top-level model = %v, want gpt-6-luna", obj["model"])
		}
		if _, hasEnvModel := env["ANTHROPIC_MODEL"]; hasEnvModel {
			t.Fatalf("unexpected env.ANTHROPIC_MODEL in %+v", env)
		}
		if env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "gpt-6-luna" || env["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "gpt-6-luna" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4-flash" {
			t.Fatalf("unexpected slot env values: %+v", env)
		}
		if _, hasDeprecated := env["ANTHROPIC_SMALL_FAST_MODEL"]; hasDeprecated {
			t.Fatalf("must never write deprecated ANTHROPIC_SMALL_FAST_MODEL: %+v", env)
		}

		// ReadCurrent & InspectAuth preserve actual slot values verbatim without silently clearing slots equal to Model.
		cur, err := w.ReadCurrent()
		if err != nil {
			t.Fatalf("ReadCurrent: %v", err)
		}
		if cur.Model != "gpt-6-luna" || cur.OpusModel != "gpt-6-luna" || cur.SonnetModel != "gpt-6-luna" || cur.HaikuModel != "glm-4-flash" || cur.AuthMode != config.AuthModeBearer {
			t.Fatalf("ReadCurrent mismatch: %+v", cur)
		}
		st, err := w.InspectAuth()
		if err != nil {
			t.Fatalf("InspectAuth: %v", err)
		}
		if st.Model != "gpt-6-luna" || st.OpusModel != "gpt-6-luna" || st.SonnetModel != "gpt-6-luna" || st.HaikuModel != "glm-4-flash" {
			t.Fatalf("InspectAuth mismatch: %+v", st)
		}

		// 2. Switch to native Claude primary model with blank slots -> deletes stale ANTHROPIC_DEFAULT_*_MODEL.
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://relay.example.com",
			APIKey:  "sk-ant-slots-123",
			Model:   "claude-sonnet-4-5",
		}); err != nil {
			t.Fatalf("Write native Claude: %v", err)
		}
		raw2, _ := os.ReadFile(filepath.Join(home, settingsFileName))
		obj2, _ := config.ParseJSONObject(raw2, settingsFileName)
		env2, _ := obj2["env"].(map[string]any)
		for _, k := range []string{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
			if _, exists := env2[k]; exists {
				t.Fatalf("expected stale %s deleted on switch to Claude model, got %+v", k, env2)
			}
		}

		// 3. Native Claude primary model with explicit HaikuModel == Model must NOT collapse on read.
		if _, err := w.Write(config.WriteOptions{
			BaseURL:    "https://relay.example.com",
			APIKey:     "sk-ant-slots-123",
			Model:      "claude-sonnet-4-5",
			HaikuModel: "claude-sonnet-4-5",
		}); err != nil {
			t.Fatalf("Write native Claude explicit haiku: %v", err)
		}
		cur3, err := w.ReadCurrent()
		if err != nil || cur3.HaikuModel != "claude-sonnet-4-5" {
			t.Fatalf("native Claude explicit HaikuModel must not collapse: cur=%+v err=%v", cur3, err)
		}

		// 4. Built-in alias opus [1M] with empty slots -> clears previous explicit haiku, no fallback.
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://relay.example.com",
			APIKey:  "sk-ant-slots-123",
			Model:   "opus [1M]",
		}); err != nil {
			t.Fatalf("Write alias opus [1M]: %v", err)
		}
		raw4, _ := os.ReadFile(filepath.Join(home, settingsFileName))
		obj4, _ := config.ParseJSONObject(raw4, settingsFileName)
		env4, _ := obj4["env"].(map[string]any)
		if _, exists := env4["ANTHROPIC_DEFAULT_HAIKU_MODEL"]; exists {
			t.Fatalf("alias primary model must not keep/fallback haiku slot: %+v", env4)
		}

		// 5. Restore on newly created settings.json deletes it cleanly (empty env pruned).
		if err := w.Restore(config.RestoreOptions{}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if _, err := os.Stat(filepath.Join(home, settingsFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected newly created settings.json deleted on Restore, err=%v", err)
		}
	})

	t.Run("read precedence env.ANTHROPIC_MODEL > model and key-level Restore of pre-existing slots", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		w.StatePath = filepath.Join(home, ".claude.json")
		settingsPath := filepath.Join(home, settingsFileName)

		// Pre-existing settings.json has both env.ANTHROPIC_MODEL and top-level model + custom haiku slot.
		orig := "{\n  \"model\": \"claude-sonnet-4-5\",\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://old.example.com\",\n    \"ANTHROPIC_API_KEY\": \"sk-old\",\n    \"ANTHROPIC_MODEL\": \"env-override-model\",\n    \"ANTHROPIC_DEFAULT_HAIKU_MODEL\": \"old-haiku\"\n  }\n}\n"
		if err := os.WriteFile(settingsPath, []byte(orig), 0o600); err != nil {
			t.Fatal(err)
		}

		// Read priority must prefer env.ANTHROPIC_MODEL over top-level "model".
		curBefore, err := w.ReadCurrent()
		if err != nil || curBefore.Model != "env-override-model" || curBefore.HaikuModel != "old-haiku" {
			t.Fatalf("expected env.ANTHROPIC_MODEL priority, got cur=%+v err=%v", curBefore, err)
		}

		// Write switches to native Claude model -> deletes env.ANTHROPIC_MODEL and old ANTHROPIC_DEFAULT_HAIKU_MODEL.
		if _, err := w.Write(config.WriteOptions{
			BaseURL: "https://new.example.com",
			APIKey:  "sk-new",
			Model:   "claude-opus-4-6",
		}); err != nil {
			t.Fatalf("Write migration: %v", err)
		}
		rawAfter, _ := os.ReadFile(settingsPath)
		objAfter, _ := config.ParseJSONObject(rawAfter, settingsFileName)
		envAfter, _ := objAfter["env"].(map[string]any)
		if _, exists := envAfter["ANTHROPIC_MODEL"]; exists {
			t.Fatalf("expected legacy env.ANTHROPIC_MODEL cleaned: %+v", envAfter)
		}
		if _, exists := envAfter["ANTHROPIC_DEFAULT_HAIKU_MODEL"]; exists {
			t.Fatalf("expected stale ANTHROPIC_DEFAULT_HAIKU_MODEL cleaned: %+v", envAfter)
		}

		// User later adds a custom field -> Restore(Force: false) performs key-level restore and MUST recover
		// original env.ANTHROPIC_MODEL and env.ANTHROPIC_DEFAULT_HAIKU_MODEL while keeping user addition.
		objAfter["userAdded"] = "keep-me"
		patched, _ := config.MarshalJSONObject(objAfter)
		if err := os.WriteFile(settingsPath, patched, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore(Force:false): %v", err)
		}
		restoredRaw, _ := os.ReadFile(settingsPath)
		restoredObj, _ := config.ParseJSONObject(restoredRaw, settingsFileName)
		restoredEnv, _ := restoredObj["env"].(map[string]any)
		if restoredObj["userAdded"] != "keep-me" || restoredObj["model"] != "claude-sonnet-4-5" ||
			restoredEnv["ANTHROPIC_MODEL"] != "env-override-model" || restoredEnv["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "old-haiku" {
			t.Fatalf("key-level restore lost pre-existing keys: %+v", restoredObj)
		}
		if _, exists := restoredEnv["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"]; exists {
			t.Fatalf("expected gatewayModelDiscovery preset reverted on Restore: %+v", restoredEnv)
		}
	})

	t.Run("gatewayModelDiscovery preset toggle, retract, and PreviewDefaults invariant", func(t *testing.T) {
		home := t.TempDir()
		w := NewClaudeWriter(home)
		w.StatePath = filepath.Join(home, ".claude.json")

		previews, err := w.PreviewDefaults("windows")
		if err != nil || len(previews) != 1 || previews[0].Key != DefaultKeyOnboarding {
			t.Fatalf("PreviewDefaults = (%+v, %v), want single onboarding preview", previews, err)
		}

		res1, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN"})
		if err != nil {
			t.Fatalf("ApplyPresets enable: %v", err)
		}
		raw1, _ := os.ReadFile(filepath.Join(home, settingsFileName))
		obj1, _ := config.ParseJSONObject(raw1, settingsFileName)
		if v, ok, _ := config.GetMapPath(obj1, []string{"env", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"}); !ok || v != "1" {
			t.Fatalf("expected gatewayModelDiscovery=1 applied, got (%v, %v): %s", v, ok, string(raw1))
		}

		// Retract gatewayModelDiscovery -> removes key and prunes empty env map.
		if _, err := w.ApplyPresets(config.PresetSyncOptions{
			TargetOS: "windows", Locale: "zh-CN",
			Prefs:   map[string]bool{"gatewayModelDiscovery": false},
			Managed: res1.ManagedPresets,
		}); err != nil {
			t.Fatalf("ApplyPresets retract: %v", err)
		}
		raw2, _ := os.ReadFile(filepath.Join(home, settingsFileName))
		obj2, _ := config.ParseJSONObject(raw2, settingsFileName)
		if _, hasEnv := obj2["env"]; hasEnv {
			t.Fatalf("expected empty env pruned after retracting gatewayModelDiscovery, got %+v", obj2)
		}
	})
}

func TestClaudeWriterRepairsCorruptJSONAfterBackup(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	brokenSettings := []byte("{broken json truncated")
	brokenState := []byte("{broken state")
	if err := os.WriteFile(filepath.Join(home, settingsFileName), brokenSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(filepath.Dir(home), stateFileName)
	if err := os.WriteFile(statePath, brokenState, 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewClaudeWriter(home)
	w.StatePath = statePath
	res, err := w.Write(config.WriteOptions{
		BaseURL: "https://relay.example.com",
		APIKey:  "sk-ant-repair-test",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Write should back up and repair corrupt JSON: %v", err)
	}
	if len(res.Warnings) < 2 {
		t.Fatalf("expected warnings for both corrupt settings.json and .claude.json, got %v", res.Warnings)
	}
	gotBak, err := os.ReadFile(filepath.Join(home, config.BackupDirName, settingsFileName+".corrupt"))
	if err != nil || string(gotBak) != string(brokenSettings) {
		t.Fatalf("settings.json.corrupt mismatch: (%q, %v)", string(gotBak), err)
	}
	gotStateBak, err := os.ReadFile(filepath.Join(home, config.BackupDirName, stateFileName+".corrupt"))
	if err != nil || string(gotStateBak) != string(brokenState) {
		t.Fatalf(".claude.json.corrupt mismatch: (%q, %v)", string(gotStateBak), err)
	}
	repairedSettings, err := os.ReadFile(filepath.Join(home, settingsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.ParseJSONObject(repairedSettings, settingsFileName); err != nil {
		t.Fatalf("repaired settings.json invalid: %v", err)
	}
	repairedState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.ParseJSONObject(repairedState, stateFileName); err != nil {
		t.Fatalf("repaired .claude.json invalid: %v", err)
	}
}

func TestClaudePresetControlsAndDiskReflection(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".claude")
	statePath := filepath.Join(filepath.Dir(home), ".claude.json")
	w := NewClaudeWriter(home)
	w.StatePath = statePath

	for _, r := range DefaultRules() {
		if r.Control == config.PresetControlSelect && len(r.Options) > config.MaxSelectPresetOptions {
			t.Fatalf("claude select preset %q exceeds MaxSelectPresetOptions (%d)", r.Key, len(r.Options))
		}
	}

	if _, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"theme": true, "showThinkingSummaries": false},
		Values:   map[string]string{"theme": "light"},
		Explicit: true,
	}); err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	items := w.PresetItems("windows", "zh-CN", map[string]bool{"showThinkingSummaries": false})
	byKey := map[string]config.PresetItem{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	if byKey["theme"].Control != config.PresetControlSelect || byKey["theme"].Value != "light" {
		t.Fatalf("expected theme select reflected as light, got %+v", byKey["theme"])
	}
	if byKey["showThinkingSummaries"].Enabled {
		t.Fatalf("expected disabled showThinkingSummaries=false, got %+v", byKey["showThinkingSummaries"])
	}
}
