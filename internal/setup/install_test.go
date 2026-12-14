package setup

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestExplicitSelectionDoesNotRestoreMissingNode(t *testing.T) {
	runner := &Runner{
		AppHome: t.TempDir(), TargetOS: "windows", TargetArch: "amd64",
		Registry:  agent.NewRegistry(codex.NewCLI()),
		UI:        ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		PathStore: &memSetupPathStore{}, MachinePathStore: &memSetupPathStore{},
		ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
		NpmRegistry:   "https://npm.test/", NodeMirrorBase: "https://node.test/",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "npm.test" {
				t.Errorf("unchecked dependency requested: %s", req.URL)
				return nil, context.Canceled
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"version":"0.200.0"}`)), Request: req}, nil
		})},
		ProbeComponentFn: func(context.Context, string) ComponentProbe { return ComponentProbe{} },
		PreflightFn: func(context.Context, string) (*detect.Report, map[string]*agent.DetectResult, error) {
			return &detect.Report{}, nil, nil
		},
	}
	result, err := runner.RunInstallComponents(context.Background(), []string{catalog.ComponentCodexCLI})
	if err == nil || !strings.Contains(err.Error(), "Node.js") || len(result.Results) != 1 || result.Results[0].Success {
		t.Fatalf("expected only a missing Node error for the selected CLI, got %+v, %v", result, err)
	}
}

func TestNodeUpdateDoesNotReplaceAnotherCopy(t *testing.T) {
	for _, scenario := range []string{"external", "unknown location", "nested copy", "CLI update", "changed copy"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			appHome := filepath.Join(root, "app")
			managedDir := install.RuntimeDir(appHome, catalog.ComponentNode)
			managed := install.NodeBinaryPath(managedDir, "windows")
			if err := os.MkdirAll(managedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(managed, []byte("other copy"), 0o755); err != nil {
				t.Fatal(err)
			}
			node := ComponentProbe{Installed: true, Location: filepath.Join(root, "node.exe"), Version: "v20.18.0"}
			switch scenario {
			case "unknown location":
				node.Location = ""
			case "nested copy":
				node.Location = filepath.Join(managedDir, "other", "node.exe")
				node.Managed = true
			}
			cli := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
			userPath := &memSetupPathStore{val: root}
			runner := &Runner{
				AppHome: appHome, TargetOS: "windows", TargetArch: "amd64",
				UI:        ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
				Registry:  agent.NewRegistry(codex.NewCLI()),
				PathStore: userPath, MachinePathStore: &memSetupPathStore{},
				ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
				NpmRegistry:   "https://npm.test/", NodeMirrorBase: "https://node.test/",
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Host != "npm.test" {
						t.Errorf("unexpected download request: %s", req.URL)
						return nil, context.Canceled
					}
					body := `{"version":"0.200.0","engines":{"node":">=24.0.0"}}`
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				})},
				CmdRunner: func(context.Context, string, []string, []string) (string, error) {
					t.Error("unexpected installer command")
					return "", context.Canceled
				},
				ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
					if id == catalog.ComponentNode {
						if scenario == "changed copy" {
							return ComponentProbe{Installed: true, Managed: true, Location: managed, Version: node.Version}
						}
						return node
					}
					return ComponentProbe{Installed: true, Managed: true, Location: cli, Version: "0.170.0"}
				},
				PreflightFn: func(context.Context, string) (*detect.Report, map[string]*agent.DetectResult, error) {
					report := &detect.Report{NodeFound: true, NodePath: node.Location, NodeVersion: node.Version}
					return report, map[string]*agent.DetectResult{
						catalog.ComponentCodexCLI: {Installed: true, Location: cli, Version: "0.170.0"},
					}, nil
				},
			}
			var err error
			if scenario == "CLI update" || scenario == "changed copy" {
				_, err = runner.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
			} else {
				_, err = runner.RunInstallSingleComponent(context.Background(), catalog.ComponentNode)
			}
			if err == nil || !strings.Contains(err.Error(), "Node.js") {
				t.Fatalf("expected Node.js guidance, got %v", err)
			}
			if data, err := os.ReadFile(managed); err != nil || string(data) != "other copy" || userPath.val != root {
				t.Fatalf("changed managed copy or PATH: %q, %v, %q", data, err, userPath.val)
			}
			if _, err := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(err) {
				t.Fatalf("unexpected state write: %v", err)
			}
		})
	}
}
