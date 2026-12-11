package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func newLoginTestEngine(t *testing.T) *Engine {
	t.Helper()
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	return testEngineBuilder(t, func(e *Engine) {
		e.SetAgentHome("codex", filepath.Join(t.TempDir(), "codex"))
		e.SetAgentHome("claude", filepath.Join(t.TempDir(), "claude"))
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			AppHome:    e.AppHome,
			OSOverride: &winOS,
			FreeDiskFn: func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
}

func TestRunOfficialLoginCodexDeviceAuthAndLockReleaseAndGeoWarn(t *testing.T) {
	eng := newLoginTestEngine(t)
	t.Setenv("OPENAI_API_KEY", "sk-parent-stale-key")

	// Mock installed codex CLI + HK geo-blocked trace server + registry env conflicts.
	eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "codex" {
			return `C:\managed\codex.cmd`, "0.2.0", true
		}
		return "", "", false
	}
	eng.EnvAuditFn = func(_, _ string) detect.EnvAudit {
		return detect.EnvAudit{
			System32InPath: true,
			RegistryEnvConflicts: []detect.RegistryEnvConflict{
				{Scope: "HKCU", Name: "OPENAI_API_KEY"},
				{Scope: "HKLM", Name: "OPENAI_BASE_URL"},
				{Scope: "HKCU", Name: "ANTHROPIC_API_KEY"}, // unrelated to codex; must be filtered out
			},
		}
	}

	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ip=1.1.1.1\ncolo=SJC\nloc=US\n")
	}))
	defer traceSrv.Close()
	origURLs := defaultProbeURLs
	t.Cleanup(func() { defaultProbeURLs = origURLs })
	defaultProbeURLs = map[string][2]string{
		"codex":  {traceSrv.URL, traceSrv.URL},
		"claude": {traceSrv.URL, traceSrv.URL},
	}

	// Pre-configure third-party API key and alive WinINET system proxy.
	cw := codex.NewCodexWriter(eng.AgentHomes["codex"])
	if _, err := cw.Write(config.WriteOptions{BaseURL: "https://relay.example.com/v1", APIKey: "sk-relay", Model: "gpt-5.4", TargetOS: "windows"}); err != nil {
		t.Fatal(err)
	}
	winProxy := netutil.ProxyConfig{
		Mode:       netutil.ProxyModeWinINET,
		Source:     "wininet",
		HTTPProxy:  "http://127.0.0.1:7897",
		HTTPSProxy: "http://127.0.0.1:7897",
		Alive:      true,
	}
	eng.ProxyOverride = &winProxy

	var gotBin string
	var gotArgs, gotEnv []string
	eng.LoginExecFn = func(_ context.Context, bin string, args []string, env []string) error {
		gotBin, gotArgs, gotEnv = bin, args, env
		// Instance lock MUST NOT be held while interactive login is running.
		lk, err := fsutil.AcquireInstanceLock(eng.AppHome)
		if err != nil {
			t.Fatalf("instance lock was still held during LoginExecFn: %v", err)
		}
		_ = lk.Release()
		// Simulate successful `codex login --device-auth` writing OAuth tokens.
		return os.WriteFile(filepath.Join(eng.AgentHomes["codex"], "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok-codex-oauth"}}`), 0o600)
	}

	res, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:    "codex",
		DeviceAuth: true,
	})
	if err != nil {
		t.Fatalf("RunOfficialLogin failed: %v", err)
	}
	if gotBin != `C:\managed\codex.cmd` || !slices.Equal(gotArgs, []string{"login", "--device-auth"}) {
		t.Fatalf("unexpected login exec: bin=%q args=%v", gotBin, gotArgs)
	}
	if proxyVal, ok := cmdutil.LookupEnv(gotEnv, "HTTPS_PROXY"); !ok || proxyVal != "http://127.0.0.1:7897" {
		t.Fatalf("expected HTTPS_PROXY in login env, got %q (ok=%v)", proxyVal, ok)
	}
	if _, stillSet := cmdutil.LookupEnv(gotEnv, "OPENAI_API_KEY"); stillSet {
		t.Fatalf("expected OPENAI_API_KEY to be stripped from login env")
	}
	if !res.CleanedConflict || !res.SavedToVault || res.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("unexpected result: %+v", res)
	}
	joinedWarn := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joinedWarn, "reg delete") || strings.Contains(joinedWarn, "ANTHROPIC_API_KEY") {
		t.Fatalf("unexpected warnings: %s", joinedWarn)
	}
	if saved, sErr := profile.Load(eng.AppHome, "codex"); sErr != nil || saved == nil || saved.APIKey != "sk-relay" {
		t.Fatalf("expected live API key snapshotted into vault before official login, got saved=%+v err=%v", saved, sErr)
	}
}

func TestRunOfficialLoginClaudeAuthLoginAndEnvStripping(t *testing.T) {
	eng := newLoginTestEngine(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-parent-stale")
	eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "claude" {
			return `C:\managed\claude.cmd`, "1.0.0", true
		}
		return "", "", false
	}

	cw := claude.NewClaudeWriter(eng.AgentHomes["claude"])
	if _, err := cw.Write(config.WriteOptions{BaseURL: "https://relay.example.com", APIKey: "sk-ant-relay", Model: "deepseek-chat", TargetOS: "windows"}); err != nil {
		t.Fatal(err)
	}
	winProxy := netutil.ProxyConfig{
		Mode:       netutil.ProxyModeWinINET,
		Source:     "wininet",
		HTTPProxy:  "http://127.0.0.1:7890",
		HTTPSProxy: "http://127.0.0.1:7890",
		Alive:      true,
	}
	eng.ProxyOverride = &winProxy

	var gotArgs, gotEnv []string
	eng.LoginExecFn = func(_ context.Context, _ string, args, env []string) error {
		gotArgs, gotEnv = args, env
		return os.WriteFile(filepath.Join(eng.AgentHomes["claude"], ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok-claude-oauth"}}`), 0o600)
	}

	res, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "claude",
		DeviceAuth:       true, // must be ignored for Claude
		SkipNetworkProbe: true,
	})
	if err != nil {
		t.Fatalf("RunOfficialLogin(claude) failed: %v", err)
	}
	if !slices.Equal(gotArgs, []string{"auth", "login"}) {
		t.Fatalf("expected [auth login], got %v", gotArgs)
	}
	if _, stillSet := cmdutil.LookupEnv(gotEnv, "ANTHROPIC_API_KEY"); stillSet {
		t.Fatalf("expected ANTHROPIC_API_KEY stripped from login env")
	}
	if proxyVal, ok := cmdutil.LookupEnv(gotEnv, "HTTPS_PROXY"); !ok || proxyVal != "http://127.0.0.1:7890" {
		t.Fatalf("expected per-agent HTTPS_PROXY in claude login env, got %q", proxyVal)
	}
	if !res.CleanedConflict || res.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("unexpected claude login result: %+v", res)
	}
}

