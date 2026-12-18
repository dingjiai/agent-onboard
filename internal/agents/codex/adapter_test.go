package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type memPathStore struct {
	val string
}

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }
func (m *memPathStore) Broadcast() error     { return nil }

func TestCodexAdapterMetaAndConfigHome(t *testing.T) {
	a := New()
	meta := a.Meta()
	if meta.ID != "codex-cli" || meta.DisplayName != "Codex CLI" || meta.BinaryName != "codex" {
		t.Fatalf("unexpected meta identity: %+v", meta)
	}
	if meta.ManagedSubdir != "agents/codex-cli/npm" {
		t.Fatalf("ManagedSubdir = %q, want agents/codex-cli/npm", meta.ManagedSubdir)
	}
	if meta.AuthScope != "codex" {
		t.Fatalf("AuthScope = %q, want codex", meta.AuthScope)
	}
	if meta.Protocol != provider.ProtocolOpenAIResponses {
		t.Fatalf("Protocol = %q, want %q", meta.Protocol, provider.ProtocolOpenAIResponses)
	}
	if !slices.Contains(meta.SensitiveFileNames, "auth.json") || !slices.Contains(meta.SensitiveFileNames, "config.toml") {
		t.Fatalf("SensitiveFileNames missing auth.json/config.toml: %v", meta.SensitiveFileNames)
	}
	if !slices.Contains(meta.SecretEnvVars, "OPENAI_API_KEY") {
		t.Fatalf("SecretEnvVars missing OPENAI_API_KEY: %v", meta.SecretEnvVars)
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
	if err != nil || w == nil {
		t.Fatalf("Config: %v", err)
	}
	if len(w.TargetPaths()) == 0 || w.TargetPaths()[0] != filepath.Join(filepath.Clean(overrideDir), configFileName) {
		t.Fatalf("TargetPaths = %v", w.TargetPaths())
	}
}

func TestCodexAdapterDetect(t *testing.T) {
	a := New()
	appHome := t.TempDir()
	cfgHome := t.TempDir()
	wantPrefix := filepath.Join(appHome, "agents", "codex-cli", "npm")

	// Case 1: Missing CLI, unconfigured.
	det1, err := a.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(_ context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
			if name != "codex" || versionArg != "--version" {
				t.Errorf("unexpected LookTool call: %q %q", name, versionArg)
			}
			if !slices.Contains(extraDirs, wantPrefix) {
				t.Errorf("expected %s in extraDirs, got %v", wantPrefix, extraDirs)
			}
			return "", "", false
		},
	}, nil)
	if err != nil {
		t.Fatalf("Detect missing: %v", err)
	}
	if det1.Installed || !det1.NeedsInstall || det1.Configured {
		t.Fatalf("unexpected DetectResult (missing): %+v", det1)
	}
	if len(det1.CheckItems) != 1 || det1.CheckItems[0].Name != "Codex CLI" {
		t.Fatalf("unexpected CLI label: %+v", det1.CheckItems)
	}

	// Write valid config so Configured becomes true.
	w := NewCodexWriter(cfgHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-detect-test-12345678",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	// Case 2: Installed managed CLI, configured.
	det2, err := a.Detect(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(_ context.Context, _ string, _ []string, _ string) (string, string, bool) {
			return filepath.Join(wantPrefix, "codex.cmd"), "0.99.0", true
		},
	}, &detect.Report{NodeFound: true, NodeMajor: 22})
	if err != nil {
		t.Fatalf("Detect installed: %v", err)
	}
	if !det2.Installed || !det2.Managed || det2.NeedsInstall || det2.Version != "0.99.0" || !det2.Configured {
		t.Fatalf("unexpected DetectResult (installed): %+v", det2)
	}
}

