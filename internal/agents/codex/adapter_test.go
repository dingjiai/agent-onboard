package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type memPathStore struct {
	val string
}

func (m *memPathStore) Get() (string, error)    { return m.val, nil }
func (m *memPathStore) Set(v string) error      { m.val = v; return nil }
func (m *memPathStore) Broadcast() error        { return nil }

func TestCodexAdapterMetaAndConfigHome(t *testing.T) {
	a := New()
	meta := a.Meta()
	if meta.ID != "codex" || meta.DisplayName != "Codex CLI" || meta.BinaryName != "codex" {
		t.Fatalf("unexpected meta identity: %+v", meta)
	}
	if meta.MinNodeMajor != 18 {
		t.Fatalf("MinNodeMajor = %d, want 18", meta.MinNodeMajor)
	}
	if meta.Protocol != provider.ProtocolOpenAIResponses {
		t.Fatalf("Protocol = %q, want %q", meta.Protocol, provider.ProtocolOpenAIResponses)
	}
	if !slices.Contains(meta.SensitiveFileNames, "auth.json") || !slices.Contains(meta.SensitiveFileNames, "config.toml") {
		t.Fatalf("SensitiveFileNames missing auth.json/config.toml: %v", meta.SensitiveFileNames)
	}
	if !meta.SupportsLiveVerify {
		t.Fatalf("expected SupportsLiveVerify=true")
	}

	overrideDir := filepath.Join(t.TempDir(), "custom-codex")
	got, err := a.ConfigHome(agent.RuntimeDeps{ConfigHomeOverride: overrideDir})
	if err != nil || got != filepath.Clean(overrideDir) {
		t.Fatalf("ConfigHome override: got=(%q, %v), want %q", got, err, overrideDir)
	}

	envDir := filepath.Join(t.TempDir(), "env-codex")
	t.Setenv("CODEX_HOME", envDir)
	gotEnv, err := a.ConfigHome(agent.RuntimeDeps{})
	if err != nil || gotEnv != filepath.Clean(envDir) {
		t.Fatalf("ConfigHome CODEX_HOME: got=(%q, %v), want %q", gotEnv, err, envDir)
	}

	w, err := a.Config(agent.RuntimeDeps{ConfigHomeOverride: overrideDir})
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if _, ok := w.(config.DefaultsPreviewer); !ok {
		t.Fatalf("Codex writer must implement DefaultsPreviewer")
	}
	if _, ok := w.(config.BackupLocator); !ok {
		t.Fatalf("Codex writer must implement BackupLocator")
	}
	if _, ok := w.(config.RestorePlanner); !ok {
		t.Fatalf("Codex writer must implement RestorePlanner")
	}
}

func TestCodexAdapterDetect(t *testing.T) {
	a := New()
	appHome := t.TempDir()
	cfgHome := t.TempDir()

	// Case 1: Missing CLI, missing desktop app, unconfigured.
	det1, err := a.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(_ context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
			if name != "codex" || versionArg != "--version" {
				t.Errorf("unexpected LookTool call: %q %q", name, versionArg)
			}
			if !slices.Contains(extraDirs, filepath.Join(appHome, "npm-global")) {
				t.Errorf("expected <AppHome>/npm-global in extraDirs, got %v", extraDirs)
			}
			return "", "", false
		},
		DetectAppFn: func(_ context.Context) (bool, string) {
			return false, ""
		},
	}, nil)
	if err != nil {
		t.Fatalf("Detect missing: %v", err)
	}
	if det1.Installed || !det1.NeedsInstall || det1.CompanionFound || det1.Configured {
		t.Fatalf("unexpected DetectResult (missing): %+v", det1)
	}
	if len(det1.CheckItems) != 2 {
		t.Fatalf("expected 2 CheckItems, got %+v", det1.CheckItems)
	}
	if det1.InstallNotice == nil || det1.InstallNotice.Status != detect.StatusWarn || !strings.Contains(det1.InstallNotice.Detail, "未检测到 Codex App") {
		t.Fatalf("unexpected InstallNotice (missing): %+v", det1.InstallNotice)
	}

	// Write valid config so Configured becomes true.
	w := config.NewCodexWriter(cfgHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-detect-test-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	// Case 2: Installed CLI, desktop app found, configured.
	det2, err := a.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(_ context.Context, _ string, _ []string, _ string) (string, string, bool) {
			return filepath.Join(appHome, "npm-global", "codex.cmd"), "0.99.0", true
		},
		DetectAppFn: func(_ context.Context) (bool, string) {
			return true, `C:\Apps\Codex.exe`
		},
	}, &detect.Report{NodeFound: true, NodeMajor: 22})
	if err != nil {
		t.Fatalf("Detect installed: %v", err)
	}
	if !det2.Installed || det2.NeedsInstall || det2.Version != "0.99.0" || !det2.CompanionFound || !det2.Configured {
		t.Fatalf("unexpected DetectResult (installed): %+v", det2)
	}
	if det2.InstallNotice == nil || det2.InstallNotice.Status != detect.StatusPass || !strings.Contains(det2.InstallNotice.Detail, "已检测到 Codex App") {
		t.Fatalf("unexpected InstallNotice (found): %+v", det2.InstallNotice)
	}
}

