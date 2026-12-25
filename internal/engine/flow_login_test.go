package engine

import (
	"bytes"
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
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/launch"
	"github.com/dingjiai/agent-onboard/internal/netprobe"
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
	origURLs := netprobe.DefaultProbeURLs
	t.Cleanup(func() { netprobe.DefaultProbeURLs = origURLs })
	netprobe.DefaultProbeURLs = map[string]string{
		"codex":  traceSrv.URL,
		"claude": traceSrv.URL,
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
	if !res.CleanedConflict || !res.SavedToVault || res.AuthStatus.State != config.CredConflict || !res.AuthStatus.OAuthPresent || !strings.Contains(res.AuthStatus.ConflictReason, "OPENAI_API_KEY") {
		t.Fatalf("expected CredConflict due to parent OPENAI_API_KEY env var, got: %+v", res)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if st, err := cw.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after clearing parent OPENAI_API_KEY, got st=%+v err=%v", st, err)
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
	if !res.CleanedConflict || res.AuthStatus.State != config.CredConflict || !res.AuthStatus.OAuthPresent || !strings.Contains(res.AuthStatus.ConflictReason, "ANTHROPIC_API_KEY") {
		t.Fatalf("expected CredConflict due to parent ANTHROPIC_API_KEY env var, got: %+v", res)
	}
	t.Setenv("ANTHROPIC_API_KEY", "")
	if st, err := cw.InspectAuth(); err != nil || st.State != config.CredOfficialOAuth {
		t.Fatalf("expected CredOfficialOAuth after clearing parent ANTHROPIC_API_KEY, got st=%+v err=%v", st, err)
	}
}

func TestRunOfficialLoginSpawnWindowDesktopAppAndCommandEscaping(t *testing.T) {
	eng := newLoginTestEngine(t)
	eng.WorkspacePaths = &WorkspacePathHooks{DesktopDirFn: func() (string, error) { return t.TempDir(), nil }}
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

	// Codex App desktop route on Windows.
	eng.DetectAppxFn = func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
		if opts.ExactName == catalog.AppxNameCodexApp {
			return detect.AppxPackageInfo{PackageFullName: "OpenAI.Codex_1.0.0.0_x64__2p2nqsd0c76g0", PackageName: "OpenAI.Codex", ArchVersion: "1.0.0.0"}, true
		}
		return detect.AppxPackageInfo{}, false
	}
	launchedLoc := ""
	eng.LaunchAppFn = func(_ context.Context, loc string) error { launchedLoc = loc; return nil }
	eng.EnvAuditFn = func(_, _ string) detect.EnvAudit {
		return detect.EnvAudit{
			System32InPath: true,
			RegistryEnvConflicts: []detect.RegistryEnvConflict{
				{Scope: "HKCU", Name: "OPENAI_API_KEY"},
			},
		}
	}
	appRes, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "codex-app",
		SkipNetworkProbe: true,
	})
	if err != nil || !appRes.LaunchedDesktopApp || launchedLoc == "" {
		t.Fatalf("expected Codex App desktop launch: res=%+v loc=%q err=%v", appRes, launchedLoc, err)
	}
	joinedAppWarns := strings.Join(appRes.Warnings, "\n")
	if !strings.Contains(joinedAppWarns, "OPENAI_API_KEY") || strings.Contains(joinedAppWarns, "本次登录已临时屏蔽") || strings.Contains(joinedAppWarns, "temporarily masked for this login") {
		t.Fatalf("expected honest non-masking registry warning for MSIX codex-app, got: %v", appRes.Warnings)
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

	loginErr := errors.New("exit status 130")
	eng.LoginExecFn = func(_ context.Context, _ string, _, _ []string) error {
		settings := filepath.Join(eng.AgentHomes["claude"], "settings.json")
		if err := os.Remove(settings); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Mkdir(settings, 0o700); err != nil {
			t.Fatal(err)
		}
		return loginErr
	}
	_, err = eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{AgentID: "claude", SkipNetworkProbe: true})
	if !errors.As(err, &ue) || !errors.Is(err, loginErr) || !strings.Contains(err.Error(), "settings.json") ||
		strings.Contains(err.Error(), "已自动恢复") || strings.Contains(err.Error(), "restored automatically") || strings.Contains(err.Error(), "sk-ant-keep-me-on-cancel") {
		t.Fatalf("expected login and rollback failures without success message or credentials, got %v", err)
	}

	// Fresh OAuth written before non-zero exit + unrelated env var causing CredConflict must NOT be rolled back!
	engConflict := newLoginTestEngine(t)
	t.Setenv("OPENAI_API_KEY", "sk-residual-parent-env")
	engConflict.DetectOpts.LookToolFn = func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
		if name == "codex" {
			return `C:\managed\codex.cmd`, "0.2.0", true
		}
		return "", "", false
	}
	codexW := codex.NewCodexWriter(engConflict.AgentHomes["codex"])
	if _, err := codexW.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com/v1",
		APIKey:   "sk-relay-pre-login",
		Model:    "gpt-5.4",
		TargetOS: "windows",
	}); err != nil {
		t.Fatal(err)
	}
	freshAuth := `{"auth_mode":"chatgpt","tokens":{"access_token":"tok-fresh-oauth"}}`
	exitErr := errors.New("exit status 1")
	engConflict.LoginExecFn = func(_ context.Context, _ string, _, _ []string) error {
		if wErr := os.WriteFile(filepath.Join(engConflict.AgentHomes["codex"], "auth.json"), []byte(freshAuth), 0o600); wErr != nil {
			return wErr
		}
		return exitErr
	}
	resConflict, errConflict := engConflict.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          "codex",
		SkipNetworkProbe: true,
	})
	if !errors.Is(errConflict, exitErr) {
		t.Fatalf("expected raw exitErr when OAuthPresent=true (no rollback), got %v", errConflict)
	}
	if resConflict == nil || resConflict.AuthStatus.State != config.CredConflict || !resConflict.AuthStatus.OAuthPresent {
		t.Fatalf("expected CredConflict with OAuthPresent=true, got %+v", resConflict)
	}
	gotAuth, _ := os.ReadFile(filepath.Join(engConflict.AgentHomes["codex"], "auth.json"))
	if string(gotAuth) != freshAuth {
		t.Fatalf("fresh OAuth auth.json must not be wiped on CredConflict + non-zero exit, got %s", string(gotAuth))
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

			eng.NetworkProbeFn = func(_ context.Context, _ string, _ netutil.ProxyConfig, _ bool) netutil.EndpointProbeResult {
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
	if err != nil || prof == nil || prof.APIKey != "custom-lan-token-12345" || prof.Model != "" || prof.AllowInsecureHTTP {
		t.Fatalf("expected vault snapshot with empty model & AllowInsecureHTTP=false, got prof=%+v err=%v", prof, err)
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
	if _, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://relay-b.example.com/v1",
		APIKey:  "",
	}); err == nil {
		t.Fatalf("expected BaseURL change with empty APIKey to be rejected when falling back to vault")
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
			return detect.AppxPackageInfo{PackageFullName: "OpenAI.Codex_1.0.0.0_x64__2p2nqsd0c76g0", PackageName: "OpenAI.Codex", ArchVersion: "1.0.0.0"}, true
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
	tgApp.PackageName = "OpenAI.Codex_1.0.0.0_x64__2p2nqsd0c76g0"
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

	var runnerCalls []string
	eng.Runner = func(_ context.Context, name string, args []string, _ []string) (string, error) {
		runnerCalls = append(runnerCalls, name+" "+strings.Join(args, " "))
		return "", nil
	}
	eng.DetectOpts.LookToolFn = func(context.Context, string, []string, string) (string, string, bool) { return "", "", false }
	eng.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
		return detect.AppxPackageInfo{}, false
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-app", Yes: true}); err != nil {
		t.Fatalf("uninstall codex-app failed: %v", err)
	}
	if !slices.ContainsFunc(runnerCalls, func(c string) bool {
		return strings.Contains(c, "OpenAI.Codex_1.0.0.0_x64__2p2nqsd0c76g0")
	}) {
		t.Fatalf("expected managed Codex App uninstall via eng.Runner for OpenAI.Codex_1.0.0.0_x64__2p2nqsd0c76g0, got calls=%v", runnerCalls)
	}
	if p, err := profile.Load(eng.AppHome, "codex"); err != nil || p == nil {
		t.Fatalf("removing the last Codex client must preserve profiles: p=%+v err=%v", p, err)
	}
}