func TestRunOfficialLoginSpawnWindowDesktopAppAndCommandEscaping(t *testing.T) {
	eng := newLoginTestEngine(t)
	eng.BundlePaths = &BundlePathHooks{DesktopDirFn: func() (string, error) { return t.TempDir(), nil }}
	eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "codex" {
			return `C:\Program Files\Codex\codex.cmd`, "0.2.0", true
		}
		return "", "", false
	}

	var capturedReq WorkspaceLaunchRequest
	eng.LaunchWorkspaceFn = func(req WorkspaceLaunchRequest) error {
		capturedReq = req
		return nil
	}
	res, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "codex",
		DeviceAuth:       true,
		SpawnWindow:      true,
		SkipNetworkProbe: true,
	})
	if err != nil {
		t.Fatalf("RunOfficialLogin(SpawnWindow) failed: %v", err)
	}
	if !res.SpawnedWindow || !slices.Equal(capturedReq.Args, []string{"login", "--device-auth"}) {
		t.Fatalf("unexpected spawn result: res=%+v req=%+v", res, capturedReq)
	}

	// Cross-platform command escaping assertions (PowerShell, cmd.exe, macOS Terminal.app).
	psCmd := formatPowerShellLaunchCommand(`C:\O'Brien\codex.cmd`, []string{"login", "--device-auth"})
	if psCmd != `& 'C:\O''Brien\codex.cmd' 'login' '--device-auth'` {
		t.Fatalf("unexpected PowerShell command: %s", psCmd)
	}
	cmdArgs := formatCmdLaunchArgs(`C:\bin\codex.cmd`, []string{"login", "--device-auth"})
	if !slices.Equal(cmdArgs, []string{"/d", "/s", "/k", `"C:\bin\codex.cmd" "login" "--device-auth"`}) {
		t.Fatalf("unexpected cmd args: %v", cmdArgs)
	}
	cmdLine, err := formatCmdLaunchCommandLine(`C:\Windows\System32\cmd.exe`, `C:\A&B(1)^%TEMP%\codex.cmd`, []string{"login", "--device-auth"})
	if err != nil || cmdLine != `"C:\Windows\System32\cmd.exe" /d /s /k ""C:\A&B(1)^%TEMP%\codex.cmd" "login" "--device-auth""` {
		t.Fatalf("unexpected cmd line: %q err=%v", cmdLine, err)
	}
	if _, err := formatCmdLaunchCommandLine(`cmd.exe`, "C:\\bad\ncodex.cmd", nil); err == nil {
		t.Fatal("expected newline in cmd targetBin rejected")
	}
	darwinNoDir := formatDarwinTerminalCommand(WorkspaceLaunchRequest{Args: []string{"login"}}, "/opt/bin/codex")
	if strings.Contains(darwinNoDir, "cd ''") || strings.Contains(darwinNoDir, "cd ") {
		t.Fatalf("empty WorkspaceDir must not emit cd command: %s", darwinNoDir)
	}
	darwinCmd := formatDarwinTerminalCommand(WorkspaceLaunchRequest{
		WorkspaceDir: "/Users/me/AI Workspace",
		ExtraPaths:   []string{"/opt/bin"},
		UnsetEnv:     []string{"OPENAI_API_KEY"},
		ExtraEnv:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:7897"},
		Args:         []string{"login", "--device-auth"},
	}, "/opt/bin/codex")
	for _, want := range []string{
		`export PATH='/opt/bin':"$PATH"`,
		`unset OPENAI_API_KEY`,
		`export HTTPS_PROXY='http://127.0.0.1:7897'`,
		`cd '/Users/me/AI Workspace'`,
		`'/opt/bin/codex' 'login' '--device-auth'`,
	} {
		if !strings.Contains(darwinCmd, want) {
			t.Fatalf("darwin command missing %q: %s", want, darwinCmd)
		}
	}

	// Codex App desktop route on Windows.
	eng.DetectAppxFn = func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
		if opts.ExactName == catalog.AppxNameCodexApp {
			return detect.AppxPackageInfo{PackageFullName: "OpenAI.Codex_1.0", PackageName: "OpenAI.Codex", ArchVersion: "1.0"}, true
		}
		return detect.AppxPackageInfo{}, false
	}
	launchedLoc := ""
	eng.LaunchAppFn = func(_ context.Context, loc string) error { launchedLoc = loc; return nil }
	appRes, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "codex-app",
		SkipNetworkProbe: true,
	})
	if err != nil || !appRes.LaunchedDesktopApp || launchedLoc == "" {
		t.Fatalf("expected Codex App desktop launch: res=%+v loc=%q err=%v", appRes, launchedLoc, err)
	}

	// PrepareOnly must succeed even when CLI is not installed.
	eng.DetectOpts.LookToolFn = func(context.Context, string, []string, string) (string, string, bool) { return "", "", false }
	prepRes, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "claude",
		PrepareOnly:      true,
		SkipNetworkProbe: true,
	})
	if err != nil || prepRes.AgentID != "claude-cli" {
		t.Fatalf("PrepareOnly should succeed without installed CLI: res=%+v err=%v", prepRes, err)
	}
}

