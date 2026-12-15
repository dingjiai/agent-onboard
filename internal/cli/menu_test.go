package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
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
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestModularMenuSelfConfigureSkipPrintsPathWithoutWriting(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	// Main menu -> [4] Account Setup -> [1] Configure API Key -> [1] Codex -> [2] Manual skip -> [0] Exit
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("4\n1\n1\n2\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu manual skip failed: %v", err)
	}

	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("self-configure skip must not create codexHome: %v", err)
	}
	got := out.String()
	for _, want := range []string{"自行配置（跳过）", "已跳过自动配置", "离线备份后原样安全写入", "Codex / Claude / Antigravity", filepath.Join(codexHome, "config.toml")} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in output:\n%s", want, got)
		}
	}
}

func TestWorkspaceSubcommandLaunchesCLIAndDesktopApp(t *testing.T) {
	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	// 1. CLI workspace launch via `workspace` subcommand
	var launched []engine.WorkspaceLaunchRequest
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.WorkspacePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
				switch bin {
				case "codex":
					return filepath.Join(root, "codex.cmd"), "0.9.0", true
				case "node":
					return filepath.Join(root, "node.exe"), "22.0.0", true
				}
				return "", "", false
			},
		}
		e.LaunchWorkspaceFn = func(req engine.WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		}
	})
	inv, err := Parse([]string{"workspace", "--target", "codex-cli"})
	if err != nil {
		t.Fatalf("Parse workspace: %v", err)
	}
	if err := (&App{Engine: eng}).RunInvocation(context.Background(), inv); err != nil {
		t.Fatalf("workspace CLI failed: %v", err)
	}
	if len(launched) != 1 || launched[0].BinaryName != "codex" {
		t.Fatalf("expected workspace subcommand to launch codex CLI, got %+v", launched)
	}

	// 2. Desktop app launch (Codex App) via `workspace --target codex-app`
	var launchedApp string
	var appOut, appErr bytes.Buffer
	engApp := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.6.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &appOut, &appErr)
		e.Registry = agent.NewRegistry(codex.NewCLI(), codex.NewApp())
		e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
			if id == catalog.ComponentCodexApp {
				return engine.ComponentProbeResult{ID: id, Installed: true, Version: "1.0", Location: `C:\Apps\Codex.exe`}, true
			}
			return engine.ComponentProbeResult{}, false
		}
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
		e.LaunchAppFn = func(_ context.Context, loc string) error {
			launchedApp = loc
			return nil
		}
	})
	invApp, err := Parse([]string{"workspace", "--target", "codex-app"})
	if err != nil {
		t.Fatalf("Parse workspace codex-app: %v", err)
	}
	if err := (&App{Engine: engApp}).RunInvocation(context.Background(), invApp); err != nil {
		t.Fatalf("workspace codex-app failed: %v", err)
	}
	if launchedApp != `C:\Apps\Codex.exe` {
		t.Fatalf("expected Codex App launched via workspace subcommand, got %q", launchedApp)
	}
}

func TestBatch3MenuQuitSupportsQ(t *testing.T) {
	for _, input := range []string{"q\n", "Q\n", "quit\n"} {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-test"
			e.UI = p
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := runModularMenu(context.Background(), eng); err != nil {
			t.Fatalf("runModularMenu(%q) returned error: %v", input, err)
		}
	}
}

func TestRunMenuInspectExpandsDetailsWithoutBundleOption(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	codexHome := t.TempDir()
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-menu6-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	desktopDir := t.TempDir()
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	// [5] Diagnostics -> [d] Expand advanced details -> Enter pause -> [0] Exit
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("5\nd\n\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.2.0-test"
		e.UI = p
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.NowFn = func() time.Time { return time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC) }
		e.WorkspacePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
		}
	})

	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("modular menu [5]->[d] inspect failed: %v", err)
	}
	if strings.Contains(out.String(), "导出诊断包") {
		t.Fatalf("menu [5] must not offer retired diagnostic ZIP export:\n%s", out.String())
	}
	if entries, err := os.ReadDir(desktopDir); err != nil || len(entries) != 0 {
		t.Fatalf("menu [5] must not create any files in desktop dir, entries=%v err=%v", entries, err)
	}
}