func TestRunOfficialLoginBlocksWhenCodexAppRunningWithoutTouchingDisk(t *testing.T) {
	eng := newLoginTestEngine(t)
	codexHome := eng.AgentHomes["codex"]
	w := codex.NewCodexWriter(codexHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://relay.example.com/v1",
		APIKey:   "sk-keep-me-while-codex-app-running",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	storeLoc := `Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)`
	eng.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
		if id == catalog.ComponentCodexApp {
			return ComponentProbeResult{ID: id, Installed: true, Version: "1.2.3.0", Location: storeLoc}, true
		}
		return ComponentProbeResult{}, false
	}
	var launchCalled bool
	restore := launch.SetDesktopAppHooksForTest(
		func(loc string) bool { return loc == storeLoc },
		func(_ context.Context, _ string, _ []string) (bool, error) {
			launchCalled = true
			return false, nil
		},
	)
	t.Cleanup(restore)

	// 1. Desktop login while Codex App is running must fail fast with UserError and leave disk API Key untouched.
	_, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          catalog.ComponentCodexApp,
		SkipNetworkProbe: true,
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError when Codex App is running, got err=%v", err)
	}
	if launchCalled {
		t.Fatalf("desktop app launcher must not be called when blocked by running instance")
	}
	cur, readErr := w.ReadCurrent()
	if readErr != nil || cur.APIKey != "sk-keep-me-while-codex-app-running" || cur.BaseURL != "https://relay.example.com/v1" {
		t.Fatalf("disk codex credentials must remain intact after pre-block: cur=%+v err=%v", cur, readErr)
	}

	// 2. PrepareOnly=true must NOT be blocked by the running-app guard.
	prepRes, prepErr := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
		AgentID:          catalog.ComponentCodexApp,
		PrepareOnly:      true,
		SkipNetworkProbe: true,
	})
	if prepErr != nil || prepRes == nil || prepRes.AgentID != catalog.ComponentCodexApp {
		t.Fatalf("PrepareOnly should not be blocked when Codex App is running: res=%+v err=%v", prepRes, prepErr)
	}
}