func TestRunOfficialLoginRollsBackAPIKeyOnSyncFailure(t *testing.T) {
	eng := newLoginTestEngine(t)
	eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "claude" {
			return `C:\managed\claude.cmd`, "1.0.0", true
		}
		return "", "", false
	}

	cw := claude.NewClaudeWriter(eng.AgentHomes["claude"])
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com",
		APIKey:   "sk-ant-keep-me-on-cancel",
		Model:    "deepseek-chat",
		TargetOS: "windows",
	}); err != nil {
		t.Fatal(err)
	}

	eng.LoginExecFn = func(_ context.Context, _ string, _, _ []string) error {
		return errors.New("exit status 130")
	}

	res, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "claude",
		SkipNetworkProbe: true,
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError on failed login, got %v", err)
	}
	if res == nil || res.AuthStatus.State != config.CredAPIKey {
		t.Fatalf("expected restored CredAPIKey status, got %+v", res)
	}
	cur, rErr := cw.ReadCurrent()
	if rErr != nil || cur.APIKey != "sk-ant-keep-me-on-cancel" || cur.BaseURL != "https://relay.example.com" {
		t.Fatalf("expected original API key rolled back intact, got cur=%+v err=%v", cur, rErr)
	}
}

func TestRunLoginCLINonTTYGuard(t *testing.T) {
	eng := newLoginTestEngine(t)
	if err := eng.RunLoginCLI(context.Background(), OfficialLoginOptions{AgentID: "codex"}); err == nil {
		t.Fatal("expected non-TTY RunLoginCLI without --prepare-only to fail fast")
	}
	if err := eng.RunLoginCLI(context.Background(), OfficialLoginOptions{AgentID: "codex", PrepareOnly: true}); err != nil {
		t.Fatalf("expected non-TTY RunLoginCLI with --prepare-only to succeed, got %v", err)
	}
}

