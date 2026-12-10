package engine

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type targetMemPathStore struct {
	val string
}

func (m *targetMemPathStore) Get() (string, error) { return m.val, nil }
func (m *targetMemPathStore) Set(v string) error   { m.val = v; return nil }

func findEnvItem(items []InstalledEnvItem, id string) (InstalledEnvItem, bool) {
	for _, it := range items {
		if it.ID == id {
			return it, true
		}
	}
	return InstalledEnvItem{}, false
}

func newTargetUninstallTestEngine(
	t *testing.T,
	appHome, codexHome, claudeHome string,
	codexAppInstalled *bool,
	codexAppLoc string,
	gitBashPathFn func() (string, bool),
	lookTool func(name string) (string, string, bool),
	runner install.CommandRunner,
	pathStore install.PathStore,
) *Engine {
	t.Helper()
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mirrorSrv.Close)

	codexAdapter := &codex.Adapter{
		DetectAppFn: func(context.Context) (bool, string) {
			if codexAppInstalled != nil && *codexAppInstalled {
				return true, codexAppLoc
			}
			return false, ""
		},
	}
	claudeAdapter := &claude.Adapter{
		FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) {
			if gitBashPathFn != nil {
				return gitBashPathFn()
			}
			return "", false
		},
	}

	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	falseVal := false
	printer.ForceRichStyle = &falseVal
	printer.IsTTYFunc = func() bool { return false }

	ok := true
	return &Engine{
		Version:  "0.5.0-test",
		UI:       printer,
		Registry: agent.NewRegistry(codexAdapter, claudeAdapter),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex":  codexHome,
			"claude": claudeHome,
		},
		HTTPClient: mirrorSrv.Client(),
		PathStore:  pathStore,
		Runner:     runner,
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: mirrorSrv.URL,
			HTTPClient:     mirrorSrv.Client(),
			OSOverride: &detect.OSInfo{
				GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true,
			},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if lookTool != nil {
					return lookTool(name)
				}
				return "", "", false
			},
			FreeDiskFn: func(string) (uint64, error) { return 50 << 30, nil },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}
}

