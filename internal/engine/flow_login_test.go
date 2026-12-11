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
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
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
		_, _ = fmt.Fprint(w, "ip=1.1.1.1\ncolo=HKG\nloc=HK\n")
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
	if !res.CleanedConflict || res.AuthStatus.State != config.CredOfficialOAuth {
		t.Fatalf("unexpected result: %+v", res)
	}
	joinedWarn := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joinedWarn, "reg delete") || !strings.Contains(joinedWarn, "HK") || strings.Contains(joinedWarn, "ANTHROPIC_API_KEY") {
		t.Fatalf("unexpected warnings: %s", joinedWarn)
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
	codexAdp, _ := eng.registry().Get("codex")
	codexAdp.(*codex.Adapter).DetectAppFn = func(context.Context) (bool, string) { return true, "Microsoft Store (OpenAI.Codex_1.0)" }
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
	if err != nil || prepRes.AgentID != "claude" {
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
