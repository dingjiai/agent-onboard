package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
)

func TestAppAdapterMetaAndSharedCodexWriter(t *testing.T) {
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

	home := t.TempDir()
	deps := agent.RuntimeDeps{ConfigHomeOverride: home, TargetOS: "windows"}

	w, err := app.Config(deps)
	if err != nil || w == nil {
		t.Fatalf("app.Config: (%v, %v)", w, err)
	}
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-shared-codex-123456",
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatalf("shared CodexWriter.Write: %v", err)
	}

	// Verify CLI adapter sees the exact same shared ~/.codex config.
	cli := NewCLI()
	cliWriter, err := cli.Config(deps)
	if err != nil {
		t.Fatalf("cli.Config: %v", err)
	}
	cur, err := cliWriter.ReadCurrent()
	if err != nil || cur.BaseURL != "https://api.example.com/v1" || cur.Model != "gpt-5-codex" {
		t.Fatalf("CLI ReadCurrent mismatch: cur=%+v err=%v", cur, err)
	}
}

func TestAppAdapterDetectAppxAndExeFallback(t *testing.T) {
	home := t.TempDir()
	deps := agent.RuntimeDeps{ConfigHomeOverride: home, TargetOS: "windows"}

	app := &AppAdapter{
		FileCandidatesFn: func() []string { return nil },
		DetectAppxFn: func(context.Context) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{
				PackageFullName: "OpenAI.Codex_1.2.3.0_x64__abc",
				PackageName:     "OpenAI.Codex",
				ArchVersion:     "1.2.3.0",
			}, true
		},
	}
	det, err := app.Detect(context.Background(), deps, nil)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !det.Installed || det.Version != "1.2.3.0" || det.Location != "Microsoft Store (OpenAI.Codex_1.2.3.0_x64__abc)" {
		t.Fatalf("unexpected Appx detect result: %+v", det)
	}

	// Standalone .exe fallback
	exePath := filepath.Join(t.TempDir(), "Codex.exe")
	if err := os.WriteFile(exePath, []byte("fake-codex-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	appExe := &AppAdapter{
		FileCandidatesFn: func() []string { return []string{exePath} },
		DetectAppxFn:     func(context.Context) (detect.AppxPackageInfo, bool) { return detect.AppxPackageInfo{}, false },
	}
	detExe, err := appExe.Detect(context.Background(), deps, nil)
	if err != nil {
		t.Fatalf("Detect(exe): %v", err)
	}
	if !detExe.Installed || detExe.Location != exePath {
		t.Fatalf("unexpected exe detect result: %+v", detExe)
	}

	// Non-Windows Install returns clean UserError
	if err := app.Install(context.Background(), agent.RuntimeDeps{TargetOS: "linux"}, nil, nil); err == nil {
		t.Fatal("expected error installing Codex App on linux")
	}
}