func TestCodexAdapterInstallAndSkipWhenPresent(t *testing.T) {
	a := New()
	appHome := t.TempDir()
	cfgHome := t.TempDir()

	// 1. Skip when already installed.
	ran := false
	err := a.Install(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			ran = true
			return "", nil
		},
	}, &agent.DetectResult{Installed: true, NeedsInstall: false}, state.New("test"))
	if err != nil {
		t.Fatalf("Install skip: %v", err)
	}
	if ran {
		t.Fatalf("Install must not invoke runner when already installed")
	}

	// 2. Install into v1-compatible <AppHome>/npm-global using managed node + mock runner.
	managedNodeDir := filepath.Join(appHome, "node")
	npmCliJS := filepath.Join(managedNodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.MkdirAll(filepath.Dir(npmCliJS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedNodeDir, "node.exe"), []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(npmCliJS, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.2.0-test")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = managedNodeDir
	st.ManagedNodeDir = managedNodeDir

	ps := &memPathStore{}
	var seenArgs [][]string
	err = a.Install(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		NpmRegistry:        "https://registry.npmmirror.com",
		ProxyConfig:        &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
		PathStore:          ps,
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			seenArgs = append(seenArgs, append([]string(nil), args...))
			return "codex 0.99.0", nil
		},
	}, &agent.DetectResult{Installed: false, NeedsInstall: true}, st)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}

	expectedDir := filepath.Join(appHome, "npm-global")
	if len(seenArgs) < 2 {
		t.Fatalf("expected npm install + --version calls, got %v", seenArgs)
	}
	joined := strings.Join(seenArgs[0], " ")
	if !strings.Contains(joined, install.CodexNpmPackage) || !strings.Contains(joined, expectedDir) {
		t.Fatalf("unexpected npm install args: %v", seenArgs[0])
	}

	ag := st.Agents["codex"]
	if ag == nil || !ag.ManagedInstall || ag.InstallDir != expectedDir || ag.ConfigHome != filepath.Clean(cfgHome) {
		t.Fatalf("unexpected state.Agents[codex]: %+v", ag)
	}
	if !st.ManagedCodex || st.ManagedNpmDir != expectedDir {
		t.Fatalf("expected v1 compat fields set: ManagedCodex=%v ManagedNpmDir=%q", st.ManagedCodex, st.ManagedNpmDir)
	}
	if !slices.Contains(st.Runtimes["node"].UsedBy, "codex") {
		t.Fatalf("expected codex registered in node runtime UsedBy: %v", st.Runtimes["node"].UsedBy)
	}
	if !st.HasAgentStep("codex", "install") {
		t.Fatalf("expected codex install step recorded")
	}
}

func TestCodexAdapterSelectModelAndVerify(t *testing.T) {
	a := New()

	sel, fb := a.SelectModel([]string{"gpt-4.1", "gpt-5.4-codex", "gpt-5-codex"})
	if sel != "gpt-5.4-codex" || fb {
		t.Fatalf("SelectModel live: got=(%q, %v)", sel, fb)
	}
	selFB, isFB := a.SelectModel(nil)
	if selFB != provider.FallbackCodexModel || !isFB {
		t.Fatalf("SelectModel fallback: got=(%q, %v)", selFB, isFB)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-verify-codex-123456" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "resp_123",
			"output_text": "你好",
		})
	}))
	defer srv.Close()

	res, err := a.Verify(context.Background(), agent.RuntimeDeps{HTTPClient: srv.Client()}, &config.CurrentConfig{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-verify-codex-123456",
		Model:   "gpt-5.4-codex",
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.ResponseID != "resp_123" || res.ReplyText != "你好" {
		t.Fatalf("unexpected ProbeResult: %+v", res)
	}

	if _, err := a.Verify(context.Background(), agent.RuntimeDeps{}, nil); err == nil {
		t.Fatalf("expected error on nil CurrentConfig")
	}
}

func TestCodexAdapterWrapUpHints(t *testing.T) {
	a := New()

	// 1. Sandbox applied + no desktop companion -> shows exact 1-line sandbox hint + manual guide.
	info1 := a.WrapUpHints(
		&agent.DetectResult{CompanionFound: false},
		&config.WriteResult{AppliedDefaults: []string{config.CodexWindowsSandboxDefaultKey}},
	)
	if info1.LaunchCommand != "codex" {
		t.Fatalf("LaunchCommand = %q, want codex", info1.LaunchCommand)
	}
	if info1.CompanionTitle != "如需图形界面（Codex App）" {
		t.Fatalf("CompanionTitle = %q, want 如需图形界面（Codex App）", info1.CompanionTitle)
	}
	if info1.ExtraLaunchNote != windowsSandboxWrapUpHint {
		t.Fatalf("ExtraLaunchNote = %q, want %q", info1.ExtraLaunchNote, windowsSandboxWrapUpHint)
	}
	if len(info1.CompanionLines) != len(install.CodexAppManualGuide()) {
		t.Fatalf("expected CodexAppManualGuide lines, got %v", info1.CompanionLines)
	}

	// 2. Sandbox NOT applied + desktop companion found -> no sandbox hint + desktop launch note.
	info2 := a.WrapUpHints(
		&agent.DetectResult{CompanionFound: true, CompanionPath: `C:\Apps\Codex.exe`},
		&config.WriteResult{AppliedDefaults: nil},
	)
	if info2.ExtraLaunchNote != "" {
		t.Fatalf("expected empty ExtraLaunchNote when sandbox was not applied, got %q", info2.ExtraLaunchNote)
	}
	if len(info2.CompanionLines) != 1 || !strings.Contains(info2.CompanionLines[0], "桌面端") {
		t.Fatalf("unexpected companion lines when found: %v", info2.CompanionLines)
	}
}
