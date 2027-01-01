package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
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
		PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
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
				PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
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

func TestExternalNpmRejectionDoesNotTouchNodeOrPath(t *testing.T) {
	for _, scenario := range []string{"missing node", "managed node behind in PATH"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			appHome := filepath.Join(root, "app")
			extDir := filepath.Join(root, "ext-codex")
			extCLI := filepath.Join(extDir, "codex.cmd")
			managedNodeDir := install.RuntimeDir(appHome, catalog.ComponentNode)
			managedNodeBin := install.NodeBinaryPath(managedNodeDir, "windows")

			initPath := extDir + `;C:\Users\novice\AppData\Local\Microsoft\WindowsApps`
			rep := &detect.Report{}
			if scenario == "managed node behind in PATH" {
				initPath = initPath + ";" + managedNodeDir
				rep.NodeFound = true
				rep.NodePath = managedNodeBin
				rep.NodeVersion = "v22.14.0"
			}
			userPath := &memSetupPathStore{val: initPath}
			var outBuf bytes.Buffer

			runner := &Runner{
				AppHome: appHome, TargetOS: "windows", TargetArch: "amd64",
				UI:        ui.NewPrinter(strings.NewReader(""), &outBuf, &outBuf),
				Registry:  agent.NewRegistry(codex.NewCLI()),
				PathStore: userPath, MachinePathStore: &memSetupPathStore{},
				ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
				NpmRegistry:   "https://npm.test/", NodeMirrorBase: "https://node.test/",
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Host != "npm.test" {
						t.Errorf("unexpected non-npm request before external rejection: %s", req.URL)
						return nil, context.Canceled
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"version":"0.200.0"}`)), Request: req}, nil
				})},
				CmdRunner: func(context.Context, string, []string, []string) (string, error) {
					t.Error("unexpected command execution when external npm takeover is rejected")
					return "", context.Canceled
				},
				ProbeComponentFn: func(context.Context, string) ComponentProbe { return ComponentProbe{} },
				PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
					return rep, map[string]*agent.DetectResult{
						catalog.ComponentCodexCLI: {Installed: true, Location: extCLI, Version: "0.1.0"},
					}, nil
				},
			}

			_, err := runner.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
			if err == nil {
				t.Fatalf("expected external takeover rejection error")
			}
			if userPath.val != initPath {
				t.Fatalf("user PATH mutated on rejection: got %q, want %q", userPath.val, initPath)
			}
			if _, statErr := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(statErr) {
				t.Fatalf("state.json must not be created on rejection: %v", statErr)
			}
			if strings.Contains(outBuf.String(), "另装托管版") || strings.Contains(outBuf.String(), "installing a separate managed version") {
				t.Fatalf("misleading takeover message emitted on rejection: %s", outBuf.String())
			}
		})
	}
}

func TestExternalNonNpmUpdateDoesNotInstallSecondCopy(t *testing.T) {
	cases := []struct {
		id       string
		location string
		version  string
	}{
		{id: catalog.ComponentGit, location: `C:\Program Files\Git\cmd\git.exe`, version: "2.30.0"},
		{id: catalog.ComponentPwsh, location: `C:\Program Files\PowerShell\7\pwsh.exe`, version: "7.0.0"},
		{id: catalog.ComponentAntigravityCLI, location: `C:\Tools\agy\agy.exe`, version: "0.1.0"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			appHome := t.TempDir()
			userPath := &memSetupPathStore{val: `C:\Tools`}
			runner := &Runner{
				AppHome: appHome, TargetOS: "windows", TargetArch: "amd64",
				UI:        ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
				PathStore: userPath, MachinePathStore: &memSetupPathStore{},
				ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					t.Errorf("unexpected network request for external %s: %s", tc.id, req.URL)
					return nil, context.Canceled
				})},
				CmdRunner: func(context.Context, string, []string, []string) (string, error) {
					t.Errorf("unexpected command execution for external %s", tc.id)
					return "", context.Canceled
				},
				ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
					if id == tc.id {
						return ComponentProbe{Installed: true, Managed: false, Location: tc.location, Version: tc.version}
					}
					return ComponentProbe{}
				},
			}
			if _, err := runner.RunInstallSingleComponent(context.Background(), tc.id); err == nil {
				t.Fatalf("RunInstallSingleComponent(%s) should reject external installation", tc.id)
			}
			if _, err := runner.RunInstallExternalTakeover(context.Background(), tc.id, tc.location, tc.version); err == nil {
				t.Fatalf("RunInstallExternalTakeover(%s) should reject non-npm component", tc.id)
			}
			if userPath.val != `C:\Tools` {
				t.Fatalf("user PATH mutated for external %s: %q", tc.id, userPath.val)
			}
			if _, err := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(err) {
				t.Fatalf("state.json must not be created for rejected external %s: %v", tc.id, err)
			}
		})
	}
}

func TestRunInstallComponentsPassesExplicitTargetToPreflight(t *testing.T) {
	var seenTargets []string
	runner := &Runner{
		AppHome:    t.TempDir(),
		TargetOS:   "windows",
		TargetArch: "amd64",
		UI:         ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:   agent.NewRegistry(codex.NewCLI(), claude.NewCLI()),
		PreflightFn: func(_ context.Context, targetID string, _ bool) (*detect.Report, map[string]*agent.DetectResult, error) {
			seenTargets = append(seenTargets, targetID)
			return &detect.Report{
				OS:    detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
				Items: []detect.CheckItem{{Name: "disk", Status: detect.StatusFail, Blocking: true, Detail: "low disk"}},
			}, map[string]*agent.DetectResult{}, nil
		},
	}

	if _, err := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI); err == nil {
		t.Fatal("expected blocking preflight error")
	}
	if len(seenTargets) != 1 || seenTargets[0] != catalog.ComponentCodexCLI {
		t.Fatalf("single-component preflight targets = %v, want [%s]", seenTargets, catalog.ComponentCodexCLI)
	}

	seenTargets = nil
	if _, err := runner.RunInstallComponents(context.Background(), []string{catalog.ComponentCodexCLI, catalog.ComponentClaudeCLI}); err == nil {
		t.Fatal("expected blocking preflight error for multi-target batch")
	}
	want := []string{catalog.ComponentCodexCLI, catalog.ComponentClaudeCLI}
	if len(seenTargets) != len(want) || seenTargets[0] != want[0] || seenTargets[1] != want[1] {
		t.Fatalf("batch preflight targets = %v, want %v", seenTargets, want)
	}
}

func TestRunInstallStandaloneManagedNodeSkipsWhenAlreadyLatest(t *testing.T) {
	cases := []struct {
		name           string
		version        string
		wantSkip       bool
		wantArchiveReq bool
	}{
		{name: "latest_skips", version: "24.14.0", wantSkip: true, wantArchiveReq: false},
		{name: "empty_version_repairs", version: "", wantSkip: false, wantArchiveReq: true},
		{name: "outdated_updates", version: "22.14.0", wantSkip: false, wantArchiveReq: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appHome := t.TempDir()
			nodeExe := install.NodeBinaryPath(install.RuntimeDir(appHome, catalog.ComponentNode), "windows")
			var archiveReqs int
			runner := &Runner{
				AppHome:        appHome,
				TargetOS:       "windows",
				TargetArch:     "amd64",
				UI:             ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
				PathStore:      &memSetupPathStore{},
				ProxyOverride:  &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
				NodeMirrorBase: "https://node.test/",
				HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/index.json" {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip"]}]`)),
							Request:    req,
						}, nil
					}
					archiveReqs++
					return nil, context.Canceled
				})},
				ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
					if id == catalog.ComponentNode {
						return ComponentProbe{Installed: true, Managed: true, Version: tc.version, Location: nodeExe}
					}
					return ComponentProbe{}
				},
			}

			res, err := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentNode)
			if tc.wantSkip {
				if err != nil || len(res.Results) != 1 || !res.Results[0].Success || !res.Results[0].Skipped {
					t.Fatalf("expected managed latest node to skip cleanly, err=%v res=%+v", err, res.Results)
				}
				if archiveReqs != 0 {
					t.Fatalf("expected 0 archive requests, got %d", archiveReqs)
				}
				return
			}
			if err == nil || archiveReqs == 0 {
				t.Fatalf("expected %s to proceed to download/repair, err=%v archiveReqs=%d", tc.name, err, archiveReqs)
			}
		})
	}
}

