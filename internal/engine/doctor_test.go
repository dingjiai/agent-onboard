package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunDoctorBlockingReturnsExitCode60(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	badOS := detect.OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统版本过旧"}
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &badOS,
			FreeDiskFn:     func(string) (uint64, error) { return 50 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})

	_, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{})
	if err == nil {
		t.Fatalf("expected blocking doctor error")
	}
	if got := ui.ErrorExitCode(err); got != ui.ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d (err=%v)", got, ui.ExitEnvBlocked, err)
	}
}

func TestRunDoctorShowFixDeduplicationAndPriority(t *testing.T) {
	// 1. Unit test inspect.SelectDoctorFixes priority & deduplication directly.
	items := []detect.CheckItem{
		{Name: "warn1", Status: detect.StatusWarn, Fix: "警告修复A"},
		{Name: "fail_nonblock", Status: detect.StatusFail, Blocking: false, Fix: "非阻断失败修复"},
		{Name: "fail_block", Status: detect.StatusFail, Blocking: true, Fix: "阻断根因修复"},
		{Name: "fail_block_dup", Status: detect.StatusFail, Blocking: true, Fix: "阻断根因修复"},
		{Name: "warn2_dup", Status: detect.StatusWarn, Fix: "警告修复A"},
		{Name: "warn3", Status: detect.StatusWarn, Fix: "警告修复B"},
	}
	primary, others := inspect.SelectDoctorFixes(items)
	if primary != "阻断根因修复" {
		t.Fatalf("primary = %q, want 阻断根因修复", primary)
	}
	wantOthers := []string{"非阻断失败修复", "警告修复A", "警告修复B"}
	if len(others) != len(wantOthers) {
		t.Fatalf("others = %v, want %v", others, wantOthers)
	}
	for i := range wantOthers {
		if others[i] != wantOthers[i] {
			t.Fatalf("others[%d] = %q, want %q", i, others[i], wantOthers[i])
		}
	}

	// 2. End-to-end RunDoctor renders primary fix at bottom + compact secondary hints,
	//    without dumping inline "建议：" under every item.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	emulatedWin11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "检测到 Windows 系统代理（127.0.0.1:7890）但端口无响应，已自动回退直连。",
	}
	falseVal := false
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.ProxyOverride = &deadProxy
		e.EnvAuditFn = func(string, string) detect.EnvAudit {
			return detect.EnvAudit{
				System32InPath:  false,
				AppHomeWritable: &falseVal,
			}
		}
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &emulatedWin11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		}
	})

	_, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{})
	if err == nil || ui.ErrorExitCode(err) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked for unwritable dir, got %v", err)
	}
	output := out.String()
	if !strings.Contains(output, "主要修复建议（根因优先）：") {
		t.Fatalf("expected primary root-cause fix highlight, got:\n%s", output)
	}
	if !strings.Contains(output, "其他提示：") {
		t.Fatalf("expected compact secondary hints section, got:\n%s", output)
	}
	// Primary fix must be the blocking directory permission error, not a warning.
	primaryLineIdx := strings.Index(output, "主要修复建议（根因优先）：")
	primarySection := output[primaryLineIdx:]
	firstNewline := strings.IndexByte(primarySection, '\n')
	if firstNewline > 0 {
		primarySection = primarySection[:firstNewline]
	}
	if !strings.Contains(primarySection, "受控文件夹访问") {
		t.Fatalf("expected blocking permission fix as primary, got line: %q", primarySection)
	}

	// 3. Controlled Folder Access ranking: Blocking Fail ranks above CFA=enabled Warn,
	//    while CFA=audit (StatusPass, empty Fix) produces zero fix entries.
	cfaItems := []detect.CheckItem{
		{Name: "受控文件夹访问 (CFA)", Status: detect.StatusWarn, Fix: "请放行 agent-onboard.exe"},
		{Name: "目录写入权限", Status: detect.StatusFail, Blocking: true, Fix: "目录不可写阻断修复"},
	}
	cfaPrimary, cfaOthers := inspect.SelectDoctorFixes(cfaItems)
	if cfaPrimary != "目录不可写阻断修复" {
		t.Fatalf("primary = %q, want 目录不可写阻断修复", cfaPrimary)
	}
	if len(cfaOthers) != 1 || cfaOthers[0] != "请放行 agent-onboard.exe" {
		t.Fatalf("others = %v, want [请放行 agent-onboard.exe]", cfaOthers)
	}

	auditPrimary, auditOthers := inspect.SelectDoctorFixes([]detect.CheckItem{
		{Name: "受控文件夹访问 (CFA)", Status: detect.StatusPass, Detail: "审核模式"},
	})
	if auditPrimary != "" || len(auditOthers) != 0 {
		t.Fatalf("CFA audit StatusPass must emit no fixes, got primary=%q others=%v", auditPrimary, auditOthers)
	}
}

func TestRunDoctorJSONOutputIsPureValidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "1.2.3-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.ProxyOverride = &direct
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		}
	})

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON): %v", err)
	}

	raw := strings.TrimSpace(out.String())
	if !strings.HasPrefix(raw, "{") || !strings.HasSuffix(raw, "}") {
		t.Fatalf("JSON mode output must contain zero banners/prose, got:\n%s", raw)
	}
	var env struct {
		SchemaVersion int           `json:"schema_version"`
		Version       string        `json:"version"`
		Report        detect.Report `json:"report"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, raw)
	}
	if env.SchemaVersion != 3 || env.Version != "1.2.3-test" {
		t.Fatalf("unexpected envelope header: schema=%d version=%q", env.SchemaVersion, env.Version)
	}
	if env.Report.OS.Display != "Windows 11 (Build 22631, amd64)" || env.Report.Proxy.Mode != netutil.ProxyModeDirect {
		t.Fatalf("unexpected report payload: %+v", env.Report)
	}
}

func TestRunDoctorBundleJSONAndBlockingZeroTrace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	secret := "sk-bundle-engine-secret-9988776655"
	fixedNow := func() time.Time { return time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC) }

	newEnv := func(t *testing.T, osInfo detect.OSInfo) (*Engine, *bytes.Buffer, *bytes.Buffer, string) {
		t.Helper()
		appHome := t.TempDir()
		codexHome := t.TempDir()
		desktopDir := t.TempDir()
		fakeHome := t.TempDir()
		fakeCwd := t.TempDir()
		fakeTemp := t.TempDir()

		// Seed state.json, diag log, and sensitive auth.json/config.toml (must NEVER enter zip).
		st := state.New("0.2.0-test")
		st.MarkStep("doctor")
		if err := state.Save(appHome, st); err != nil {
			t.Fatalf("state.Save: %v", err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"`+secret+`"}`), 0o600); err != nil {
			t.Fatalf("seed auth.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"gpt-5.4\"\n"), 0o600); err != nil {
			t.Fatalf("seed config.toml: %v", err)
		}

		logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
		if err != nil {
			t.Fatalf("NewDiagLogger: %v", err)
		}
		t.Cleanup(func() { _ = logger.Close() })

		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.Logger = logger
		p.RegisterSecret(secret)

		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.2.0-test"
			e.UI = p
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.NowFn = fixedNow
			e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
			e.BundlePaths.UserHomeDirFn = func() (string, error) { return fakeHome, nil }
			e.BundlePaths.CwdFn = func() (string, error) { return fakeCwd, nil }
			e.BundlePaths.TempDirFn = func() string { return fakeTemp }
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &osInfo,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			}
		})
		return eng, &out, &errOut, desktopDir
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	// 1. Text mode `doctor --bundle` writes zip into injected Desktop dir with valid doctor.json and no secrets.
	eng1, out1, _, desktop1 := newEnv(t, win11)
	if _, err := eng1.RunDoctorWithOptions(context.Background(), DoctorOptions{Bundle: true}); err != nil {
		t.Fatalf("doctor --bundle failed: %v", err)
	}
	wantZip1 := filepath.Join(desktop1, "agent-onboard-diag-20261207-153000.zip")
	if !strings.Contains(out1.String(), "已导出脱敏诊断包："+wantZip1) {
		t.Fatalf("expected bundle OK path %q in stdout:\n%s", wantZip1, out1.String())
	}
	files1 := inspectBundleZip(t, wantZip1)
	if _, ok := files1["doctor.json"]; !ok {
		t.Fatalf("missing doctor.json in bundle")
	}
	if _, ok := files1["auth.json"]; ok {
		t.Fatalf("auth.json must NEVER be included in bundle")
	}
	if _, ok := files1["config.toml"]; ok {
		t.Fatalf("config.toml must NEVER be included in bundle")
	}
	for name, content := range files1 {
		if strings.Contains(string(content), secret) {
			t.Fatalf("bundle entry %s leaked secret!", name)
		}
	}
	var docParsed map[string]any
	if err := json.Unmarshal(files1["doctor.json"], &docParsed); err != nil {
		t.Fatalf("doctor.json inside zip is not valid JSON: %v", err)
	}

	// 2. Combined `doctor --json --bundle` keeps stdout 100% pure JSON including bundle_path.
	eng2, out2, _, desktop2 := newEnv(t, win11)
	if _, err := eng2.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, Bundle: true}); err != nil {
		t.Fatalf("doctor --json --bundle failed: %v", err)
	}
	raw2 := strings.TrimSpace(out2.String())
	if !strings.HasPrefix(raw2, "{") || !strings.HasSuffix(raw2, "}") {
		t.Fatalf("stdout must be pure JSON, got:\n%s", raw2)
	}
	var env2 struct {
		SchemaVersion  int           `json:"schema_version"`
		Version        string        `json:"version"`
		Report         detect.Report `json:"report"`
		BundlePath     string        `json:"bundle_path"`
		BundleWarnings []string      `json:"bundle_warnings"`
	}
	if err := json.Unmarshal([]byte(raw2), &env2); err != nil {
		t.Fatalf("parse doctor --json --bundle stdout: %v\nraw:\n%s", err, raw2)
	}
	wantZip2 := filepath.Join(desktop2, "agent-onboard-diag-20261207-153000.zip")
	if env2.BundlePath != wantZip2 {
		t.Fatalf("bundle_path = %q, want %q", env2.BundlePath, wantZip2)
	}
	files2 := inspectBundleZip(t, env2.BundlePath)
	if _, ok := files2["doctor.json"]; !ok {
		t.Fatalf("missing doctor.json in --json --bundle zip")
	}

	// 3. Blocking failure environment STILL emits the diagnostic bundle before returning ExitEnvBlocked!
	badOS := detect.OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统版本过旧"}
	eng3, out3, _, desktop3 := newEnv(t, badOS)
	_, err3 := eng3.RunDoctorWithOptions(context.Background(), DoctorOptions{Bundle: true})
	if err3 == nil || ui.ErrorExitCode(err3) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked, got %v", err3)
	}
	wantZip3 := filepath.Join(desktop3, "agent-onboard-diag-20261207-153000.zip")
	if _, statErr := os.Stat(wantZip3); statErr != nil {
		t.Fatalf("expected bundle created even on blocking failure: %v", statErr)
	}
	if !strings.Contains(out3.String(), "已导出脱敏诊断包："+wantZip3) {
		t.Fatalf("expected bundle path printed before ExitEnvBlocked:\n%s", out3.String())
	}

	// 4. Blocking failure with BOTH --json and --bundle emits pure JSON with bundle_path AND returns ExitEnvBlocked!
	eng4, out4, _, _ := newEnv(t, badOS)
	customOut4 := filepath.Join(t.TempDir(), "broken-diag.zip")
	_, err4 := eng4.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, BundleOut: customOut4})
	if err4 == nil || ui.ErrorExitCode(err4) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked in --json --bundle-out, got %v", err4)
	}
	var env4 struct {
		BundlePath string `json:"bundle_path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out4.String())), &env4); err != nil {
		t.Fatalf("expected pure valid JSON on blocking --json --bundle-out: %v\nraw:\n%s", err, out4.String())
	}
	if env4.BundlePath != customOut4 {
		t.Fatalf("bundle_path = %q, want %q", env4.BundlePath, customOut4)
	}
	if _, statErr := os.Stat(customOut4); statErr != nil {
		t.Fatalf("expected custom bundle zip created on disk: %v", statErr)
	}
}

func TestMultiAgentQuickMenuAndDoctorBundleZeroLeak(t *testing.T) {
	codexSecret := "sk-multi-codex-secret-1111222233"
	claudeSecret := "sk-multi-claude-secret-4444555566"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_menu","content":[{"type":"text","text":"Claude快捷验活成功"}]}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	desktopDir := t.TempDir()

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
	// Seed extra Claude sensitive files that must NEVER enter the diagnostic ZIP.
	_ = os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), []byte(`{"token":"`+claudeSecret+`"}`), 0o600)

	// 1. Modular main menu shows both configured agents, and choice 4 -> 2 verifies Claude.
	var outMenu, errMenu bytes.Buffer
	pMenu := ui.NewPrinter(strings.NewReader("4\n2\n0\n"), &outMenu, &errMenu)
	pMenu.IsTTYFunc = func() bool { return true }
	engMenu := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.3.0-test"
		e.UI = pMenu
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
	})
	if err := engMenu.RunDefault(context.Background()); err != nil {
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

	// 2. doctor --json --bundle includes Report.Agents["codex"] & ["claude"], keeps top-level Codex fields,
	// and leaks ZERO secrets or sensitive files into the ZIP archive.
	var outDoc, errDoc bytes.Buffer
	pDoc := ui.NewPrinter(strings.NewReader(""), &outDoc, &errDoc)
	pDoc.RegisterSecret(codexSecret)
	pDoc.RegisterSecret(claudeSecret)

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	engDoc := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.3.0-test"
		e.UI = pDoc
		e.Registry = agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.NowFn = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
		e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\node\node.exe`, "v22.14.0", true
				case "codex":
					return `C:\npm\codex.cmd`, "0.174.0", true
				case "claude":
					return `C:\claude\claude.cmd`, "1.0.20", true
				}
				return "", "", false
			},
		}
		e.DetectAppxFn = func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			if opts.ExactName == "OpenAI.Codex" {
				return detect.AppxPackageInfo{ArchVersion: "1.2.3.0", PackageFullName: "OpenAI.Codex_1.2.3.0_x64__test", InstallLocation: `C:\CodexApp`}, true
			}
			return detect.AppxPackageInfo{}, false
		}
	})

	if _, err := engDoc.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, Bundle: true}); err != nil {
		t.Fatalf("doctor --json --bundle failed: %v", err)
	}
	var env struct {
		Report     detect.Report `json:"report"`
		BundlePath string        `json:"bundle_path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(outDoc.String())), &env); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\nraw:\n%s", err, outDoc.String())
	}
	if !env.Report.Agents["codex-app"].Installed {
		t.Fatalf("expected report.agents[codex-app].installed=true: %+v", env.Report.Agents["codex-app"])
	}
	if !env.Report.Agents["codex-cli"].Installed || !env.Report.Agents["codex-cli"].Configured {
		t.Fatalf("expected report.agents[codex-cli] installed & configured, got %+v", env.Report.Agents["codex-cli"])
	}
	if !env.Report.Agents["claude-cli"].Installed || !env.Report.Agents["claude-cli"].Configured {
		t.Fatalf("expected report.agents[claude-cli] installed & configured, got %+v", env.Report.Agents["claude-cli"])
	}

	files := inspectBundleZip(t, env.BundlePath)
	for _, forbidden := range []string{"auth.json", "config.toml", "settings.json", ".claude.json", ".credentials.json"} {
		if _, exists := files[forbidden]; exists {
			t.Fatalf("forbidden sensitive file %s found in diagnostic bundle!", forbidden)
		}
	}
	for name, content := range files {
		text := string(content)
		if strings.Contains(text, codexSecret) || strings.Contains(text, claudeSecret) {
			t.Fatalf("bundle entry %s leaked plaintext secret!", name)
		}
	}
}

func TestDoctorScopedToTargetAgentDoesNotLeakUnrelatedWarnings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	claudeNoGitBash := claude.NewCLI()

	newEng := func(out, errOut *bytes.Buffer) *Engine {
		// Isolate ALL agents via DefaultAgentHomeRoot alone (no CodexHome / ClaudeHome set).
		return testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), out, errOut)
			e.Registry = agent.NewRegistry(codex.New(), claudeNoGitBash)
			e.AgentHomeRoot = t.TempDir()
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return `C:\node\node.exe`, "v22.14.0", true
					}
					return "", "", false
				},
			}
		})
	}

	// 1. Scoped to codex -> must NOT include Claude CLI or Git Bash warnings/fixes.
	var outCodex, errCodex bytes.Buffer
	repCodex, err := newEng(&outCodex, &errCodex).RunDoctorWithOptions(context.Background(), DoctorOptions{Agent: "codex"})
	if err != nil {
		t.Fatalf("doctor --agent codex failed: %v", err)
	}
	if _, ok := repCodex.Agents["codex-cli"]; !ok {
		t.Fatalf("expected codex-cli in rep.Agents")
	}
	if _, ok := repCodex.Agents["claude-cli"]; ok {
		t.Fatalf("claude-cli must NOT be detected when scoped to codex-cli")
	}
	if strings.Contains(outCodex.String(), "Claude Code") || strings.Contains(outCodex.String(), "Git Bash") || strings.Contains(outCodex.String(), "git-scm.com") {
		t.Fatalf("codex-scoped doctor leaked unrelated Claude/Git Bash items:\n%s", outCodex.String())
	}

	// 2. Scoped to claude -> must NOT include Codex CLI or Codex App items.
	var outClaude, errClaude bytes.Buffer
	repClaude, err := newEng(&outClaude, &errClaude).RunDoctorWithOptions(context.Background(), DoctorOptions{Agent: "claude"})
	if err != nil {
		t.Fatalf("doctor --agent claude failed: %v", err)
	}
	if _, ok := repClaude.Agents["claude-cli"]; !ok {
		t.Fatalf("expected claude-cli in rep.Agents")
	}
	if _, ok := repClaude.Agents["codex-cli"]; ok {
		t.Fatalf("codex-cli must NOT be detected when scoped to claude-cli")
	}
	if strings.Contains(outClaude.String(), "Codex CLI") || strings.Contains(outClaude.String(), "Codex App") {
		t.Fatalf("claude-scoped doctor leaked unrelated Codex items:\n%s", outClaude.String())
	}

	// 3. Global doctor (no --agent) -> detects BOTH agents.
	var outAll, errAll bytes.Buffer
	repAll, err := newEng(&outAll, &errAll).RunDoctorWithOptions(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("global doctor failed: %v", err)
	}
	if _, ok := repAll.Agents["codex-cli"]; !ok {
		t.Fatalf("expected codex-cli in global rep.Agents")
	}
	if _, ok := repAll.Agents["claude-cli"]; !ok {
		t.Fatalf("expected claude-cli in global rep.Agents")
	}
}

func TestRunDoctorJSONScrubsSecretsPreservesPathsAndUint64(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	nodePath := filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")
	codexPath := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
	const exactFreeBytes uint64 = 9007199254740993 // 2^53 + 1: loses precision if decoded as float64

	registeredSecret := "custom-registered-secret-token-xyz"
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.RegisterSecret(registeredSecret)

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	proxyCfg := netutil.ProxyConfig{
		Mode:          netutil.ProxyModeWinINET,
		Source:        "wininet",
		HTTPProxy:     "http://alice:proxy-pass-999@127.0.0.1:7890",
		HTTPSProxy:    "https://CORP\\bob:ad-secret-888@proxy.corp.local:8443",
		AutoConfigURL: "http://pac.corp.local/proxy.pac?token=pac-secret-token-777&api_key=pac-key-666",
		Alive:         true,
		Warning:       "Authorization: Bearer bearer-secret-555; leaked=" + registeredSecret,
	}

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = p
		e.AppHome = appHome
		e.AgentHomeRoot = t.TempDir()
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &proxyCfg
		e.EnvAuditFn = func(string, string) detect.EnvAudit {
			return detect.EnvAudit{
				System32InPath: true,
				CmdAutoRun:     []string{"set OPENAI_API_KEY=sk-autorun-secret-abcdef12345"},
			}
		}
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return exactFreeBytes, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return nodePath, "v22.14.0", true
				}
				if name == "codex" {
					return codexPath, "0.174.0", true
				}
				return "", "", false
			},
		}
	})

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON): %v", err)
	}

	raw := out.String()
	for _, secret := range []string{
		"proxy-pass-999",
		"ad-secret-888",
		"pac-secret-token-777",
		"pac-key-666",
		"bearer-secret-555",
		registeredSecret,
		"sk-autorun-secret-abcdef12345",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("doctor --json leaked secret %q:\n%s", secret, raw)
		}
	}
	if !strings.Contains(raw, "9007199254740993") {
		t.Fatalf("doctor --json lost exact uint64 precision for free_disk_bytes:\n%s", raw)
	}

	var env struct {
		SchemaVersion int            `json:"schema_version"`
		Version       string         `json:"version"`
		Report        *detect.Report `json:"report"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &env); err != nil {
		t.Fatalf("doctor --json output is not valid JSON: %v\nraw:\n%s", err, raw)
	}
	if env.Report == nil {
		t.Fatalf("expected non-nil report in doctor JSON envelope")
	}
	if env.Report.FreeDiskBytes != exactFreeBytes {
		t.Fatalf("free_disk_bytes = %d, want %d", env.Report.FreeDiskBytes, exactFreeBytes)
	}
	if env.Report.NodePath != nodePath {
		t.Fatalf("expected unmasked local NodePath %q, got %q", nodePath, env.Report.NodePath)
	}
	if env.Report.Agents["codex-cli"].BinaryPath != codexPath {
		t.Fatalf("expected unmasked local BinaryPath %q, got %q", codexPath, env.Report.Agents["codex-cli"].BinaryPath)
	}
}

