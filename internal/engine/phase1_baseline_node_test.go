package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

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

func buildEngineTestNodeZip(t *testing.T, ver string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range []struct {
		name string
		body string
	}{
		{"node-" + ver + "-win-x64/node.exe", "fake-node-" + ver},
		{"node-" + ver + "-win-x64/npm.cmd", "fake-npm-" + ver},
		{"node-" + ver + "-win-x64/npm", "fake-npm-" + ver},
	} {
		f, err := zw.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(entry.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

func TestRunInstallWithOptionsInitializesBaselineAndUninstallsCleanly(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	t.Run("codex install initializes windows.sandbox baseline without auth.json and uninstalls cleanly", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		codexHome := filepath.Join(root, "codex-home")
		nodeDir := filepath.Join(appHome, "runtimes", "node")
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}

		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		var out bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.2.0"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &out)
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.NpmRegistry = mirrorSrv.URL
			e.HTTPClient = mirrorSrv.Client()
			e.ProxyOverride = &direct
			e.PathStore = &updateTestPathStore{}
			e.MachinePathStore = &updateTestPathStore{}
			e.DetectOpts = &detect.Options{
				OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true, Display: "Windows 11"},
				FreeDiskFn: func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return filepath.Join(nodeDir, "node.exe"), "v22.14.0", true
					}
					return "", "", false
				},
			}
			e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				if len(args) > 0 && args[0] == "--version" {
					return "codex-cli 0.175.0", nil
				}
				return "ok", nil
			}
		})

		if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
			t.Fatalf("RunInstallWithOptions(codex) failed: %v", err)
		}

		// Iron law: install must NEVER touch ~/.codex/config.toml or auth.json.
		cfgPath := filepath.Join(codexHome, "config.toml")
		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("install must not create config.toml, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); !os.IsNotExist(err) {
			t.Fatalf("install must not create auth.json, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(codexHome, "backup-agent-onboard")); !os.IsNotExist(err) {
			t.Fatalf("install must not create backup-agent-onboard, stat err=%v", err)
		}

		if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "codex", Yes: true}); err != nil {
			t.Fatalf("RunUninstall(codex) failed: %v", err)
		}
	})

	t.Run("claude install initializes GitBash and onboarding baseline without API key and uninstalls cleanly", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		claudeHome := filepath.Join(root, "claude-home")
		nodeDir := filepath.Join(appHome, "runtimes", "node")
		gitBash := filepath.Join(appHome, "runtimes", "git", "usr", "bin", "bash.exe")
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(gitBash), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(gitBash, []byte("stub-bash"), 0o755); err != nil {
			t.Fatal(err)
		}

		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		var out bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.2.0"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &out)
			e.AppHome = appHome
			e.Registry = agent.NewRegistry(
				codex.NewCLI(),
				claude.NewCLI(),
			)
			e.SetAgentHome("claude", claudeHome)
			e.NpmRegistry = mirrorSrv.URL
			e.HTTPClient = mirrorSrv.Client()
			e.ProxyOverride = &direct
			e.PathStore = &updateTestPathStore{}
			e.MachinePathStore = &updateTestPathStore{}
			e.DetectOpts = &detect.Options{
				OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true, Display: "Windows 11"},
				FreeDiskFn: func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "node":
						return filepath.Join(nodeDir, "node.exe"), "v22.14.0", true
					case "bash":
						return gitBash, "GNU bash 5.2", true
					default:
						return "", "", false
					}
				},
			}
			e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				if len(args) > 0 && args[0] == "--version" {
					return "2.1.400 (Claude Code)", nil
				}
				return "ok", nil
			}
		})

		if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "claude"}); err != nil {
			t.Fatalf("RunInstallWithOptions(claude) failed: %v", err)
		}

		// Iron law: install must NEVER touch ~/.claude/settings.json or ~/.claude.json.
		settingsPath := filepath.Join(claudeHome, "settings.json")
		statePath := filepath.Join(claudeHome, ".claude.json")
		if _, err := os.Stat(settingsPath); !os.IsNotExist(err) {
			t.Fatalf("install must not create settings.json, stat err=%v", err)
		}
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("install must not create .claude.json, stat err=%v", err)
		}

		if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "claude", Yes: true}); err != nil {
			t.Fatalf("RunUninstall(claude) failed: %v", err)
		}
		if _, err := os.Stat(settingsPath); !os.IsNotExist(err) {
			t.Fatalf("expected settings.json removed after uninstall, stat err=%v", err)
		}
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("expected .claude.json removed after uninstall, stat err=%v", err)
		}
	})
}