func TestRunOfficialLoginNetworkAndGeoHardGateNoConfigTouch(t *testing.T) {
	cases := []struct {
		name      string
		probe     netutil.EndpointProbeResult
		wantCode  string
		wantMatch string
	}{
		{
			name:      "unreachable_no_vpn",
			probe:     netutil.EndpointProbeResult{Reachable: false, ErrorCategory: "timeout", ErrorDetail: "i/o timeout"},
			wantCode:  "official_login_network_blocked",
			wantMatch: "VPN",
		},
		{
			name:      "geo_blocked_hk",
			probe:     netutil.EndpointProbeResult{Reachable: true, ExitLoc: "HK", GeoBlocked: true},
			wantCode:  "official_login_geo_blocked",
			wantMatch: "HK",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := newLoginTestEngine(t)
			eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "codex" {
					return `C:\managed\codex.cmd`, "0.2.0", true
				}
				return "", "", false
			}
			cw := codex.NewCodexWriter(eng.AgentHomes["codex"])
			if _, err := cw.Write(config.WriteOptions{
				BaseURL:  "https://relay.example.com/v1",
				APIKey:   "sk-must-not-touch",
				Model:    "gpt-5.4",
				TargetOS: "windows",
			}); err != nil {
				t.Fatal(err)
			}
			cfgPath := filepath.Join(eng.AgentHomes["codex"], "config.toml")
			beforeBytes, _ := os.ReadFile(cfgPath)

			origProbe := networkProbeFn
			t.Cleanup(func() { networkProbeFn = origProbe })
			networkProbeFn = func(_ context.Context, _ string, _ netutil.ProxyConfig, _ bool) netutil.EndpointProbeResult {
				return tc.probe
			}

			execCalled := false
			spawnCalled := false
			eng.LoginExecFn = func(_ context.Context, _ string, _, _ []string) error { execCalled = true; return nil }
			eng.LaunchWorkspaceFn = func(_ WorkspaceLaunchRequest) error { spawnCalled = true; return nil }

			_, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
				AgentID:     "codex",
				SpawnWindow: true,
			})
			var ue *ui.UserError
			if !errors.As(err, &ue) || ue.Code != tc.wantCode || !strings.Contains(ue.Title+ue.Cause, tc.wantMatch) {
				t.Fatalf("expected UserError code=%s containing %q, got %+v", tc.wantCode, tc.wantMatch, err)
			}
			if execCalled || spawnCalled {
				t.Fatalf("hard gate must not spawn or exec login process")
			}
			afterBytes, _ := os.ReadFile(cfgPath)
			if string(afterBytes) != string(beforeBytes) {
				t.Fatalf("hard gate must leave config.toml untouched")
			}
		})
	}
}

