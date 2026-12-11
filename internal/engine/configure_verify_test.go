package engine

import (
	"bytes"
	"context"
	"errors"
	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunConfigureNonTTYCancelRetryRestoreAndOverrides(t *testing.T) {
	badSecret := "sk-wrong-secret-000011112222"
	goodSecret := "sk-valid-secret-999988887777"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+goodSecret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid key ` + badSecret + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4.1"}]}`))
		case "/v1/responses", "/no-models/responses", "/no-models/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+goodSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		case "/no-models/v1/models", "/no-models/models":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Non-TTY without --yes must refuse and leave CodexHome untouched.
	codexHome1 := t.TempDir()
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("y\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return false }
	eng1 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = p1
		e.SetAgentHome("codex", codexHome1)
		e.HTTPClient = srv.Client()
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", goodSecret)
	if err := eng1.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL}); err == nil {
		t.Fatalf("expected non-TTY refusal without --yes")
	}
	if _, err := os.Stat(filepath.Join(codexHome1, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("config.toml must not be written when non-TTY refused")
	}

	// 2. TTY user answers 'n' on confirmation -> no files written.
	var out2, errOut2 bytes.Buffer
	p2 := ui.NewPrinter(strings.NewReader("\nn\n"), &out2, &errOut2)
	p2.IsTTYFunc = func() bool { return true }
	eng2 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = p2
		e.SetAgentHome("codex", codexHome1)
		e.HTTPClient = srv.Client()
	})
	if err := eng2.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL}); err != nil {
		t.Fatalf("cancel configure returned error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome1, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("config.toml must not be written when user cancelled")
	}

	// 3. Interactive offline configure with --model override; secrets must NEVER leak.
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	codexHome3 := t.TempDir()
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader(srv.URL+"\ny\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	secretCall := 0
	p3.ReadSecretFn = func(_ string) (string, error) {
		secretCall++
		return goodSecret, nil
	}
	eng3 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = p3
		e.SetAgentHome("codex", codexHome3)
		e.HTTPClient = srv.Client()
	})
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Model: "gpt-4.1"}); err != nil {
		t.Fatalf("offline configure failed: %v", err)
	}
	if secretCall != 1 {
		t.Fatalf("expected 1 secret prompt, got %d", secretCall)
	}
	combined := out3.String() + "\n" + errOut3.String()
	if strings.Contains(combined, badSecret) || strings.Contains(combined, goodSecret) {
		t.Fatalf("terminal output leaked secret:\n%s", combined)
	}
	cur, err := codex.NewCodexWriter(codexHome3).ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.Model != "gpt-4.1" {
		t.Fatalf("expected --model override gpt-4.1, got %q", cur.Model)
	}

	// 4. Clean first-touch .bak restore: even after user edits top-level model in config.toml, restore cleanly reverts to pre-write state.
	cfgPath := filepath.Join(codexHome3, "config.toml")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgDoc, err := config.ParseTOMLDoc(rawCfg, "config.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfgDoc["model"] = "user-edited"
	editedCfg, err := config.MarshalTOMLDoc(cfgDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, editedCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true}); err != nil {
		t.Fatalf("expected restore to succeed cleanly: %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected freshly created config.toml removed after restore")
	}

	// 5. Offline configure writes verbatim URL even when endpoint has no /models route.
	codexHome5 := t.TempDir()
	var out5, errOut5 bytes.Buffer
	eng5 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out5, &errOut5)
		e.SetAgentHome("codex", codexHome5)
		e.HTTPClient = srv.Client()
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", goodSecret)
	if err := eng5.RunConfigure(context.Background(), ConfigureOptions{
		BaseURL: srv.URL + "/no-models",
		Yes:     true,
	}); err != nil {
		t.Fatalf("offline configure failed: %v", err)
	}
	cur5, err := codex.NewCodexWriter(codexHome5).ReadCurrent()
	if err != nil || cur5.BaseURL != srv.URL+"/no-models" {
		t.Fatalf("expected verbatim BaseURL %q, got %+v err=%v", srv.URL+"/no-models", cur5, err)
	}
}