func TestInstalledEnvDedupLockAndExternalNoDeadlock(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	managedNodeDir := install.RuntimeDir(appHome, "node")
	managedGitDir := install.RuntimeDir(appHome, "git")
	managedClaudeDir := install.ManagedInstallDir(appHome, claude.ManagedSubdir)

	if err := os.MkdirAll(managedNodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(managedGitDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(managedClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	managedNodeExe := filepath.Join(managedNodeDir, "node.exe")
	managedBashExe := filepath.Join(managedGitDir, "bin", "bash.exe")
	managedClaudeBin := filepath.Join(managedClaudeDir, "claude.cmd")
	externalCodexBin := filepath.Join(root, "external", "codex.cmd")

	claudeInstalled := true
	codexAppInstalled := false
	eng := newTargetUninstallTestEngine(
		t, appHome, codexHome, claudeHome,
		&codexAppInstalled, "",
		func() (string, bool) { return managedBashExe, true },
		func(name string) (string, string, bool) {
			switch name {
			case "node":
				return managedNodeExe, "v22.14.0", true
			case "codex":
				return externalCodexBin, "0.25.0", true
			case "claude":
				if claudeInstalled {
					return managedClaudeBin, "1.0.10", true
				}
			}
			return "", "", false
		},
		nil,
		&targetMemPathStore{},
	)

	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice: %v", err)
	}

	// Node must be deduplicated into a single dependency row.
	nodeCount := 0
	for _, it := range summary.InstalledEnv {
		if it.ID == "node" {
			nodeCount++
		}
	}
	if nodeCount != 1 {
		t.Fatalf("node entries = %d, want 1", nodeCount)
	}

	// External Codex CLI must be non-uninstallable with "系统已有".
	codexItem, ok := findEnvItem(summary.InstalledEnv, "codex")
	if !ok || codexItem.Managed || codexItem.CanUninstall || codexItem.BlockReason != "系统已有" {
		t.Fatalf("unexpected external codex item: %+v (found=%v)", codexItem, ok)
	}

	// Managed Node is locked ONLY by managed Claude Code (external Codex must NOT lock it).
	nodeItem, ok := findEnvItem(summary.InstalledEnv, "node")
	if !ok || !nodeItem.Managed || nodeItem.CanUninstall || len(nodeItem.UsedBy) != 1 || nodeItem.UsedBy[0] != "Claude Code" {
		t.Fatalf("unexpected managed node item: %+v (found=%v)", nodeItem, ok)
	}

	// Managed Git Bash is locked by Claude Code.
	gitItem, ok := findEnvItem(summary.InstalledEnv, "git-bash")
	if !ok || !gitItem.Managed || gitItem.CanUninstall || len(gitItem.UsedBy) != 1 || gitItem.UsedBy[0] != "Claude Code" {
		t.Fatalf("unexpected managed git-bash item: %+v (found=%v)", gitItem, ok)
	}

	// Once managed Claude Code is gone, managed Node and Git Bash both unlock even though external Codex remains.
	claudeInstalled = false
	summary2, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice after claude removal: %v", err)
	}
	nodeItem2, _ := findEnvItem(summary2.InstalledEnv, "node")
	if !nodeItem2.CanUninstall || len(nodeItem2.UsedBy) != 0 || nodeItem2.BlockReason != "" {
		t.Fatalf("expected managed node unlocked after managed claude removed, got: %+v", nodeItem2)
	}
	gitItem2, _ := findEnvItem(summary2.InstalledEnv, "git-bash")
	if !gitItem2.CanUninstall || len(gitItem2.UsedBy) != 0 {
		t.Fatalf("expected managed git-bash unlocked after managed claude removed, got: %+v", gitItem2)
	}
}

func TestUninstallTargetLifecycleNoSelfExitAndSharedConfigProtection(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	managedNodeDir := install.RuntimeDir(appHome, "node")
	managedCodexDir := install.ManagedInstallDir(appHome, codex.ManagedSubdir)
	if err := os.MkdirAll(managedNodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(managedCodexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed Codex config backup so we can verify shared-config protection.
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-target-test-123456",
		Model:    "gpt-5-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	// Seed state.json with managed node, codex CLI, and managed codex-app.
	st := state.New("0.5.0-test")
	nodeRT := st.EnsureRuntime("node")
	nodeRT.InstallDir = managedNodeDir
	st.AddRuntimePathEntry("node", managedNodeDir)
	ag := st.EnsureAgent("codex")
	ag.ManagedInstall = true
	ag.InstallDir = managedCodexDir
	st.AddAgentPathEntry("codex", managedCodexDir)
	st.AddRuntimeUser("node", "codex")
	comp := st.EnsureCompanion(ComponentIDCodexApp)
	comp.AgentID = "codex"
	comp.PackageName = "OpenAI.Codex"
	comp.Channel = "microsoft-cdn"
	if err := state.Save(appHome, st); err != nil {
		t.Fatalf("save state: %v", err)
	}

	pathStore := &targetMemPathStore{val: strings.Join([]string{managedCodexDir, managedNodeDir, filepath.Join(root, "sysbin")}, string(os.PathListSeparator))}
	codexAppInstalled := true
	var removedAppxCmd string
	runner := func(_ context.Context, _ string, args []string, _ []string) (string, error) {
		removedAppxCmd = strings.Join(args, " ")
		codexAppInstalled = false
		return "", nil
	}

	eng := newTargetUninstallTestEngine(
		t, appHome, codexHome, claudeHome,
		&codexAppInstalled, "Microsoft Store (OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0)",
		nil,
		func(name string) (string, string, bool) {
			switch name {
			case "node":
				if _, err := os.Stat(managedNodeDir); err == nil {
					return filepath.Join(managedNodeDir, "node.exe"), "v22.14.0", true
				}
			case "codex":
				if _, err := os.Stat(managedCodexDir); err == nil {
					return filepath.Join(managedCodexDir, "codex.cmd"), "0.25.0", true
				}
			}
			return "", "", false
		},
		runner,
		pathStore,
	)

	// 1. Trying to uninstall managed node while codex CLI still uses it must fail with UserError.
	err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "node", Yes: true})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected UserError when uninstalling locked node, got %v", err)
	}

	// 2. Uninstall codex CLI only: must NOT self-exit, must NOT remove node, and must KEEP shared config because codex-app is still installed.
	var fullTeardown bool
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex", Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall target codex: %v", err)
	}
	if fullTeardown {
		t.Fatalf("single-target uninstall must NEVER trigger fullTeardown")
	}
	if _, err := os.Stat(managedCodexDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed codex dir removed, err=%v", err)
	}
	if _, err := os.Stat(managedNodeDir); err != nil {
		t.Fatalf("single-target codex uninstall must NOT delete managed node: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("shared codex config must be preserved while codex-app is still installed: %v", err)
	}

	// 3. Uninstall managed codex-app: must call Remove-AppxPackage with exact -eq 'OpenAI.Codex', restore shared config backup, and NOT self-exit.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-app", Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall target codex-app: %v", err)
	}
	if fullTeardown {
		t.Fatalf("codex-app single uninstall must NEVER trigger fullTeardown")
	}
	if !strings.Contains(removedAppxCmd, "-eq 'OpenAI.Codex'") || !strings.Contains(removedAppxCmd, "Remove-AppxPackage") {
		t.Fatalf("unexpected PowerShell remove command: %q", removedAppxCmd)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected codex config restored (removed) once all codex variants are uninstalled")
	}

	// 4. Now node is unlocked: uninstall target node must succeed without self-exit, and CanFullUninstall stays true for AppHome cleanup.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "node", Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall target node: %v", err)
	}
	if fullTeardown {
		t.Fatalf("node single uninstall must NEVER trigger fullTeardown")
	}
	if _, err := os.Stat(managedNodeDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed node dir removed, err=%v", err)
	}
	summaryAfter, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice after all single uninstalls: %v", err)
	}
	if !summaryAfter.CanFullUninstall {
		t.Fatalf("expected CanFullUninstall=true while state.json footprint remains in AppHome")
	}

	// 5. Full uninstall (All: true) triggers fullTeardown and removes state.json.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall all: %v", err)
	}
	if !fullTeardown {
		t.Fatalf("expected fullTeardown=true for All: true")
	}
	if _, err := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("expected state.json removed after full uninstall")
	}
}

