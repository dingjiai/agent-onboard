package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
)

func TestAuthActivationPureLaunchAndSetWorkspaceSync(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")

	eng := newLoginTestEngine(t)
	eng.DetectOpts = &detect.Options{
		LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
			switch bin {
			case "codex":
				return `C:\managed\codex.cmd`, "0.157.0", true
			case "claude":
				return `C:\managed\claude.cmd`, "1.0.0", true
			case "node":
				return `C:\managed\node.exe`, "22.0.0", true
			case "git":
				return `C:\managed\git.exe`, "2.47.0", true
			}
			return "", "", false
		},
	}

	daemonStops := 0
	eng.DaemonStopFn = func(context.Context, string, []string, []string) error {
		daemonStops++
		return nil
	}
	launchedCount := 0
	eng.LaunchWorkspaceFn = func(WorkspaceLaunchRequest) error {
		launchedCount++
		return nil
	}
	desktopDir := t.TempDir()
	eng.WorkspacePaths = &WorkspacePathHooks{DesktopDirFn: func() (string, error) { return desktopDir, nil }}

	// Seed Codex with API key config + OAuth tokens in auth.json.
	codexHome := eng.AgentHomes["codex"]
	claudeHome := eng.AgentHomes["claude"]
	if _, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: "https://relay.example.com/v1",
		APIKey:  "sk-relay-launch-test",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if daemonStops != 1 {
		t.Fatalf("expected ConfigureDirect to stop codex daemon once, got %d", daemonStops)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-acc"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. ActivateOfficialAuth from api_key -> switches to official_oauth, writes workspace trust preset, stops daemon once.
	daemonStops = 0
	resOff, err := eng.ActivateOfficialAuth(context.Background(), "codex-cli")
	if err != nil || resOff == nil || !resOff.CleanedConflict {
		t.Fatalf("ActivateOfficialAuth failed: res=%+v err=%v", resOff, err)
	}
	if resOff.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth, got %+v", resOff.AuthStatus)
	}
	if daemonStops != 1 {
		t.Fatalf("expected 1 daemon stop on ActivateOfficialAuth, got %d", daemonStops)
	}
	defaultWS := filepath.Join(desktopDir, DefaultWorkspaceFolderName)
	rawCodexOff, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if !strings.Contains(strings.ToLower(string(rawCodexOff)), strings.ToLower(filepath.Base(defaultWS))) {
		t.Fatalf("expected ActivateOfficialAuth to preserve/apply workspace trust for %s, got:\n%s", defaultWS, string(rawCodexOff))
	}

	// 2. Repeated ActivateOfficialAuth when already official_oauth and presets up to date -> no daemon stop.
	daemonStops = 0
	resOff2, err := eng.ActivateOfficialAuth(context.Background(), "codex-cli")
	if err != nil || resOff2 == nil {
		t.Fatalf("second ActivateOfficialAuth failed: %v", err)
	}
	if daemonStops != 0 {
		t.Fatalf("expected 0 daemon stops when already official_oauth with up-to-date presets, got %d", daemonStops)
	}

	// 3. Uncheck project_doc_fallback_filenames in oauth mode, then ActivateSavedAPIKey -> restores vault profile without resurrecting unchecked preset.
	if _, err := eng.ApplyPresets(context.Background(), "codex-cli", map[string]bool{"project_doc_fallback_filenames": false}, true); err != nil {
		t.Fatalf("ApplyPresets uncheck project_doc_fallback_filenames: %v", err)
	}
	daemonStops = 0
	resKey, err := eng.ActivateSavedAPIKey(context.Background(), "codex-cli")
	if err != nil || resKey == nil || resKey.AuthStatus.State != config.CredAPIKey {
		t.Fatalf("ActivateSavedAPIKey failed: res=%+v err=%v", resKey, err)
	}
	if daemonStops != 1 {
		t.Fatalf("expected 1 daemon stop on ActivateSavedAPIKey, got %d", daemonStops)
	}
	rawCodexCfg, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	codexDoc, _ := config.ParseTOMLDoc(rawCodexCfg, "config.toml")
	if _, exists, _ := config.GetMapPath(codexDoc, []string{"project_doc_fallback_filenames"}); exists {
		t.Fatalf("unchecked project_doc_fallback_filenames must not resurrect on ActivateSavedAPIKey: %s", string(rawCodexCfg))
	}

	// 4. Pure LaunchTarget: never writes disk config and never stops Codex daemon.
	cfgBeforeLaunch, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	daemonStops, launchedCount = 0, 0
	if _, err := eng.LaunchTarget(context.Background(), "codex-cli"); err != nil {
		t.Fatalf("LaunchTarget(codex-cli) failed: %v", err)
	}
	if daemonStops != 0 || launchedCount != 1 {
		t.Fatalf("expected 0 daemon stops and 1 launch on pure LaunchTarget, got stops=%d launches=%d", daemonStops, launchedCount)
	}
	cfgAfterLaunch, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if string(cfgBeforeLaunch) != string(cfgAfterLaunch) {
		t.Fatalf("pure LaunchTarget must not modify config.toml")
	}

	// 5. SetWorkspaceDir syncs workspace trust preset to existing on-disk config without self-deadlock,
	// stops Codex daemon once, and does NOT create config files for unconfigured targets (claude).
	customWS := filepath.Join(t.TempDir(), "my-project")
	if err := os.MkdirAll(customWS, 0o755); err != nil {
		t.Fatal(err)
	}
	daemonStops = 0
	effWS, isCustom, err := eng.SetWorkspaceDir(customWS)
	if err != nil || !isCustom || effWS != filepath.Clean(customWS) {
		t.Fatalf("SetWorkspaceDir failed: eff=%q custom=%v err=%v", effWS, isCustom, err)
	}
	if daemonStops != 1 {
		t.Fatalf("expected SetWorkspaceDir to stop codex daemon once after syncing presets, got %d", daemonStops)
	}
	rawAfterWS, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if !strings.Contains(string(rawAfterWS), "my-project") {
		t.Fatalf("expected SetWorkspaceDir to write workspace trust for my-project into config.toml:\n%s", string(rawAfterWS))
	}
	if _, statErr := os.Stat(filepath.Join(claudeHome, "settings.json")); !os.IsNotExist(statErr) {
		t.Fatalf("SetWorkspaceDir must not create config files for targets without existing on-disk config")
	}

	// 6. Verify CodexWriter state stayed clean and isolated inside TempDir.
	if st, err := codex.NewCodexWriter(codexHome).InspectAuth(); err != nil || st.State != config.CredAPIKey {
		t.Fatalf("expected isolated Codex CredAPIKey, got st=%+v err=%v", st, err)
	}
}

