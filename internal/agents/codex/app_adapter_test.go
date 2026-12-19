package codex

import (
	"context"
	"path/filepath"
	"strings"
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

func TestCodexCLIAndAppHaveSeparatePresetManifestsAndDiskReflection(t *testing.T) {
	sharedHome := filepath.Join(t.TempDir(), "codex-presets")
	deps := agent.RuntimeDeps{ConfigHomeOverride: sharedHome}
	cliW, err := NewCLI().Config(deps)
	if err != nil {
		t.Fatalf("CLI Config: %v", err)
	}
	appW, err := NewApp().Config(deps)
	if err != nil {
		t.Fatalf("App Config: %v", err)
	}

	cliItems := cliW.PresetItems("windows", "zh-CN", nil)
	appItems := appW.PresetItems("windows", "zh-CN", nil)
	if len(cliItems) != 8 {
		t.Fatalf("expected 8 codex-cli presets on windows, got %d", len(cliItems))
	}
	if len(appItems) != 5 {
		t.Fatalf("expected 5 codex-app presets on windows (no CLI-only rules), got %d", len(appItems))
	}
	for _, it := range appItems {
		if it.Key == "projects.trust" || it.Key == "notice.hide_world_writable_warning" || it.Key == "file_opener" {
			t.Fatalf("codex-app preset list must not include CLI-only key %q", it.Key)
		}
		if it.Key == "model_reasoning_effort" {
			t.Fatalf("codex-app must not include model_reasoning_effort")
		}
		if it.Control == config.PresetControlSelect && len(it.Options) > config.MaxSelectPresetOptions {
			t.Fatalf("select preset %q exceeds MaxSelectPresetOptions (%d)", it.Key, len(it.Options))
		}
	}
	for _, it := range cliItems {
		if it.Key == "model_reasoning_effort" {
			t.Fatalf("codex-cli must not include model_reasoning_effort")
		}
		if it.Control == config.PresetControlSelect && len(it.Options) > config.MaxSelectPresetOptions {
			t.Fatalf("select preset %q exceeds MaxSelectPresetOptions (%d)", it.Key, len(it.Options))
		}
	}

	// Explicit value edit via codex-app writes to shared config.toml and reflects on read-back.
	if _, err := appW.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{WindowsSandboxDefaultKey: true, "project_doc_fallback_filenames": true},
		Values: map[string]string{
			WindowsSandboxDefaultKey:         "elevated",
			"project_doc_fallback_filenames": "CLAUDE.md, CURSOR.md",
		},
		Explicit: true,
	}); err != nil {
		t.Fatalf("appW.ApplyPresets: %v", err)
	}
	reflected := appW.PresetItems("windows", "zh-CN", nil)
	gotVals := map[string]string{}
	for _, it := range reflected {
		gotVals[it.Key] = it.Value
	}
	if gotVals[WindowsSandboxDefaultKey] != "elevated" {
		t.Fatalf("expected reflected windows.sandbox=elevated, got %q", gotVals[WindowsSandboxDefaultKey])
	}
	if gotVals["project_doc_fallback_filenames"] != "CLAUDE.md, CURSOR.md" {
		t.Fatalf("expected reflected fallbacks='CLAUDE.md, CURSOR.md', got %q", gotVals["project_doc_fallback_filenames"])
	}
}

func TestCodexAppManualGuideHasNoBulletPrefix(t *testing.T) {
	for _, goos := range []string{"windows", "darwin"} {
		guide := CodexAppManualGuideForOS(goos)
		if len(guide) == 0 {
			t.Fatalf("CodexAppManualGuideForOS(%q) returned empty slice", goos)
		}
		for i, line := range guide {
			if strings.HasPrefix(strings.TrimSpace(line), "•") {
				t.Fatalf("CodexAppManualGuideForOS(%q)[%d] has redundant bullet prefix: %q", goos, i, line)
			}
		}
	}
}
