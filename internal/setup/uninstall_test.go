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

type memSetupPathStore struct {
	val    string
	setErr error
}

func (m *memSetupPathStore) Get() (string, error) { return m.val, nil }
func (m *memSetupPathStore) Set(v string) error {
	if m.setErr != nil {
		return m.setErr
	}
	m.val = v
	return nil
}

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
	if err := r.UninstallTargetBinary(context.Background(), nil, catalog.ComponentCodexCLI, codex.New(), false, nil); err != nil {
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
	wtProbe := ComponentProbe{
		Installed: true,
		Managed:   false,
		Version:   "1.24.11911.0",
		Location:  "Microsoft Store (Microsoft.WindowsTerminal_1.24.11911.0_x64__8wekyb3d8bbwe)",
	}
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
				return wtProbe
			}
			return ComponentProbe{}
		},
	}
	if err := r.UninstallRuntime(context.Background(), state.New("0.6.0-test"), catalog.ComponentWT, &wtProbe); err != nil {
		t.Fatalf("external wt UninstallRuntime failed: %v", err)
	}
	if !strings.Contains(removedCmd, "Microsoft.WindowsTerminal") || !strings.Contains(removedCmd, "Remove-AppxPackage") {
		t.Fatalf("unexpected external wt remove command: %q", removedCmd)
	}

	extDir := filepath.Join(root, "ext-agy")
	_ = os.MkdirAll(extDir, 0o755)
	extAgy := filepath.Join(extDir, "agy.exe")
	_ = os.WriteFile(extAgy, []byte("old-agy"), 0o755)
	agyProbe := ComponentProbe{Installed: true, Managed: false, Version: "0.2.0", Location: extAgy}
	r.ProbeComponentFn = func(_ context.Context, id string) ComponentProbe {
		if id == catalog.ComponentAntigravityCLI {
			return agyProbe
		}
		return ComponentProbe{}
	}
	if err := r.UninstallTargetBinary(context.Background(), state.New(r.Version), catalog.ComponentAntigravityCLI, antigravity.NewCLI(), false, &agyProbe); err != nil {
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

func TestUninstallCopyConsistencyAndNoManagedExternalCrossfall(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	copyA, copyB, extNode := filepath.Join(root, "ext-a", "codex.cmd"), filepath.Join(root, "ext-b", "codex.cmd"), filepath.Join(root, "ext-node", "node.exe")
	for _, f := range []string{copyA, copyB, extNode} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var cmdCalls int
	var lastCmd string
	var cmdErr error
	var liveProbe ComponentProbe
	var out bytes.Buffer
	r := &Runner{
		Version: "0.6.0-test", UI: ui.NewPrinter(strings.NewReader(""), &out, &out),
		AppHome: appHome, TargetOS: "windows", PathStore: &memSetupPathStore{},
		CmdRunner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			cmdCalls++
			lastCmd = strings.Join(args, " ")
			return "", cmdErr
		},
		ProbeComponentFn: func(context.Context, string) ComponentProbe { return liveProbe },
	}

	expectCopyA := &ComponentProbe{Installed: true, Version: "0.25.0", Location: copyA}

	// 1. Same-version external path swap A -> B rejected without deleting B.
	liveProbe = ComponentProbe{Installed: true, Version: "0.25.0", Location: copyB}
	if err := r.UninstallTargetBinary(context.Background(), state.New(r.Version), catalog.ComponentCodexCLI, codex.New(), false, expectCopyA); err == nil || cmdCalls != 0 {
		t.Fatalf("expected A->B drift error with 0 cmdCalls, err=%v cmdCalls=%d", err, cmdCalls)
	}
	if _, err := os.Stat(copyB); err != nil {
		t.Fatalf("expected copy B untouched: %v", err)
	}

	// 2. Confirmed managed copy vanished exposing external copy -> never falls through to delete external copy.
	liveProbe = *expectCopyA
	expectManagedCodex := &ComponentProbe{Installed: true, Managed: true, Version: "0.25.0", Location: filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")}
	if err := r.UninstallTargetBinary(context.Background(), state.New(r.Version), catalog.ComponentCodexCLI, codex.New(), false, expectManagedCodex); err == nil {
		t.Fatal("expected error when managed codex vanished exposing external copy")
	}
	liveProbe = ComponentProbe{Installed: true, Version: "22.14.0", Location: extNode}
	expectManagedNode := &ComponentProbe{Installed: true, Managed: true, Version: "22.14.0", Location: filepath.Join(appHome, "runtimes", "node", "node.exe")}
	if err := r.UninstallRuntime(context.Background(), state.New(r.Version), catalog.ComponentNode, expectManagedNode); err == nil {
		t.Fatal("expected error when managed node vanished exposing external node")
	}
	for _, p := range []string{copyA, extNode} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s untouched: %v", p, err)
		}
	}

	// 3. Confirmed external copy A while stale managed dir exists -> deletes external A, leaves stale managed dir intact.
	staleManagedDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if err := os.MkdirAll(staleManagedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := state.New(r.Version)
	tg := st.EnsureTarget(catalog.ComponentCodexCLI)
	tg.ManagedInstall, tg.InstallDir = true, staleManagedDir
	liveProbe = *expectCopyA
	if err := r.UninstallTargetBinary(context.Background(), st, catalog.ComponentCodexCLI, codex.New(), false, expectCopyA); err != nil {
		t.Fatalf("expected external copy A uninstall to succeed: %v", err)
	}
	if _, err := os.Stat(copyA); !os.IsNotExist(err) {
		t.Fatalf("expected external copy A deleted, err=%v", err)
	}
	if _, err := os.Stat(staleManagedDir); err != nil {
		t.Fatalf("expected stale managed dir preserved: %v", err)
	}

	// 4. Store drift aborts before Remove-AppxPackage; confirmed package wins over stale state; failure retains state.json.
	cmdCalls = 0
	stStore := state.New(r.Version)
	tgApp := stStore.EnsureTarget(catalog.ComponentCodexApp)
	tgApp.ManagedInstall, tgApp.PackageName = true, "OpenAI.Codex"
	if err := state.Save(appHome, stStore); err != nil {
		t.Fatal(err)
	}
	expectBeta := &ComponentProbe{
		Installed: true, Managed: true, Version: "26.1209.4107.0",
		Location:        "Microsoft Store (OpenAI.CodexBeta_26.1209.4107.0_x64__2p2nqsd0c76g0)",
		PackageFullName: "OpenAI.CodexBeta_26.1209.4107.0_x64__2p2nqsd0c76g0",
		BundleVersion:   "2026.200.1.0",
	}
	liveProbe = *expectBeta
	liveProbe.BundleVersion = "2026.215.100.0"
	if err := r.UninstallTargetBinary(context.Background(), stStore, catalog.ComponentCodexApp, codex.NewApp(), true, expectBeta); err == nil || cmdCalls != 0 {
		t.Fatalf("expected Store drift to abort with 0 cmdCalls, err=%v cmdCalls=%d", err, cmdCalls)
	}
	liveProbe = *expectBeta
	cmdErr = errors.New("Remove-AppxPackage access denied")
	if err := r.UninstallTargetBinary(context.Background(), stStore, catalog.ComponentCodexApp, codex.NewApp(), true, expectBeta); err == nil || !stStore.HasManagedTarget(catalog.ComponentCodexApp) {
		t.Fatalf("expected Store failure to retain managed record, err=%v", err)
	}
	cmdErr = nil
	if err := r.UninstallTargetBinary(context.Background(), stStore, catalog.ComponentCodexApp, codex.NewApp(), true, expectBeta); err != nil || !strings.Contains(lastCmd, "PackageFullName -eq 'OpenAI.CodexBeta_26.1209.4107.0_x64__2p2nqsd0c76g0'") {
		t.Fatalf("expected confirmed OpenAI.CodexBeta PackageFullName removed, err=%v cmd=%q", err, lastCmd)
	}
}