func TestLaunchWorkspaceAutoPickAndUninstalledError(t *testing.T) {
	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var launched []WorkspaceLaunchRequest

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	lookOnlyCodex := func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
		switch bin {
		case "codex":
			return filepath.Join(root, "codex.cmd"), "0.9.0", true
		case "node":
			return filepath.Join(root, "node.exe"), "22.0.0", true
		}
		return "", "", false
	}

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.AppHome = filepath.Join(root, "app")
		e.WorkspacePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: lookOnlyCodex,
		}
		e.LaunchWorkspaceFn = func(req WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		}
	})

	// 1. Direct LaunchWorkspace with empty agentID auto-picks the sole installed agent (codex).
	dir, err := eng.LaunchWorkspace(context.Background(), "")
	if err != nil {
		t.Fatalf("LaunchWorkspace('') failed: %v", err)
	}
	wantDir := filepath.Join(desktopDir, DefaultWorkspaceFolderName)
	if dir != wantDir {
		t.Fatalf("workspaceDir = %q, want %q", dir, wantDir)
	}
	if _, statErr := os.Stat(wantDir); statErr != nil {
		t.Fatalf("expected workspace directory created: %v", statErr)
	}
	if len(launched) != 1 || launched[0].BinaryName != "codex" {
		t.Fatalf("unexpected launch requests: %+v", launched)
	}

	// 2. Explicit uninstalled agent (claude) returns clear UserError.
	if _, err := eng.LaunchWorkspace(context.Background(), "claude"); err == nil || !strings.Contains(err.Error(), "尚未安装") {
		t.Fatalf("expected uninstalled error for claude, got %v", err)
	}
}

func TestLaunchClientDispatchesDesktopApp(t *testing.T) {
	var launchedLoc string
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.5.0-test"
		e.DetectOpts = &detect.Options{OSOverride: &win11}
		e.LaunchAppFn = func(_ context.Context, loc string) error {
			launchedLoc = loc
			return nil
		}
	})
	if _, err := eng.LaunchClient(context.Background(), "codex", catalog.ComponentCodexApp); err == nil || !strings.Contains(err.Error(), "尚未安装") {
		t.Fatalf("expected uninstalled error for codex-app, got %v", err)
	}
	// Inject installed Codex App location and verify LaunchClient dispatches LaunchAppFn.
	wantLoc := `Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)`
	eng.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
		if id == catalog.ComponentCodexApp {
			return ComponentProbeResult{ID: id, Installed: true, Version: "1.2.3.0", Location: wantLoc}, true
		}
		return ComponentProbeResult{}, false
	}
	gotTarget, err := eng.LaunchClient(context.Background(), "codex", catalog.ComponentCodexApp)
	if err != nil {
		t.Fatalf("LaunchClient(codex, codex-app) failed: %v", err)
	}
	if gotTarget != wantLoc || launchedLoc != wantLoc {
		t.Fatalf("LaunchClient target=%q launched=%q, want %q", gotTarget, launchedLoc, wantLoc)
	}
}