func TestUninstallTargetRuntimeDiskFallbackAndNonCodexSafety(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	// Physical runtimes/git dir exists WITHOUT any state.json record.
	managedGitDir := install.RuntimeDir(appHome, "git")
	managedGitCmd := filepath.Join(managedGitDir, "cmd")
	if err := os.MkdirAll(managedGitCmd, 0o755); err != nil {
		t.Fatal(err)
	}
	pathStore := &targetMemPathStore{val: strings.Join([]string{managedGitCmd, filepath.Join(root, "sysbin")}, string(os.PathListSeparator))}

	eng := newTargetUninstallTestEngine(t, appHome, codexHome, claudeHome, nil, "", nil, nil, nil, pathStore)

	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "git-bash", Yes: true}); err != nil {
		t.Fatalf("disk-fallback git-bash uninstall failed: %v", err)
	}
	if _, err := os.Stat(managedGitDir); !os.IsNotExist(err) {
		t.Fatalf("expected physical runtimes/git dir removed by fallback")
	}
	if strings.Contains(strings.ToLower(pathStore.val), strings.ToLower(managedGitCmd)) {
		t.Fatalf("expected managed git cmd path removed from PATH, got %q", pathStore.val)
	}

	// Safety red-line: uninstallManagedCodexApp must refuse any non-codex package (e.g. OpenAI.ChatGPT).
	err := eng.uninstallManagedCodexApp(context.Background(), "OpenAI.ChatGPT")
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected UserError refusing non-codex package OpenAI.ChatGPT, got %v", err)
	}
}