func TestQuickMenuReturnZeroDoesNotConsumeInvalidAttemptsAndPrintsHint(t *testing.T) {
	homeRoot := t.TempDir()
	codexHome := filepath.Join(homeRoot, "codex")
	claudeHome := filepath.Join(homeRoot, "claude")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-menu-return-codex-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL: "https://api.anthropic.example.com",
		APIKey:  "sk-menu-return-claude-123456",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}

	// Return from [4] Account Setup 4 times, trigger one invalid input ('8'), then exit via '0'.
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("4\n0\n4\n0\n4\n0\n4\n0\n8\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = p
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "多次输入无效") {
		t.Fatalf("returning [0] from submenu must NOT consume invalidAttempts:\n%s", got)
	}
	if !strings.Contains(got, "无效选项") {
		t.Fatalf("expected invalid option warning on '8':\n%s", got)
	}
	if !strings.Contains(got, "已返回主菜单（1安装 2升级 3卸载 4配置 5体检 0退出）。") {
		t.Fatalf("expected concise return reminder line:\n%s", got)
	}
	if !strings.Contains(got, "已退出。") {
		t.Fatalf("expected clean exit after [0]:\n%s", got)
	}
}

func TestModularMenuMultiAgentVerifyClaude(t *testing.T) {
	codexSecret := "sk-multi-codex-secret-99998888"
	claudeSecret := "sk-ant-multi-claude-secret-77776666"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_menu","type":"message","content":[{"type":"text","text":"Claude快捷验活成功"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  codexSecret,
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL: srv.URL,
		APIKey:  claudeSecret,
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}

	// [4] Account Setup -> [3] Test Connection -> [2] Claude -> [0] Exit
	var outMenu, errMenu bytes.Buffer
	pMenu := ui.NewPrinter(strings.NewReader("4\n3\n2\n0\n"), &outMenu, &errMenu)
	pMenu.IsTTYFunc = func() bool { return true }
	engMenu := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = pMenu
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "codex" || name == "claude" {
					return "/bin/" + name, "1.0.0", true
				}
				return "", "", false
			},
		}
	})
	if err := RunInteractiveMenu(context.Background(), engMenu); err != nil {
		t.Fatalf("multi-agent modular menu verify claude failed: %v", err)
	}
	menuOut := outMenu.String()
	for _, want := range []string{
		"agent-onboard",
		"已装: Codex, Claude Code",
		"安装组件",
		"检测连通 — 请选择助手",
		"Claude快捷验活成功",
	} {
		if !strings.Contains(menuOut, want) {
			t.Fatalf("expected %q in modular menu output:\n%s", want, menuOut)
		}
	}
}

func TestRunInteractiveMenuVerifyUpdateAndExit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_menu","object":"response","output_text":"菜单验活通过"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"v0.1.0-test","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	codexHome := t.TempDir()
	w := codex.NewCodexWriter(codexHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-menu-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	// [4] Account Setup -> [3] Test Connection -> [0] Exit
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("4\n3\n0\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return true }
	eng1 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p1
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng1); err != nil {
		t.Fatalf("modular menu [4]->[3] (verify) failed: %v", err)
	}
	if !strings.Contains(out1.String(), "agent-onboard") || !strings.Contains(out1.String(), "菜单验活通过") {
		t.Fatalf("unexpected menu [4]->[3] output:\n%s", out1.String())
	}

	// [2] Check Updates -> all up to date -> [0] Exit
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader("2\n0\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	eng3 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p3
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.UpdateManifestURL = srv.URL + "/manifest.json"
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng3); err != nil {
		t.Fatalf("modular menu [2] (update) failed: %v", err)
	}
	if !strings.Contains(out3.String(), "已是最新版本") {
		t.Fatalf("unexpected menu [2] output:\n%s", out3.String())
	}

	// [0] Exit cleanly
	var out0, errOut0 bytes.Buffer
	p0 := ui.NewPrinter(strings.NewReader("0\n"), &out0, &errOut0)
	p0.IsTTYFunc = func() bool { return true }
	eng0 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p0
		e.SetAgentHome("codex", codexHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng0); err != nil {
		t.Fatalf("quick menu choice 0 failed: %v", err)
	}
	if !strings.Contains(out0.String(), "已退出") {
		t.Fatalf("unexpected menu choice 0 output:\n%s", out0.String())
	}
}