func TestTakeoverCopyVerificationNormalizesVersionAndWindowsPath(t *testing.T) {
	appHome := t.TempDir()
	runner := &Runner{
		AppHome:       appHome,
		TargetOS:      "windows",
		TargetArch:    "amd64",
		UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:      agent.NewRegistry(codex.NewCLI()),
		PathStore:     &memSetupPathStore{},
		ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
		NpmRegistry:   "https://npm.test/",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"version":"0.1.0"}`)), Request: req}, nil
		})},
		PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
			rep := &detect.Report{
				OS:          detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
				NodeFound:   true,
				NodeVersion: "v22.14.0",
				NodePath:    `C:\Node\node.exe`,
			}
			dets := map[string]*agent.DetectResult{
				catalog.ComponentCodexCLI: {
					Installed: true,
					Managed:   false,
					Version:   "0.1.0",
					Location:  `C:\ExtTools\codex.cmd`,
				},
			}
			return rep, dets, nil
		},
	}

	res, err := runner.RunInstallExternalTakeover(context.Background(), catalog.ComponentCodexCLI, `c:\exttools\codex.cmd`, "v0.1.0")
	if err != nil || len(res.Results) != 1 || !res.Results[0].Success || !res.Results[0].Skipped {
		t.Fatalf("expected normalized copy match to succeed cleanly, err=%v res=%+v", err, res.Results)
	}
	if _, err := runner.RunInstallExternalTakeover(context.Background(), catalog.ComponentCodexCLI, `C:\OtherTools\codex.cmd`, "0.1.0"); err == nil || !strings.Contains(err.Error(), "组件状态已变化") {
		t.Fatalf("expected mismatched path to be rejected, got %v", err)
	}
}

func TestRunInstallPreflightSingleCallbackAndSaveFailureHonesty(t *testing.T) {
	t.Run("CLI and component paths share single scoped PreflightFn with verbose flag", func(t *testing.T) {
		type call struct {
			id      string
			verbose bool
		}
		var calls []call
		runner := &Runner{
			AppHome:    t.TempDir(),
			TargetOS:   "windows",
			TargetArch: "amd64",
			UI:         ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:   agent.NewRegistry(codex.NewCLI()),
			PreflightFn: func(_ context.Context, targetID string, verbose bool) (*detect.Report, map[string]*agent.DetectResult, error) {
				calls = append(calls, call{id: targetID, verbose: verbose})
				return &detect.Report{
					OS:    detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
					Items: []detect.CheckItem{{Name: "disk", Status: detect.StatusFail, Blocking: true, Detail: "low disk"}},
				}, map[string]*agent.DetectResult{}, errors.New("blocked")
			},
		}
		if _, err := runner.RunInstallWithOptions(context.Background(), codex.NewCLI()); err == nil {
			t.Fatal("expected RunInstallWithOptions preflight error")
		}
		if _, err := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI); err == nil {
			t.Fatal("expected RunInstallSingleComponent preflight error")
		}
		want := []call{{id: catalog.ComponentCodexCLI, verbose: true}, {id: catalog.ComponentCodexCLI, verbose: false}}
		if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] {
			t.Fatalf("PreflightFn calls = %+v, want %+v", calls, want)
		}
	})

	t.Run("real npm adapter reports partial success when state.Save fails, then retry skips reinstall", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		fakeBinDir := filepath.Join(root, "fake-npm")
		if err := os.MkdirAll(fakeBinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		npmName := "npm"
		shimName := "codex"
		managedDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
		managedBinDir := filepath.Join(managedDir, "bin")
		if runtime.GOOS == "windows" {
			npmName = "npm.cmd"
			shimName = "codex.cmd"
			managedBinDir = managedDir
		}
		if err := os.WriteFile(filepath.Join(fakeBinDir, npmName), []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		stateBlocker := filepath.Join(appHome, "state.json")
		managedBin := filepath.Join(managedBinDir, shimName)
		var npmInstallCalls int
		var installedOnDisk bool
		runner := &Runner{
			AppHome:       appHome,
			TargetOS:      runtime.GOOS,
			TargetArch:    runtime.GOARCH,
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:      agent.NewRegistry(codex.NewCLI()),
			PathStore:     &memSetupPathStore{},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			NpmRegistry:   "https://npm.test/",
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"version":"0.200.0"}`)), Request: req}, nil
			})},
			CmdRunner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				if slices.Contains(args, "install") {
					npmInstallCalls++
					if err := os.MkdirAll(managedBinDir, 0o755); err != nil {
						return "", err
					}
					if err := os.WriteFile(managedBin, []byte("@echo off\r\necho codex-cli 0.200.0\r\n"), 0o755); err != nil {
						return "", err
					}
					installedOnDisk = true
					return "added 1 package", nil
				}
				if slices.Contains(args, "--version") {
					// Block state.json right after binary verification succeeds.
					if err := os.MkdirAll(stateBlocker, 0o755); err != nil {
						return "", err
					}
					return "codex-cli 0.200.0", nil
				}
				return "", nil
			},
			ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
				if id == catalog.ComponentCodexCLI && installedOnDisk {
					return ComponentProbe{Installed: true, Managed: true, Version: "0.200.0", Location: managedBin}
				}
				return ComponentProbe{}
			},
			PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
				det := &agent.DetectResult{TargetID: catalog.ComponentCodexCLI, NeedsInstall: true}
				if installedOnDisk {
					det = &agent.DetectResult{TargetID: catalog.ComponentCodexCLI, Installed: true, Managed: true, Version: "0.200.0", Location: managedBin}
				}
				return &detect.Report{
					OS:          detect.OSInfo{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Supported: true},
					NodeFound:   true,
					NodeVersion: "v22.14.0",
					NodePath:    filepath.Join(fakeBinDir, "node"),
				}, map[string]*agent.DetectResult{catalog.ComponentCodexCLI: det}, nil
			},
		}

		res, err := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI)
		if err == nil || len(res.Results) != 1 || res.Results[0].Success {
			t.Fatalf("expected partial-success error when state.Save fails on real npm install, res=%+v err=%v", res, err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) || (!strings.Contains(ue.Title, "已安装完成") && !strings.Contains(ue.Title, "was installed")) {
			t.Fatalf("expected UserError distinguishing installed binary from state save error, got %T: %v", err, err)
		}
		if npmInstallCalls != 1 {
			t.Fatalf("expected 1 npm install call, got %d", npmInstallCalls)
		}

		// Unblock state.json and retry: must detect already-installed latest copy, skip reinstall, and persist state.json.
		if err := os.RemoveAll(stateBlocker); err != nil {
			t.Fatal(err)
		}
		retryRes, retryErr := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI)
		if retryErr != nil || len(retryRes.Results) != 1 || !retryRes.Results[0].Success || !retryRes.Results[0].Skipped {
			t.Fatalf("expected retry to skip already-latest managed npm CLI, res=%+v err=%v", retryRes, retryErr)
		}
		if npmInstallCalls != 1 {
			t.Fatalf("retry must not re-run npm install, got %d total calls", npmInstallCalls)
		}
		saved, sErr := state.Load(appHome, "")
		if sErr != nil || !saved.HasManagedTarget(catalog.ComponentCodexCLI) {
			t.Fatalf("expected retry to reconcile and persist managed codex-cli in state.json, err=%v targets=%+v", sErr, saved.Targets)
		}
	})
}

