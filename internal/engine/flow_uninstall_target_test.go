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
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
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
	lookTool func(name string) (string, string, bool),
	runner install.CommandRunner,
	pathStore install.PathStore,
) *Engine {
	t.Helper()
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mirrorSrv.Close)

	codexAppAdapter := codex.NewApp()

	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	falseVal := false
	printer.ForceRichStyle = &falseVal
	printer.IsTTYFunc = func() bool { return false }

	ok := true
	return &Engine{
		Version:  "0.5.0-test",
		UI:       printer,
		Registry: agent.NewRegistry(codex.NewCLI(), codexAppAdapter, claude.NewCLI()),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex":      codexHome,
			"codex-cli":  codexHome,
			"codex-app":  codexHome,
			"claude":     claudeHome,
			"claude-cli": claudeHome,
		},
		HTTPClient: mirrorSrv.Client(),
		PathStore:  pathStore,
		Runner:     runner,
		DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			if opts.ExactName == catalog.AppxNameCodexApp && codexAppInstalled != nil && *codexAppInstalled {
				pkgFull, _ := catalog.ExtractStorePackageInner(codexAppLoc)
				if pkgFull == "" {
					pkgFull = "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0"
				}
				archVer := ""
				if parts := strings.Split(pkgFull, "_"); len(parts) >= 2 {
					archVer = parts[1]
				}
				return detect.AppxPackageInfo{
					PackageFullName: pkgFull,
					PackageName:     catalog.AppxNameCodexApp,
					ArchVersion:     archVer,
				}, true
			}
			return detect.AppxPackageInfo{}, false
		},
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