func TestEngineProxyNoticeInInstallConfigureAndUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.1.0-test","artifacts":{}}`))
		case "/@openai/codex/latest", "/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"0.174.0"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	// 1. ProxyModeWinINET emits Info notice once in RunConfigure.
	var outCfg, errCfg bytes.Buffer
	aliveProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       true,
		ProbeTarget: "127.0.0.1:7890",
	}
	engCfg := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &outCfg, &errCfg)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &aliveProxy
	})
	if _, err := engCfg.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL,
		APIKey:  "sk-proxy-notice-12345678",
	}); err != nil {
		t.Fatalf("TestConfigDirect: %v", err)
	}
	if !strings.Contains(outCfg.String(), "已自动识别并复用 Windows 系统代理") {
		t.Fatalf("expected WinINET proxy info notice in TestConfigDirect, got:\n%s", outCfg.String())
	}

	// 2. ProxyModeWinINETDead emits Warn notice once in RunUpdate.
	var outUpd, errUpd bytes.Buffer
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "检测到 Windows 系统代理（127.0.0.1:7890）但端口无响应，已自动回退直连。",
	}
	engUpd := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &outUpd, &errUpd)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
		e.ProxyOverride = &deadProxy
	})
	if err := engUpd.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate: %v", err)
	}
	if !strings.Contains(outUpd.String(), "[提示]") || !strings.Contains(outUpd.String(), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy warn notice in RunUpdate, got:\n%s", outUpd.String())
	}

	// 3. RunVerifyWithOptions emits WinINET proxy info/warn notices after reading valid config,
	//    and does not emit a spurious proxy notice when local config is missing.
	verifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`))
	}))
	defer verifySrv.Close()

	verifyCodexHome := t.TempDir()
	if _, err := codex.NewCodexWriter(verifyCodexHome).Write(config.WriteOptions{
		BaseURL: verifySrv.URL + "/v1",
		APIKey:  "sk-verify-proxy-notice-1234",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed codex config for verify: %v", err)
	}

	var outVerAlive, errVerAlive bytes.Buffer
	engVerAlive := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &outVerAlive, &errVerAlive)
		e.SetAgentHome("codex", verifyCodexHome)
		e.HTTPClient = verifySrv.Client()
		e.ProxyOverride = &aliveProxy
	})
	if err := engVerAlive.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions (alive proxy): %v", err)
	}
	if !strings.Contains(outVerAlive.String(), "已自动识别并复用 Windows 系统代理") {
		t.Fatalf("expected WinINET proxy info notice in RunVerifyWithOptions, got:\n%s", outVerAlive.String())
	}

	var outVerDead, errVerDead bytes.Buffer
	engVerDead := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &outVerDead, &errVerDead)
		e.SetAgentHome("codex", verifyCodexHome)
		e.HTTPClient = verifySrv.Client()
		e.ProxyOverride = &deadProxy
	})
	if err := engVerDead.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions (dead proxy): %v", err)
	}
	if !strings.Contains(outVerDead.String(), "[提示]") || !strings.Contains(outVerDead.String(), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy warn notice in RunVerifyWithOptions, got:\n%s", outVerDead.String())
	}

	var outVerMissing, errVerMissing bytes.Buffer
	engVerMissing := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &outVerMissing, &errVerMissing)
		e.HTTPClient = verifySrv.Client()
		e.ProxyOverride = &aliveProxy
	})
	if err := engVerMissing.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err == nil {
		t.Fatalf("expected error when config is missing")
	}
	if strings.Contains(outVerMissing.String(), "代理") {
		t.Fatalf("missing local config must not emit proxy notice, got:\n%s", outVerMissing.String())
	}
}

func TestRunConfigureLogsWriteResultWarningsToDiagLogger(t *testing.T) {
	secret := "sk-warn-config-secret-55667788"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
			return
		}
		if r.URL.Path == "/v1/responses" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	defer logger.Close()

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.Logger = logger

	warnText := "当前文件系统不支持 NTFS ACL，已跳过 auth.json 权限加固"
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.ConfigWriterFn = func(home string) config.Writer {
			return &stubWarningWriter{
				codexHome: home,
				warnings:  []string{warnText},
			}
		}
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", secret)

	if err := eng.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunConfigure: %v", err)
	}
	if err := logger.Sync(); err != nil {
		t.Fatalf("logger.Sync: %v", err)
	}
	logRaw, err := os.ReadFile(logger.Path())
	if err != nil {
		t.Fatalf("read diag log: %v", err)
	}
	if !strings.Contains(out.String(), warnText) {
		t.Fatalf("expected ACL warning in output:\n%s", out.String())
	}
	if !strings.Contains(string(logRaw), `"level":"warn"`) || !strings.Contains(string(logRaw), warnText) {
		t.Fatalf("expected ACL warning recorded in DiagLogger:\n%s", string(logRaw))
	}
	if strings.Contains(string(logRaw), secret) || strings.Contains(out.String(), secret) {
		t.Fatalf("secret leaked in log or stdout!")
	}
}

func TestConfigurePreviewAndWrapUpForCodexWindowsAndClaudeGitBash(t *testing.T) {
	codexSecret := "sk-codex-preview-1234567890"
	claudeSecret := "sk-claude-preview-1234567890"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/openai/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/openai/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("Codex Windows fresh applies unelevated default and prints confirmation + wrap-up hint", func(t *testing.T) {
		appHome := t.TempDir()
		codexHome := t.TempDir()
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL + "/npm/"
			e.ProxyOverride = &direct
			e.DetectOpts = &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			}
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai", Yes: true}); err != nil {
			t.Fatalf("RunConfigure codex failed: %v", err)
		}
		rawCfg, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawCfg), `sandbox = "unelevated"`) && !strings.Contains(string(rawCfg), "sandbox = 'unelevated'") {
			t.Fatalf("expected unelevated sandbox written on Windows, got:\n%s", string(rawCfg))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：Windows 免管理员沙箱（unelevated") {
			t.Fatalf("expected confirmation preview for Windows sandbox, got:\n%s", got)
		}
	})

	t.Run("Codex Windows existing elevated sandbox is preserved", func(t *testing.T) {
		appHome := t.TempDir()
		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[windows]\nsandbox = \"elevated\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL + "/npm/"
			e.ProxyOverride = &direct
			e.DetectOpts = &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			}
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai", Yes: true}); err != nil {
			t.Fatalf("RunConfigure codex existing sandbox failed: %v", err)
		}
		rawCfg, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if !strings.Contains(string(rawCfg), `sandbox = "elevated"`) && !strings.Contains(string(rawCfg), "sandbox = 'elevated'") {
			t.Fatalf("existing elevated sandbox must NOT be downgraded, got:\n%s", string(rawCfg))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：检测到你已配置过 Windows 沙箱模式，将保持原样不修改") {
			t.Fatalf("expected preserved sandbox preview line, got:\n%s", got)
		}
	})

	t.Run("Claude Windows applies hasCompletedOnboarding on configure", func(t *testing.T) {
		appHome := t.TempDir()
		claudeHome := t.TempDir()
		var out, errOut bytes.Buffer
		claudeAdapter := claude.NewCLI()
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.Registry = agent.NewRegistry(codex.NewCLI(), claudeAdapter)
			e.AppHome = appHome
			e.SetAgentHome("claude", claudeHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL + "/npm/"
			e.ProxyOverride = &direct
			e.DetectOpts = &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			}
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", claudeSecret)
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL + "/anthropic/v1", Yes: true}); err != nil {
			t.Fatalf("RunConfigure claude failed: %v", err)
		}
		rawState, err := os.ReadFile(filepath.Join(claudeHome, ".claude.json"))
		if err != nil {
			t.Fatalf("expected .claude.json written: %v", err)
		}
		if !strings.Contains(string(rawState), `"hasCompletedOnboarding": true`) {
			t.Fatalf("expected hasCompletedOnboarding=true in .claude.json, got:\n%s", string(rawState))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：跳过首次英文引导（hasCompletedOnboarding=true") {
			t.Fatalf("expected onboarding default preview in confirmation, got:\n%s", got)
		}
	})
}

func TestConfigurePreviewDefaultsFailsClosedOnCorruptConfigAndRestoreCleansState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openai/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Run("corrupt config.toml fails closed during PreviewDefaults before confirmation", func(t *testing.T) {
		homeRoot := t.TempDir()
		codexHome := filepath.Join(homeRoot, "codex")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = [broken\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("y\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = p
			e.AgentHomeRoot = homeRoot
			e.HTTPClient = srv.Client()
			e.DetectOpts = &detect.Options{OSOverride: &winOS}
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-corrupt-preview-12345678")
		err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai"})
		if err == nil {
			t.Fatalf("expected PreviewDefaults to fail closed on corrupt config.toml")
		}
		if strings.Contains(out.String(), "确认写入配置") {
			t.Fatalf("must fail BEFORE confirmation prompt when PreviewDefaults errors:\n%s", out.String())
		}
	})

	t.Run("configure --restore cleans state.json backup references", func(t *testing.T) {
		appHome := t.TempDir()
		homeRoot := t.TempDir()
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.AgentHomeRoot = homeRoot
			e.HTTPClient = srv.Client()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-restore-state-12345678")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL + "/anthropic", Yes: true}); err != nil {
			t.Fatalf("configure claude failed: %v", err)
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", Restore: true, Yes: true}); err != nil {
			t.Fatalf("configure --restore claude failed: %v", err)
		}
		st, err := state.Load(appHome, eng.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := st.Targets["claude-cli"]; exists {
			t.Fatalf("expected config-only Targets[claude-cli] cleared after configure --restore")
		}
	})
}

func TestRunConfigureForwardsProxyConfigToProbeErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	proxyCfg := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		ProbeTarget: "127.0.0.1:7890",
		Alive:       false,
	}
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.ProxyOverride = &proxyCfg
		e.HTTPClient = &http.Client{Transport: failTransport{err: errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connectex: connection refused")}}
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-proxy-hint-test-123456")

	_, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-proxy-hint-test-123456",
	})
	if err == nil {
		t.Fatalf("expected TestConfigDirect probe failure")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
	}
	joinedFix := strings.Join(ue.Fix, "\n")
	if !strings.Contains(joinedFix, "代理") {
		t.Fatalf("expected proxy diagnostic hint in UserError.Fix when ProxyConfig is forwarded, got:\n%s", joinedFix)
	}
}

func TestRunConfigureOfflineZeroHTTPAndProbeDefersError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	// (a) Offline RunConfigure succeeds verbatim even when remote endpoint would return 401.
	t.Run("OfflineConfigureNeverCallsServer", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.IsTTYFunc = func() bool { return false }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.0-test"
			e.UI = p
			e.HTTPClient = srv.Client()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-offline-verbatim-1234")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
			t.Fatalf("offline RunConfigure should succeed without hitting server: %v", err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("unexpected stderr on offline configure: %s", errOut.String())
		}
	})

	// (b) Active TestConfigDirect returns 401 probe error cleanly without duplicate inline render.
	t.Run("ActiveProbe401DefersRenderToCaller", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.IsTTYFunc = func() bool { return false }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.0-test"
			e.UI = p
			e.HTTPClient = srv.Client()
		})
		if _, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
			Agent:   "codex",
			BaseURL: srv.URL,
			APIKey:  "sk-non-tty-401-test-1234",
		}); err == nil {
			t.Fatalf("expected 401 probe error from TestConfigDirect")
		}
		if errOut.Len() != 0 {
			t.Fatalf("TestConfigDirect failure must not render error inline, got:\n%s", errOut.String())
		}
	})
}

func TestConfigureAndOnboardingProtocolAwareWording(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":1}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	goodOS := detect.OSInfo{GOOS: "linux", GOARCH: "amd64", Display: "Ubuntu 24.04", Supported: true}
	newEng := func(out, errOut *bytes.Buffer) *Engine {
		toolDir := t.TempDir()
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), out, errOut)
			e.HTTPClient = srv.Client()
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &goodOS,
				FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "node":
						return filepath.Join(toolDir, "node"), "v22.14.0", true
					case "claude":
						return filepath.Join(toolDir, "claude"), "2.1.0", true
					default:
						return filepath.Join(toolDir, "codex"), "0.174.0", true
					}
				},
			}
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-wording-check-12345678")
		return eng
	}

	// Both Claude and Codex RunConfigure are strictly offline verbatim writes with zero HTTP requests.
	for _, agentID := range []string{"claude", "codex"} {
		var out, errOut bytes.Buffer
		eng := newEng(&out, &errOut)
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: agentID, BaseURL: srv.URL, Yes: true}); err != nil {
			t.Fatalf("%s configure: %v", agentID, err)
		}
		got := out.String()
		if !strings.Contains(got, "离线") {
			t.Fatalf("%s configure expected offline wording, got:\n%s", agentID, got)
		}
	}
}
