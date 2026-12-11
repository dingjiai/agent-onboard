package engine

import (
	"bytes"
	"context"
	"errors"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEngineSingleInstanceLockContentionAndReentrancy(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_lock","object":"response","output_text":"ok"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.1.0-test","artifacts":{}}`))
		case "/@openai/codex/latest", "/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"0.174.0"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-lock-test-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	newEng := func() *Engine {
		return testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.0-test"
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.UpdateBaseURL = srv.URL
			e.DetectOpts = &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &goodOS,
				FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return filepath.Join(t.TempDir(), "node.exe"), "v22.14.0", true
					}
					return filepath.Join(t.TempDir(), "codex.cmd"), "0.174.0", true
				},
			}
		})
	}

	// 1. Hold external instance lock -> all 5 mutating commands must reject with clear Chinese UserError.
	lk, err := fsutil.AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}

	assertLocked := func(name string, gotErr error) {
		t.Helper()
		var ue *ui.UserError
		if !errors.As(gotErr, &ue) || !strings.Contains(ue.Title, "另一个 agent-onboard 实例正在运行") {
			t.Fatalf("%s: expected single-instance lock UserError, got: %v", name, gotErr)
		}
	}

	engLocked := newEng()
	_, installErr := engLocked.RunInstallWithOptions(context.Background(), InstallOptions{})
	assertLocked("RunInstall", installErr)
	assertLocked("RunConfigure", engLocked.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}))
	assertLocked("RunUpdate(full)", engLocked.RunUpdate(context.Background(), UpdateOptions{CheckOnly: false}))
	assertLocked("RunUninstall", engLocked.RunUninstall(context.Background(), UninstallOptions{Yes: true}))

	// 2. Read-only RunDoctor, RunVerify, and RunUpdate(CheckOnly) MUST remain unlocked while another instance holds the lock.
	if _, err := engLocked.RunDoctorWithOptions(context.Background(), DoctorOptions{}); err != nil {
		t.Fatalf("RunDoctor should stay unlocked, got: %v", err)
	}
	if err := engLocked.RunVerifyWithOptions(context.Background(), VerifyOptions{}); err != nil {
		t.Fatalf("RunVerify should stay unlocked, got: %v", err)
	}
	if err := engLocked.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate(CheckOnly) should stay unlocked, got: %v", err)
	}

	// 3. Release lock -> RunInstall + RunConfigure must succeed cleanly without deadlocking, and release the lock afterward.
	if err := lk.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-lock-test-1234567890")
	engReentrant := newEng()
	if _, err := engReentrant.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstallWithOptions failed: %v", err)
	}
	if err := engReentrant.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunConfigure failed: %v", err)
	}

	// Lock must be released after RunConfigure returns.
	lkAfter, err := fsutil.AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("expected instance lock released after RunConfigure, got: %v", err)
	}
	_ = lkAfter.Release()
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
	p := ui.NewPrinter(strings.NewReader("6\n1\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := testEngineBuilder(t, func(e *Engine) {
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

	if err := eng.RunDefault(context.Background()); err != nil {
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

	// Return from submenu 4 times (exceeds 3 invalidAttempts limit if wrongly counted!), then exit cleanly via 0.
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("4\n0\n4\n0\n4\n0\n4\n0\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.3.0-test"
		e.UI = p
		e.AgentHomeRoot = homeRoot
	})
	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "多次输入无效") {
		t.Fatalf("returning [0] from submenu must NOT consume invalidAttempts:\n%s", got)
	}
	if !strings.Contains(got, "已返回主菜单（1检测 2安装 3配置 4验活 5打开终端 6维护 7官方登录 0退出）。") {
		t.Fatalf("expected concise return reminder line:\n%s", got)
	}
	if !strings.Contains(got, "已退出。") {
		t.Fatalf("expected clean exit after [0]:\n%s", got)
	}
}
