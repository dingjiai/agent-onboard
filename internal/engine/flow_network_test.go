package engine

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func newNetworkTestEngine(t *testing.T) *Engine {
	t.Helper()
	root := t.TempDir()
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	return &Engine{
		Version:       "0.2.0-test",
		AppHome:       filepath.Join(root, "app"),
		UI:            p,
		Registry:      agent.NewRegistry(codex.New(), claude.New()),
		AgentHomes:    map[string]string{"codex": filepath.Join(root, "codex"), "claude": filepath.Join(root, "claude")},
		ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
		DetectOpts: &detect.Options{
			OSOverride:    &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
			EnvAuditFn:    func(_, _ string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			FreeDiskFn:    func(string) (uint64, error) { return 20 << 30, nil },
			LookToolFn:    func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		},
	}
}

func TestDiagnoseAgentNetworkCustomBaseURLAndClaudeSOCKSCompatibility(t *testing.T) {
	eng := newNetworkTestEngine(t)

	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ip=1.1.1.1\ncolo=HKG\nloc=HK\n")
	}))
	defer traceSrv.Close()
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, "ip=2.2.2.2\ncolo=SHA\nloc=CN\n")
	}))
	defer relaySrv.Close()

	// Configure a custom relay BaseURL for codex so APIProbe targets it with checkGeoBlock=false.
	cw := codex.NewCodexWriter(eng.AgentHomes["codex"])
	if _, err := cw.Write(config.WriteOptions{BaseURL: relaySrv.URL, APIKey: "sk-test-123456", Model: "gpt-5.4", TargetOS: "windows"}); err != nil {
		t.Fatalf("codex write failed: %v", err)
	}

	origSniff, origURLs := networkSniffFn, defaultProbeURLs
	t.Cleanup(func() { networkSniffFn, defaultProbeURLs = origSniff, origURLs })
	networkSniffFn = func(context.Context, string, []int) []netutil.LocalProxyCandidate {
		return []netutil.LocalProxyCandidate{
			{Port: 7897, Protocol: "http", URL: "http://127.0.0.1:7897"},
			{Port: 1080, Protocol: "socks5", URL: "socks5://127.0.0.1:1080"},
		}
	}
	defaultProbeURLs = map[string][2]string{
		"codex":  {traceSrv.URL, traceSrv.URL},
		"claude": {traceSrv.URL, traceSrv.URL},
	}

	// Test codex-app alias resolves to codex, TraceProbe reports HK GeoBlocked, custom relay APIProbe is Reachable & NOT GeoBlocked.
	diag, err := eng.DiagnoseAgentNetwork(context.Background(), "codex-app", "")
	if err != nil {
		t.Fatalf("DiagnoseAgentNetwork(codex-app) failed: %v", err)
	}
	if diag.AgentID != "codex" || !diag.TraceProbe.GeoBlocked || diag.TraceProbe.ExitLoc != "HK" {
		t.Fatalf("unexpected trace probe: %+v", diag)
	}
	if !diag.APIProbe.Reachable || diag.APIProbe.StatusCode != 401 || diag.APIProbe.GeoBlocked {
		t.Fatalf("custom relay APIProbe should be reachable and not geo-blocked: %+v", diag.APIProbe)
	}

	// Both codex and claude must mark socks5 candidate as incompatible.
	if len(diag.LocalCandidates) != 2 || !diag.LocalCandidates[0].Compatible || diag.LocalCandidates[1].Compatible || diag.LocalCandidates[1].IncompatibleReason == "" {
		t.Fatalf("expected codex to mark socks5 candidate incompatible: %+v", diag.LocalCandidates)
	}
	cDiag, err := eng.DiagnoseAgentNetwork(context.Background(), "claude", "")
	if err != nil {
		t.Fatalf("DiagnoseAgentNetwork(claude) failed: %v", err)
	}
	if len(cDiag.LocalCandidates) != 2 || !cDiag.LocalCandidates[0].Compatible || cDiag.LocalCandidates[1].Compatible || cDiag.LocalCandidates[1].IncompatibleReason == "" {
		t.Fatalf("expected claude to mark socks5 candidate incompatible: %+v", cDiag.LocalCandidates)
	}
}