func TestCodexAdapterInstallAndReconcileWhenPresent(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	a := New()
	appHome := t.TempDir()
	cfgHome := t.TempDir()

	// 1. Skip when already installed OUTSIDE managed prefix.
	ran := false
	err := a.Install(context.Background(), agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		PathStore:          &memPathStore{},
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			ran = true
			return "", nil
		},
	}, &agent.DetectResult{Installed: true, NeedsInstall: false, Location: filepath.Join(t.TempDir(), "codex.exe")}, state.New("test"))
	if err != nil {
		t.Fatalf("Install skip external: %v", err)
	}
	if ran {
		t.Fatalf("Install must not invoke runner when already installed")
	}

	managedNodeDir := filepath.Join(appHome, "runtimes", "node")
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

	expectedDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if len(seenArgs) < 2 {
		t.Fatalf("expected npm install + --version calls, got %v", seenArgs)
	}
	spec, ok := catalog.GetComponent(TargetID)
	if !ok || spec.NpmPackage != a.Meta().NpmPackage {
		t.Fatalf("npm package: catalog %q, adapter %q", spec.NpmPackage, a.Meta().NpmPackage)
	}
	if !slices.Contains(seenArgs[0], spec.NpmPackage) || !slices.Contains(seenArgs[0], expectedDir+".staging") {
		t.Fatalf("expected %q in staging prefix %q, got %v", spec.NpmPackage, expectedDir+".staging", seenArgs[0])
	}

	tg := st.Targets["codex-cli"]
	if tg == nil || !tg.ManagedInstall || tg.InstallDir != expectedDir || tg.ConfigHome != filepath.Clean(cfgHome) || tg.AuthScope != AuthScope {
		t.Fatalf("unexpected state.Targets[codex-cli]: %+v", tg)
	}
	if !slices.Contains(tg.CompletedSteps, "install") {
		t.Fatalf("expected codex-cli install step recorded")
	}

	// 3. Reconcile when already installed INSIDE managed prefix repairs .ps1/.cmd/PATH without invoking npm.
	if runtime.GOOS == "windows" {
		_ = os.WriteFile(filepath.Join(expectedDir, "codex.ps1"), []byte("ps1"), 0o644)
		_ = os.WriteFile(filepath.Join(expectedDir, "codex.cmd"), []byte("@echo off\r\nSET dp0=%~dp0\r\nSETLOCAL\r\nIF EXIST \"%dp0%\\node.exe\" (\r\n  SET \"_prog=%dp0%\\node.exe\"\r\n) ELSE (\r\n  SET \"_prog=node\"\r\n)\r\nendLocal & \"%_prog%\" \"%dp0%\\node_modules\\@openai\\codex\\bin\\codex.js\" %*\r\n"), 0o755)
		repairPS := &memPathStore{}
		repairSt := state.New("0.2.0-test")
		repairSt.EnsureRuntime("node").InstallDir = managedNodeDir
		ranRepair := false
		if err := a.Install(context.Background(), agent.RuntimeDeps{
			AppHome:            appHome,
			ConfigHomeOverride: cfgHome,
			TargetOS:           "windows",
			UsingManagedNode:   true,
			PathStore:          repairPS,
			Runner: func(context.Context, string, []string, []string) (string, error) {
				ranRepair = true
				return "", nil
			},
		}, &agent.DetectResult{
			Installed:    true,
			NeedsInstall: false,
			Location:     filepath.Join(expectedDir, "codex.cmd"),
		}, repairSt); err != nil {
			t.Fatalf("Install reconcile: %v", err)
		}
		if ranRepair {
			t.Fatalf("reconcile must not invoke runner")
		}
		if _, err := os.Stat(filepath.Join(expectedDir, "codex.ps1")); !os.IsNotExist(err) {
			t.Fatalf("expected codex.ps1 removed during reconcile")
		}
		if !strings.Contains(repairPS.val, expectedDir) {
			t.Fatalf("expected PATH repaired with %q, got %q", expectedDir, repairPS.val)
		}
	}
}

func TestCodexAdapterSelectModelAndVerify(t *testing.T) {
	a := New()

	sel, fb := a.SelectModel([]string{"gpt-4.1", "gpt-5.4-codex", "gpt-5-codex"})
	if sel != "gpt-5.4-codex" || fb {
		t.Fatalf("SelectModel live: got=(%q, %v)", sel, fb)
	}
	selFB, isFB := a.SelectModel(nil)
	if selFB != FallbackModel || !isFB {
		t.Fatalf("SelectModel fallback: got=(%q, %v)", selFB, isFB)
	}
	if want := provider.ProtocolMeta[provider.ProtocolOpenAIResponses].DefaultModel; FallbackModel != want {
		t.Fatalf("FallbackModel = %q, want sync with provider.ProtocolMeta (%q)", FallbackModel, want)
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

	info1 := a.WrapUpHints(
		&agent.DetectResult{},
		&config.WriteResult{AppliedDefaults: []string{WindowsSandboxDefaultKey}},
	)
	if info1.LaunchCommand != "codex" {
		t.Fatalf("LaunchCommand = %q, want codex", info1.LaunchCommand)
	}
	if len(info1.ExtraLaunchNotes) != 1 || info1.ExtraLaunchNotes[0] != windowsSandboxWrapUpHint {
		t.Fatalf("ExtraLaunchNotes = %v, want [%q]", info1.ExtraLaunchNotes, windowsSandboxWrapUpHint)
	}

	info2 := a.WrapUpHints(
		&agent.DetectResult{},
		&config.WriteResult{AppliedDefaults: nil},
	)
	if len(info2.ExtraLaunchNotes) != 0 {
		t.Fatalf("expected empty ExtraLaunchNotes when sandbox was not applied, got %v", info2.ExtraLaunchNotes)
	}
}