func TestUninstallSelfDeferredModesAndEmptyStateCleanup(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	binDir := filepath.Join(appHome, "bin")
	binExe := filepath.Join(binDir, "agent-onboard.exe")
	standaloneExe := filepath.Join(root, "Downloads", "agent-onboard-x64.exe")
	testBinaryExe := filepath.Join(root, "tmp", "agent-onboard.test.exe")
	for _, f := range []string{binExe, standaloneExe, testBinaryExe} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st := state.New("0.6.0-test")
	st.SelfBinDir = binDir
	st.AddSelfPathEntry(binDir)
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	var gotExe, gotBin, gotHome string
	curExe := binExe
	r := &Runner{
		AppHome:   appHome,
		TargetOS:  "windows",
		PathStore: &memSetupPathStore{val: binDir},
		ExePathFn: func() (string, error) { return curExe, nil },
		DeferredSelfDeleteFn: func(exePath, bDir, aHome string) error {
			gotExe, gotBin, gotHome = exePath, bDir, aHome
			return nil
		},
	}

	// 1. Running from <AppHome>/bin schedules deferred delete for (binExe, binDir, appHome) and removes self-only state.json.
	if err := r.UninstallSelf(st); err != nil {
		t.Fatalf("UninstallSelf from binDir: %v", err)
	}
	if gotExe != binExe || gotBin != binDir || gotHome != appHome {
		t.Fatalf("unexpected bin deferred args: exe=%q bin=%q home=%q", gotExe, gotBin, gotHome)
	}
	if _, err := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("expected self-only state.json removed, stat err=%v", err)
	}

	// 2. Running standalone exe schedules deferred delete for (standaloneExe, "", "") without touching parent directory.
	gotExe, gotBin, gotHome = "", "dirty", "dirty"
	curExe = standaloneExe
	if err := r.UninstallSelf(state.New("0.6.0-test")); err != nil {
		t.Fatalf("UninstallSelf standalone: %v", err)
	}
	if gotExe != standaloneExe || gotBin != "" || gotHome != "" {
		t.Fatalf("unexpected standalone deferred args: exe=%q bin=%q home=%q", gotExe, gotBin, gotHome)
	}

	// 3. Running *.test.exe never invokes self-delete on test runner binaries.
	gotExe = ""
	curExe = testBinaryExe
	if err := r.UninstallSelf(state.New("0.6.0-test")); err != nil || gotExe != "" {
		t.Fatalf("test runner binary must never be self-deleted: err=%v gotExe=%q", err, gotExe)
	}
}
