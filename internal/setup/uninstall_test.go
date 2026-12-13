package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestUninstallManagedStoreAppAllowlist(t *testing.T) {
	r := &Runner{TargetOS: "windows"}
	err := r.UninstallManagedStoreApp(context.Background(), catalog.ComponentCodexApp, "OpenAI.ChatGPT")
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected allowlist UserError for OpenAI.ChatGPT, got %v", err)
	}
}

type memSetupPathStore struct{ val string }

func (m *memSetupPathStore) Get() (string, error) { return m.val, nil }
func (m *memSetupPathStore) Set(v string) error   { m.val = v; return nil }

func TestUninstallNilStateCleansDiskWithoutOverwritingStateJSON(t *testing.T) {
	appHome := t.TempDir()
	codexDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinelState := `{"schema_version":3,"tool_version":"sentinel-preserve","targets":{"claude-cli":{"id":"claude-cli","managed_install":true}}}`
	statePath := filepath.Join(appHome, "state.json")
	if err := os.WriteFile(statePath, []byte(sentinelState), 0o600); err != nil {
		t.Fatal(err)
	}

	ps := &memSetupPathStore{val: codexDir + string(os.PathListSeparator) + "/keep/bin"}
	r := &Runner{
		AppHome:   appHome,
		TargetOS:  "windows",
		PathStore: ps,
	}
	if err := r.UninstallTargetBinary(context.Background(), nil, catalog.ComponentCodexCLI, codex.New(), false); err != nil {
		t.Fatalf("UninstallTargetBinary with nil state failed: %v", err)
	}
	if _, err := os.Stat(codexDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed codex-cli dir removed when st == nil, stat err=%v", err)
	}
	if strings.Contains(ps.val, codexDir) {
		t.Fatalf("expected managed codex-cli PATH entry removed when st == nil, got %q", ps.val)
	}
	gotState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("expected existing state.json preserved on disk: %v", err)
	}
	if string(gotState) != sentinelState {
		t.Fatalf("state.json was modified when st == nil:\ngot:  %s\nwant: %s", string(gotState), sentinelState)
	}
}

func TestExplicitExternalUninstall(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	if err := os.MkdirAll(appHome, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. External Store wt uninstalls via allowlisted Remove-AppxPackage without state record.
	var removedCmd string
	var out bytes.Buffer
	r := &Runner{
		Version:   "0.6.0-test",
		UI:        ui.NewPrinter(strings.NewReader(""), &out, &out),
		AppHome:   appHome,
		TargetOS:  "windows",
		PathStore: &memSetupPathStore{},
		CmdRunner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			removedCmd = strings.Join(args, " ")
			return "", nil
		},
		ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
			if id == catalog.ComponentWT {
				return ComponentProbe{
					Installed: true,
					Managed:   false,
					Version:   "1.24.11911.0",
					Location:  "Microsoft Store (Microsoft.WindowsTerminal_1.24.11911.0_x64__8wekyb3d8bbwe)",
				}
			}
			return ComponentProbe{}
		},
	}
	if err := r.UninstallRuntime(context.Background(), state.New("0.6.0-test"), catalog.ComponentWT); err != nil {
		t.Fatalf("external wt UninstallRuntime failed: %v", err)
	}
	if !strings.Contains(removedCmd, "Microsoft.WindowsTerminal") || !strings.Contains(removedCmd, "Remove-AppxPackage") {
		t.Fatalf("unexpected external wt remove command: %q", removedCmd)
	}

	extDir := filepath.Join(root, "ext-agy")
	_ = os.MkdirAll(extDir, 0o755)
	extAgy := filepath.Join(extDir, "agy.exe")
	_ = os.WriteFile(extAgy, []byte("old-agy"), 0o755)
	r.ProbeComponentFn = func(_ context.Context, id string) ComponentProbe {
		return ComponentProbe{Installed: id == catalog.ComponentAntigravityCLI, Location: extAgy}
	}
	if err := r.UninstallTargetBinary(context.Background(), state.New(r.Version), catalog.ComponentAntigravityCLI, antigravity.NewCLI(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(extAgy); !os.IsNotExist(err) {
		t.Fatalf("expected old external agy.exe removed, stat err=%v", err)
	}

	residualFile := filepath.Join(root, "ext-custom", "claude-wrapper.exe")
	_ = os.MkdirAll(filepath.Dir(residualFile), 0o755)
	_ = os.WriteFile(residualFile, []byte("still-here"), 0o755)
	if err := r.uninstallExternalComponent(context.Background(), catalog.ComponentClaudeCLI, residualFile); err == nil {
		t.Fatalf("expected error when external binary still exists on disk after uninstall")
	}
}
