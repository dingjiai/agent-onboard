package codex

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestAppAdapterMetaAndSharedCodexConfig(t *testing.T) {
	app := NewApp()
	meta := app.Meta()
	if meta.ID != catalog.ComponentCodexApp {
		t.Fatalf("Meta().ID = %q, want %q", meta.ID, catalog.ComponentCodexApp)
	}
	if meta.Kind != catalog.TargetKindApp {
		t.Fatalf("Meta().Kind = %q, want %q", meta.Kind, catalog.TargetKindApp)
	}
	if meta.AuthScope != catalog.AuthScopeCodex {
		t.Fatalf("Meta().AuthScope = %q, want %q", meta.AuthScope, catalog.AuthScopeCodex)
	}

	// Verify shared CodexWriter with Codex CLI via ConfigHomeOverride.
	sharedHome := filepath.Join(t.TempDir(), "codex-shared")
	deps := agent.RuntimeDeps{ConfigHomeOverride: sharedHome}
	cliW, err := NewCLI().Config(deps)
	if err != nil {
		t.Fatalf("CLI Config: %v", err)
	}
	if _, err := cliW.Write(config.WriteOptions{
		BaseURL: "https://relay.example.com/v1",
		APIKey:  "sk-shared-codex-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("CLI Write: %v", err)
	}

	appW, err := app.Config(deps)
	if err != nil {
		t.Fatalf("App Config: %v", err)
	}
	cur, err := appW.ReadCurrent()
	if err != nil {
		t.Fatalf("App ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://relay.example.com/v1" || cur.Model != "gpt-5.4-codex" {
		t.Fatalf("App did not read shared Codex config: %+v", cur)
	}

	det, err := app.Detect(context.Background(), deps, nil)
	if err != nil {
		t.Fatalf("App Detect: %v", err)
	}
	if !det.Configured {
		t.Fatalf("expected App Detect Configured=true when shared config is written")
	}

	if model, fallback := app.SelectModel([]string{"gpt-5.4-codex", "gpt-4o"}); model != "gpt-5.4-codex" || fallback {
		t.Fatalf("SelectModel = (%q, %v), want (gpt-5.4-codex, false)", model, fallback)
	}
	hints := app.WrapUpHints(nil, nil)
	if hints.LaunchCommand != "Codex App" {
		t.Fatalf("WrapUpHints.LaunchCommand = %q, want Codex App", hints.LaunchCommand)
	}
}