func TestUpdateSingleInstalledCLIUpgradesManagedNodeWhenEngineBumped(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	zip24, hash24 := buildEngineTestNodeZip(t, "v24.2.0")

	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/@openai/codex/latest" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"0.200.0","engines":{"node":">=24.0.0"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer npmSrv.Close()

	var nodeZipHits atomic.Int32
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[
				{"version":"v24.2.0","lts":"Krypton","files":["win-x64-zip"]},
				{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}
			]`))
		case "/v24.2.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(hash24 + "  node-v24.2.0-win-x64.zip\n"))
		case "/v24.2.0/node-v24.2.0-win-x64.zip":
			nodeZipHits.Add(1)
			_, _ = w.Write(zip24)
		default:
			http.NotFound(w, r)
		}
	}))
	defer nodeSrv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("Windows automatically upgrades managed Node before updating CLI", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		nodeDir := install.RuntimeDir(appHome, "node")
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("old-npm"), 0o755); err != nil {
			t.Fatal(err)
		}
		managedCodexBin := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")

		st := state.New("0.2.0")
		rt := st.EnsureRuntime("node")
		rt.InstallDir = nodeDir
		rt.Version = "v20.18.0"
		if err := state.Save(appHome, st); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		var npmInstallCalls atomic.Int32
		eng := &Engine{
			Version:        "0.2.0",
			UI:             ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:       agent.NewRegistry(codex.New()),
			AppHome:        appHome,
			NpmRegistry:    npmSrv.URL,
			NodeMirrorBase: nodeSrv.URL,
			HTTPClient:     npmSrv.Client(),
			ProxyOverride:  &direct,
			PathStore:      &updateTestPathStore{},
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
				MirrorCheckURL: npmSrv.URL,
				HTTPClient:     npmSrv.Client(),
				ProxyOverride:  &direct,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "codex":
						return managedCodexBin, "codex-cli 0.170.0", true
					case "node":
						if nodeZipHits.Load() > 0 {
							return filepath.Join(nodeDir, "node.exe"), "v24.2.0", true
						}
						return filepath.Join(nodeDir, "node.exe"), "v20.18.0", true
					default:
						return "", "", false
					}
				},
			},
			EnvAuditFn: func(string, string) detect.EnvAudit { return detect.EnvAudit{} },
			Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				if strings.HasSuffix(name, "node.exe") && len(args) == 1 && args[0] == "-v" {
					return "v24.2.0\n", nil
				}
				if len(args) > 0 && args[0] == "--version" {
					return "codex-cli 0.200.0", nil
				}
				npmInstallCalls.Add(1)
				return "added 1 package", nil
			},
		}

		res, err := eng.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
		if err != nil {
			t.Fatalf("RunInstallTarget failed: %v", err)
		}
		if res == nil || len(res.Results) != 1 || !res.Results[0].Success || !strings.Contains(res.Results[0].Detail, "0.200.0") {
			t.Fatalf("unexpected install/update result: %+v", res)
		}
		if nodeZipHits.Load() != 1 {
			t.Fatalf("expected managed Node v24.2.0 archive to be downloaded once, got %d", nodeZipHits.Load())
		}
		if npmInstallCalls.Load() != 1 {
			t.Fatalf("expected 1 npm install call after Node upgrade, got %d", npmInstallCalls.Load())
		}
		if strings.Contains(out.String(), "不重下 Node/Git") {
			t.Fatalf("expected accurate upgrade message instead of '不重下 Node/Git', got:\n%s", out.String())
		}
		saved, err := state.Load(appHome, "0.2.0")
		if err != nil {
			t.Fatal(err)
		}
		if saved.Runtimes["node"] == nil || saved.Runtimes["node"].Version != "v24.2.0" {
			t.Fatalf("expected saved runtime node version v24.2.0, got %+v", saved.Runtimes["node"])
		}
	})

	t.Run("non-Windows returns actionable UserError when Node does not satisfy engines.node", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		managedCodexBin := filepath.Join(appHome, "agents", "codex-cli", "npm", "bin", "codex")

		var out bytes.Buffer
		eng := &Engine{
			Version:       "0.2.0",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.New()),
			AppHome:       appHome,
			NpmRegistry:   npmSrv.URL,
			HTTPClient:    npmSrv.Client(),
			ProxyOverride: &direct,
			PathStore:     &updateTestPathStore{},
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				OSOverride:     &detect.OSInfo{GOOS: "freebsd", GOARCH: "amd64", Supported: true},
				MirrorCheckURL: npmSrv.URL,
				HTTPClient:     npmSrv.Client(),
				ProxyOverride:  &direct,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "codex":
						return managedCodexBin, "codex-cli 0.170.0", true
					case "node":
						return "/usr/bin/node", "v20.18.0", true
					default:
						return "", "", false
					}
				},
			},
			EnvAuditFn: func(string, string) detect.EnvAudit { return detect.EnvAudit{} },
		}

		_, err := eng.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
		if err == nil {
			t.Fatalf("expected error on non-Windows with incompatible Node")
		}
		if !strings.Contains(err.Error(), ">=24.0.0") {
			t.Fatalf("expected required engine >=24.0.0 in error message, got: %v", err)
		}
	})
}