func TestConfigureAgentNetworkSyncsCmdAndSurvivesUpdateAndDirectWorkspaceUnset(t *testing.T) {
	eng := newNetworkTestEngine(t)
	adapter, _ := eng.lookupAgent("codex")
	managedDir := eng.managedInstallDirForAdapter(adapter)
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmdPath := filepath.Join(managedDir, "codex.cmd")
	baseShim := "@ECHO off\r\nSETLOCAL DISABLEDELAYEDEXPANSION\r\nSET \"dp0=%~dp0\"\r\nSET \"_prog=node\"\r\n\"%_prog%\"  \"%dp0%\\codex.js\" %*\r\n"
	if err := os.WriteFile(cmdPath, []byte(baseShim), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Configure proxy with password -> registers secret & syncs codex.cmd.
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://u:mySecretPass@127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(proxy) failed: %v", err)
	}
	raw, _ := os.ReadFile(cmdPath)
	if !strings.Contains(string(raw), `SET "HTTP_PROXY=http://u:mySecretPass@127.0.0.1:7897"`) {
		t.Fatalf("codex.cmd not synced with proxy:\n%s", string(raw))
	}
	if !strings.Contains(strings.Join(eng.UI.Secrets(), ","), "mySecretPass") {
		t.Fatalf("expected proxy password registered in UI secret registry")
	}

	// 2. Simulate npm update overwriting codex.cmd, then sync hook restores proxy.
	if err := os.WriteFile(cmdPath, []byte(baseShim), 0o755); err != nil {
		t.Fatal(err)
	}
	eng.syncManagedAgentLauncherProxy(adapter)
	raw, _ = os.ReadFile(cmdPath)
	if !strings.Contains(string(raw), `SET "HTTP_PROXY=http://u:mySecretPass@127.0.0.1:7897"`) {
		t.Fatalf("proxy lost after simulated update rewrite:\n%s", string(raw))
	}

	// 3. InspectDevice surfaces redacted network status.
	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}
	var foundCodex bool
	for _, ag := range summary.Agents {
		if ag.AgentID == "codex" {
			foundCodex = true
			if ag.NetworkMode != config.NetworkModeProxy || strings.Contains(ag.ProxyURL, "mySecretPass") {
				t.Fatalf("unexpected inspect network fields: %+v", ag)
			}
		}
	}
	if !foundCodex {
		t.Fatal("codex missing from InspectDevice summary")
	}

	// 4. Switch to NetworkModeDirect -> BuildWorkspaceEnv must strip host proxy env vars.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9999")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9999")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:9999")
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{Mode: config.NetworkModeDirect}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(direct) failed: %v", err)
	}
	req := eng.buildWorkspaceLaunchRequest(adapter, nil, nil, t.TempDir())
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		if v, ok := cmdutil.LookupEnv(req.MergedEnv, k); ok {
			t.Fatalf("NetworkModeDirect workspace env must unset %s, got %q", k, v)
		}
	}

	// 5. Restore via RunConfigure(--restore) strips codex.cmd proxy block.
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", Restore: true, Yes: true}); err != nil {
		t.Fatalf("RunConfigure --restore failed: %v", err)
	}
	raw, _ = os.ReadFile(cmdPath)
	if strings.Contains(string(raw), "agent-onboard:proxy-begin") {
		t.Fatalf("expected Restore to strip codex.cmd proxy block:\n%s", string(raw))
	}
}