func TestWorkspaceDirPreviewMatchesLaunchAcrossModes(t *testing.T) {
	root := t.TempDir()
	redirectedDesktop := filepath.Join(root, "OneDrive", "Desktop")
	if err := os.MkdirAll(redirectedDesktop, 0o755); err != nil {
		t.Fatal(err)
	}
	userHome := filepath.Join(root, "user-home")
	if err := os.MkdirAll(userHome, 0o755); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(root, "my-projects", "repo-a")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var desktopErr error
	desktopPath := redirectedDesktop
	var launchedDir string

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.6.0-test"
		e.AppHome = filepath.Join(root, "app")
		e.WorkspacePaths = &WorkspacePathHooks{
			DesktopDirFn:  func() (string, error) { return desktopPath, desktopErr },
			UserHomeDirFn: func() (string, error) { return userHome, nil },
		}
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
				switch bin {
				case "codex":
					return filepath.Join(root, "codex.cmd"), "0.9.0", true
				case "node":
					return filepath.Join(root, "node.exe"), "22.0.0", true
				}
				return "", "", false
			},
		}
		e.LaunchWorkspaceFn = func(req WorkspaceLaunchRequest) error {
			launchedDir = req.WorkspaceDir
			return nil
		}
	})

	assertPreviewMatchesLaunch := func(label, want string, wantCustom bool) {
		t.Helper()
		launchedDir = ""
		summary, err := eng.InspectDevice(context.Background())
		if err != nil {
			t.Fatalf("%s: InspectDevice failed: %v", label, err)
		}
		if summary.WorkspaceDir != want || summary.CustomWorkspace != wantCustom {
			t.Fatalf("%s: InspectDevice WorkspaceDir=%q custom=%v, want %q custom=%v", label, summary.WorkspaceDir, summary.CustomWorkspace, want, wantCustom)
		}
		got, err := eng.LaunchWorkspace(context.Background(), "codex")
		if err != nil {
			t.Fatalf("%s: LaunchWorkspace failed: %v", label, err)
		}
		if got != want || launchedDir != want {
			t.Fatalf("%s: LaunchWorkspace got=%q launched=%q, want %q", label, got, launchedDir, want)
		}
	}

	// 1. Redirected Desktop (e.g. OneDrive Desktop).
	wantDefault := filepath.Join(redirectedDesktop, DefaultWorkspaceFolderName)
	assertPreviewMatchesLaunch("redirected-desktop", wantDefault, false)

	// 2. Custom workspace path via SetWorkspaceDir.
	if eff, isCustom, err := eng.SetWorkspaceDir(customDir); err != nil || !isCustom || eff != customDir {
		t.Fatalf("SetWorkspaceDir(custom) = (%q, %v, %v), want (%q, true, nil)", eff, isCustom, err, customDir)
	}
	assertPreviewMatchesLaunch("custom-dir", customDir, true)

	// 3. Reset to default via SetWorkspaceDir("").
	if eff, isCustom, err := eng.SetWorkspaceDir(""); err != nil || isCustom || eff != wantDefault {
		t.Fatalf("SetWorkspaceDir('') = (%q, %v, %v), want (%q, false, nil)", eff, isCustom, err, wantDefault)
	}
	assertPreviewMatchesLaunch("reset-default", wantDefault, false)

	// 4. Desktop unavailable -> fallback to userHome/AI-Workspace.
	desktopPath = ""
	desktopErr = os.ErrNotExist
	wantHomeFallback := filepath.Join(userHome, DefaultWorkspaceFolderName)
	assertPreviewMatchesLaunch("no-desktop-fallback", wantHomeFallback, false)

	// 5. UNC and NT device paths must be rejected directly by SetWorkspaceDir before os.Stat.
	for _, bad := range []string{`\\server\share`, `//server/share`, `\??\C:\Windows`, `/??/C:/Windows`, `\\?\` + customDir} {
		if _, _, err := eng.SetWorkspaceDir(bad); err == nil || !strings.Contains(err.Error(), "UNC") {
			t.Fatalf("SetWorkspaceDir(%q) = %v, want UNC/device rejection error", bad, err)
		}
	}
}