func TestUninstallAgentCodexPreservesStateAndConfigWhenManagedCodexAppPresent(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	codexNPM := install.ManagedInstallDir(appHome, codex.ManagedSubdir)
	if err := os.MkdirAll(codexNPM, 0o755); err != nil {
		t.Fatal(err)
	}
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-codex-shared-123456",
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.2.0")
	ag := st.EnsureAgent("codex")
	ag.ManagedInstall = true
	ag.InstallDir = codexNPM
	ag.BackupDir = cw.BackupDir()
	comp := st.EnsureCompanion(ComponentIDCodexApp)
	comp.AgentID = "codex"
	comp.PackageName = "OpenAI.Codex"
	comp.Channel = "microsoft-cdn"
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	pathStore := &targetMemPathStore{val: strings.Join([]string{codexNPM, filepath.Join(root, "sysbin")}, string(os.PathListSeparator))}
	codexAppInstalled := true
	eng := newTargetUninstallTestEngine(t, appHome, codexHome, claudeHome, &codexAppInstalled, "Microsoft Store (OpenAI.Codex_26.1201.0_x64__2p2nqsd0c76g0)", nil, nil, nil, pathStore)

	fullTeardown := false
	if err := eng.RunUninstall(context.Background(), UninstallOptions{
		Agent:        "codex",
		Yes:          true,
		FullTeardown: &fullTeardown,
	}); err != nil {
		t.Fatalf("RunUninstall --agent codex failed: %v", err)
	}
	if fullTeardown {
		t.Fatalf("expected fullTeardown=false while managed codex-app remains")
	}
	if _, err := os.Stat(filepath.Join(appHome, "state.json")); err != nil {
		t.Fatalf("expected state.json preserved while managed codex-app remains: %v", err)
	}
	afterSt, err := state.Load(appHome, "0.2.0")
	if err != nil {
		t.Fatalf("state.Load: %v", err)
	}
	if afterSt.Companions[ComponentIDCodexApp] == nil {
		t.Fatalf("expected managed codex-app companion record preserved in state.json")
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("expected shared ~/.codex/config.toml preserved while Codex App is installed: %v", err)
	}
}

func TestUninstallManagedCodexCLICleansPrivateNetworkSidecarWhenUnmanagedCodexAppPresent(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	codexNPM := install.ManagedInstallDir(appHome, codex.ManagedSubdir)
	if err := os.MkdirAll(codexNPM, 0o755); err != nil {
		t.Fatal(err)
	}
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	}); err != nil {
		t.Fatal(err)
	}

	// Only managed Codex CLI is in state.json; Codex App is pre-installed (unmanaged, not in st.Companions).
	st := state.New("0.2.0")
	ag := st.EnsureAgent("codex")
	ag.ManagedInstall = true
	ag.InstallDir = codexNPM
	ag.BackupDir = cw.BackupDir()
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	pathStore := &targetMemPathStore{val: strings.Join([]string{codexNPM, filepath.Join(root, "sysbin")}, string(os.PathListSeparator))}
	codexAppInstalled := true
	eng := newTargetUninstallTestEngine(t, appHome, codexHome, claudeHome, &codexAppInstalled, "Microsoft Store (OpenAI.Codex_26.1201.0_x64__2p2nqsd0c76g0)", nil, nil, nil, pathStore)

	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "codex", Yes: true}); err != nil {
		t.Fatalf("RunUninstall --agent codex failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "agent-onboard-network.json")); !os.IsNotExist(err) {
		t.Fatalf("expected private agent-onboard-network.json removed on uninstall, err=%v", err)
	}
	if _, err := os.Stat(cw.BackupDir()); !os.IsNotExist(err) {
		t.Fatalf("expected empty backup-agent-onboard removed after cleaning sidecar, err=%v", err)
	}
}
