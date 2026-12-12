package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestLaunchTargetWithModeAndCodexDaemonStopDiscipline(t *testing.T) {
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

	// 1. Launch in oauth mode from api_key -> switches to official_oauth, stops daemon once, launches.
	daemonStops, launchedCount = 0, 0
	if _, switched, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "oauth"); err != nil || !switched {
		t.Fatalf("LaunchTargetWithMode(oauth) from api_key: switched=%v err=%v", switched, err)
	}
	if daemonStops != 1 || launchedCount != 1 {
		t.Fatalf("expected 1 daemon stop and 1 launch on oauth switch, got stops=%d launches=%d", daemonStops, launchedCount)
	}

	// 2. Launch in oauth mode again when already official_oauth -> NO switch, NO daemon stop.
	daemonStops, launchedCount = 0, 0
	if _, switched, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "oauth"); err != nil || switched {
		t.Fatalf("LaunchTargetWithMode(oauth) already oauth: switched=%v err=%v", switched, err)
	}
	if daemonStops != 0 || launchedCount != 1 {
		t.Fatalf("expected 0 daemon stops on plain launch, got stops=%d launches=%d", daemonStops, launchedCount)
	}

	// 3. Launch in oauth mode with conflicting OPENAI_API_KEY env var -> abort launch with error.
	t.Setenv("OPENAI_API_KEY", "sk-env-conflict")
	launchedCount = 0
	if _, _, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "oauth"); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Fatalf("expected conflict error mentioning OPENAI_API_KEY, got %v", err)
	}
	if launchedCount != 0 {
		t.Fatalf("must not launch client when oauth conflict remains, launchedCount=%d", launchedCount)
	}
	t.Setenv("OPENAI_API_KEY", "")

	// 4. Uncheck features.memories in oauth mode, then launch in api_key mode -> restores vault profile without resurrecting unchecked preset.
	if _, err := eng.ApplyPresets(context.Background(), "codex-cli", map[string]bool{"features.memories": false}, true); err != nil {
		t.Fatalf("ApplyPresets uncheck features.memories: %v", err)
	}
	daemonStops, launchedCount = 0, 0
	if _, switched, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "api_key"); err != nil || !switched {
		t.Fatalf("LaunchTargetWithMode(api_key) from oauth: switched=%v err=%v", switched, err)
	}
	if daemonStops != 1 || launchedCount != 1 {
		t.Fatalf("expected 1 daemon stop and 1 launch on api_key switch, got stops=%d launches=%d", daemonStops, launchedCount)
	}
	rawCodexCfg, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	codexDoc, _ := config.ParseTOMLDoc(rawCodexCfg, "config.toml")
	if _, exists, _ := config.GetMapPath(codexDoc, []string{"features", "memories"}); exists {
		t.Fatalf("unchecked features.memories must not resurrect on api_key switch: %s", string(rawCodexCfg))
	}

	// 5. Launch in api_key mode again when already api_key -> NO switch, NO daemon stop.
	daemonStops, launchedCount = 0, 0
	if _, switched, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "api_key"); err != nil || switched {
		t.Fatalf("LaunchTargetWithMode(api_key) already api_key: switched=%v err=%v", switched, err)
	}
	if daemonStops != 0 || launchedCount != 1 {
		t.Fatalf("expected 0 daemon stops on plain api_key launch, got stops=%d launches=%d", daemonStops, launchedCount)
	}

	// 6. Symmetric conflict check on api_key launch (Claude settings.json with CLAUDE_CODE_OAUTH_TOKEN + API key).
	claudeHome := eng.AgentHomes["claude"]
	cw := claude.NewClaudeWriter(claudeHome)
	if _, err := cw.Write(config.WriteOptions{BaseURL: "https://relay.example.com", APIKey: "sk-ant-relay", Model: "claude-sonnet-4-5", TargetOS: "windows"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeHome, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com","ANTHROPIC_API_KEY":"sk-ant-relay","CLAUDE_CODE_OAUTH_TOKEN":"oat-conflict"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	launchedCount = 0
	if _, _, err := eng.LaunchTargetWithMode(context.Background(), "claude-cli", "api_key"); err == nil {
		t.Fatalf("expected CredConflict error on Claude api_key launch with CLAUDE_CODE_OAUTH_TOKEN")
	}
	if launchedCount != 0 {
		t.Fatalf("must not launch Claude when api_key conflict exists, launchedCount=%d", launchedCount)
	}

	// 7. Verify CodexWriter state stayed clean and isolated inside TempDir.
	if st, err := codex.NewCodexWriter(codexHome).InspectAuth(); err != nil || st.State != config.CredAPIKey {
		t.Fatalf("expected isolated Codex CredAPIKey, got st=%+v err=%v", st, err)
	}

	// 8. End-to-end <= v0.2.11 self-healing on plain official_oauth launch:
	// seed official_oauth state with legacy windows_wsl_setup_acknowledged=true + features.prefer_mxc=true
	// (plus active features.memories=true) and managed tokens, then verify LaunchTargetWithMode removes
	// both retired keys, keeps features.memories=true, clears both tokens, synchronously stops daemon
	// BEFORE invoking LaunchWorkspaceFn, and launches once.
	if _, err := eng.ActivateOfficialAuth(context.Background(), "codex-cli"); err != nil {
		t.Fatalf("ActivateOfficialAuth for self-heal setup: %v", err)
	}
	curCfgRaw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	seedDoc, err := config.ParseTOMLDoc(curCfgRaw, "config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SetMapPath(seedDoc, []string{"windows_wsl_setup_acknowledged"}, true); err != nil {
		t.Fatal(err)
	}
	if err := config.SetMapPath(seedDoc, []string{"features", "prefer_mxc"}, true); err != nil {
		t.Fatal(err)
	}
	if err := config.SetMapPath(seedDoc, []string{"features", "memories"}, true); err != nil {
		t.Fatal(err)
	}
	seedRaw, err := config.MarshalTOMLDoc(seedDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), seedRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(eng.AppHome, "")
	if err != nil {
		t.Fatal(err)
	}
	st.SetScopePresetPrefs(catalog.AuthScopeCodex, nil)
	managed := append(st.ScopeManagedPresets(catalog.AuthScopeCodex), "windows_wsl_setup_acknowledged", "features.prefer_mxc", "features.memories")
	st.SetScopeManagedPresets(catalog.AuthScopeCodex, managed)
	if err := state.Save(eng.AppHome, st); err != nil {
		t.Fatal(err)
	}

	daemonStops, launchedCount = 0, 0
	stopsSeenAtLaunch := -1
	eng.LaunchWorkspaceFn = func(WorkspaceLaunchRequest) error {
		stopsSeenAtLaunch = daemonStops
		launchedCount++
		return nil
	}
	if _, switched, err := eng.LaunchTargetWithMode(context.Background(), "codex-cli", "oauth"); err != nil || switched {
		t.Fatalf("LaunchTargetWithMode(oauth) self-heal: switched=%v err=%v", switched, err)
	}
	if daemonStops != 1 || launchedCount != 1 || stopsSeenAtLaunch != 1 {
		t.Fatalf("expected synchronous daemon stop BEFORE launch: stops=%d launches=%d stopsSeenAtLaunch=%d", daemonStops, launchedCount, stopsSeenAtLaunch)
	}
	healedRaw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	healedDoc, err := config.ParseTOMLDoc(healedRaw, "config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := config.GetMapPath(healedDoc, []string{"windows_wsl_setup_acknowledged"}); exists {
		t.Fatalf("expected windows_wsl_setup_acknowledged removed from config.toml:\n%s", string(healedRaw))
	}
	if _, exists, _ := config.GetMapPath(healedDoc, []string{"features", "prefer_mxc"}); exists {
		t.Fatalf("expected features.prefer_mxc removed from config.toml:\n%s", string(healedRaw))
	}
	if v, exists, _ := config.GetMapPath(healedDoc, []string{"features", "memories"}); !exists || v != true {
		t.Fatalf("expected active features.memories preserved in config.toml, got (%v, %v):\n%s", v, exists, string(healedRaw))
	}
	stAfter, err := state.Load(eng.AppHome, "")
	if err != nil {
		t.Fatal(err)
	}
	afterManaged := stAfter.ScopeManagedPresets(catalog.AuthScopeCodex)
	if slices.Contains(afterManaged, "windows_wsl_setup_acknowledged") || slices.Contains(afterManaged, "features.prefer_mxc") {
		t.Fatalf("expected retired keys removed from state.json ManagedPresets, got %v", afterManaged)
	}
}