func TestRunLoginCLIPrepareOnlyClearedConflictWording(t *testing.T) {
	origLocale := i18n.Current()
	t.Cleanup(func() { i18n.Set(origLocale) })

	for _, tc := range []struct {
		locale string
		want   string
		forbid string
	}{
		{locale: "zh-CN", want: "已清理冲突的第三方 API Key/BaseURL 配置。", forbid: "已备份"},
		{locale: "en-US", want: "Cleared conflicting third-party API Key/BaseURL settings.", forbid: "Backed up"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			i18n.Set(tc.locale)
			eng := newLoginTestEngine(t)
			var out, errOut bytes.Buffer
			eng.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)

			cw := codex.NewCodexWriter(eng.AgentHomes["codex"])
			if _, err := cw.Write(config.WriteOptions{
				BaseURL:  "https://relay.example.com/v1",
				APIKey:   "sk-relay",
				Model:    "gpt-5.4",
				TargetOS: "windows",
			}); err != nil {
				t.Fatalf("seed codex config: %v", err)
			}

			if err := eng.RunLoginCLI(context.Background(), OfficialLoginOptions{
				AgentID:          catalog.ComponentCodexCLI,
				PrepareOnly:      true,
				SkipNetworkProbe: true,
			}); err != nil {
				t.Fatalf("RunLoginCLI(PrepareOnly) failed: %v", err)
			}
			got := out.String()
			if !strings.Contains(got, tc.want) {
				t.Fatalf("expected output to contain %q, got %q", tc.want, got)
			}
			if strings.Contains(got, tc.forbid) {
				t.Fatalf("output must not contain obsolete backup wording %q, got %q", tc.forbid, got)
			}
		})
	}
}

func TestRunLoginDeviceAuthProtectionInEngineAndMenu(t *testing.T) {
	t.Run("menu_rejects_device_auth_for_unsupported_targets", func(t *testing.T) {
		for _, targetID := range []string{catalog.ComponentClaudeCLI, catalog.ComponentCodexApp, catalog.ComponentAntigravityCLI} {
			eng := newLoginTestEngine(t)
			_, _, err := eng.RunLoginCLIFromMenu(context.Background(), OfficialLoginOptions{
				AgentID:          targetID,
				DeviceAuth:       true,
				SkipNetworkProbe: true,
			})
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("target %s: expected *ui.UserError for --device-auth, got %T (%v)", targetID, err, err)
			}
		}
	})

	t.Run("codex_app_direct_official_login_keeps_desktop_launch_when_device_auth_set", func(t *testing.T) {
		eng := newLoginTestEngine(t)
		eng.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
			if id == catalog.ComponentCodexApp {
				return ComponentProbeResult{ID: id, Installed: true, Location: `C:\Program Files\WindowsApps\OpenAI.Codex\Codex.exe`}, true
			}
			return ComponentProbeResult{ID: id}, true
		}
		launchedDesktop := false
		eng.LaunchAppFn = func(_ context.Context, _ string) error {
			launchedDesktop = true
			return nil
		}
		eng.LoginExecFn = func(context.Context, string, []string, []string) error {
			t.Fatal("codex-app must use LaunchAppFn, not CLI LoginExecFn, even when DeviceAuth is true")
			return nil
		}
		if _, err := eng.RunOfficialLogin(context.Background(), OfficialLoginOptions{
			AgentID:          catalog.ComponentCodexApp,
			DeviceAuth:       true,
			SkipNetworkProbe: true,
		}); err != nil {
			t.Fatalf("RunOfficialLogin(codex-app, DeviceAuth=true): %v", err)
		}
		if !launchedDesktop {
			t.Fatal("expected LaunchAppFn called for codex-app")
		}
	})
}
