package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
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
	eng.BundlePaths = &BundlePathHooks{DesktopDirFn: func() (string, error) { return desktopDir, nil }}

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