type menuTransport func(*http.Request) (*http.Response, error)

func (transport menuTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestMenuUpgradeSelectionAndDevProtection(t *testing.T) {
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	var manifestHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.200.0"}`))
		case "/node/index.json":
			t.Error("single assistant update contacted the Node installer")
			w.WriteHeader(http.StatusNotFound)
		case "/manifest.json":
			manifestHits.Add(1)
			_, _ = w.Write([]byte(`{"version":"v9.9.9","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	t.Run("install list and self-only upgrade avoid account reads and component downloads", func(t *testing.T) {
		var output bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(eng *engine.Engine) {
			eng.Version = "v0.1.0"
			eng.Registry = agent.NewRegistry(codex.NewCLI())
			eng.UI = ui.NewPrinter(strings.NewReader("0\n0\n"), &output, &output)
			eng.UpdateManifestURL = srv.URL + "/manifest.json"
			eng.DetectOpts = &detect.Options{OSOverride: &win11}
			eng.ConfigWriterFn = func(string) config.Writer {
				t.Error("component menu opened a config writer")
				return nil
			}
			eng.EnvAuditFn = func(string, string) detect.EnvAudit {
				t.Error("component menu ran an environment audit")
				return detect.EnvAudit{}
			}
			eng.HTTPClient = &http.Client{Transport: menuTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != eng.UpdateManifestURL {
					t.Errorf("unexpected request: %s", req.URL)
					return nil, context.Canceled
				}
				return srv.Client().Transport.RoundTrip(req)
			})}
			eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				return engine.ComponentProbeResult{Installed: id == catalog.ComponentCodexCLI, Version: "1.0.0"}, true
			}
		})
		if _, readErr, err := runMenuInstall(context.Background(), eng); err != nil || readErr != nil || manifestHits.Load() != 0 {
			t.Fatalf("install list: %v %v requests=%d", err, readErr, manifestHits.Load())
		}
		eng.ProbeComponentFn = func(context.Context, string) (engine.ComponentProbeResult, bool) {
			return engine.ComponentProbeResult{}, true
		}
		if _, readErr, err := runMenuUpgrade(context.Background(), eng); err != nil || readErr != nil || manifestHits.Load() != 1 ||
			!strings.Contains(output.String(), "v9.9.9") || strings.Contains(output.String(), "一键全部升级") {
			t.Fatalf("self-only menu: %v %v requests=%d %s", err, readErr, manifestHits.Load(), output.String())
		}
	})

	t.Run("failed package check is not reported as current", func(t *testing.T) {
		var output bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(eng *engine.Engine) {
			eng.Version = "0.2.0-dev"
			eng.UI = ui.NewPrinter(strings.NewReader(""), &output, &output)
			eng.HTTPClient, eng.NpmRegistry, eng.ProxyOverride = srv.Client(), srv.URL, &direct
			eng.DetectOpts = &detect.Options{OSOverride: &win11}
			eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				return engine.ComponentProbeResult{ID: id, Installed: id == catalog.ComponentClaudeCLI, Version: "1.0.0"}, true
			}
		})
		if _, _, err := runMenuUpgrade(context.Background(), eng); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), "未能检查更新") || strings.Contains(output.String(), "已是最新版本") {
			t.Fatalf("unexpected upgrade status: %s", output.String())
		}
	})

	t.Run("external Node update is reported without offering a second copy", func(t *testing.T) {
		mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/index.json" {
				t.Errorf("unexpected download: %s", req.URL)
			}
			_, _ = io.WriteString(w, `[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip","win-arm64-zip"]}]`)
		}))
		defer mirror.Close()
		var output bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(eng *engine.Engine) {
			eng.Version = "0.2.0-dev"
			eng.UI = ui.NewPrinter(strings.NewReader(""), &output, &output)
			eng.HTTPClient, eng.NodeMirrorBase, eng.ProxyOverride = mirror.Client(), mirror.URL, &direct
			eng.DetectOpts = &detect.Options{OSOverride: &win11}
			eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				return engine.ComponentProbeResult{ID: id, Installed: id == catalog.ComponentNode, Version: "20.18.0"}, true
			}
		})
		_, readErr, err := runMenuUpgrade(context.Background(), eng)
		if err != nil || readErr != nil || !strings.Contains(output.String(), "24.14.0") ||
			!strings.Contains(output.String(), "原安装方式") || strings.Contains(output.String(), "已是最新版本") {
			t.Fatalf("unexpected upgrade status: %v %v\n%s", err, readErr, output.String())
		}
	})

	t.Run("external non-npm updates are warned without offering doomed upgrade entries", func(t *testing.T) {
		var output bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-dev"
			e.Registry = agent.NewRegistry(codex.NewCLI(), antigravity.NewCLI())
			e.UI = ui.NewPrinter(strings.NewReader(""), &output, &output)
			e.ProxyOverride = &direct
			e.HTTPClient = &http.Client{Transport: menuTransport(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, ".json") {
					body := `{"version":"2.0.0","url":"https://example.invalid/agy.exe","sha512":"` + strings.Repeat("a", 128) + `"}`
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				}
				t.Errorf("unexpected network request: %s", req.URL)
				return nil, context.Canceled
			})}
			e.DetectOpts = &detect.Options{OSOverride: &win11}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				switch id {
				case catalog.ComponentAntigravityCLI:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: false, Version: "1.0.0", Location: `C:\Tools\agy\agy.exe`}, true
				case catalog.ComponentGit:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: false, Version: "2.30.0", Location: `C:\Program Files\Git\cmd\git.exe`}, true
				case catalog.ComponentPwsh:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: false, Version: "7.0.0", Location: `C:\Program Files\PowerShell\7\pwsh.exe`}, true
				default:
					return engine.ComponentProbeResult{ID: id}, true
				}
			}
		})
		_, readErr, err := runMenuUpgrade(context.Background(), eng)
		out := output.String()
		if err != nil || readErr != nil ||
			!strings.Contains(out, "Antigravity CLI") || !strings.Contains(out, "Git") || !strings.Contains(out, "PowerShell 7") ||
			!strings.Contains(out, "原安装方式") || strings.Contains(out, "可用升级") || strings.Contains(out, "已是最新版本") {
			t.Fatalf("unexpected upgrade menu for external antigravity/git/pwsh: err=%v readErr=%v\n%s", err, readErr, out)
		}
	})

	t.Run("external takeover confirmation applies only to the displayed copy", func(t *testing.T) {
		for _, answer := range []string{"n", "y"} {
			var output bytes.Buffer
			var preflight atomic.Int32
			eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.Version = "0.2.0-dev"
				e.Registry = agent.NewRegistry(codex.NewCLI())
				e.UI = ui.NewPrinter(strings.NewReader("1\n"+answer+"\n"), &output, &output)
				e.UI.IsTTYFunc = func() bool { return true }
				e.HTTPClient, e.NpmRegistry = srv.Client(), srv.URL
				e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
					if id == catalog.ComponentCodexCLI {
						return engine.ComponentProbeResult{Installed: true, Location: "A/codex.cmd", Version: "0.100.0"}, true
					}
					return engine.ComponentProbeResult{}, true
				}
				e.DetectOpts = &detect.Options{
					OSOverride: &win11, MirrorCheckURL: srv.URL, HTTPClient: srv.Client(),
					FreeDiskFn: func(string) (uint64, error) { return 20 << 30, nil },
					LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
						if name == "codex" {
							preflight.Add(1)
							return "B/codex.cmd", "0.100.0", true
						}
						return "", "", false
					},
				}
			})
			acted, readErr, err := runMenuUpgrade(context.Background(), eng)
			if !acted || readErr != nil || !strings.Contains(output.String(), "另装托管版") {
				t.Fatalf("confirmation not reached: %v %v %s", readErr, err, output.String())
			}
			if answer == "n" && (err != nil || preflight.Load() != 0) {
				t.Fatalf("cancelled takeover entered preflight: %v", err)
			}
			if answer == "y" && (err == nil || !strings.Contains(err.Error(), "组件状态已变化")) {
				t.Fatalf("expected copy change before dependency processing, got %v", err)
			}
		}
	})

	t.Run("selecting an assistant update does not install missing Node", func(t *testing.T) {
		var output bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(eng *engine.Engine) {
			eng.Version = "0.2.0-dev"
			eng.Registry = agent.NewRegistry(codex.NewCLI())
			eng.UI = ui.NewPrinter(strings.NewReader("1\n"), &output, &output)
			eng.HTTPClient, eng.NpmRegistry = srv.Client(), srv.URL
			eng.NodeMirrorBase = srv.URL + "/node"
			eng.DetectOpts = &detect.Options{
				OSOverride: &win11, MirrorCheckURL: srv.URL, HTTPClient: srv.Client(),
				FreeDiskFn: func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "codex" {
						return filepath.Join(eng.AppHome, "agents", "codex-cli", "npm", "codex.cmd"), "0.100.0", true
					}
					return "", "", false
				},
			}
		})
		acted, readErr, err := runMenuUpgrade(context.Background(), eng)
		if !acted || readErr != nil || err == nil || !strings.Contains(err.Error(), "Node.js") {
			t.Fatalf("expected missing Node error, got %v %v %v\n%s", acted, readErr, err, output.String())
		}
	})

	t.Run("dev build skips self-update check and never includes agent-onboard in upgrade list", func(t *testing.T) {
		manifestHits.Store(0)
		var out, errOut bytes.Buffer
		// [2] Check Updates -> [0] Back -> [0] Exit
		p := ui.NewPrinter(strings.NewReader("2\n0\n0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-dev"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.UpdateManifestURL = srv.URL + "/manifest.json"
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "codex" {
						return `C:\npm\codex.cmd`, "0.100.0", true
					}
					if name == "node" {
						return `C:\node\node.exe`, "v26.15.0", true
					}
					return "", "", false
				},
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("dev upgrade check failed: %v", err)
		}
		if manifestHits.Load() != 0 {
			t.Fatalf("dev version must not fetch self-update manifest, got %d hits", manifestHits.Load())
		}
		got := out.String()
		if strings.Contains(got, "一键全部升级") {
			t.Fatalf("global upgrade must not be offered:\n%s", got)
		}
		for _, want := range []string{"Codex CLI", "0.100.0 → 0.200.0", "开发版本"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in upgrade list output:\n%s", want, got)
			}
		}
	})

	t.Run("old upgrade-all key does nothing and numeric selection updates only the app", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Store version checks are Windows-only")
		}
		manifestHits.Store(0)
		var order []string
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("A\n0\n1\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.1.0"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewApp())
			e.HTTPClient = &http.Client{Transport: menuTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == srv.URL+"/manifest.json" {
					return srv.Client().Transport.RoundTrip(req)
				}
				if strings.HasSuffix(req.URL.Path, "/windows-release.json") {
					body := `{"schemaVersion":1,"packageVersion":"26.1209.2770.0"}`
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				}
				return &http.Response{StatusCode: 404, Body: http.NoBody, Request: req}, nil
			})}
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.UpdateManifestURL = srv.URL + "/manifest.json"
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				if id == catalog.ComponentCodexApp {
					return engine.ComponentProbeResult{ID: id, Installed: true, Version: "1.0.0.0", Location: "Microsoft Store (OpenAI.Codex_1.0.0.0_x64__abc)"}, true
				}
				return engine.ComponentProbeResult{ID: id, Installed: false}, true
			}
			e.StoreAppInstallerFn = func(_ context.Context, id string) (string, string, error) {
				order = append(order, "store:"+id)
				return "msstore", "updated", nil
			}
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if acted, readErr, err := runMenuUpgrade(context.Background(), eng); acted || readErr != nil || err != nil || len(order) != 0 || manifestHits.Load() != 1 {
			t.Fatalf("retired shortcut triggered an operation: %v %v %v order=%v", acted, readErr, err, order)
		}
		_, readErr, err := runMenuUpgrade(context.Background(), eng)
		if err != nil || readErr != nil || !reflect.DeepEqual(order, []string{"store:codex-app"}) || manifestHits.Load() != 2 || !strings.Contains(out.String(), "v9.9.9") {
			t.Fatalf("component-only upgrade: %v %v order=%v manifest=%d out:\n%s\n%s", err, readErr, order, manifestHits.Load(), out.String(), errOut.String())
		}
	})
}

