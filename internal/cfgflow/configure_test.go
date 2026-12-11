package cfgflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestConfigureDirectOfflineVerbatimAndProfileVault(t *testing.T) {
	appHome := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	r := &Runner{
		Version:    "0.2.0-test",
		UI:         ui.NewPrinter(nil, nil, nil),
		AppHome:    appHome,
		AgentHomes: map[string]string{"codex": codexHome},
		TargetOS:   "windows",
	}
	adapter := codex.New()

	// Intentionally pass URL without /v1 and plaintext http:// -> cfgflow must write verbatim offline.
	res, err := r.ConfigureDirect(context.Background(), adapter, DirectConfigureInput{
		Agent:   "codex",
		BaseURL: "http://relay.example.com/custom",
		APIKey:  "sk-offline-verbatim-key-1234",
		Model:   "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if res.BaseURL != "http://relay.example.com/custom" {
		t.Fatalf("BaseURL rewritten: got %q, want verbatim", res.BaseURL)
	}
	if !r.IsConfigured(adapter) {
		t.Fatal("expected IsConfigured=true after ConfigureDirect")
	}
	if _, ok := r.HasBackupOnDisk(adapter, nil); !ok {
		t.Fatal("expected backup manifest on disk after ConfigureDirect")
	}
	if _, err := os.Stat(filepath.Join(appHome, "profiles", "codex.json")); err != nil {
		t.Fatalf("expected 0600 profile vault written: %v", err)
	}
}