func TestInstallRefusalIncludesLocationMinVersionAndFix(t *testing.T) {
	t.Run("external_old_node_reports_claude_min_22_and_location", func(t *testing.T) {
		nodePath := filepath.Join(t.TempDir(), "node.exe")
		runner := &Runner{
			AppHome: t.TempDir(), TargetOS: "windows", TargetArch: "amd64",
			Registry:         agent.NewRegistry(claude.NewCLI()),
			UI:               ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			PathStore:        &memSetupPathStore{},
			MachinePathStore: &memSetupPathStore{},
			ProxyOverride:    &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			NpmRegistry:      "https://npm.test/", NodeMirrorBase: "https://node.test/",
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"version":"2.1.0","engines":{"node":">=18.0.0"}}`)),
				}, nil
			})},
			ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
				if id == catalog.ComponentNode {
					return ComponentProbe{Installed: true, Managed: false, Version: "20.11.0", Location: nodePath}
				}
				return ComponentProbe{}
			},
			PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
				return &detect.Report{
					OS:          detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
					NodeFound:   true,
					NodeVersion: "v20.11.0",
					NodePath:    nodePath,
				}, map[string]*agent.DetectResult{catalog.ComponentClaudeCLI: {TargetID: catalog.ComponentClaudeCLI, NeedsInstall: true}}, nil
			},
		}

		_, err := runner.RunInstallWithOptions(context.Background(), claude.NewCLI())
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
		}
		if !strings.Contains(ue.Cause, "22.0.0") {
			t.Fatalf("expected Cause to require >=22.0.0 for Claude, got %q", ue.Cause)
		}
		if !strings.Contains(ue.Cause, nodePath) {
			t.Fatalf("expected Cause to include external node path %q, got %q", nodePath, ue.Cause)
		}
		if len(ue.Fix) == 0 {
			t.Fatalf("expected actionable Fix steps for external old Node, got none")
		}
	})

	t.Run("external_cli_refusal_includes_location_and_fix", func(t *testing.T) {
		extBin := filepath.Join(t.TempDir(), "codex.cmd")
		runner := &Runner{
			AppHome: t.TempDir(), TargetOS: "windows", TargetArch: "amd64",
			Registry:         agent.NewRegistry(codex.NewCLI()),
			UI:               ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			PathStore:        &memSetupPathStore{},
			MachinePathStore: &memSetupPathStore{},
			ProxyOverride:    &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			NpmRegistry:      "https://npm.test/",
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"version":"0.200.0"}`)),
				}, nil
			})},
			PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
				rep := &detect.Report{
					OS:          detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
					NodeFound:   true,
					NodeVersion: "v22.14.0",
				}
				agents := map[string]*agent.DetectResult{
					catalog.ComponentCodexCLI: {
						TargetID:  catalog.ComponentCodexCLI,
						Installed: true,
						Managed:   false,
						Version:   "0.118.0",
						Location:  extBin,
					},
				}
				return rep, agents, nil
			},
		}

		_, err := runner.RunInstallWithOptions(context.Background(), codex.NewCLI())
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
		}
		if !strings.Contains(ue.Cause, extBin) {
			t.Fatalf("expected Cause to include external CLI location %q, got %q", extBin, ue.Cause)
		}
		if len(ue.Fix) == 0 {
			t.Fatalf("expected actionable Fix steps for external CLI refusal, got none")
		}
	})
}

