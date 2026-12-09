package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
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

	res, err := eng.RunInstallComponents(context.Background(), []string{ComponentIDCodexApp})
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
					return `C:\node\node.exe`, "v22.14.0", true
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

	res, err := eng.RunInstallComponents(context.Background(), []string{"codex", ComponentIDCodexApp})
	if err != nil {
		t.Fatalf("multi-select install failed: %v", err)
	}
	if len(res.Results) != 2 || !res.Results[0].Success || !res.Results[1].Success {
		t.Fatalf("expected 2 successful component results, got %+v", res.Results)
	}
}