func TestMASDynamicGreenHighlightTransitions(t *testing.T) {
	const green = "\x1b[1;32m"
	boolPtr := func(v bool) *bool { return &v }
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	renderFirstScreen := func(installed bool, authenticated bool) string {
		root := t.TempDir()
		codexHome := filepath.Join(root, "codex")
		if authenticated {
			if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
				BaseURL: "https://api.example.com/v1",
				APIKey:  "sk-mas-highlight-secret-123456",
				Model:   "gpt-5.4-codex",
			}); err != nil {
				t.Fatal(err)
			}
		}
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v1.0.0"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.SetAgentHome("codex", codexHome)
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if installed && name == "codex" {
						return `C:\npm\codex.cmd`, "0.100.0", true
					}
					return "", "", false
				},
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu failed: %v", err)
		}
		return out.String()
	}

	// Stage 1: Nothing installed -> only [1] Install is green.
	s1 := renderFirstScreen(false, false)
	if !strings.Contains(s1, green+"[1]") || strings.Contains(s1, green+"[4]") {
		t.Fatalf("empty machine should highlight only [1] in green:\n%q", s1)
	}
	if !strings.Contains(s1, "尚未安装 AI 助手") {
		t.Fatalf("empty machine should show 尚未安装 AI 助手:\n%s", s1)
	}

	// Stage 2: Installed but unauthenticated -> only [4] Account Setup is green.
	s2 := renderFirstScreen(true, false)
	if strings.Contains(s2, green+"[1]") || !strings.Contains(s2, green+"[4]") {
		t.Fatalf("installed & unconfigured machine should highlight only [4] in green:\n%q", s2)
	}
	if !strings.Contains(s2, "已装: Codex") {
		t.Fatalf("installed machine should show 已装: Codex:\n%s", s2)
	}

	// Stage 3: Installed and authenticated -> no green highlight on [1] or [4].
	s3 := renderFirstScreen(true, true)
	if strings.Contains(s3, green+"[1]") || strings.Contains(s3, green+"[4]") {
		t.Fatalf("installed & authenticated machine should have no green highlight on [1] or [4]:\n%q", s3)
	}
}

