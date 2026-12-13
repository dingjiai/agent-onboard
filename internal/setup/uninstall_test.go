package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestExternalUninstallAndCleanupExternalCopyBestEffort(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	if err := os.MkdirAll(appHome, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. External Store wt uninstalls via allowlisted Remove-AppxPackage without state record.
	var removedCmd string
	var out bytes.Buffer
	r := &Runner{
		Version:  "0.6.0-test",
		UI:       ui.NewPrinter(strings.NewReader(""), &out, &out),
		AppHome:  appHome,
		TargetOS: "windows",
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

	// 2. CleanupExternalCopyBestEffort cleans external single-binary agy copy after managed upgrade.
	extDir := filepath.Join(root, "ext-agy")
	_ = os.MkdirAll(extDir, 0o755)
	extAgy := filepath.Join(extDir, "agy.exe")
	_ = os.WriteFile(extAgy, []byte("old-agy"), 0o755)
	cleaned, warn := r.CleanupExternalCopyBestEffort(context.Background(), catalog.ComponentAntigravityCLI, extAgy)
	if !cleaned || warn != "" {
		t.Fatalf("expected external agy cleaned with empty warning, got cleaned=%v warn=%q", cleaned, warn)
	}
	if _, err := os.Stat(extAgy); !os.IsNotExist(err) {
		t.Fatalf("expected old external agy.exe removed, stat err=%v", err)
	}

	// 3. CleanupExternalCopyBestEffort on unknown runtime dir returns honest warning without panicking/failing.
	unknownNode := filepath.Join(root, "custom-node", "node.exe")
	_ = os.MkdirAll(filepath.Dir(unknownNode), 0o755)
	_ = os.WriteFile(unknownNode, []byte("node"), 0o755)
	cleaned2, warn2 := r.CleanupExternalCopyBestEffort(context.Background(), catalog.ComponentNode, unknownNode)
	if cleaned2 || warn2 == "" {
		t.Fatalf("expected cleaned=false with honest warning for unknown runtime dir, got cleaned=%v warn=%q", cleaned2, warn2)
	}

	// 4. Residual-file guard: if externalLocation still exists on disk after uninstall, must return error (no fake success).
	residualFile := filepath.Join(root, "ext-custom", "claude-wrapper.exe")
	_ = os.MkdirAll(filepath.Dir(residualFile), 0o755)
	_ = os.WriteFile(residualFile, []byte("still-here"), 0o755)
	if err := r.uninstallExternalComponent(context.Background(), catalog.ComponentClaudeCLI, residualFile); err == nil {
		t.Fatalf("expected error when external binary still exists on disk after uninstall")
	}
}