func TestReadOnlyDoctorAndVerifyDoNotCleanupStaleOldBinaries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_ro","object":"response","output_text":"ok"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.2.0","artifacts":{}}`))
		case "/npm/@openai/codex/latest", "/npm/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"22.14.0"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	staleExeOld := fakeExe + ".old"
	staleBinOld := filepath.Join(appHome, "bin", "agent-onboard.exe.old")
	if err := os.MkdirAll(filepath.Dir(staleBinOld), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleExeOld, []byte("exe-old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBinOld, []byte("bin-old"), 0o644); err != nil {
		t.Fatal(err)
	}

	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-readonly-verify-1234",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.ExePathFn = nil
		{
			exeVal := fakeExe
			e.ExePathFn = func() (string, error) { return exeVal, nil }
		}
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL + "/npm/"
		e.UpdateManifestURL = srv.URL + "/manifest.json"
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
		}
	})

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions: %v", err)
	}
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions: %v", err)
	}
	for _, p := range []string{staleExeOld, staleBinOld} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("read-only doctor/verify must NOT remove %s: %v", p, err)
		}
	}

	// Read-only CheckOnly update ALSO must NOT remove stale .old binaries (ENG-P1-7).
	if err := eng.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate(CheckOnly): %v", err)
	}
	for _, p := range []string{staleExeOld, staleBinOld} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("read-only RunUpdate(CheckOnly) must NOT remove %s: %v", p, err)
		}
	}

	// Mutating locked operation cleans up stale .old binaries once inside withInstanceLock.
	if err := os.WriteFile(fakeExe, []byte("current-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUpdate(context.Background(), UpdateOptions{CheckOnly: false}); err != nil {
		t.Fatalf("RunUpdate(full): %v", err)
	}
	for _, p := range []string{staleExeOld, staleBinOld} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected locked mutating operation to clean up %s, stat err=%v", p, err)
		}
	}
}