func TestPageViewMenuClearScreenStateMachine(t *testing.T) {
	const clearSeq = "\x1b[3J\x1b[2J\x1b[H"
	boolPtr := func(v bool) *bool { return &v }

	t.Run("first render flush top, submenu 0 returns without extra enter, empty uninstall pauses once", func(t *testing.T) {
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		// Flow:
		//   4 -> 0 (cancel Account Setup -> immediate clear + redraw main menu, no extra Enter)
		//   3 -> "" (nothing to uninstall -> pauses once for return -> clear + redraw main menu)
		//   0 (exit)
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("4\n0\n3\n\n0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu failed: %v", err)
		}
		got := out.String()
		if !strings.HasPrefix(got, clearSeq) {
			t.Fatalf("expected output to start with clear screen sequence, got %q", got[:min(len(got), 32)])
		}
		if strings.HasPrefix(strings.TrimPrefix(got, clearSeq), "\n") {
			t.Fatalf("expected main menu flush at top without leading newline after clear")
		}
		if strings.Contains(got, "已返回主菜单（1安装") {
			t.Fatalf("page-view mode should not print legacy return hint:\n%s", got)
		}
		if !strings.Contains(got, "未检测到可卸载的程序") {
			t.Fatalf("expected empty uninstall info in output:\n%s", got)
		}
		if gotPauseCount := strings.Count(got, "返回主菜单..."); gotPauseCount != 1 {
			t.Fatalf("expected exactly 1 pause prompt (for empty uninstall, not for 4->0), got %d:\n%s", gotPauseCount, got)
		}
		if !strings.Contains(got, "已退出。") {
			t.Fatalf("expected clean exit:\n%s", got)
		}
	})

	t.Run("choice 5 diagnostics: enter returns immediately; d expands then enter returns without extra pause", func(t *testing.T) {
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		// Flow:
		//   5 -> "" (diagnostics -> Enter immediately returns to main menu)
		//   5 -> "d" -> "" (diagnostics -> d clears & expands -> Enter immediately returns to main menu)
		//   0 (exit)
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("5\n\n5\nd\n\n0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu diagnostics flow failed: %v", err)
		}
		got := out.String()
		if !strings.Contains(got, "高级检测详情") {
			t.Fatalf("expected expanded advanced diagnostics after pressing d:\n%s", got)
		}
		if gotPauseCount := strings.Count(got, "返回主菜单..."); gotPauseCount != 0 {
			t.Fatalf("expected 0 extra pause prompts after diagnostics return, got %d", gotPauseCount)
		}
		if !strings.Contains(got, "已退出。") {
			t.Fatalf("expected clean exit after second diagnostics:\n%s", got)
		}
	})

	t.Run("choice 4->1 configure clears green highlight on [4] after saving credentials", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, "codex")
		claudeHome := filepath.Join(root, "claude")
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

		// Flow:
		//   4 (Account) -> 1 (Configure) -> 1 (Codex) -> 1 (Guided) -> baseURL -> apiKey -> model("") -> y -> "" (pause) -> 0 (exit)
		input := strings.Join([]string{
			"4", "1", "1", "1",
			"https://api.example.com/v1",
			"sk-pageview-test-secret-123456",
			"",
			"y",
			"",
			"0",
		}, "\n") + "\n"
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
			e.SetAgentHome("codex", codexHome)
			e.SetAgentHome("claude", claudeHome)
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "codex" {
						return `C:\npm\codex.cmd`, "0.100.0", true
					}
					return "", "", false
				},
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu configure flow failed: %v", err)
		}
		got := out.String()
		if strings.Contains(got, "sk-pageview-test-secret-123456") {
			t.Fatalf("output leaked plaintext secret!")
		}
		// Last redraw of main menu must render [4] in dim (no longer green).
		parts := strings.Split(got, clearSeq)
		lastScreen := parts[len(parts)-1]
		if !strings.Contains(lastScreen, "\x1b[2m[4]\x1b[0m") {
			t.Fatalf("expected [4] to return to muted after configuring Codex:\n%q", lastScreen)
		}
	})

	t.Run("main menu layout is borderless, compact, and uses SpaceBefore without dividers", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu layout check failed: %v", err)
		}
		got := strings.TrimPrefix(out.String(), clearSeq)
		for _, boxCh := range []string{"╭", "╮", "│", "╰", "╯", "├", "┤"} {
			if strings.Contains(got, boxCh) {
				t.Fatalf("borderless main menu must not contain %q:\n%s", boxCh, got)
			}
		}
		promptIdx := strings.Index(got, "请选择 [0-5]: ")
		if promptIdx < 0 {
			t.Fatalf("missing main menu prompt in:\n%s", got)
		}
		firstScreen := got[:promptIdx+len("请选择 [0-5]: ")]
		if lineCount := strings.Count(firstScreen, "\n") + 1; lineCount > 12 {
			t.Fatalf("expected compact minimalist first screen <= 12 lines, got %d:\n%s", lineCount, firstScreen)
		}
	})
}