func TestInstalledEnvDynamicProtectionAndRecommendedAlwaysRemovable(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	managedNodeDir := install.RuntimeDir(appHome, "node")
	managedGitDir := install.RuntimeDir(appHome, "git")
	managedPwshDir := install.RuntimeDir(appHome, "pwsh")
	managedClaudeDir := install.ManagedInstallDir(appHome, claude.ManagedSubdir)

	for _, d := range []string{managedNodeDir, filepath.Join(managedGitDir, "bin"), managedPwshDir, managedClaudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	managedNodeExe := filepath.Join(managedNodeDir, "node.exe")
	managedBashExe := filepath.Join(managedGitDir, "bin", "bash.exe")
	managedPwshExe := filepath.Join(managedPwshDir, "pwsh.exe")
	managedClaudeBin := filepath.Join(managedClaudeDir, "claude.cmd")
	externalCodexBin := filepath.Join(root, "external", "codex.cmd")
	for _, f := range []string{managedBashExe, managedPwshExe} {
		if err := os.WriteFile(f, []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	claudeInstalled := true
	codexAppInstalled := false
	eng := newTargetUninstallTestEngine(
		t, appHome, codexHome, claudeHome,
		&codexAppInstalled, "",
		func(name string) (string, string, bool) {
			switch name {
			case "node":
				return managedNodeExe, "v26.15.0", true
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

	// External Codex CLI is individually removable (no Managed lock) and carries its detected Location.
	codexItem, ok := findEnvItem(summary.InstalledEnv, catalog.ComponentCodexCLI)
	if !ok || codexItem.Managed || !codexItem.CanUninstall || codexItem.Location != externalCodexBin {
		t.Fatalf("unexpected external codex-cli item: %+v (found=%v)", codexItem, ok)
	}

	// Managed Node (RequiredDep) surfaces all installed dependents (both Codex CLI and Claude Code) in UsedBy
	// for confirmation warnings, while remaining individually removable (CanUninstall=true).
	nodeItem, ok := findEnvItem(summary.InstalledEnv, catalog.ComponentNode)
	if !ok || !nodeItem.Managed || !nodeItem.CanUninstall || len(nodeItem.UsedBy) != 2 {
		t.Fatalf("unexpected managed node item: %+v (found=%v)", nodeItem, ok)
	}

	// Managed Git and PowerShell 7 (RecommendedDeps) are always individually removable.
	gitItem, ok := findEnvItem(summary.InstalledEnv, catalog.ComponentGit)
	if !ok || !gitItem.Managed || !gitItem.CanUninstall || gitItem.Tier != EnvTierRecommended {
		t.Fatalf("expected managed git (recommended) always removable, got: %+v (found=%v)", gitItem, ok)
	}
	pwshItem, ok := findEnvItem(summary.InstalledEnv, catalog.ComponentPwsh)
	if !ok || !pwshItem.Managed || !pwshItem.CanUninstall || pwshItem.Tier != EnvTierRecommended {
		t.Fatalf("expected managed pwsh (recommended) always removable, got: %+v (found=%v)", pwshItem, ok)
	}

	// Once Claude Code is removed, UsedBy narrows to remaining Codex CLI.
	claudeInstalled = false
	summary2, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice after claude removal: %v", err)
	}
	nodeItem2, _ := findEnvItem(summary2.InstalledEnv, catalog.ComponentNode)
	if !nodeItem2.CanUninstall || len(nodeItem2.UsedBy) != 1 || nodeItem2.UsedBy[0] != "Codex CLI" {
		t.Fatalf("expected managed node UsedBy=[Codex CLI] after claude removed, got: %+v", nodeItem2)
	}
}

func TestUninstallTargetLifecycleAuthScopeRefcountAndBackupPreservation(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	managedNodeDir := install.RuntimeDir(appHome, "node")
	managedCodexDir := install.ManagedInstallDir(appHome, codex.ManagedSubdir)
	for _, d := range []string{managedNodeDir, managedCodexDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Seed Codex config backup + profile vault.
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-target-test-123456",
		Model:    "gpt-5-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}
	if err := profile.Save(appHome, profile.SavedProfile{
		AgentID: catalog.ComponentCodexCLI,
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-target-test-123456",
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatalf("profile.Save: %v", err)
	}

	// Seed v3 state.json with managed node, codex-cli (holding BackupDir), and managed codex-app (no BackupDir yet).
	st := state.New("0.5.0-test")
	nodeRT := st.EnsureRuntime(catalog.ComponentNode)
	nodeRT.InstallDir = managedNodeDir
	st.AddRuntimePathEntry(catalog.ComponentNode, managedNodeDir)
	tgCLI := st.EnsureTarget(catalog.ComponentCodexCLI)
	tgCLI.AuthScope = catalog.AuthScopeCodex
	tgCLI.ManagedInstall = true
	tgCLI.InstallDir = managedCodexDir
	tgCLI.BackupDir = cw.BackupDir()
	tgCLI.ConfigHome = codexHome
	st.AddTargetPathEntry(catalog.ComponentCodexCLI, managedCodexDir)
	tgApp := st.EnsureTarget(catalog.ComponentCodexApp)
	tgApp.AuthScope = catalog.AuthScopeCodex
	tgApp.InstallKind = state.InstallKindMSStore
	tgApp.ManagedInstall = true
	tgApp.PackageName = catalog.AppxNameCodexApp
	tgApp.Channel = "microsoft-cdn"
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
		func(name string) (string, string, bool) {
			switch name {
			case "node":
				if _, err := os.Stat(managedNodeDir); err == nil {
					return filepath.Join(managedNodeDir, "node.exe"), "v26.15.0", true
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

	// 1. Uninstall codex-cli only: must keep shared config & profile AND migrate BackupDir to sibling codex-app.
	var fullTeardown bool
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex", Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall target codex: %v", err)
	}
	if fullTeardown {
		t.Fatalf("single-target uninstall must NEVER trigger fullTeardown")
	}
	if _, err := os.Stat(managedCodexDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed codex-cli dir removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("shared codex config must be preserved while codex-app is still installed: %v", err)
	}
	if p, _ := profile.Load(appHome, catalog.AuthScopeCodex); p == nil {
		t.Fatalf("shared profiles/codex.json must be preserved while codex-app is still installed")
	}
	stAfterCLI, err := state.Load(appHome, "0.5.0-test")
	if err != nil || stAfterCLI.Targets[catalog.ComponentCodexApp] == nil || stAfterCLI.Targets[catalog.ComponentCodexApp].BackupDir != cw.BackupDir() {
		t.Fatalf("expected BackupDir migrated to sibling codex-app, got %+v (err=%v)", stAfterCLI.Targets[catalog.ComponentCodexApp], err)
	}

	// 3. Uninstall managed codex-app: AuthScope refcount reaches 0 -> restores backup & deletes profiles/codex.json.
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
		t.Fatalf("expected codex config restored (removed) once AuthScope refcount reaches 0")
	}
	if p, _ := profile.Load(appHome, catalog.AuthScopeCodex); p != nil {
		t.Fatalf("expected profiles/codex.json deleted once AuthScope refcount reaches 0")
	}

	// 4. Now node is unlocked: uninstall target node succeeds without self-exit.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "node", Yes: true, FullTeardown: &fullTeardown}); err != nil {
		t.Fatalf("uninstall target node: %v", err)
	}
	if fullTeardown {
		t.Fatalf("node single uninstall must NEVER trigger fullTeardown")
	}
	if _, err := os.Stat(managedNodeDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed node dir removed, err=%v", err)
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

func TestUninstallGitClearsManagedClaudeBashPathAndRefusesUnmanagedWT(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	managedGitDir := install.RuntimeDir(appHome, "git")
	managedGitCmd := filepath.Join(managedGitDir, "cmd")
	managedBash := filepath.Join(managedGitDir, "bin", "bash.exe")
	for _, d := range []string{managedGitCmd, filepath.Dir(managedBash)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(managedBash, []byte("fake-bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed Claude settings.json (must never be touched when uninstalling Git).
	cw := claude.NewClaudeWriter(claudeHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-ant-git-123456",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("seed claude settings: %v", err)
	}
	settingsBefore, err := os.ReadFile(filepath.Join(claudeHome, "settings.json"))
	if err != nil {
		t.Fatalf("read claude settings: %v", err)
	}

	pathStore := &targetMemPathStore{val: strings.Join([]string{managedGitCmd, filepath.Join(root, "sysbin")}, string(os.PathListSeparator))}
	eng := newTargetUninstallTestEngine(t, appHome, codexHome, claudeHome, nil, "", nil, nil, pathStore)

	// Uninstall managed git -> must remove runtimes/git and clean PATH without touching Claude settings.json.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "git-bash", Yes: true}); err != nil {
		t.Fatalf("disk-fallback git uninstall failed: %v", err)
	}
	if _, err := os.Stat(managedGitDir); !os.IsNotExist(err) {
		t.Fatalf("expected physical runtimes/git dir removed")
	}
	if strings.Contains(strings.ToLower(pathStore.val), strings.ToLower(managedGitCmd)) {
		t.Fatalf("expected managed git cmd path removed from PATH, got %q", pathStore.val)
	}
	settingsAfter, err := os.ReadFile(filepath.Join(claudeHome, "settings.json"))
	if err != nil || string(settingsAfter) != string(settingsBefore) {
		t.Fatalf("uninstalling git must not touch Claude settings.json")
	}

	// Safety red-line: uninstallManagedStoreApp must refuse non-allowlisted package OpenAI.ChatGPT.
	err = eng.setupRunner().UninstallManagedStoreApp(context.Background(), catalog.ComponentCodexApp, "OpenAI.ChatGPT")
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected UserError refusing non-codex package OpenAI.ChatGPT, got %v", err)
	}

	// Unmanaged Win11 preinstalled wt can be individually uninstalled via allowlisted Remove-AppxPackage.
	var wtRemoveCmd string
	eng.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
		wtRemoveCmd = strings.Join(args, " ")
		return "", nil
	}
	eng.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
		if id == catalog.ComponentWT {
			return ComponentProbeResult{
				ID:        catalog.ComponentWT,
				Installed: true,
				Managed:   false,
				Version:   "1.22.10731.0",
				Location:  "Microsoft Store (Microsoft.WindowsTerminal_1.22.10731.0_x64__8wekyb3d8bbwe)",
			}, true
		}
		return ComponentProbeResult{}, false
	}
	if err = eng.RunUninstall(context.Background(), UninstallOptions{Target: catalog.ComponentWT, Yes: true}); err != nil {
		t.Fatalf("expected unmanaged Win11 wt individual uninstall to succeed via allowlisted Appx command, got %v", err)
	}
	if !strings.Contains(wtRemoveCmd, "-eq 'Microsoft.WindowsTerminal'") || !strings.Contains(wtRemoveCmd, "Remove-AppxPackage") {
		t.Fatalf("unexpected wt remove command: %q", wtRemoveCmd)
	}
}
