package inspect

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestProbeComponentManagedFirstAndUnmanagedWT(t *testing.T) {
	appHome := t.TempDir()
	r := &Runner{
		Version: "0.2.0-test",
		AppHome: appHome,
		DetectOpts: &detect.Options{
			OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
		},
	}

	pwshDir := install.RuntimeDir(appHome, catalog.ComponentPwsh)
	if err := os.MkdirAll(pwshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pwshExe := filepath.Join(pwshDir, "pwsh.exe")
	if err := os.WriteFile(pwshExe, []byte("fake-pwsh"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := state.New(r.Version)
	st.EnsureRuntime(catalog.ComponentPwsh).Version = "7.7.1"
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	pwshProbe := r.ProbeComponent(context.Background(), catalog.ComponentPwsh)
	if !pwshProbe.Installed || !pwshProbe.Managed || pwshProbe.Location != pwshExe || pwshProbe.Version != "7.7.1" {
		t.Fatalf("unexpected managed pwsh probe: %+v", pwshProbe)
	}

	gitBash := install.GitBashPath(appHome)
	if err := os.MkdirAll(filepath.Dir(gitBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitBash, []byte("fake-bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	st.EnsureRuntime(catalog.ComponentGit).Version = "2.56.1.2"
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	gitProbe := r.ProbeComponent(context.Background(), "git-bash")
	if !gitProbe.Installed || !gitProbe.Managed || gitProbe.ID != catalog.ComponentGit || gitProbe.Location != gitBash {
		t.Fatalf("unexpected managed git probe: %+v", gitProbe)
	}

	if isStoreComponentManaged(catalog.ComponentWT, st) {
		t.Fatal("expected Win11 preinstalled wt without state record to be unmanaged")
	}
	st.EnsureRuntime(catalog.ComponentWT).PackageName = catalog.AppxNameWT
	if !isStoreComponentManaged(catalog.ComponentWT, st) {
		t.Fatal("expected wt with state.Runtimes[wt] to be managed")
	}
}

func TestProbeComponentManagedBeatsSystemPATH(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	sysBinDir := filepath.Join(root, "sys-bin")
	managedDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if runtime.GOOS != "windows" {
		managedDir = filepath.Join(managedDir, "bin")
	}
	if err := os.MkdirAll(sysBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFakeShim := func(dir, ver string) string {
		if runtime.GOOS == "windows" {
			p := filepath.Join(dir, "codex.cmd")
			if err := os.WriteFile(p, []byte("@echo off\r\necho codex-cli "+ver+"\r\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			return p
		}
		p := filepath.Join(dir, "codex")
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"codex-cli "+ver+"\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	_ = writeFakeShim(sysBinDir, "0.100.0")
	managedShim := writeFakeShim(managedDir, "0.200.0")
	t.Setenv("PATH", sysBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	r := &Runner{AppHome: appHome}
	pr := r.ProbeComponent(context.Background(), catalog.ComponentCodexCLI)
	if !pr.Installed || !pr.Managed {
		t.Fatalf("expected managed codex-cli to win over system PATH, got %+v", pr)
	}
	if !strings.EqualFold(filepath.Clean(pr.Location), filepath.Clean(managedShim)) {
		t.Fatalf("Location = %q, want managed %q", pr.Location, managedShim)
	}
	if !strings.Contains(pr.Version, "0.200.0") {
		t.Fatalf("Version = %q, want 0.200.0 (managed) instead of 0.100.0 (system)", pr.Version)
	}
}

func TestFetchRemoteNodeLTSAndOfflineFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/node/index.json" {
			_, _ = w.Write([]byte(`[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip","win-arm64-zip"]},{"version":"v28.2.0","lts":"Argon","files":["win-x64-zip","win-arm64-zip"]}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	nodeSpec, _ := catalog.GetComponent(catalog.ComponentNode)
	r := &Runner{NodeMirrorBase: srv.URL + "/node", HTTPClient: srv.Client()}

	// Managed outdated Node reports update available against dynamic LTS.
	ver, avail := r.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: true, Version: "24.14.0"}, srv.Client(), nil, "windows", "amd64")
	if ver != "28.2.0" || !avail {
		t.Fatalf("managed dynamic Node LTS = (%q, %v), want (28.2.0, true)", ver, avail)
	}

	// External outdated Node reports UpdateAvailable=true uniformly (no Managed fork).
	extVer, extAvail := r.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: false, Version: "22.14.0"}, srv.Client(), nil, "windows", "amd64")
	if extVer != "28.2.0" || !extAvail {
		t.Fatalf("external outdated Node LTS = (%q, %v), want (28.2.0, true)", extVer, extAvail)
	}

	// External already-latest Node reports UpdateAvailable=false.
	extCurVer, extCurAvail := r.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: false, Version: "28.2.0"}, srv.Client(), nil, "windows", "amd64")
	if extCurVer != "28.2.0" || extCurAvail {
		t.Fatalf("external latest Node LTS = (%q, %v), want (28.2.0, false)", extCurVer, extCurAvail)
	}

	// Offline/failed Node mirror returns empty LatestVersion and UpdateAvailable=false (no fake pinned fallback).
	rOffline := &Runner{NodeMirrorBase: srv.URL + "/missing", HTTPClient: srv.Client()}
	fbVer, fbAvail := rOffline.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: true, Version: "22.0.0"}, srv.Client(), nil, "windows", "amd64")
	if fbVer != "" || fbAvail {
		t.Fatalf("offline Node fallback = (%q, %v), want (\"\", false)", fbVer, fbAvail)
	}
}

func TestProbeNodeComponentUsesLookBestNodeWhenReportIsNil(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "node-old")
	newDir := filepath.Join(root, "node-new")
	for _, d := range []string{oldDir, newDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFakeNode := func(dir, ver string) string {
		if runtime.GOOS == "windows" {
			p := filepath.Join(dir, "node.cmd")
			_ = os.WriteFile(p, []byte("@echo off\r\necho "+ver+"\r\n"), 0o755)
			return p
		}
		p := filepath.Join(dir, "node")
		_ = os.WriteFile(p, []byte("#!/bin/sh\necho "+ver+"\n"), 0o755)
		return p
	}
	_ = writeFakeNode(oldDir, "v16.20.2")
	bestBin := writeFakeNode(newDir, "v22.14.0")
	t.Setenv("PATH", oldDir+string(os.PathListSeparator)+newDir)

	r := &Runner{AppHome: filepath.Join(root, "app")}
	pr := r.ProbeComponent(context.Background(), catalog.ComponentNode)
	if !pr.Installed || pr.Managed {
		t.Fatalf("expected external installed node, got %+v", pr)
	}
	if pr.Version != "22.14.0" {
		t.Fatalf("ProbeComponent(node).Version = %q, want 22.14.0 via LookBestNode", pr.Version)
	}
	if !strings.EqualFold(filepath.Clean(pr.Location), filepath.Clean(bestBin)) {
		t.Fatalf("ProbeComponent(node).Location = %q, want %q", pr.Location, bestBin)
	}
}

func TestApplyComponentUpdatesSameScaleAndClamping(t *testing.T) {
	summary := &DeviceSummary{
		Components: map[string]ComponentStatus{
			"node-ext-old": {ID: "node-ext-old", Installed: true, Managed: false, DynamicRemote: true, Version: "20.10.0"},
			"node-ext-cur": {ID: "node-ext-cur", Installed: true, Managed: false, DynamicRemote: true, Version: "22.14.0"},
			"wt":           {ID: "wt", Installed: true, Managed: false, DynamicRemote: true, Version: "1.21.3231.0", BundleVersion: "2022.1213.2133.0"},
			"git":          {ID: "git", Installed: true, Managed: true, DynamicRemote: true, Version: "2.49.0.windows.1"},
			"codex-cli":    {ID: "codex-cli", Installed: true, Managed: true, DynamicRemote: true, Version: "0.118.0"},
			"pinned-tool":  {ID: "pinned-tool", Installed: true, Managed: true, DynamicRemote: false, Version: "2.49.0.1"},
		},
		Targets: []TargetStatus{
			{
				TargetID:  "codex-cli",
				Installed: true,
				Managed:   true,
				Version:   "0.118.0",
				RequiredDeps: []ComponentDepStatus{
					{ID: "node-ext-old", Installed: true, Managed: false, Version: "20.10.0", MinVersion: "20.0.0", MeetsMin: true},
				},
			},
		},
	}

	ApplyComponentUpdates(summary, map[string]ComponentUpdateInfo{
		"node-ext-old": {LatestVersion: "22.14.0", UpdateAvailable: true},
		"node-ext-cur": {LatestVersion: "22.14.0", UpdateAvailable: false},
		"wt":           {LatestVersion: "2022.1213.2133.0", UpdateAvailable: false},
		"git":          {LatestVersion: "2.49.0.1", UpdateAvailable: false},
		"codex-cli":    {LatestVersion: "0.118.0", UpdateAvailable: true}, // stale cache ghost update
		"pinned-tool":  {LatestVersion: "2.49.0.1", UpdateAvailable: false},
	})

	// 1. Unmanaged external Node: outdated => UpdateAvailable=true; >= remote => ConfirmedLatest=true.
	if c := summary.Components["node-ext-old"]; !c.UpdateAvailable || c.ConfirmedLatest {
		t.Fatalf("node-ext-old = %+v, want UpdateAvailable=true ConfirmedLatest=false", c)
	}
	if c := summary.Components["node-ext-cur"]; c.UpdateAvailable || !c.ConfirmedLatest {
		t.Fatalf("node-ext-cur = %+v, want UpdateAvailable=false ConfirmedLatest=true", c)
	}
	// 2. MS Store year-based BundleVersion matches same-scale BundleVersion without false update.
	if c := summary.Components["wt"]; c.UpdateAvailable || !c.ConfirmedLatest {
		t.Fatalf("wt = %+v, want UpdateAvailable=false ConfirmedLatest=true", c)
	}
	// 3. Git for Windows 4-part version & stale equal-version ghost-update clamping.
	if c := summary.Components["git"]; c.UpdateAvailable || !c.ConfirmedLatest {
		t.Fatalf("git = %+v, want UpdateAvailable=false ConfirmedLatest=true", c)
	}
	if c := summary.Components["codex-cli"]; c.UpdateAvailable || !c.ConfirmedLatest {
		t.Fatalf("codex-cli = %+v, want clamped UpdateAvailable=false ConfirmedLatest=true", c)
	}
	if tg := summary.Targets[0]; tg.EnvState != EnvStateLatest || !tg.ConfirmedLatest || tg.UpdateAvailable || !tg.RequiredDeps[0].UpdateAvailable {
		t.Fatalf("compatible external Node should offer an individual update only: %+v", tg)
	}
	summary.Targets[0].RequiredDeps[0].Managed = true
	if status, ready := evaluateTargetEnvState(summary.Targets[0]); status != EnvStateOutdated || !ready {
		t.Fatal("managed dependency updates must still be offered for the target")
	}
	// 4. Static pinned component (DynamicRemote=false) always has ConfirmedLatest=false.
	if c := summary.Components["pinned-tool"]; c.ConfirmedLatest {
		t.Fatalf("pinned-tool = %+v, want ConfirmedLatest=false", c)
	}
}

func TestCollectDoctorWithProbesMemoizesLookTool(t *testing.T) {
	root := t.TempDir()
	var mu sync.Mutex
	calls := map[string]int{}

	lookFn := func(_ context.Context, name string, _ []string, versionArg string) (string, string, bool) {
		key := strings.ToLower(strings.TrimSpace(name)) + "|" + strings.TrimSpace(versionArg)
		mu.Lock()
		calls[key]++
		mu.Unlock()
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "node":
			return filepath.Join(root, "node"), "v22.14.0", true
		case "codex":
			return filepath.Join(root, "codex"), "codex-cli 0.118.0", true
		case "claude":
			return filepath.Join(root, "claude"), "2.1.76 (Claude Code)", true
		case "agy":
			return filepath.Join(root, "agy"), "1.0.0", true
		default:
			return "", "", false
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	r := &Runner{
		Version:       "0.2.0-test",
		Registry:      agent.NewRegistry(codex.New(), claude.New(), antigravity.NewCLI()),
		AppHome:       filepath.Join(root, "app"),
		AgentHomeRoot: filepath.Join(root, "homes"),
		DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		},
		DetectOpts: &detect.Options{
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
			LookToolFn:     lookFn,
			FreeDiskFn:     func(string) (uint64, error) { return 50 << 30, nil },
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			EnvAuditFn:     func(string, string) detect.EnvAudit { return detect.EnvAudit{} },
		},
	}

	_, dets, probes, _, err := r.CollectDoctorWithProbes(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("CollectDoctorWithProbes error: %v", err)
	}
	for _, cli := range []string{"codex", "claude", "agy"} {
		key := cli + "|--version"
		if got := calls[key]; got != 1 {
			t.Fatalf("LookToolFn(%q) called %d times, want 1 (memoized across probeAllComponentsOnce and adapter.Detect)", key, got)
		}
	}
	if !probes[catalog.ComponentCodexCLI].Installed || dets[catalog.ComponentCodexCLI] == nil || !dets[catalog.ComponentCodexCLI].Installed {
		t.Fatalf("expected codex-cli installed in both probes and dets: probe=%+v det=%+v", probes[catalog.ComponentCodexCLI], dets[catalog.ComponentCodexCLI])
	}
	if !probes[catalog.ComponentClaudeCLI].Installed || dets[catalog.ComponentClaudeCLI] == nil || !dets[catalog.ComponentClaudeCLI].Installed {
		t.Fatalf("expected claude-cli installed in both probes and dets: probe=%+v det=%+v", probes[catalog.ComponentClaudeCLI], dets[catalog.ComponentClaudeCLI])
	}
}

func TestInstalledTargetGroupsFastDedupAndMockIsolation(t *testing.T) {
	t.Run("deduplicates codex-cli and codex-app into single Codex group via mocks", func(t *testing.T) {
		var lookCalls []string
		var appxCalls int
		r := &Runner{
			Registry: agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI(), antigravity.NewCLI()),
			AppHome:  t.TempDir(),
			DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				appxCalls++
				if opts.ExactName == catalog.AppxNameCodexApp {
					return detect.AppxPackageInfo{PackageName: "OpenAI.Codex", ArchVersion: "1.0.0.0"}, true
				}
				return detect.AppxPackageInfo{}, false
			},
			DetectOpts: &detect.Options{
				OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					lookCalls = append(lookCalls, name)
					if name == "codex" || name == "claude" {
						return `/mock/` + name, "1.0.0", true
					}
					return "", "", false
				},
			},
		}

		got := r.InstalledTargetGroupsFast(context.Background())
		want := []string{"Codex", "Claude Code"}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("InstalledTargetGroupsFast() = %v, want %v", got, want)
		}
		if appxCalls != 1 {
			t.Fatalf("expected DetectAppxFn called once, got %d", appxCalls)
		}
		if len(lookCalls) != 3 {
			t.Fatalf("expected LookToolFn called 3 times (codex/claude/agy), got %v", lookCalls)
		}
	})

	t.Run("zero-subprocess filesystem stat detects fake managed binary without executing it", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		binName := "codex"
		if runtime.GOOS == "windows" {
			binName = "codex.cmd"
		}
		// Write invalid non-executable script content: if a subprocess were spawned, it would fail;
		// stat-only HasToolFast succeeds without spawning anything.
		managedBin := filepath.Join(appHome, "agents", "codex-cli", "npm", binName)
		if err := os.MkdirAll(filepath.Dir(managedBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(managedBin, []byte("not-a-valid-program-must-not-run"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", t.TempDir())

		r := &Runner{
			Registry: agent.NewRegistry(codex.NewCLI(), claude.NewCLI()),
			AppHome:  appHome,
			DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			},
		}
		got := r.InstalledTargetGroupsFast(context.Background())
		if len(got) != 1 || got[0] != "Codex" {
			t.Fatalf("stat-only InstalledTargetGroupsFast() = %v, want [Codex]", got)
		}
	})
}

type countingAdapter struct {
	agent.Adapter
	detectCalls *atomic.Int32
	configCalls *atomic.Int32
}

func (c *countingAdapter) Detect(ctx context.Context, deps agent.RuntimeDeps, host *detect.Report) (*agent.DetectResult, error) {
	c.detectCalls.Add(1)
	return c.Adapter.Detect(ctx, deps, host)
}

func (c *countingAdapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	c.configCalls.Add(1)
	return c.Adapter.Config(deps)
}

func TestCollectInstallPreflightScopedAndSkipsConfigs(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var detectCalls, configCalls atomic.Int32
	var probedIDs []string
	var auditedTargetHome string
	okTrue := true
	okFalse := false

	reg := agent.NewRegistry(
		&countingAdapter{Adapter: codex.NewCLI(), detectCalls: &detectCalls, configCalls: &configCalls},
		&countingAdapter{Adapter: codex.NewApp(), detectCalls: &detectCalls, configCalls: &configCalls},
		&countingAdapter{Adapter: claude.NewCLI(), detectCalls: &detectCalls, configCalls: &configCalls},
		&countingAdapter{Adapter: antigravity.NewCLI(), detectCalls: &detectCalls, configCalls: &configCalls},
	)

	r := &Runner{
		Version:       "0.2.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:      reg,
		AppHome:       appHome,
		AgentHomeRoot: filepath.Join(root, "homes"),
		ConfigWriterFn: func(home string) config.Writer {
			t.Fatalf("preflight must never open config writer (home=%q)", home)
			return nil
		},
		ProbeComponentFn: func(_ context.Context, id string) (ComponentProbeResult, bool) {
			probedIDs = append(probedIDs, id)
			return ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.118.0", Location: filepath.Join(appHome, "codex.cmd")}, true
		},
		DetectOpts: &detect.Options{
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
			TargetHome:     filepath.Join(root, "should-not-audit"),
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			FreeDiskFn:     func(string) (uint64, error) { return 50 << 30, nil },
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			EnvAuditFn: func(_, targetHome string) detect.EnvAudit {
				auditedTargetHome = targetHome
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &okTrue}
			},
		},
	}

	if _, _, err := r.CollectInstallPreflight(context.Background(), ""); err == nil {
		t.Fatal("CollectInstallPreflight(\"\") should reject empty target")
	}

	for _, targetID := range []string{catalog.ComponentCodexCLI, catalog.ComponentClaudeCLI, catalog.ComponentAntigravityCLI} {
		probedIDs = nil
		detectCalls.Store(0)
		configCalls.Store(0)
		auditedTargetHome = "unset"
		rep, dets, err := r.CollectInstallPreflight(context.Background(), targetID)
		if err != nil {
			t.Fatalf("CollectInstallPreflight(%s) error = %v", targetID, err)
		}
		if len(probedIDs) != 1 || probedIDs[0] != targetID {
			t.Fatalf("%s component probes = %v, want [%s]", targetID, probedIDs, targetID)
		}
		if got := detectCalls.Load(); got != 1 {
			t.Fatalf("%s adapter.Detect calls = %d, want 1", targetID, got)
		}
		if got := configCalls.Load(); got != 0 {
			t.Fatalf("%s adapter.Config calls = %d, want 0", targetID, got)
		}
		if auditedTargetHome != "" {
			t.Fatalf("%s EnvAudit targetHome = %q, want empty", targetID, auditedTargetHome)
		}
		if len(dets) != 1 || dets[targetID] == nil || dets[targetID].ConfigSnapshot != nil {
			t.Fatalf("%s unexpected dets: %+v", targetID, dets)
		}
		if len(rep.Agents) != 1 || rep.Agents[targetID].AgentID != targetID {
			t.Fatalf("%s rep.Agents = %+v, want only %s", targetID, rep.Agents, targetID)
		}
	}
	if _, statErr := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(statErr) {
		t.Fatalf("state.json must not be created during preflight: %v", statErr)
	}

	// AppHome unwritable must still block RunInstallPreflight.
	var out bytes.Buffer
	r.UI = ui.NewPrinter(strings.NewReader(""), &out, &out)
	r.DetectOpts.EnvAuditFn = func(_, _ string) detect.EnvAudit {
		return detect.EnvAudit{System32InPath: true, AppHomeWritable: &okFalse}
	}
	if _, _, err := r.RunInstallPreflight(context.Background(), catalog.ComponentCodexCLI); ui.ErrorExitCode(err) != ui.ExitEnvBlocked {
		t.Fatalf("RunInstallPreflight with unwritable AppHome err = %v, want ExitEnvBlocked", err)
	}
}

func TestFormatTargetDepsSummaryIcons(t *testing.T) {
	deps := []ComponentDepStatus{
		{Name: "Ready", Installed: true, MeetsMin: true, UpdateAvailable: false, Version: "22.14.0"},
		{Name: "Updatable", Installed: true, MeetsMin: true, UpdateAvailable: true, Version: "18.20.4"},
		{Name: "TooOld", Installed: true, MeetsMin: false, UpdateAvailable: true, Version: "16.20.2"},
		{Name: "Missing", Installed: false, MeetsMin: false},
	}

	rich := FormatTargetDepsSummary(deps, true)
	for _, want := range []string{"✓ Ready 22.14.0", "↑ Updatable 18.20.4", "⚠ TooOld 16.20.2", "○ Missing"} {
		if !strings.Contains(rich, want) {
			t.Fatalf("rich summary = %q, missing %q", rich, want)
		}
	}
	plain := FormatTargetDepsSummary(deps, false)
	for _, want := range []string{"[就绪] Ready 22.14.0", "[可升] Updatable 18.20.4", "[过旧] TooOld 16.20.2", "[未装] Missing"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain summary = %q, missing %q", plain, want)
		}
	}
}

func TestProbeAllComponentsOnceRunsConcurrently(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	r := &Runner{
		AppHome: t.TempDir(),
		ProbeComponentFn: func(_ context.Context, id string) (ComponentProbeResult, bool) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			inFlight.Add(-1)
			return ComponentProbeResult{ID: id, Installed: true, Version: "1.0.0"}, true
		},
	}

	start := time.Now()
	got := r.probeAllComponentsOnce(context.Background(), "windows", nil, nil, nil)
	elapsed := time.Since(start)
	if len(got) < 4 {
		t.Fatalf("expected >=4 probed components, got %d", len(got))
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent component probes (maxInFlight >= 2), got %d", maxInFlight.Load())
	}
	if elapsed >= 220*time.Millisecond {
		t.Fatalf("expected concurrent probing far faster than serial sum, took %v", elapsed)
	}
}

func TestProbeMacCodexAppDarwinArm64VsAmd64(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	userHome := filepath.Join(root, "home")
	sysApps := filepath.Join(root, "sys-apps")
	t.Setenv(detect.EnvMacOSAppsDir, sysApps)

	// Install a fake Codex.app (com.openai.codex) under ~/Applications/Codex.app.
	appPath := filepath.Join(userHome, "Applications", catalog.MacAppNameCodexApp)
	if err := os.MkdirAll(filepath.Join(appPath, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appPath, "Contents", "MacOS", "ChatGPT"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appPath, "Contents", "Info.plist"), []byte(`<?xml version="1.0"?><plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.openai.codex</string>
<key>CFBundleExecutable</key><string>ChatGPT</string>
<key>CFBundleShortVersionString</key><string>26.1215.22330</string>
<key>CFBundleVersion</key><string>43690</string>
</dict></plist>`), 0o644); err != nil {
		t.Fatal(err)
	}

	arm64OS := detect.OSInfo{GOOS: "darwin", GOARCH: "arm64", HostArch: "arm64", Major: 15, Supported: true}
	rArm := &Runner{
		AppHome:        appHome,
		DetectOpts:     &detect.Options{OSOverride: &arm64OS},
		WorkspacePaths: &WorkspacePathHooks{UserHomeDirFn: func() (string, error) { return userHome, nil }},
	}
	pr := rArm.ProbeComponent(context.Background(), catalog.ComponentCodexApp)
	if !pr.Installed || pr.Managed || pr.Version != "26.1215.22330" || pr.BundleVersion != "43690" || pr.PackageFullName != catalog.MacBundleIDCodexApp {
		t.Fatalf("expected unmanaged darwin/arm64 codex-app probe, got %+v", pr)
	}

	// Mark as managed in state.json -> Managed must become true.
	st := state.New("0.2.0-test")
	tg := st.EnsureTarget(catalog.ComponentCodexApp)
	tg.InstallKind = state.InstallKindMacApp
	tg.ManagedInstall = true
	tg.InstallDir = appPath
	tg.PackageName = catalog.MacBundleIDCodexApp
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}
	pr = rArm.ProbeComponent(context.Background(), catalog.ComponentCodexApp)
	if !pr.Installed || !pr.Managed {
		t.Fatalf("expected managed darwin/arm64 codex-app probe, got %+v", pr)
	}

	// Intel Mac (darwin/amd64) must NOT report codex-app as supported/installed.
	amd64OS := detect.OSInfo{GOOS: "darwin", GOARCH: "amd64", HostArch: "amd64", Major: 15, Supported: true}
	rIntel := &Runner{
		AppHome:        appHome,
		DetectOpts:     &detect.Options{OSOverride: &amd64OS},
		WorkspacePaths: &WorkspacePathHooks{UserHomeDirFn: func() (string, error) { return userHome, nil }},
	}
	prIntel := rIntel.ProbeComponent(context.Background(), catalog.ComponentCodexApp)
	if prIntel.Installed {
		t.Fatalf("expected darwin/amd64 codex-app probe to be skipped, got %+v", prIntel)
	}
}

func TestApplyComponentUpdatesPreservesMacAppBuildOnlyUpdate(t *testing.T) {
	summary := &DeviceSummary{
		Components: map[string]ComponentStatus{
			catalog.ComponentCodexApp: {
				ID:        catalog.ComponentCodexApp,
				Driver:    string(catalog.DriverMacApp),
				Installed: true,
				Version:   "26.1215.22330",
			},
		},
	}
	ApplyComponentUpdates(summary, map[string]ComponentUpdateInfo{
		catalog.ComponentCodexApp: {
			LatestVersion:   "26.1215.22330",
			UpdateAvailable: true,
		},
	})
	if !summary.Components[catalog.ComponentCodexApp].UpdateAvailable {
		t.Fatal("expected build-only macOS app update (same short version) to remain UpdateAvailable=true")
	}
}

func TestInspectDeviceUsesLookupEnvFnForTargetEnvKeyVars(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	r := &Runner{
		AppHome:    t.TempDir(),
		AgentHomes: map[string]string{"codex": t.TempDir()},
		Registry:   agent.NewRegistry(codex.NewCLI()),
		LookupEnvFn: func(name string) string {
			if name == "OPENAI_API_KEY" {
				return "sk-from-effective-env"
			}
			return ""
		},
		ProbeComponentFn: func(_ context.Context, id string) (ComponentProbeResult, bool) {
			return ComponentProbeResult{ID: id}, true
		},
		DetectOpts: &detect.Options{
			OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Build: 22631},
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		},
	}
	summary, err := r.InspectDeviceWithOptions(context.Background(), InspectOptions{})
	if err != nil {
		t.Fatalf("InspectDeviceWithOptions: %v", err)
	}
	if len(summary.Targets) != 1 {
		t.Fatalf("expected 1 target, got %d", len(summary.Targets))
	}
	if len(summary.Targets[0].EnvKeyVars) != 1 || summary.Targets[0].EnvKeyVars[0] != "OPENAI_API_KEY" {
		t.Fatalf("expected EnvKeyVars to read via LookupEnvFn ([OPENAI_API_KEY]), got %v", summary.Targets[0].EnvKeyVars)
	}
}

func TestMemoizeLookToolDistinguishesExtraDirs(t *testing.T) {
	var calls int
	wrapped := memoizeLookTool(func(_ context.Context, name string, extraDirs []string, _ string) (string, string, bool) {
		calls++
		if len(extraDirs) > 0 {
			return filepath.Join(extraDirs[0], name), "v22.0.0", true
		}
		return "/usr/bin/" + name, "v20.0.0", true
	})

	dirA := filepath.Join(t.TempDir(), "managed")
	bin1, ver1, ok1 := wrapped(context.Background(), "node", []string{dirA}, "-v")
	bin2, ver2, ok2 := wrapped(context.Background(), "node", []string{dirA + string(filepath.Separator)}, "-v")
	bin3, ver3, ok3 := wrapped(context.Background(), "node", nil, "-v")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("unexpected miss: %v %v %v", ok1, ok2, ok3)
	}
	if bin1 != bin2 || ver1 != ver2 {
		t.Fatalf("normalized extraDirs should hit cache: (%q,%q) vs (%q,%q)", bin1, ver1, bin2, ver2)
	}
	if ver3 != "v20.0.0" || bin3 == bin1 {
		t.Fatalf("different extraDirs reused stale cache entry: got (%q,%q)", bin3, ver3)
	}
	if calls != 2 {
		t.Fatalf("underlying lookFn calls = %d, want 2", calls)
	}
}