func TestProgressLoggerHeartbeatSpeedSlowHintAndSelfUpdateWiring(t *testing.T) {
	origNow := progressNow
	t.Cleanup(func() { progressNow = origNow })
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	progressNow = func() time.Time { return now }

	var out bytes.Buffer
	r := &Runner{
		Version: "0.2.22",
		UI:      ui.NewPrinter(strings.NewReader(""), &out, &out),
	}

	// 1. Slow download emits heartbeat every 5s with KB/s speed and fires slow hint once after 15s (<50 KB/s).
	const total = int64(50 * 1024 * 1024)
	cb := r.progressLoggerWithSlowHint("Antigravity CLI", "slow google hint")
	cb(100*1024, total) // 0% initial milestone
	now = now.Add(6 * time.Second)
	cb(200*1024, total) // heartbeat at 6s (~33 KB/s), below 15s -> no slow hint yet
	if strings.Contains(out.String(), "slow google hint") {
		t.Fatalf("slow hint must not fire before 15s:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "KB/s") {
		t.Fatalf("expected KB/s speed on heartbeat output:\n%s", out.String())
	}
	now = now.Add(10 * time.Second) // 16s total
	cb(320*1024, total)             // 20 KB/s -> fires slow hint once
	now = now.Add(6 * time.Second)  // 22s total
	cb(440*1024, total)             // must not repeat slow hint
	if strings.Count(out.String(), "slow google hint") != 1 {
		t.Fatalf("expected slow hint exactly once, got:\n%s", out.String())
	}

	// 2. Self-update config wires non-nil Progress callback.
	out.Reset()
	cfg := r.buildSelfUpdateConfig(UpdateOptions{}, nil)
	if cfg.Progress == nil {
		t.Fatal("expected buildSelfUpdateConfig to wire Progress callback")
	}
	cfg.Progress(2*1024*1024, 10*1024*1024)
	now = now.Add(2 * time.Second)
	cfg.Progress(10*1024*1024, 10*1024*1024)
	if !strings.Contains(out.String(), "100%") || !strings.Contains(out.String(), "MB/s") {
		t.Fatalf("expected self-update progress output with 100%% and MB/s, got:\n%s", out.String())
	}
}

func TestRetryAlreadyLatestReconcilesPathShimsAndState(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := install.RuntimeDir(appHome, catalog.ComponentNode)
	gitCmdDir, pwshDir := install.GitCmdDir(appHome), install.RuntimeDir(appHome, catalog.ComponentPwsh)
	agySpec, _ := catalog.GetComponent(catalog.ComponentAntigravityCLI)
	agyDir := install.ManagedInstallDir(appHome, agySpec.ManagedSubdir)

	cmdShim := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
	if err := os.MkdirAll(filepath.Dir(cmdShim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdShim, []byte("@ECHO off\r\nSET \"_prog=node\"\r\n\"%_prog%\"  \"%~dp0\\node_modules\\@openai\\codex\\bin\\codex.js\" %*\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	userPath := &memSetupPathStore{setErr: errors.New("registry locked")}
	runner := &Runner{
		AppHome: appHome, TargetOS: "windows", TargetArch: "amd64",
		UI: ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard), PathStore: userPath,
		ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}, NodeMirrorBase: "https://node.test/",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.URL.Path == "/index.json":
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip"]}]`)), Request: req}, nil
			case strings.HasSuffix(req.URL.Path, "/windows_amd64.json"):
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"version":"1.2.3","url":"https://storage.googleapis.com/agy/agy.exe","sha512":"` + strings.Repeat("a", 128) + `"}`)), Request: req}, nil
			default:
				t.Errorf("unexpected payload download during skip-reconcile: %s", req.URL)
				return nil, context.Canceled
			}
		})},
		ProbeComponentFn: func(_ context.Context, id string) ComponentProbe {
			switch id {
			case catalog.ComponentNode:
				return ComponentProbe{Installed: true, Managed: true, Version: "24.14.0", Location: install.NodeBinaryPath(nodeDir, "windows")}
			case catalog.ComponentGit:
				return ComponentProbe{Installed: true, Managed: true, Version: catalog.PinnedGitVersion, Location: filepath.Join(gitCmdDir, "git.exe")}
			case catalog.ComponentPwsh:
				return ComponentProbe{Installed: true, Managed: true, Version: install.PinnedPwshVersion, Location: filepath.Join(pwshDir, "pwsh.exe")}
			case catalog.ComponentAntigravityCLI:
				return ComponentProbe{Installed: true, Managed: true, Version: "1.2.3", Location: filepath.Join(agyDir, "agy.exe")}
			default:
				return ComponentProbe{}
			}
		},
	}

	if res, err := runner.RunInstallSingleComponent(context.Background(), catalog.ComponentNode); err == nil || (len(res.Results) > 0 && res.Results[0].Success) {
		t.Fatalf("expected blocked PATH on retry to report error, got res=%+v err=%v", res, err)
	}
	userPath.setErr = nil
	for _, id := range []string{catalog.ComponentNode, catalog.ComponentGit, catalog.ComponentPwsh, catalog.ComponentAntigravityCLI} {
		if res, err := runner.RunInstallSingleComponent(context.Background(), id); err != nil || len(res.Results) != 1 || !res.Results[0].Success || !res.Results[0].Skipped {
			t.Fatalf("RunInstallSingleComponent(%s) = %+v, err=%v; want Success+Skipped", id, res, err)
		}
	}
	if shimBytes, err := os.ReadFile(cmdShim); err != nil || !strings.Contains(string(shimBytes), "agent-onboard:managed-node") {
		t.Fatalf("expected codex.cmd shim rebound to managed Node, got:\n%s", shimBytes)
	}
	for _, wantDir := range []string{nodeDir, gitCmdDir, pwshDir, agyDir} {
		if !strings.Contains(strings.ToLower(userPath.val), strings.ToLower(wantDir)) {
			t.Fatalf("expected user PATH %q to contain %q", userPath.val, wantDir)
		}
	}
	saved, err := state.Load(appHome, "")
	if err != nil || saved.Runtimes[catalog.ComponentNode] == nil || saved.Runtimes[catalog.ComponentNode].Version != "v24.14.0" ||
		saved.Runtimes[catalog.ComponentGit] == nil || saved.Runtimes[catalog.ComponentPwsh] == nil || !saved.HasManagedTarget(catalog.ComponentAntigravityCLI) {
		t.Fatalf("expected node/git/pwsh/agy recorded in state.json, err=%v runtimes=%+v targets=%+v", err, saved.Runtimes, saved.Targets)
	}
}

func TestRunInstallComponentVersionDowngradeAndTakeover(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := install.RuntimeDir(appHome, catalog.ComponentNode)
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	managedCodexBin := filepath.Join(install.ManagedInstallDir(appHome, catalog.CodexCLIManagedSubdir), "codex.cmd")
	extCodexBin := filepath.Join(t.TempDir(), "global", "codex.cmd")

	var curDet *agent.DetectResult
	var installedSpec string

	newRunner := func() *Runner {
		return &Runner{
			AppHome:       appHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:      agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI()),
			PathStore:     &memSetupPathStore{},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			NpmRegistry:   "https://npm.test",
			CmdRunner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				if len(args) > 0 && args[0] == "--version" {
					return "codex-cli 0.172.0", nil
				}
				installedSpec = strings.Join(args, " ")
				return "added 1 package", nil
			},
			PreflightFn: func(context.Context, string, bool) (*detect.Report, map[string]*agent.DetectResult, error) {
				cp := *curDet
				rep := &detect.Report{
					OS:          detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
					NodeFound:   true,
					NodeVersion: "v22.14.0",
				}
				return rep, map[string]*agent.DetectResult{catalog.ComponentCodexCLI: &cp}, nil
			},
		}
	}

	if _, err := newRunner().RunInstallComponentVersion(context.Background(), catalog.ComponentCodexApp, "0.172.0", nil); err == nil {
		t.Fatal("expected codex-app to reject historical version install")
	}
	if _, err := newRunner().RunInstallComponentVersion(context.Background(), catalog.ComponentCodexCLI, "not-a-ver", nil); err == nil {
		t.Fatal("expected invalid version to be rejected")
	}

	// Managed downgrade 0.180.0 -> 0.172.0 flows through adapter.Install -> InstallVersion.
	curDet = &agent.DetectResult{TargetID: catalog.ComponentCodexCLI, Installed: true, Managed: true, Version: "0.180.0", Location: managedCodexBin}
	res, err := newRunner().RunInstallComponentVersion(context.Background(), catalog.ComponentCodexCLI, "0.172.0", nil)
	if err != nil || len(res.Results) != 1 || !res.Results[0].Success || res.Results[0].Skipped || !strings.Contains(installedSpec, "@openai/codex@0.172.0") {
		t.Fatalf("downgrade failed: res=%+v err=%v spec=%q", res, err, installedSpec)
	}

	// Same managed version short-circuits as Skipped while still reconciling managed PATH.
	installedSpec = ""
	curDet.Version = "0.172.0"
	rSame := newRunner()
	res, err = rSame.RunInstallComponentVersion(context.Background(), catalog.ComponentCodexCLI, "0.172.0", nil)
	if err != nil || len(res.Results) != 1 || !res.Results[0].Skipped || installedSpec != "" {
		t.Fatalf("expected same-version skip, got res=%+v err=%v spec=%q", res, err, installedSpec)
	}
	if ps := rSame.PathStore.(*memSetupPathStore); !strings.Contains(ps.val, filepath.Dir(managedCodexBin)) {
		t.Fatalf("expected same-version skip to reconcile managed PATH with %q, got %q", filepath.Dir(managedCodexBin), ps.val)
	}

	// External copy refuses without takeover and succeeds with explicit takeover.
	curDet = &agent.DetectResult{TargetID: catalog.ComponentCodexCLI, Installed: true, Managed: false, Version: "0.180.0", Location: extCodexBin}
	if _, err := newRunner().RunInstallComponentVersion(context.Background(), catalog.ComponentCodexCLI, "0.172.0", nil); err == nil {
		t.Fatal("expected external copy without takeover to be refused")
	}
	res, err = newRunner().RunInstallComponentVersion(context.Background(), catalog.ComponentCodexCLI, "0.172.0", &ComponentProbe{Location: extCodexBin, Version: "0.180.0"})
	if err != nil || len(res.Results) != 1 || !res.Results[0].Success {
		t.Fatalf("expected external takeover version install to succeed, got res=%+v err=%v", res, err)
	}
}

func TestUpdateManagedNpmCLIForwardsInstallerLogsToUI(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := install.RuntimeDir(appHome, catalog.ComponentNode)
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/@openai/codex/latest" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"version":"0.180.0"}`)),
				Request:    req,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})}

	r := &Runner{
		AppHome:       appHome,
		TargetOS:      "windows",
		TargetArch:    "amd64",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
		PathStore:     &memSetupPathStore{},
		NpmRegistry:   "https://npm.test",
		ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
		ProbeComponentFn: func(context.Context, string) ComponentProbe {
			return ComponentProbe{Installed: true, Managed: true, Version: "0.177.1"}
		},
		CmdRunner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if len(args) > 0 && args[0] == "--version" {
				return "codex-cli 0.180.0", nil
			}
			return "added 1 package", nil
		},
	}

	st := state.New("0.2.40")
	res := r.updateManagedNpmCLI(context.Background(), codex.NewCLI(), client, netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}, st, nil, false)
	if res.Error != nil || !res.Updated {
		t.Fatalf("updateManagedNpmCLI = %+v, want Updated=true without error", res)
	}
	if !strings.Contains(out.String(), "https://npm.test") {
		t.Fatalf("expected npm installer registry/progress log forwarded to UI, got:\n%s", out.String())
	}
}
