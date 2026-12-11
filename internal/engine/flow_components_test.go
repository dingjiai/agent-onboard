package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestRunInstallComponentsSelectCodexAppOnlyDoesNotInstallNode(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)

	var appCalled bool
	var runnerCalled bool
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.5.0-test"
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("codex", filepath.Join(root, "codex"))
		e.SetAgentHome("claude", filepath.Join(root, "claude"))
		e.Runner = func(context.Context, string, []string, []string) (string, error) {
			runnerCalled = true
			return "", nil
		}
		e.CodexAppInstallerFn = func(context.Context) (string, string, error) {
			appCalled = true
			return "microsoft-cdn", "已通过微软官方 CDN 安装 Codex App", nil
		}
	})

	res, err := eng.RunInstallComponents(context.Background(), []string{catalog.ComponentCodexApp})
	if err != nil {
		t.Fatalf("RunInstallComponents(codex-app) failed: %v", err)
	}
	if !appCalled {
		t.Fatalf("expected CodexAppInstallerFn called")
	}
	if runnerCalled {
		t.Fatalf("selecting only Codex App must NOT invoke Node/npm command runner")
	}
	if len(res.Results) != 1 || !res.Results[0].Success || res.Results[0].Channel != "microsoft-cdn" {
		t.Fatalf("unexpected results: %+v", res.Results)
	}
}

func TestRunInstallComponentsMultiSelectCLIAndApp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.5.0-test"
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("codex", filepath.Join(root, "codex"))
		e.SetAgentHome("claude", filepath.Join(root, "claude"))
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return `C:\node\node.exe`, "v" + catalog.PinnedNodeLTSBaseline, true
				}
				if name == "codex" {
					return `C:\npm\codex.cmd`, "0.174.0", true
				}
				return "", "", false
			},
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		}
		e.CodexAppInstallerFn = func(context.Context) (string, string, error) {
			return "microsoft-cdn", "已安装 Codex App", nil
		}
	})

	res, err := eng.RunInstallComponents(context.Background(), []string{"codex", catalog.ComponentCodexApp})
	if err != nil {
		t.Fatalf("multi-select install failed: %v", err)
	}
	if len(res.Results) != 2 || !res.Results[0].Success || !res.Results[1].Success {
		t.Fatalf("expected 2 successful component results, got %+v", res.Results)
	}
}

func TestRunInstallTargetUpgradesOutdatedRequiredNodeWithoutTouchingRecommendedDeps(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	zipBytes, zipHash := makeFakeNodeZip(t)
	var nodeDownloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/npm/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.200.0"}`))
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip","win-arm64-zip"]}]`))
		case "/node/v24.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v24.14.0-win-x64.zip\n" + zipHash + "  node-v24.14.0-win-arm64.zip\n"))
		case "/node/v24.14.0/node-v24.14.0-win-x64.zip", "/node/v24.14.0/node-v24.14.0-win-arm64.zip":
			nodeDownloads.Add(1)
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true

	var out, errOut bytes.Buffer
	var npmInstallHits atomic.Int32
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.6.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					managedNode := filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")
					if _, err := os.Stat(managedNode); err == nil {
						return managedNode, "v24.14.0", true
					}
					// Simulate pre-existing external Node v20.18.0 (meets min v18, but UpdateAvailable == true against v24.14.0)
					return `C:\Program Files\nodejs\node.exe`, "v20.18.0", true
				case "codex":
					managedCodex := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
					if _, err := os.Stat(managedCodex); err == nil {
						return managedCodex, "0.200.0", true
					}
					return "", "", false
				default:
					return "", "", false
				}
			},
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		}
		e.Runner = func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "@openai/codex") {
				npmInstallHits.Add(1)
				dir := filepath.Join(appHome, "agents", "codex-cli", "npm")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "codex.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "added 1 package", nil
			}
			if strings.Contains(joined, "-v") {
				return "v24.14.0\n", nil
			}
			return "0.200.0\n", nil
		}
	})

	res, err := eng.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
	if err != nil {
		t.Fatalf("RunInstallTarget(codex-cli) failed: %v\nout:\n%s", err, out.String())
	}
	if len(res.Results) != 1 || !res.Results[0].Success {
		t.Fatalf("expected successful codex-cli result, got %+v", res.Results)
	}
	if nodeDownloads.Load() != 1 {
		t.Fatalf("expected outdated RequiredDep Node (v20.18.0 < v24.14.0) to be upgraded via managed LTS, got downloads=%d", nodeDownloads.Load())
	}
	if npmInstallHits.Load() != 1 {
		t.Fatalf("expected codex-cli npm install called once, got %d", npmInstallHits.Load())
	}
	st, err := state.Load(appHome, eng.Version)
	if err != nil {
		t.Fatalf("state.Load: %v", err)
	}
	if st.Runtimes[catalog.ComponentNode] == nil {
		t.Fatalf("expected managed node recorded in state.Runtimes")
	}
	for _, rec := range []string{catalog.ComponentGit, catalog.ComponentPwsh, catalog.ComponentWT} {
		if st.Runtimes[rec] != nil {
			t.Fatalf("installing target must NOT install RecommendedDep %s", rec)
		}
	}
}
