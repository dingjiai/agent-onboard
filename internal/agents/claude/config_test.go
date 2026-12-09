package claude

import (
	"os"
	"path/filepath"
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

	w := NewClaudeWriter(defaultDir)
	res1, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic-relay.com/v1",
		APIKey:   "sk-ant-first",
		Model:    "claude-sonnet-4-5",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if len(res1.AppliedDefaults) != 1 || res1.AppliedDefaults[0] != DefaultKeyOnboarding {
		t.Fatalf("AppliedDefaults = %v", res1.AppliedDefaults)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.anthropic-relay.com" || cur.APIKey != "sk-ant-first" || cur.Model != "claude-sonnet-4-5" {
		t.Fatalf("ReadCurrent = %+v", cur)
	}

	// Simulate Claude Code subsequently writing runtime session data into newly created ~/.claude.json.
	if err := os.WriteFile(siblingStatePath, []byte(`{"hasCompletedOnboarding":true,"numStartups":3,"userID":"u-1"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Restore removes only hasCompletedOnboarding from newly-created ~/.claude.json while keeping userID/numStartups!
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
		BaseURL: "https://relay.example.com/v1",
		APIKey:  "sk-ant-new",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(res.AppliedDefaults) != 0 {
		t.Fatalf("must not overwrite pre-existing hasCompletedOnboarding=false: %v", res.AppliedDefaults)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("expected conflicting ANTHROPIC_AUTH_TOKEN warning, got %v", res.Warnings)
	}

	// Repeat Write must not overwrite initial settings.json.bak.
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://relay2.example.com",
		APIKey:  "sk-ant-second",
		Model:   "claude-opus-4-1",
	}); err != nil {
		t.Fatalf("second Write: %v", err)
	}

	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restoredSettings, _ := os.ReadFile(filepath.Join(home, "settings.json"))
	if string(restoredSettings) != origSettings {
		t.Fatalf("restored settings.json = %q, want %q", string(restoredSettings), origSettings)
	}
}
