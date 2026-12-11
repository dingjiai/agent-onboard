package inspect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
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
	ver, avail := r.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: true, Version: "24.14.0"}, srv.Client(), nil, "windows")
	if ver != "28.2.0" || !avail {
		t.Fatalf("managed dynamic Node LTS = (%q, %v), want (28.2.0, true)", ver, avail)
	}

	// External compliant Node still returns latest remote version for display, but UpdateAvailable=false.
	extVer, extAvail := r.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: false, Version: "22.14.0"}, srv.Client(), nil, "windows")
	if extVer != "28.2.0" || extAvail {
		t.Fatalf("external dynamic Node LTS = (%q, %v), want (28.2.0, false)", extVer, extAvail)
	}

	// Offline/failed Node mirror returns empty LatestVersion and UpdateAvailable=false (no fake pinned fallback).
	rOffline := &Runner{NodeMirrorBase: srv.URL + "/missing", HTTPClient: srv.Client()}
	fbVer, fbAvail := rOffline.fetchRemoteComponentUpdate(context.Background(), nodeSpec, ComponentProbeResult{Installed: true, Managed: true, Version: "22.0.0"}, srv.Client(), nil, "windows")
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