func TestMenuUninstallSelfExitsOnlyAfterConfirmation(t *testing.T) {
	eng := newIsolatedCLIEngine(t)
	exe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	if err := os.WriteFile(exe, []byte("standalone"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng.ExePathFn = func() (string, error) { return exe, nil }
	eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		return engine.ComponentProbeResult{ID: id}, true
	}
	for _, answer := range []string{"n", "y"} {
		var out bytes.Buffer
		eng.UI = ui.NewPrinter(strings.NewReader("1\n"+answer+"\n"), &out, &out)
		eng.UI.IsTTYFunc = func() bool { return true }
		exit, _, readErr, err := runMenuUninstall(context.Background(), eng)
		_, statErr := os.Stat(exe)
		if err != nil || readErr != nil || exit != (answer == "y") || os.IsNotExist(statErr) != exit {
			t.Fatalf("answer=%s exit=%v read=%v err=%v stat=%v\n%s", answer, exit, readErr, err, statErr, out.String())
		}
	}
}

func TestCLIUninstallDriftBetweenSelectionConfirmationAndExecution(t *testing.T) {
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	setupEnv := func(t *testing.T, input string, probeAt func(call int32, copyA, copyB string) engine.ComponentProbeResult) (*engine.Engine, *bytes.Buffer, string, string) {
		t.Helper()
		root := t.TempDir()
		copyA, copyB := filepath.Join(root, "ext-a", "codex.cmd"), filepath.Join(root, "ext-b", "codex.cmd")
		for _, p := range []string{copyA, copyB} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("@echo off\r\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var calls atomic.Int32
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.Runner = func(context.Context, string, []string, []string) (string, error) { return "", nil }
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				if id != catalog.ComponentCodexCLI {
					return engine.ComponentProbeResult{ID: id}, true
				}
				return probeAt(calls.Add(1), copyA, copyB), true
			}
		})
		return eng, &out, copyA, copyB
	}

	// 1. Menu selection sees copy A (calls 1-2), then PATH swaps to same-version copy B before RunUninstall (call 3).
	engMenu, outMenu, menuA, menuB := setupEnv(t, "3\n1\n\n0\n", func(n int32, copyA, copyB string) engine.ComponentProbeResult {
		loc := copyA
		if n >= 3 {
			loc = copyB
		}
		return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: loc}
	})
	_ = RunInteractiveMenu(context.Background(), engMenu)
	for _, p := range []string{menuA, menuB} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s preserved after menu drift: %v\n%s", p, err, outMenu.String())
		}
	}
	if strings.Contains(outMenu.String(), "已卸载") {
		t.Fatalf("must not report uninstall success after menu drift:\n%s", outMenu.String())
	}

	// 2. Direct interactive uninstall sees copy A at (y/N) prompt (call 1), then swaps to B or disappears before deletion (call 2).
	for _, disappear := range []bool{false, true} {
		eng, out, copyA, copyB := setupEnv(t, "y\n", func(n int32, copyA, copyB string) engine.ComponentProbeResult {
			if n == 1 {
				return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyA}
			}
			if disappear {
				return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI}
			}
			return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyB}
		})
		if err := eng.RunUninstall(context.Background(), engine.UninstallOptions{Target: "codex-cli"}); err == nil {
			t.Fatalf("expected error on drift (disappear=%v), got nil\n%s", disappear, out.String())
		}
		if !strings.Contains(out.String(), copyA) || strings.Contains(out.String(), "已卸载") {
			t.Fatalf("unexpected confirmation/output (disappear=%v):\n%s", disappear, out.String())
		}
		for _, p := range []string{copyA, copyB} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected %s untouched (disappear=%v): %v", p, disappear, err)
			}
		}
	}
}