func TestConfigureAgentNetworkRecordsAndClearsStateBackupDir(t *testing.T) {
	eng := newNetworkTestEngine(t)
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(proxy) failed: %v", err)
	}
	st, err := state.Load(eng.AppHome, eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	if st.Agents["codex"] == nil || st.Agents["codex"].BackupDir == "" {
		t.Fatalf("expected state.json to record codex BackupDir after ConfigureAgentNetwork(proxy), got %+v", st.Agents["codex"])
	}

	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{
		Mode: config.NetworkModeInherit,
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(inherit) failed: %v", err)
	}
	st2, err := state.Load(eng.AppHome, eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Agents["codex"] != nil && st2.Agents["codex"].BackupDir != "" {
		t.Fatalf("expected BackupDir cleared after Inherit unbinds empty backup dir, got %+v", st2.Agents["codex"])
	}
}

func TestConfigureRestoreReplaysBaselineOnlyForManagedClaudeInstall(t *testing.T) {
	eng := newNetworkTestEngine(t)
	gitDir := install.RuntimeDir(eng.AppHome, "git")
	wantBash := filepath.Join(gitDir, "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(wantBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantBash, []byte("bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	cw := claude.NewClaudeWriter(eng.AgentHomes["claude"])
	if _, err := cw.EnsureBaseline(config.BaselineOptions{TargetOS: "windows", GitBashPath: wantBash}); err != nil {
		t.Fatal(err)
	}
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:     "https://relay.example.com",
		APIKey:      "sk-ant-restore-baseline-test",
		Model:       "claude-sonnet-4-6",
		TargetOS:    "windows",
		GitBashPath: wantBash,
	}); err != nil {
		t.Fatal(err)
	}

	st := state.New(eng.Version)
	ag := st.EnsureAgent("claude")
	ag.ManagedInstall = true
	ag.InstallDir = install.ManagedInstallDir(eng.AppHome, claude.ManagedSubdir)
	ag.BackupDir = cw.BackupDir()
	if err := state.Save(eng.AppHome, st); err != nil {
		t.Fatal(err)
	}

	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", Restore: true, Yes: true}); err != nil {
		t.Fatalf("RunConfigure(--restore) failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(eng.AgentHomes["claude"], "settings.json"))
	if err != nil {
		t.Fatalf("expected settings.json preserved with managed Git Bash baseline: %v", err)
	}
	obj, err := config.ParseJSONObject(raw, "settings.json")
	if err != nil {
		t.Fatal(err)
	}
	gotBash, ok, _ := config.GetMapPath(obj, []string{"env", "CLAUDE_CODE_GIT_BASH_PATH"})
	if !ok || gotBash != wantBash {
		t.Fatalf("expected CLAUDE_CODE_GIT_BASH_PATH=%q replayed, got %v (ok=%v)", wantBash, gotBash, ok)
	}
	if _, hasKey, _ := config.GetMapPath(obj, []string{"env", "ANTHROPIC_API_KEY"}); hasKey {
		t.Fatalf("expected ANTHROPIC_API_KEY removed after restore: %v", obj)
	}
	stAfter, err := state.Load(eng.AppHome, eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.Agents["claude"] == nil || stAfter.Agents["claude"].BackupDir == "" {
		t.Fatalf("expected replayed baseline BackupDir saved in state.json, got %+v", stAfter.Agents["claude"])
	}
}

func TestPerAgentProxyPlumbingThroughConfigureVerifyAndDirectNoProxy(t *testing.T) {
	eng := newNetworkTestEngine(t)

	// 1. ConfigureAgentNetwork for codex-app and unmanaged codex emits scope warnings.
	appRes, err := eng.ConfigureAgentNetwork(context.Background(), "codex-app", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	})
	if err != nil {
		t.Fatalf("ConfigureAgentNetwork(codex-app) failed: %v", err)
	}
	if appRes == nil || len(appRes.Warnings) == 0 {
		t.Fatalf("expected scope warning when configuring proxy for codex-app, got %+v", appRes)
	}

	// 2. Direct mode injects NO_PROXY=* into workspace launch env.
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{
		Mode: config.NetworkModeDirect,
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(codex direct) failed: %v", err)
	}
	adapter, err := eng.lookupAgent("codex")
	if err != nil {
		t.Fatal(err)
	}
	req := eng.buildWorkspaceLaunchRequest(adapter, nil, nil, t.TempDir())
	if req.ExtraEnv["NO_PROXY"] != "*" {
		t.Fatalf("expected NO_PROXY=* in direct workspace launch env, got %+v", req.ExtraEnv)
	}

	// 3. Per-agent explicit proxy is honored by resolveEffectiveAgentProxy (used by configure/verify/GUI test)
	// even when Engine.ProxyOverride is direct.
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:17890",
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork(codex proxy) failed: %v", err)
	}
	eff := eng.resolveEffectiveAgentProxy(context.Background(), adapter, "windows")
	if eff.Mode != netutil.ProxyModeExplicit || eff.HTTPProxy != "http://127.0.0.1:17890" {
		t.Fatalf("expected per-agent explicit proxy http://127.0.0.1:17890, got %+v", eff)
	}
}
