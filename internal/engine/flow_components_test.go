package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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
		e.StoreAppInstallerFn = func(_ context.Context, id string) (string, string, error) {
			if id != catalog.ComponentCodexApp {
				t.Errorf("unexpected componentID %q", id)
			}
			appCalled = true
			return "microsoft-cdn", "已通过微软官方 CDN 安装 Codex App", nil
		}
	})

	res, err := eng.RunInstallComponents(context.Background(), []string{catalog.ComponentCodexApp})
	if err != nil {
		t.Fatalf("RunInstallComponents(codex-app) failed: %v", err)
	}
	if !appCalled {
		t.Fatalf("expected StoreAppInstallerFn called")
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
		e.StoreAppInstallerFn = func(_ context.Context, id string) (string, string, error) {
			if id != catalog.ComponentCodexApp {
				t.Errorf("unexpected componentID %q", id)
			}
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

func TestInstallReusesCompatibleNodeUnlessUpdateRequested(t *testing.T) {
	bin := t.TempDir()
	npm := "npm"
	if runtime.GOOS == "windows" {
		npm = "npm.cmd"
	}
	if err := os.WriteFile(filepath.Join(bin, npm), []byte("test-only"), 0o755); err != nil {
		t.Fatal(err)
	}

	zipBytes, zipHash := makeFakeNodeZip(t)
	var nodeDownloads, nodeIndexHits atomic.Int32
	var nodeIndexOffline atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/npm/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.200.0","engines":{"node":">=20.0.0"}}`))
		case "/node/index.json":
			nodeIndexHits.Add(1)
			if nodeIndexOffline.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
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

	type outcome struct{ downloads, npmInstalls int32 }
	reuse := outcome{npmInstalls: 1}
	upgrade := outcome{downloads: 1, npmInstalls: 1}
	blocked := outcome{}
	runCase := func(name string, managedInitial bool, initialVer string, oneClick bool, want outcome, selected ...string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", bin)
			nodeDownloads.Store(0)
			nodeIndexHits.Store(0)
			root := t.TempDir()
			appHome := filepath.Join(root, "app")
			externalNode := filepath.Join(root, "node.exe")
			if err := os.WriteFile(externalNode, []byte("external-node"), 0o755); err != nil {
				t.Fatal(err)
			}
			win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
			direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
			ok := true

			managedNode := filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")
			if managedInitial {
				if err := os.MkdirAll(filepath.Dir(managedNode), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(managedNode, []byte("old-managed-node"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			var out, errOut bytes.Buffer
			var npmInstallHits atomic.Int32
			userPath := &memPathStore{}
			eng := testEngineBuilder(t, func(e *Engine) {
				e.PathStore = userPath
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
					LookToolFn: func(_ context.Context, tool string, _ []string, _ string) (string, string, bool) {
						switch tool {
						case "node":
							if nodeDownloads.Load() > 0 {
								return managedNode, "v24.14.0", true
							}
							if managedInitial {
								return managedNode, initialVer, true
							}
							return externalNode, initialVer, true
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
				e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
					joined := strings.Join(args, " ")
					if strings.Contains(joined, "@openai/codex") {
						npmInstallHits.Add(1)
						dir := npmPrefixArg(args, filepath.Join(appHome, "agents", "codex-cli", "npm"))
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

			var res *InstallComponentsResult
			var err error
			wantResults := 1
			if len(selected) > 0 {
				res, err = eng.RunInstallComponents(context.Background(), selected)
				wantResults = len(selected)
			} else if oneClick {
				res, err = eng.RunInstallTarget(context.Background(), catalog.ComponentCodexCLI)
			} else {
				res, err = eng.RunInstallWithDependencies(context.Background(), catalog.ComponentCodexCLI)
			}
			wantSuccess := want != blocked
			if (err == nil) != wantSuccess || res == nil || len(res.Results) != wantResults || res.Results[0].Success != wantSuccess {
				t.Errorf("want success=%v, result=%+v, error=%v", wantSuccess, res, err)
			}
			if want == blocked && (err == nil || !strings.Contains(err.Error(), "Node.js")) {
				t.Errorf("expected Node.js guidance, got %v", err)
			}
			if nodeDownloads.Load() != want.downloads || npmInstallHits.Load() != want.npmInstalls {
				t.Fatalf("downloads=%d, npm installs=%d, want %+v", nodeDownloads.Load(), npmInstallHits.Load(), want)
			}
			if nodeIndexOffline.Load() {
				if nodeIndexHits.Load() == 0 || !strings.Contains(out.String()+errOut.String(), "Node.js") {
					t.Fatal("expected a failed Node update check and a warning")
				}
			} else if want.downloads == 0 && nodeIndexHits.Load() != 0 {
				t.Fatal("unexpected Node mirror lookup")
			}
			if data, err := os.ReadFile(externalNode); err != nil || string(data) != "external-node" {
				t.Fatalf("external Node modified: %v", err)
			}
			if len(selected) == 1 && strings.Contains(userPath.val, filepath.Dir(managedNode)) {
				t.Fatal("CLI-only selection promoted the unchecked Node directory")
			}
			st, err := state.Load(appHome, eng.Version)
			if err != nil {
				t.Fatalf("state.Load: %v", err)
			}
			wantManagedNodeInState := (managedInitial && wantSuccess) || want.downloads > 0
			if (st.Runtimes[catalog.ComponentNode] != nil) != wantManagedNodeInState {
				t.Fatalf("managed node in state = %v, want %v", st.Runtimes[catalog.ComponentNode] != nil, wantManagedNodeInState)
			}
			for _, rec := range []string{catalog.ComponentGit, catalog.ComponentPwsh, catalog.ComponentWT} {
				if st.Runtimes[rec] != nil {
					t.Fatalf("installing target must NOT install RecommendedDep %s", rec)
				}
			}
		})
	}

	runCase("install reuses compatible external Node", false, "v20.18.0", false, reuse)
	runCase("install reuses compatible managed Node", true, "v20.18.0", false, reuse)
	runCase("one-click reuses external latest Node", false, "v24.14.0", true, reuse)
	runCase("one-click does not replace compatible external Node", false, "v20.18.0", true, reuse)
	runCase("external Node meets catalog floor but not npm engines", false, "v18.19.0", true, blocked)
	runCase("one-click updates managed Node to newer LTS", true, "v20.18.0", true, upgrade)
	runCase("external below-min Node cannot be replaced", false, "v16.20.2", true, blocked)
	runCase("install updates incompatible managed Node", true, "v16.20.2", false, upgrade)
	runCase("checked Node and CLI install once each", true, "v20.18.0", false, upgrade, catalog.ComponentNode, catalog.ComponentCodexCLI)
	runCase("unchecked compatible Node is reused", true, "v20.18.0", false, reuse, catalog.ComponentCodexCLI)
	runCase("unchecked Node cannot be upgraded for npm", true, "v18.19.0", false, blocked, catalog.ComponentCodexCLI)
	nodeIndexOffline.Store(true)
	runCase("unavailable Node index cannot authorize an upgrade", true, "v20.18.0", true, reuse)
}

func TestRunInstallSingleComponentDecoupledAndExternalCLITakeover(t *testing.T) {
	fakeNpmDir := t.TempDir()
	for _, name := range []string{"npm.cmd", "npm"} {
		if err := os.WriteFile(filepath.Join(fakeNpmDir, name), []byte("@echo off\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeNpmDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var nodeMirrorHits atomic.Int32
	var npmInstallHits atomic.Int32
	var offline atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/node/index.json":
			nodeMirrorHits.Add(1)
			http.Error(w, "node mirror must not be called in single-component CLI mode", http.StatusInternalServerError)
		case "/@openai/codex/latest":
			if offline.Load() {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"version":"0.177.0","engines":{"node":">=18.0.0"}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	ok := true

	// Case 1: Missing Node -> single-component codex-cli must fail fast with UserError and NEVER touch Node mirror.
	engMissing := testEngineBuilder(t, func(e *Engine) {
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL
		e.DetectOpts = &detect.Options{
			AppHome:    e.AppHome,
			TargetHome: e.AgentHomes["codex"],
			OSOverride: &win11,
			FreeDiskFn: func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		}
	})
	if _, err := engMissing.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI); err == nil {
		t.Fatalf("expected UserError when Node.js is missing for single-component codex-cli")
	}
	if nodeMirrorHits.Load() != 0 {
		t.Fatalf("expected 0 Node mirror hits when Node is missing, got %d", nodeMirrorHits.Load())
	}

	// Case 2: External outdated codex-cli (0.166.0) + compatible Node (v22.14.0)
	// -> normal selection must stop before takeover; explicit takeover may proceed.
	var appHome string
	externalDir := t.TempDir()
	externalCLI := filepath.Join(externalDir, "codex.cmd")
	if err := os.WriteFile(externalCLI, []byte("external-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	userPath := &memPathStore{val: externalDir}
	engTakeover := testEngineBuilder(t, func(e *Engine) {
		appHome = e.AppHome
		e.PathStore = userPath
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL
		e.DetectOpts = &detect.Options{
			AppHome:    e.AppHome,
			TargetHome: e.AgentHomes["codex"],
			OSOverride: &win11,
			FreeDiskFn: func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\Program Files\nodejs\node.exe`, "v22.14.0", true
				case "codex":
					managedCodex := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
					if _, err := os.Stat(managedCodex); err == nil {
						return managedCodex, "codex-cli 0.177.0", true
					}
					return externalCLI, "codex-cli 0.166.0", true
				default:
					return "", "", false
				}
			},
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "uninstall") && strings.Contains(joined, "@openai/codex") {
				t.Error("managed update attempted to uninstall the external CLI")
				return "", os.ErrPermission
			}
			if strings.Contains(joined, "@openai/codex") {
				npmInstallHits.Add(1)
				dir := npmPrefixArg(args, filepath.Join(appHome, "agents", "codex-cli", "npm"))
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "codex.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "added 1 package", nil
			}
			return "codex-cli 0.177.0\n", nil
		}
	})

	// Verify ProbeComponent cleans version strings before takeover.
	if pr := engTakeover.ProbeComponent(context.Background(), catalog.ComponentCodexCLI); pr.Version != "0.166.0" {
		t.Fatalf("ProbeComponent(codex-cli).Version = %q, want 0.166.0", pr.Version)
	}
	if pr := engTakeover.ProbeComponent(context.Background(), catalog.ComponentNode); pr.Version != "22.14.0" {
		t.Fatalf("ProbeComponent(node).Version = %q, want 22.14.0", pr.Version)
	}

	if _, err := engTakeover.RunInstallComponents(context.Background(), []string{catalog.ComponentCodexCLI}); err == nil ||
		npmInstallHits.Load() != 0 || nodeMirrorHits.Load() != 0 || userPath.val != externalDir {
		t.Fatalf("selection must not switch to a second CLI: error=%v, PATH=%s", err, userPath.val)
	}
	res, err := engTakeover.RunInstallSingleComponent(context.Background(), catalog.ComponentCodexCLI)
	if err == nil || res == nil || len(res.Results) != 1 || res.Results[0].Success ||
		npmInstallHits.Load() != 0 || nodeMirrorHits.Load() != 0 || userPath.val != externalDir {
		t.Fatalf("normal update must not switch to a second CLI: result=%+v error=%v PATH=%s", res, err, userPath.val)
	}
	offline.Store(true)
	res, err = engTakeover.RunInstallExternalTakeover(context.Background(), catalog.ComponentCodexCLI, externalCLI, "0.166.0")
	if err == nil || len(res.Results) != 1 || res.Results[0].Success || npmInstallHits.Load() != 0 || userPath.val != externalDir {
		t.Fatalf("failed takeover check must not report success or switch: result=%+v error=%v PATH=%s", res, err, userPath.val)
	}
	offline.Store(false)
	res, err = engTakeover.RunInstallExternalTakeover(context.Background(), catalog.ComponentCodexCLI, externalCLI, "0.166.0")
	if err != nil {
		t.Fatalf("RunInstallExternalTakeover(codex-cli) failed: %v", err)
	}
	if len(res.Results) != 1 || !res.Results[0].Success || res.Results[0].Skipped {
		t.Fatalf("expected non-skipped managed takeover result, got %+v", res.Results)
	}
	if nodeMirrorHits.Load() != 0 {
		t.Fatalf("single-component codex-cli takeover must NEVER touch Node mirror, got %d hits", nodeMirrorHits.Load())
	}
	if npmInstallHits.Load() != 1 {
		t.Fatalf("expected 1 managed npm takeover install, got %d", npmInstallHits.Load())
	}
	if pr := engTakeover.ProbeComponent(context.Background(), catalog.ComponentCodexCLI); !pr.Managed || pr.Version != "0.177.0" {
		t.Fatalf("expected managed codex-cli 0.177.0 after takeover, got %+v", pr)
	}
	if data, err := os.ReadFile(externalCLI); err != nil || string(data) != "external-cli" {
		t.Fatalf("external CLI changed during update: %v", err)
	}
	if err := engTakeover.RunUninstall(context.Background(), UninstallOptions{Target: catalog.ComponentCodexCLI, Yes: true}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(externalCLI); err != nil || string(data) != "external-cli" || userPath.val != externalDir {
		t.Fatalf("external CLI or PATH not preserved after cleanup: %v", err)
	}
}

func TestConfigDirectManualCodexAuthJSONEmptyModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-manual-authjson" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_1","output":[{"type":"message","content":[{"type":"output_text","text":"你好"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	eng := testEngineBuilder(t, func(e *Engine) {
		e.HTTPClient = srv.Client()
	})
	codexHome := eng.AgentHomes["codex"]
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	// Hand-edited config.toml WITHOUT model and WITHOUT experimental_bearer_token, plus auth.json OPENAI_API_KEY.
	toml := "model_provider = \"dingji\"\n[model_providers.dingji]\nbase_url = \"" + srv.URL + "/v1\"\nwire_api = \"responses\"\n"
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-manual-authjson"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:             catalog.ComponentCodexCLI,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("TestConfigDirect with manual auth.json & empty model failed: %v", err)
	}
	if !res.GatewayOK || !res.ChatOK || res.TestedModel != "gpt-5.4-codex" {
		t.Fatalf("unexpected TestConfigDirect result: %+v", res)
	}
}

func npmPrefixArg(args []string, fallback string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--prefix" {
			return args[i+1]
		}
	}
	return fallback
}
