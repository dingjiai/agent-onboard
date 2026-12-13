package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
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

	// Main menu -> [3] Configure -> [1] Codex -> [2] Manual skip -> [0] Exit
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("3\n1\n2\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
	})
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu manual skip failed: %v", err)
	}

	// Self-configure skip must NOT create codexHome or write any files.
	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("self-configure skip must not create codexHome: %v", err)
	}
	got := out.String()
	for _, want := range []string{"自行配置（跳过）", "已跳过自动配置", "离线备份后原样安全写入", "Antigravity CLI", filepath.Join(codexHome, "config.toml")} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in output:\n%s", want, got)
		}
	}
}

func TestParseComponentSelectionMultiSelect(t *testing.T) {
	comps := []engine.InstallComponentInfo{
		{ID: catalog.ComponentCodexCLI, DisplayName: "Codex CLI"},
		{ID: catalog.ComponentCodexApp, DisplayName: "Codex App"},
		{ID: catalog.ComponentClaudeCLI, DisplayName: "Claude Code"},
	}

	got, ok := parseComponentSelection("1, 2，1", comps)
	if !ok || len(got) != 2 || got[0] != catalog.ComponentCodexCLI || got[1] != catalog.ComponentCodexApp {
		t.Fatalf("parseComponentSelection(1, 2, 1) = %v, %v", got, ok)
	}

	all, ok := parseComponentSelection("all", comps)
	if !ok || len(all) != 3 {
		t.Fatalf("parseComponentSelection(all) = %v, %v", all, ok)
	}

	if _, ok := parseComponentSelection("99", comps); ok {
		t.Fatalf("expected out-of-range selection to fail")
	}
}

func TestModularMenuChoice5LaunchesCLIAndDesktopApp(t *testing.T) {
	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	// 1. CLI workspace launch via menu [6]
	var launched []engine.WorkspaceLaunchRequest
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("6\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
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
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu choice 5 (CLI) failed: %v", err)
	}
	if len(launched) != 1 || launched[0].BinaryName != "codex" {
		t.Fatalf("expected menu choice 5 to launch codex CLI, got %+v", launched)
	}
	if !strings.Contains(out.String(), "打开终端") {
		t.Fatalf("expected menu output to contain 打开终端:\n%s", out.String())
	}

	// 2. Desktop app launch (Codex App) via menu [6]
	var launchedApp string
	var menuOut, menuErr bytes.Buffer
	menuPrinter := ui.NewPrinter(strings.NewReader("6\n0\n"), &menuOut, &menuErr)
	menuPrinter.IsTTYFunc = func() bool { return true }
	engApp := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.6.0-test"
		e.UI = menuPrinter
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
	if err := RunInteractiveMenu(context.Background(), engApp); err != nil {
		t.Fatalf("RunInteractiveMenu desktop launch failed: %v", err)
	}
	if launchedApp != `C:\Apps\Codex.exe` {
		t.Fatalf("expected Codex App launched via menu [5], got %q (out=%s)", launchedApp, menuOut.String())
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
		})
		if err := runModularMenu(context.Background(), eng); err != nil {
			t.Fatalf("runModularMenu(%q) returned error: %v", input, err)
		}
	}
}

func TestRunQuickMenuChoice6ExportsDiagnosticBundle(t *testing.T) {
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

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("7\n1\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.2.0-test"
		e.UI = p
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.NowFn = func() time.Time { return time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC) }
		e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
		}
	})

	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("modular menu maintenance choice 1 (bundle) failed: %v", err)
	}
	wantZip := filepath.Join(desktopDir, "agent-onboard-diag-20261207-160000.zip")
	if _, err := os.Stat(wantZip); err != nil {
		t.Fatalf("expected bundle created at %s: %v", wantZip, err)
	}
	if !strings.Contains(out.String(), "导出脱敏诊断包") || !strings.Contains(out.String(), wantZip) {
		t.Fatalf("unexpected maintenance bundle output:\n%s", out.String())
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

	// Return from submenu 4 times (exceeds 3 invalidAttempts limit if wrongly counted!),
	// trigger one out-of-range input (8) to verify 0-7 warning, then exit cleanly via 0.
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("5\n0\n5\n0\n5\n0\n5\n0\n8\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = p
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
	})
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "多次输入无效") {
		t.Fatalf("returning [0] from submenu must NOT consume invalidAttempts:\n%s", got)
	}
	if !strings.Contains(got, "请输入 0 到 7 之间的数字编号。") {
		t.Fatalf("expected 0-7 range warning on invalid input '8':\n%s", got)
	}
	if !strings.Contains(got, "已返回主菜单（1检测 2安装 3配置 4官方登录 5验活 6打开终端 7维护 0退出）。") {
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

	var outMenu, errMenu bytes.Buffer
	pMenu := ui.NewPrinter(strings.NewReader("5\n2\n0\n"), &outMenu, &errMenu)
	pMenu.IsTTYFunc = func() bool { return true }
	engMenu := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = pMenu
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
	})
	if err := RunInteractiveMenu(context.Background(), engMenu); err != nil {
		t.Fatalf("multi-agent modular menu verify claude failed: %v", err)
	}
	menuOut := outMenu.String()
	for _, want := range []string{
		"AI 编程助手工作台",
		"已配置：Codex、Claude Code",
		"安装组件",
		"请选择要操作的助手：",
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
			w.WriteHeader(http.StatusNotFound)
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

	// Choice 5: verify via modular main menu
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("5\n0\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return true }
	eng1 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p1
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
	})
	if err := RunInteractiveMenu(context.Background(), eng1); err != nil {
		t.Fatalf("modular menu choice 4 (verify) failed: %v", err)
	}
	if !strings.Contains(out1.String(), "AI 编程助手工作台") || !strings.Contains(out1.String(), "菜单验活通过") {
		t.Fatalf("unexpected menu choice 4 output:\n%s", out1.String())
	}

	// Choice 7 -> 2: update check via maintenance submenu
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader("7\n2\n0\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	eng3 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p3
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
	})
	if err := RunInteractiveMenu(context.Background(), eng3); err != nil {
		t.Fatalf("modular menu choice 6->2 (update) failed: %v", err)
	}
	if !strings.Contains(out3.String(), "已是最新版本") {
		t.Fatalf("unexpected menu choice 6->2 output:\n%s", out3.String())
	}

	// Choice 0: exit cleanly
	var out0, errOut0 bytes.Buffer
	p0 := ui.NewPrinter(strings.NewReader("0\n"), &out0, &errOut0)
	p0.IsTTYFunc = func() bool { return true }
	eng0 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p0
		e.SetAgentHome("codex", codexHome)
	})
	if err := RunInteractiveMenu(context.Background(), eng0); err != nil {
		t.Fatalf("quick menu choice 0 failed: %v", err)
	}
	if !strings.Contains(out0.String(), "已退出") {
		t.Fatalf("unexpected menu choice 0 output:\n%s", out0.String())
	}
}