func TestActivateOfficialAndSavedAPIKeySymmetricSwitchWithEmptyModelAndHTTP(t *testing.T) {
	eng := newLoginTestEngine(t)
	codexHome := eng.AgentHomes["codex"]
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed hand-edited config.toml WITHOUT model + LAN http:// BaseURL + non-sk bearer token,
	// alongside an existing official OAuth auth.json.
	origAuth := `{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-live-acc"}}`
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	handTOML := "model_provider = \"custom\"\n[model_providers.custom]\nname = \"custom\"\nbase_url = \"http://192.168.1.99:8000/v1\"\nwire_api = \"responses\"\nexperimental_bearer_token = \"custom-lan-token-12345\"\nrequires_openai_auth = false\n"
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(handTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Switch to Official (<10ms local projection): snapshots hand-edited no-model profile into vault.
	swOff, err := eng.ActivateOfficialAuth(context.Background(), "codex")
	if err != nil {
		t.Fatalf("ActivateOfficialAuth failed: %v", err)
	}
	if !swOff.SavedToVault || swOff.AuthStatus.State != config.CredOfficialOAuth || !swOff.AuthStatus.OAuthPresent {
		t.Fatalf("unexpected ActivateOfficialAuth result: %+v", swOff)
	}
	prof, err := profile.Load(eng.AppHome, "codex")
	if err != nil || prof == nil || prof.APIKey != "custom-lan-token-12345" || prof.Model != "" || !prof.AllowInsecureHTTP {
		t.Fatalf("expected vault snapshot with empty model & AllowInsecureHTTP=true, got prof=%+v err=%v", prof, err)
	}
	// auth.json must be byte-for-byte untouched.
	gotAuth, _ := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if string(gotAuth) != origAuth {
		t.Fatalf("auth.json mutated during ActivateOfficialAuth")
	}

	// 2. Switch back to Saved API Key (<10ms local projection): restores without writing model="".
	swKey, err := eng.ActivateSavedAPIKey(context.Background(), "codex-app")
	if err != nil {
		t.Fatalf("ActivateSavedAPIKey failed: %v", err)
	}
	if swKey.AuthStatus.State != config.CredAPIKey || !swKey.AuthStatus.OAuthPresent || !swKey.AuthStatus.KeyConfigured {
		t.Fatalf("unexpected ActivateSavedAPIKey result: %+v", swKey)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	doc, _ := config.ParseTOMLDoc(rawCfg, "config.toml")
	if _, hasModel := doc["model"]; hasModel {
		t.Fatalf("ActivateSavedAPIKey must not write dirty empty model key: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "experimental_bearer_token"}); !ok || v != "custom-lan-token-12345" {
		t.Fatalf("restored bearer token mismatch: %+v", doc)
	}
}

func TestConfigureRestoreDeletesVaultAndBaseURLChangeRefusesKeyReuse(t *testing.T) {
	eng := newLoginTestEngine(t)
	cw := codex.NewCodexWriter(eng.AgentHomes["codex"])
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://relay-a.example.com/v1",
		APIKey:   "sk-secret-a",
		Model:    "gpt-5.4",
		TargetOS: "windows",
	}); err != nil {
		t.Fatal(err)
	}
	if err := profile.Save(eng.AppHome, profile.SavedProfile{
		AgentID: "codex",
		BaseURL: "https://relay-a.example.com/v1",
		APIKey:  "sk-secret-a",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatal(err)
	}
	// Strip live config to verify vault fallback still enforces strict BaseURL match.
	if _, err := cw.PrepareOfficialLogin(); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.prepareConfigureDirectInternal(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://relay-b.example.com/v1",
		APIKey:  "",
	}, true); err == nil {
		t.Fatalf("expected BaseURL change with empty APIKey to be rejected when falling back to vault")
	}

	// Explicit configure --restore must delete profiles/codex.json.
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", Restore: true, Yes: true}); err != nil {
		t.Fatalf("RunConfigure(--restore) failed: %v", err)
	}
	if p, err := profile.Load(eng.AppHome, "codex"); err != nil || p != nil {
		t.Fatalf("expected vault profile deleted after explicit restore, got p=%+v err=%v", p, err)
	}
}

func TestRunLoginCLIFastPathAndReloginAndUninstallRetention(t *testing.T) {
	eng := newLoginTestEngine(t)
	codexHome := eng.AgentHomes["codex"]
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{BaseURL: "https://relay.example.com/v1", APIKey: "sk-fast-1", Model: "gpt-5.4", TargetOS: "windows"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-fast"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Non-TTY `agent-onboard login --agent codex` must take <10ms fast path without invoking LoginExecFn.
	execCalled := false
	eng.LoginExecFn = func(_ context.Context, _ string, _, _ []string) error { execCalled = true; return nil }
	if err := eng.RunLoginCLI(context.Background(), OfficialLoginOptions{AgentID: "codex"}); err != nil {
		t.Fatalf("RunLoginCLI fast path failed: %v", err)
	}
	if execCalled {
		t.Fatalf("fast path must not invoke external login process")
	}
	if st, err := cw.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after fast path, got st=%+v err=%v", st, err)
	}
	if p, _ := profile.Load(eng.AppHome, "codex"); p == nil || p.APIKey != "sk-fast-1" {
		t.Fatalf("expected API key saved to vault during fast path, got %+v", p)
	}

	// Uninstall codex-cli while codex-app is still installed -> must KEEP profiles/codex.json.
	eng.DetectAppxFn = func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
		if opts.ExactName == catalog.AppxNameCodexApp {
			return detect.AppxPackageInfo{PackageFullName: "OpenAI.Codex_1.0", PackageName: "OpenAI.Codex", ArchVersion: "1.0"}, true
		}
		return detect.AppxPackageInfo{}, false
	}
	codexDir := filepath.Join(eng.AppHome, "agents", "codex-cli", "npm")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(codexDir, "codex.cmd"), []byte("codex"), 0o755)
	st := state.New(eng.Version)
	tgCLI := st.EnsureTarget(catalog.ComponentCodexCLI)
	tgCLI.AuthScope = catalog.AuthScopeCodex
	tgCLI.ManagedInstall = true
	tgCLI.InstallDir = codexDir
	tgApp := st.EnsureTarget(catalog.ComponentCodexApp)
	tgApp.AuthScope = catalog.AuthScopeCodex
	tgApp.InstallKind = state.InstallKindMSStore
	tgApp.ManagedInstall = true
	tgApp.PackageName = "OpenAI.Codex_1.0"
	if err := state.Save(eng.AppHome, st); err != nil {
		t.Fatal(err)
	}
	eng.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "codex" {
			return filepath.Join(codexDir, "codex.cmd"), "0.2.0", true
		}
		return "", "", false
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex", Yes: true}); err != nil {
		t.Fatalf("uninstall --target codex failed: %v", err)
	}
	if p, _ := profile.Load(eng.AppHome, "codex"); p == nil {
		t.Fatalf("expected profiles/codex.json preserved while codex-app remains installed")
	}

	// Full uninstall --all must wipe profiles/ completely and invoke managed Codex App removal via eng.Runner.
	var runnerCalls []string
	eng.Runner = func(_ context.Context, name string, args []string, _ []string) (string, error) {
		runnerCalls = append(runnerCalls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	eng.DetectOpts.LookToolFn = func(context.Context, string, []string, string) (string, string, bool) { return "", "", false }
	eng.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
		return detect.AppxPackageInfo{}, false
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("uninstall --all failed: %v", err)
	}
	if !slices.ContainsFunc(runnerCalls, func(c string) bool { return strings.Contains(c, "OpenAI.Codex_1.0") }) {
		t.Fatalf("expected managed Codex App uninstall via eng.Runner for OpenAI.Codex_1.0, got calls=%v", runnerCalls)
	}
	if profile.HasAny(eng.AppHome) {
		t.Fatalf("expected profiles/ wiped after uninstall --all")
	}
}