func TestPageViewMenuClearScreenStateMachine(t *testing.T) {
	const clearSeq = "\x1b[3J\x1b[2J\x1b[H"
	boolPtr := func(v bool) *bool { return &v }

	t.Run("first render flush top-left, submenu 0 returns without extra enter, choice 5 warn pauses", func(t *testing.T) {
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
		// Flow:
		//   3 -> 0 (cancel adapter select -> immediate clear + redraw main menu, no extra Enter)
		//   6 -> "" (no installed assistant warning -> pauses for Enter -> clear + redraw main menu)
		//   0 (exit)
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("3\n0\n6\n\n0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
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
			t.Fatalf("expected main menu flush at top-left without leading newline after clear")
		}
		if strings.Contains(got, "已返回主菜单（1检测") {
			t.Fatalf("page-view mode should not print legacy return hint:\n%s", got)
		}
		if !strings.Contains(got, "当前尚未检测到已安装的 AI 助手") {
			t.Fatalf("expected choice 5 warning in output:\n%s", got)
		}
		if gotPauseCount := strings.Count(got, "按回车键返回主菜单..."); gotPauseCount != 1 {
			t.Fatalf("expected exactly 1 pause prompt (for choice 5 warn, not for choice 3->0), got %d:\n%s", gotPauseCount, got)
		}
		if !strings.Contains(got, "已退出。") {
			t.Fatalf("expected clean exit:\n%s", got)
		}
	})

	t.Run("choice 1 inspect: enter returns immediately without double enter; d clears and expands then pauses once", func(t *testing.T) {
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		// Flow:
		//   1 -> "" (inspect with AdvancedItems -> Enter immediately returns to main menu, NO second Enter!)
		//   1 -> "d" -> "" (inspect -> d clears & expands -> Enter returns to main menu)
		//   0 (exit)
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("1\n\n1\nd\n\n0\n"), &out, &errOut)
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
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu inspect flow failed: %v", err)
		}
		got := out.String()
		if !strings.Contains(got, "高级检测详情") {
			t.Fatalf("expected expanded advanced diagnostics after pressing d:\n%s", got)
		}
		if gotPauseCount := strings.Count(got, "按回车键返回主菜单..."); gotPauseCount != 1 {
			t.Fatalf("expected exactly 1 pause prompt (only after pressing d, not after direct Enter), got %d", gotPauseCount)
		}
		if !strings.Contains(got, "已退出。") {
			t.Fatalf("expected clean exit after second inspect:\n%s", got)
		}
	})

	t.Run("choice 3 configure refreshes main menu subtitle with newly configured agent", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, "codex")
		claudeHome := filepath.Join(root, "claude")

		// Flow:
		//   3 -> 1 (Codex) -> 1 (Guided setup) -> baseURL -> apiKey -> model("") -> y (confirm) -> "" (pause Enter) -> 0 (exit)
		input := strings.Join([]string{
			"3", "1", "1",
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
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu configure flow failed: %v", err)
		}
		got := out.String()
		if !strings.Contains(got, "已配置：Codex") {
			t.Fatalf("expected refreshed main menu subtitle to show 已配置：Codex:\n%s", got)
		}
		if strings.Contains(got, "sk-pageview-test-secret-123456") {
			t.Fatalf("output leaked plaintext secret!")
		}
	})

	t.Run("main menu layout has 4 zones, no read-only badge, and fits in 17 lines", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)
		p.TermWidthFunc = func() int { return 120 }

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.9.0-test"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu layout check failed: %v", err)
		}
		got := strings.TrimPrefix(out.String(), clearSeq)
		if strings.Contains(got, "[只读]") {
			t.Fatalf("main menu [1] should not render [只读] badge:\n%s", got)
		}
		if strings.Count(got, "├") != 2 || strings.Count(got, "┤") != 2 {
			t.Fatalf("expected exactly 2 inner dividers (subtitle + maintenance footer), got:\n%s", got)
		}
		// Count lines up to and including the input prompt line (before "已退出。").
		promptIdx := strings.Index(got, "请输入功能编号并按回车（0-7）：")
		if promptIdx < 0 {
			t.Fatalf("missing main menu prompt in:\n%s", got)
		}
		firstScreen := got[:promptIdx+len("请输入功能编号并按回车（0-7）：")]
		if lineCount := strings.Count(firstScreen, "\n") + 1; lineCount != 17 {
			t.Fatalf("expected main workbench first screen to be 17 lines (fits 24-row terminal), got %d:\n%s", lineCount, firstScreen)
		}
	})
}
