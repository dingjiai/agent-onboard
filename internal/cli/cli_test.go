package cli

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

type memPathStore struct{ val string }

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }

var cliAmbientSecretEnvVars = []string{
	"AGENT_ONBOARD_API_KEY",
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"GEMINI_API_KEY",
}

func TestMain(m *testing.M) {
	for _, k := range cliAmbientSecretEnvVars {
		_ = os.Setenv(k, "")
	}
	os.Exit(m.Run())
}

func newIsolatedCLIEngine(t *testing.T, opts ...func(*engine.Engine)) *engine.Engine {
	t.Helper()
	for _, k := range cliAmbientSecretEnvVars {
		t.Setenv(k, "")
	}
	t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", "")

	root := t.TempDir()
	fakeExeDir := filepath.Join(root, "exe")
	if err := os.MkdirAll(fakeExeDir, 0o755); err != nil {
		t.Fatalf("mkdir fakeExeDir: %v", err)
	}
	fakeExe := filepath.Join(fakeExeDir, "agent-onboard.test.exe")
	if err := os.WriteFile(fakeExe, []byte("isolated-cli-test-exe"), 0o755); err != nil {
		t.Fatalf("write fakeExe: %v", err)
	}

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	eng := &engine.Engine{
		Version: "0.1.0-test",
		UI:      ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
		Registry: agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		),
		DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		},
		AppHome: filepath.Join(root, "app-home"),
		AgentHomes: map[string]string{
			"codex":  filepath.Join(root, "codex-home"),
			"claude": filepath.Join(root, "claude-home"),
		},
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
		ProxyOverride:    &direct,
		EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		ExePathFn:        func() (string, error) { return fakeExe, nil },
		BundlePaths: &engine.BundlePathHooks{
			DesktopDirFn:  func() (string, error) { return filepath.Join(root, "desktop"), nil },
			UserHomeDirFn: func() (string, error) { return filepath.Join(root, "user-home"), nil },
			CwdFn:         func() (string, error) { return filepath.Join(root, "cwd"), nil },
			TempDirFn:     func() string { return filepath.Join(root, "temp") },
		},
	}
	for _, fn := range opts {
		if fn != nil {
			fn(eng)
		}
	}
	return eng
}

func TestCLIRejectsPlaintextAPIKeyFlag(t *testing.T) {
	rawKeySecret := "myNonSkPlaintextSecretValue_987654321"
	cases := [][]string{
		{"configure", "--api-key", rawKeySecret},
		{"configure", "-api-key", rawKeySecret},
		{"configure", "-API-KEY=" + rawKeySecret},
		{"configure", "--API-KEY=" + rawKeySecret},
		{"configure", "-k", rawKeySecret},
		{"configure", "--k", rawKeySecret},
		{"configure", "-K=" + rawKeySecret},
		{"configure", "--K=" + rawKeySecret},
		{"configure", "--apikey", rawKeySecret},
		{"configure", "--apikey=" + rawKeySecret},
		{"configure", "-apikey=" + rawKeySecret},
		{"configure", "--api_key", rawKeySecret},
		{"configure", "--api_key=" + rawKeySecret},
		{"configure", "--key", rawKeySecret},
		{"configure", "--key=" + rawKeySecret},
		{"configure", "-key=" + rawKeySecret},
		{"configure", "--token", rawKeySecret},
		{"configure", "--token=" + rawKeySecret},
		{"configure", "--auth-token", rawKeySecret},
		{"configure", "--auth-token=" + rawKeySecret},
		{"configure", "--auth_token=" + rawKeySecret},
		{"configure", "--secret", rawKeySecret},
		{"configure", "--secret=" + rawKeySecret},
		{"configure", "--api-secret=" + rawKeySecret},
		{"configure", "--bearer-token=" + rawKeySecret},
		{"configure", "--password=" + rawKeySecret},
		{"--apikey=" + rawKeySecret},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		app := &App{Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		})}
		err := app.Run(context.Background(), args)
		if err == nil {
			t.Fatalf("args %v: expected error rejecting plaintext API key flag", args)
		}
		if !strings.Contains(err.Error(), "禁止通过命令行参数传入 API Key") {
			t.Fatalf("args %v: unexpected error: %v", args, err)
		}
		if strings.Contains(err.Error(), rawKeySecret) || strings.Contains(out.String(), rawKeySecret) || strings.Contains(errOut.String(), rawKeySecret) {
			t.Fatalf("args %v: leaked secret flag value in error/output: %v", args, err)
		}
	}
}

func TestCLIRootRestoreShortCircuitsToConfigureWithoutInstalling(t *testing.T) {
	var netHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		netHits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()

	origCodex := "model = \"orig-model\"\n"
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(origCodex), 0o600); err != nil {
		t.Fatal(err)
	}
	cw, err := codex.New().Config(agent.RuntimeDeps{ConfigHomeOverride: codexHome})
	if err != nil {
		t.Fatalf("resolve codex config writer: %v", err)
	}
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-restore-test-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	clw := claude.NewClaudeWriter(claudeHome)
	if _, err := clw.Write(config.WriteOptions{
		BaseURL: "https://api.example.com",
		APIKey:  "sk-restore-claude-123456",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("seed claude config: %v", err)
	}

	var runnerCalls int
	var out, errOut bytes.Buffer
	app := &App{
		Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.SetAgentHome("claude", claudeHome)
			e.HTTPClient = srv.Client()
			e.NodeMirrorBase = srv.URL + "/node"
			e.NpmRegistry = srv.URL + "/npm/"
			e.Runner = func(context.Context, string, []string, []string) (string, error) {
				runnerCalls++
				return "", os.ErrPermission
			}
		}),
	}

	// Root command no longer accepts implicit configure/restore flags.
	if err := app.Run(context.Background(), []string{"--restore", "--yes"}); err == nil {
		t.Fatalf("expected root --restore --yes to be rejected without configure subcommand")
	}

	if err := app.Run(context.Background(), []string{"configure", "--restore", "--yes"}); err != nil {
		t.Fatalf("configure --restore --yes failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	gotCodex, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCodex) != origCodex {
		t.Fatalf("codex config.toml not restored: got %q want %q", string(gotCodex), origCodex)
	}

	if err := app.Run(context.Background(), []string{"configure", "--agent", "claude", "--restore", "--yes"}); err != nil {
		t.Fatalf("configure --agent claude --restore --yes failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected newly created claude settings.json deleted by configure --restore")
	}

	if netHits != 0 || runnerCalls != 0 {
		t.Fatalf("configure --restore must perform zero network/install calls: netHits=%d runnerCalls=%d", netHits, runnerCalls)
	}
}

func TestEndToEndOnboardingVerifyAndUninstallIsolated(t *testing.T) {
	secret := "sk-e2e-super-secret-9988776655"

	// Build a fake portable Node zip archive.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("node-v22.14.0-win-x64/node.exe")
	_, _ = f1.Write([]byte("fake-node"))
	f2, _ := zw.Create("node-v22.14.0-win-x64/npm.cmd")
	_, _ = f2.Write([]byte("fake-npm"))
	_ = zw.Close()
	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	zipHash := hex.EncodeToString(sum[:])

	// Mock server acting as both domestic mirror and OpenAI-compatible gateway.
	var responsesHitCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip","win-arm64-zip"]}]`))
		case "/node/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n" + zipHash + "  node-v22.14.0-win-arm64.zip\n"))
		case "/node/v22.14.0/node-v22.14.0-win-x64.zip", "/node/v22.14.0/node-v22.14.0-win-arm64.zip":
			_, _ = w.Write(zipBytes)
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var reqObj map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqObj)
			if _, hasInput := reqObj["input"]; !hasInput {
				// Wave 4 zero-billing preflight omits "input" -> 400 missing input (0 tokens billed)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			responsesHitCount++
			_, _ = w.Write([]byte(`{"id":"resp_e2e","object":"response","output_text":"你好"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Protect process PATH via t.Setenv.
	t.Setenv("PATH", os.Getenv("PATH"))

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")
	pathStore := &memPathStore{val: existingPath}

	// Interactive input: modular menu [7] One-Click Onboarding + agent choice 1 (Codex CLI) + BaseURL + model picker + confirm y + menu [0] exit.
	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader("7\n1\n"+srv.URL+"\n\ny\n0\n"), &out, &errOut)
	printer.IsTTYFunc = func() bool { return true }
	printer.ReadSecretFn = func(_ string) (string, error) { return secret, nil }

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11 (mock)", Supported: true}
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "0.1.0-test"
		e.UI = printer
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = pathStore
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
		e.Runner = func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			if strings.Contains(joined, "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		}
	})

	app := &App{Engine: eng}

	// 1. Explicit install + offline configure must NOT touch config on install and must NOT call /responses.
	if err := app.Run(context.Background(), []string{"install", "--agent", "codex"}); err != nil {
		t.Fatalf("install failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("install must not create config.toml")
	}
	if err := app.Run(context.Background(), []string{"configure", "--agent", "codex", "--base-url", srv.URL + "/v1", "--yes"}); err != nil {
		t.Fatalf("configure failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if responsesHitCount != 0 {
		t.Fatalf("offline configure must not invoke /responses, hit count = %d", responsesHitCount)
	}
	if strings.Contains(out.String(), secret) || strings.Contains(errOut.String(), secret) {
		t.Fatalf("terminal output leaked plaintext secret!")
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("expected config.toml written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected auth.json NOT created by CodexWriter.Write(): %v", err)
	}

	// 2. Explicit `verify` must call /responses and succeed.
	if err := app.Run(context.Background(), []string{"verify"}); err != nil {
		t.Fatalf("verify failed: %v", err)
	}
	if responsesHitCount != 1 {
		t.Fatalf("expected 1 /responses hit after verify, got %d", responsesHitCount)
	}
	if !strings.Contains(out.String(), "你好") {
		t.Fatalf("expected model reply in verify output")
	}

	configPath := filepath.Join(codexHome, "config.toml")
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "codex-cli", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(configPath); err != nil || !bytes.Equal(before, after) {
		t.Fatal("uninstall changed config.toml")
	}
	if err := app.Run(context.Background(), []string{"configure", "--agent", "codex", "--restore", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatal("expected generated config removed by explicit restore")
	}
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "node", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if pathStore.val != existingPath {
		t.Fatalf("expected user PATH restored cleanly, got %q want %q", pathStore.val, existingPath)
	}
}

func TestCLIHelpAndVersionSubcommandsDoNotExecuteActions(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cases := [][]string{
		{"--help"},
		{"-h"},
		{"help"},
		{"version"},
		{"--version"},
		{"doctor", "--help"},
		{"doctor", "-h"},
		{"install", "--help"},
		{"configure", "--help"},
		{"verify", "--help"},
		{"uninstall", "--help"},
		{"update", "--help"},
		{"--help", "--base-url", "https://example.com"},
	}

	for _, args := range cases {
		var out, errOut bytes.Buffer
		app := &App{
			Commit: "abc1234",
			Date:   "2026-12-07",
			Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.Version = "0.1.0-test"
				e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
				e.HTTPClient = srv.Client()
				e.UpdateManifestURL = srv.URL + "/manifest.json"
				e.NpmRegistry = srv.URL
			}),
		}
		if err := app.Run(context.Background(), args); err != nil {
			t.Fatalf("args %v returned error: %v", args, err)
		}
		if strings.TrimSpace(out.String()) == "" {
			t.Fatalf("args %v produced empty output", args)
		}
		if len(args) == 1 && args[0] == "--help" {
			// Root help must stay concise and jargon-free for novices.
			if strings.Contains(out.String(), "--auth-mode") || strings.Contains(out.String(), "--force") || strings.Contains(out.String(), "--all") {
				t.Fatalf("root --help should not expose removed or advanced flags:\n%s", out.String())
			}
			if !strings.Contains(out.String(), "--agent") {
				t.Fatalf("root --help should document --agent:\n%s", out.String())
			}
		}
	}
	if hits != 0 {
		t.Fatalf("help/version subcommands must never trigger network actions, got %d hits", hits)
	}
}

func TestCLIValidationErrors(t *testing.T) {
	badCases := []struct {
		args []string
		want string
	}{
		{[]string{"-k", "sk-123"}, "禁止通过命令行参数传入 API Key"},
		{[]string{"--api-key=sk-123"}, "禁止通过命令行参数传入 API Key"},
		{[]string{"-k=sk-123"}, "禁止通过命令行参数传入 API Key"},
		{[]string{"unknown-cmd"}, "未知子命令"},
		{[]string{"doctor", "extra"}, "不接受多余参数"},
		{[]string{"install", "extra"}, "不接受多余参数"},
		{[]string{"verify", "extra"}, "不接受多余参数"},
		{[]string{"configure", "--auth-mode=bearer_token"}, "参数错误"},
		{[]string{"configure", "positional"}, "未知参数"},
		{[]string{"uninstall", "extra"}, "参数错误"},
		{[]string{"update", "extra"}, "参数错误"},
		{[]string{"--unknown-flag"}, "参数错误"},
	}

	for _, tc := range badCases {
		var out, errOut bytes.Buffer
		app := &App{
			Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			}),
		}
		err := app.Run(context.Background(), tc.args)
		if err == nil {
			t.Fatalf("args %v expected error containing %q, got nil", tc.args, tc.want)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("args %v error = %q, want substring %q", tc.args, err.Error(), tc.want)
		}
	}
}

func TestCLIUpdateCheckDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.9.0","artifacts":{}}`))
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	app := &App{
		Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.1.0"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = srv.Client()
		}),
	}
	if err := app.Run(context.Background(), []string{"update", "--check", "--manifest", srv.URL}); err != nil {
		t.Fatalf("update --check failed: %v", err)
	}
	if !strings.Contains(out.String(), "0.9.0") {
		t.Fatalf("expected 0.9.0 in output:\n%s", out.String())
	}
}

func TestInstallScriptIsPureASCIIWithoutBOM(t *testing.T) {
	p := filepath.Join("..", "..", "scripts", "install.ps1")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read scripts/install.ps1: %v", err)
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		t.Fatalf("scripts/install.ps1 must NOT have UTF-8 BOM (breaks Windows PowerShell 5.1 irm | iex)")
	}
	for i, b := range raw {
		if b >= 0x80 {
			t.Fatalf("scripts/install.ps1 contains non-ASCII byte 0x%02x at offset %d (breaks PowerShell 5.1 -File across locales)", b, i)
		}
	}
}

func TestCLIDoctorJSONOutputsPureValidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	app := &App{
		Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
			e.DetectOpts = &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &win11,
				FreeDiskFn:     func(string) (uint64, error) { return 25 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return `C:\node\node.exe`, "v22.14.0", true
					}
					if name == "codex" {
						return `C:\npm\codex.cmd`, "0.174.0", true
					}
					return "", "", false
				},
			}
		}),
	}

	if err := app.Run(context.Background(), []string{"doctor", "--json"}); err != nil {
		t.Fatalf("doctor --json failed: %v\nstderr:\n%s", err, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("expected empty stderr for healthy doctor --json, got:\n%s", errOut.String())
	}

	trimmed := strings.TrimSpace(out.String())
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		t.Fatalf("doctor --json must emit pure JSON without prose, got:\n%s", trimmed)
	}
	var payload struct {
		SchemaVersion int           `json:"schema_version"`
		Version       string        `json:"version"`
		Report        detect.Report `json:"report"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		t.Fatalf("failed to parse doctor --json output: %v\nraw:\n%s", err, trimmed)
	}
	if payload.SchemaVersion != 3 {
		t.Fatalf("schema_version = %d, want 3", payload.SchemaVersion)
	}
	if payload.Version != "0.2.0-test" {
		t.Fatalf("version = %q, want 0.2.0-test", payload.Version)
	}
	if payload.Report.OS.Display != "Windows 11 (Build 22631, amd64)" {
		t.Fatalf("os.display = %q", payload.Report.OS.Display)
	}
	if payload.Report.Proxy.Mode != netutil.ProxyModeDirect {
		t.Fatalf("proxy.mode = %q, want direct", payload.Report.Proxy.Mode)
	}
	if len(payload.Report.Items) == 0 {
		t.Fatalf("expected non-empty report.items in JSON output")
	}

	// Verify `doctor --help` documents --json, --bundle, and --bundle-out.
	var helpOut, helpErr bytes.Buffer
	app.Engine.UI = ui.NewPrinter(strings.NewReader(""), &helpOut, &helpErr)
	if err := app.Run(context.Background(), []string{"doctor", "--help"}); err != nil {
		t.Fatalf("doctor --help failed: %v", err)
	}
	for _, wantFlag := range []string{"--agent", "--json", "--bundle", "--bundle-out"} {
		if !strings.Contains(helpOut.String(), wantFlag) {
			t.Fatalf("doctor --help must document %s:\n%s", wantFlag, helpOut.String())
		}
	}
}

func TestCLIDoctorBundleAndJSONBundleFlags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fixedNow := func() time.Time { return time.Date(2026, 12, 7, 17, 45, 0, 0, time.UTC) }
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	newApp := func(t *testing.T) (*App, *bytes.Buffer, *bytes.Buffer, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		desktopDir := t.TempDir()
		app := &App{
			Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.Version = "0.2.0-test"
				e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
				e.HTTPClient = srv.Client()
				e.NpmRegistry = srv.URL
				e.ProxyOverride = &direct
				e.NowFn = fixedNow
				e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
				e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
				e.DetectOpts = &detect.Options{
					MirrorCheckURL: srv.URL,
					HTTPClient:     srv.Client(),
					OSOverride:     &win11,
					FreeDiskFn:     func(string) (uint64, error) { return 25 * 1024 * 1024 * 1024, nil },
					LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
				}
			}),
		}
		return app, &out, &errOut, desktopDir
	}

	assertZipHasValidDoctorJSON := func(t *testing.T, zipPath string) {
		t.Helper()
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("open bundle zip %s: %v", zipPath, err)
		}
		defer zr.Close()
		found := false
		for _, f := range zr.File {
			if f.Name == "doctor.json" {
				found = true
				rc, err := f.Open()
				if err != nil {
					t.Fatalf("open doctor.json: %v", err)
				}
				var buf bytes.Buffer
				_, _ = buf.ReadFrom(rc)
				_ = rc.Close()
				var parsed map[string]any
				if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
					t.Fatalf("doctor.json invalid JSON: %v", err)
				}
			}
		}
		if !found {
			t.Fatalf("bundle %s missing doctor.json", zipPath)
		}
	}

	// 1. `doctor --bundle` writes to injected Desktop dir.
	app1, out1, _, desktop1 := newApp(t)
	if err := app1.Run(context.Background(), []string{"doctor", "--bundle"}); err != nil {
		t.Fatalf("doctor --bundle failed: %v", err)
	}
	wantZip1 := filepath.Join(desktop1, "agent-onboard-diag-20261207-174500.zip")
	if !strings.Contains(out1.String(), "已导出脱敏诊断包："+wantZip1) {
		t.Fatalf("expected bundle path in output:\n%s", out1.String())
	}
	assertZipHasValidDoctorJSON(t, wantZip1)

	// 2. `doctor --bundle-out <path>` auto-enables --bundle without needing explicit --bundle.
	app2, out2, _, _ := newApp(t)
	customZip := filepath.Join(t.TempDir(), "custom-diag.zip")
	if err := app2.Run(context.Background(), []string{"doctor", "--bundle-out", customZip}); err != nil {
		t.Fatalf("doctor --bundle-out failed: %v", err)
	}
	if !strings.Contains(out2.String(), "已导出脱敏诊断包："+customZip) {
		t.Fatalf("expected custom bundle path in output:\n%s", out2.String())
	}
	assertZipHasValidDoctorJSON(t, customZip)

	// 3. `doctor --json --bundle` outputs pure valid JSON containing bundle_path AND creates zip.
	app3, out3, errOut3, desktop3 := newApp(t)
	if err := app3.Run(context.Background(), []string{"doctor", "--json", "--bundle"}); err != nil {
		t.Fatalf("doctor --json --bundle failed: %v\nstderr:\n%s", err, errOut3.String())
	}
	if errOut3.Len() != 0 {
		t.Fatalf("expected empty stderr on healthy doctor --json --bundle, got:\n%s", errOut3.String())
	}
	raw3 := strings.TrimSpace(out3.String())
	if !strings.HasPrefix(raw3, "{") || !strings.HasSuffix(raw3, "}") {
		t.Fatalf("doctor --json --bundle must output pure JSON:\n%s", raw3)
	}
	var payload3 struct {
		SchemaVersion int           `json:"schema_version"`
		Version       string        `json:"version"`
		Report        detect.Report `json:"report"`
		BundlePath    string        `json:"bundle_path"`
	}
	if err := json.Unmarshal([]byte(raw3), &payload3); err != nil {
		t.Fatalf("unmarshal doctor --json --bundle stdout: %v\nraw:\n%s", err, raw3)
	}
	wantZip3 := filepath.Join(desktop3, "agent-onboard-diag-20261207-174500.zip")
	if payload3.BundlePath != wantZip3 {
		t.Fatalf("bundle_path = %q, want %q", payload3.BundlePath, wantZip3)
	}
	assertZipHasValidDoctorJSON(t, payload3.BundlePath)

	// 4. Root `--help` mentions --bundle cleanly.
	var rootHelpOut, rootHelpErr bytes.Buffer
	app3.Engine.UI = ui.NewPrinter(strings.NewReader(""), &rootHelpOut, &rootHelpErr)
	if err := app3.Run(context.Background(), []string{"--help"}); err != nil {
		t.Fatalf("root --help failed: %v", err)
	}
	if !strings.Contains(rootHelpOut.String(), "--bundle") {
		t.Fatalf("root --help should mention --bundle:\n%s", rootHelpOut.String())
	}
}

func TestExtractLeadingAgentFlagAndValidation(t *testing.T) {
	t.Run("extracts leading --agent forms cleanly", func(t *testing.T) {
		cases := []struct {
			in        []string
			wantAgent string
			wantRest  []string
		}{
			{[]string{"--agent", "claude", "doctor", "--json"}, "claude", []string{"doctor", "--json"}},
			{[]string{"--agent=Claude", "install"}, "claude", []string{"install"}},
			{[]string{"-agent", "codex", "verify"}, "codex", []string{"verify"}},
			{[]string{"-agent=codex"}, "codex", nil},
			{[]string{"doctor", "--agent", "claude", "--json"}, "", []string{"doctor", "--agent", "claude", "--json"}},
			{nil, "", nil},
		}
		for _, tc := range cases {
			gotAgent, gotRest, err := ExtractLeadingAgentFlag(tc.in)
			if err != nil {
				t.Fatalf("ExtractLeadingAgentFlag(%v) unexpected err: %v", tc.in, err)
			}
			if gotAgent != tc.wantAgent {
				t.Fatalf("ExtractLeadingAgentFlag(%v) agent = %q, want %q", tc.in, gotAgent, tc.wantAgent)
			}
			if len(gotRest) != len(tc.wantRest) {
				t.Fatalf("ExtractLeadingAgentFlag(%v) rest = %v, want %v", tc.in, gotRest, tc.wantRest)
			}
			for i := range tc.wantRest {
				if gotRest[i] != tc.wantRest[i] {
					t.Fatalf("ExtractLeadingAgentFlag(%v) rest[%d] = %q, want %q", tc.in, i, gotRest[i], tc.wantRest[i])
				}
			}
		}
	})

	t.Run("rejects malformed or conflicting --agent flags", func(t *testing.T) {
		badCases := [][]string{
			{"--agent"},
			{"--agent="},
			{"--agent", "--help"},
			{"--agent", "codex", "configure", "--agent", "claude"},
			{"--agent", "unknown-agent", "verify"},
			{"--agent", "claude", "update"},
			{"--agent", "bogus", "update"},
			{"update", "--agent", "claude"},
		}
		for _, args := range badCases {
			var out, errOut bytes.Buffer
			app := &App{
				Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
					e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
				}),
			}
			if err := app.Run(context.Background(), args); err == nil {
				t.Fatalf("args %v expected error, got nil", args)
			}
		}
	})
}

func TestCLIEndToEndClaudeAgentAndAllUninstall(t *testing.T) {
	claudeSecret := "sk-cli-claude-secret-1122334455"
	codexSecret := "sk-cli-codex-secret-6677889900"

	var messagesHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/v1/models":
			if r.Header.Get("Authorization") == "Bearer "+codexSecret {
				_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
				return
			}
			if r.Header.Get("x-api-key") == claudeSecret && r.Header.Get("Authorization") == "" && r.Header.Get("anthropic-version") == "2023-06-01" {
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+codexSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		case "/v1/messages":
			messagesHits++
			if r.Header.Get("x-api-key") != claudeSecret || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") != "2023-06-01" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg_cli","content":[{"type":"text","text":"Claude CLI 验活通过"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("PATH", os.Getenv("PATH"))

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")
	pathStore := &memPathStore{val: existingPath}
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "0.3.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL + "/npm/"
		e.ProxyOverride = &direct
		e.PathStore = pathStore
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
		}
	})
	app := &App{Engine: eng}

	// 1. Explicit install + offline configure writes Claude config with zero /v1/messages calls.
	t.Setenv("AGENT_ONBOARD_API_KEY", claudeSecret)
	if err := app.Run(context.Background(), []string{"install", "--agent", "claude"}); err != nil {
		t.Fatalf("claude install failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("install must not create Claude settings.json")
	}
	if err := app.Run(context.Background(), []string{"configure", "--agent", "claude", "--base-url", srv.URL, "--yes"}); err != nil {
		t.Fatalf("claude configure failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if messagesHits != 0 {
		t.Fatalf("offline configure must not hit /v1/messages, got %d", messagesHits)
	}
	if strings.Contains(out.String(), claudeSecret) || strings.Contains(errOut.String(), claudeSecret) {
		t.Fatalf("output leaked claude secret!")
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "settings.json")); err != nil {
		t.Fatalf("expected settings.json written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeHome, ".claude.json")); err != nil {
		t.Fatalf("expected .claude.json written: %v", err)
	}

	// 2. Post-subcommand `verify --agent claude` hits /v1/messages and succeeds.
	if err := app.Run(context.Background(), []string{"verify", "--agent", "claude"}); err != nil {
		t.Fatalf("verify --agent claude failed: %v", err)
	}
	if messagesHits != 1 {
		t.Fatalf("expected 1 /v1/messages hit, got %d", messagesHits)
	}
	if !strings.Contains(out.String(), "Claude CLI 验活通过") {
		t.Fatalf("expected Claude verify reply in output:\n%s", out.String())
	}

	t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
	if err := app.Run(context.Background(), []string{"configure", "--agent", "codex", "--base-url", srv.URL, "--yes"}); err != nil {
		t.Fatalf("configure --agent codex failed: %v", err)
	}

	beforePath := pathStore.val
	for _, args := range [][]string{
		{"uninstall", "--yes"},
		{"uninstall", "--all"},
		{"uninstall", "--all", "--yes"},
		{"uninstall", "--force", "--target", "self", "--yes"},
		{"uninstall", "--all", "--target", "claude-cli", "--yes"},
		{"uninstall", "--all=false", "--agent", "claude", "--yes"},
	} {
		err := app.Run(context.Background(), args)
		if err == nil || !strings.Contains(err.Error(), "uninstall --target <id>") || !strings.Contains(err.Error(), "configure --agent <id> --restore") {
			t.Fatalf("%v: expected single-target and restore guidance, got %v", args, err)
		}
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(claudeHome, "settings.json"),
		filepath.Join(claudeHome, ".claude.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if pathStore.val != beforePath {
		t.Fatal("invalid uninstall changed PATH")
	}

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"install", "--help"}, []string{"--agent"}},
		{[]string{"configure", "--help"}, []string{"--agent"}},
		{[]string{"verify", "--help"}, []string{"--agent"}},
		{[]string{"uninstall", "--help"}, []string{"--agent", "--target", "--restore"}},
	} {
		var hOut, hErr bytes.Buffer
		app.Engine.UI = ui.NewPrinter(strings.NewReader(""), &hOut, &hErr)
		if err := app.Run(context.Background(), tc.args); err != nil {
			t.Fatalf("%v failed: %v", tc.args, err)
		}
		if tc.args[0] == "uninstall" && (strings.Contains(hOut.String(), "--all") || strings.Contains(hOut.String(), "--force")) {
			t.Fatal("help advertises retired uninstall flags")
		}
		for _, w := range tc.want {
			if !strings.Contains(hOut.String(), w) {
				t.Fatalf("%v help missing %q:\n%s", tc.args, w, hOut.String())
			}
		}
	}
}

func TestCLINeverEchoesNonSKPositionalOrUnknownAgentSecrets(t *testing.T) {
	// Deliberately uses a non-`sk-` custom relay token format so `reSKOrRKToken` alone would NOT catch it:
	// CLI parsing & validation itself must never echo arbitrary positional or unknown `--agent` tokens (`RT-NEW-5`).
	rawSecret := "customRelayCredential_NoSkPrefix_9988776655"

	cases := []struct {
		name     string
		envAgent string
		args     []string
	}{
		{name: "root_unknown_subcommand", args: []string{rawSecret}},
		{name: "configure_positional", args: []string{"configure", rawSecret}},
		{name: "install_positional", args: []string{"install", rawSecret}},
		{name: "verify_positional", args: []string{"verify", rawSecret}},
		{name: "doctor_positional", args: []string{"doctor", rawSecret}},
		{name: "uninstall_positional", args: []string{"uninstall", rawSecret}},
		{name: "update_positional", args: []string{"update", rawSecret}},
		{name: "root_flag_mode_positional", args: []string{"--yes", rawSecret}},
		{name: "leading_unknown_agent_equals", args: []string{"--agent=" + rawSecret, "verify"}},
		{name: "trailing_unknown_agent", args: []string{"verify", "--agent", rawSecret}},
		{name: "doctor_unknown_agent", args: []string{"doctor", "--agent=" + rawSecret}},
		{name: "leading_duplicate_agent_conflict", args: []string{"--agent", "codex", "--agent", rawSecret, "verify"}},
		{name: "trailing_duplicate_agent_conflict", args: []string{"configure", "--agent", "codex", "--agent", rawSecret}},
		{name: "cross_position_agent_conflict", args: []string{"--agent", "codex", "configure", "--agent", rawSecret}},
		{name: "env_unknown_agent", envAgent: rawSecret, args: []string{"verify"}},
		{name: "malformed_bool_flag_value", args: []string{"doctor", "--json=" + rawSecret}},
		{name: "long_unknown_flag_name", args: []string{"--" + rawSecret}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_ONBOARD_AGENT", tc.envAgent)

			logDir := filepath.Join(t.TempDir(), "logs")
			logger, err := ui.NewDiagLogger(logDir, 3)
			if err != nil {
				t.Fatalf("NewDiagLogger: %v", err)
			}
			defer logger.Close()

			var out, errOut bytes.Buffer
			printer := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			printer.Logger = logger

			app := &App{
				Engine: newIsolatedCLIEngine(t, func(e *engine.Engine) {
					e.UI = printer
				}),
			}

			runErr := app.Run(context.Background(), tc.args)
			if runErr == nil {
				t.Fatalf("expected validation error for %v, got nil", tc.args)
			}

			logger.Log("error", runErr.Error())
			ui.RenderError(&errOut, runErr)
			_ = logger.Close()

			if strings.Contains(runErr.Error(), rawSecret) {
				t.Fatalf("runErr.Error() echoed raw secret token: %q", runErr.Error())
			}
			if strings.Contains(out.String(), rawSecret) || strings.Contains(errOut.String(), rawSecret) {
				t.Fatalf("stdout/stderr echoed raw secret token:\nstdout=%s\nstderr=%s", out.String(), errOut.String())
			}

			rawLog, err := os.ReadFile(logger.Path())
			if err != nil {
				t.Fatalf("read diag log: %v", err)
			}
			if strings.Contains(string(rawLog), rawSecret) {
				t.Fatalf("logs/run-*.jsonl leaked raw secret token:\n%s", string(rawLog))
			}
		})
	}
}

func TestSinglePassParseConsistencyAndEdgeCases(t *testing.T) {
	// 1. `--agent claude update --help` must reject `--agent` rather than bypassing validation via --help (`[P2-2]`).
	if _, err := Parse([]string{"--agent", "claude", "update", "--help"}); err == nil {
		t.Fatal("expected `--agent claude update --help` to reject unsupported --agent on update")
	}

	// 2. Trailing duplicate conflicting `--agent` flags must be rejected (`[P2-2]`).
	if _, err := Parse([]string{"configure", "--agent", "codex", "--agent", "claude"}); err == nil {
		t.Fatal("expected conflicting trailing --agent flags to fail")
	}
	// Identical repeated `--agent` remains idempotent.
	invSame, err := Parse([]string{"--agent", "claude", "verify", "--agent", "claude"})
	if err != nil || invSame.Agent != "claude" {
		t.Fatalf("expected identical repeated --agent to succeed, got inv=%+v err=%v", invSame, err)
	}

	// 3. Single-dash `-help`, `--help=true`, and `--` / positional terminators never drift (`ENG-P1-5`).
	invHelp, err := Parse([]string{"doctor", "--json", "-help"})
	if err != nil || !invHelp.ShowHelp || invHelp.JSONMode || invHelp.EnableDiagLog || invHelp.ShowBundleHint {
		t.Fatalf("unexpected `doctor --json -help` invocation: %+v err=%v", invHelp, err)
	}
	if invTerm, _ := Parse([]string{"doctor", "--", "--json"}); invTerm.JSONMode {
		t.Fatalf("`doctor -- --json` must not set JSONMode=true: %+v", invTerm)
	}
	invBundleDashH, err := Parse([]string{"doctor", "--bundle-out", "-h"})
	if err != nil || invBundleDashH.ShowHelp || !invBundleDashH.Doctor.Bundle || invBundleDashH.Doctor.BundleOut != "-h" {
		t.Fatalf("`doctor --bundle-out -h` must treat `-h` as bundle-out path, got %+v err=%v", invBundleDashH, err)
	}

	// 4. `configure --auth-mode` parses cleanly into typed ConfigureOptions and dispatches through narrow EngineRunner,
	//    while removed `--allow-insecure-http` is rejected on offline configure.
	if _, err := Parse([]string{"configure", "--agent", "codex", "--base-url", "http://example.com/v1", "--yes", "--allow-insecure-http"}); err == nil {
		t.Fatalf("expected removed --allow-insecure-http on configure to be rejected")
	}
	invCfg, err := Parse([]string{"configure", "--agent", "claude", "--base-url", "http://example.com/v1", "--auth-mode", "bearer", "--yes"})
	if err != nil || invCfg.Configure.AuthMode != "bearer" {
		t.Fatalf("expected --auth-mode parsed cleanly into ConfigureOptions, got %+v err=%v", invCfg, err)
	}

	var out, errOut bytes.Buffer
	var launchedApp string
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.DetectOpts = &detect.Options{OSOverride: &win11}
		e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
			if id == catalog.ComponentCodexApp {
				return engine.ComponentProbeResult{ID: id, Installed: true, Version: "1.0.0", Location: `C:\Apps\Codex.exe`}, true
			}
			return engine.ComponentProbeResult{}, false
		}
		e.LaunchAppFn = func(_ context.Context, loc string) error {
			launchedApp = loc
			return nil
		}
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-cli-dispatch-claude-123456")
	app := &App{Engine: eng, Out: &out}
	if err := app.RunInvocation(context.Background(), invCfg); err != nil {
		t.Fatalf("RunInvocation configure failed: %v", err)
	}
	gotClaude, err := claude.NewClaudeWriter(eng.AgentHomes["claude"]).ReadCurrent()
	if err != nil || gotClaude.BaseURL != "http://example.com/v1" || gotClaude.AuthMode != "bearer" || gotClaude.APIKey != "sk-cli-dispatch-claude-123456" {
		t.Fatalf("unexpected claude config after dispatch: cfg=%+v err=%v", gotClaude, err)
	}

	// 5. `workspace --agent codex --client codex-app` parses and dispatches to Engine.LaunchClient.
	invWS, err := Parse([]string{"workspace", "--agent", "codex", "--client", "codex-app"})
	if err != nil || invWS.Command != CommandWorkspace || invWS.Agent != "codex" || invWS.WorkspaceClient != "codex-app" {
		t.Fatalf("expected workspace --agent codex --client codex-app parsed cleanly, got inv=%+v err=%v", invWS, err)
	}
	if err := app.RunInvocation(context.Background(), invWS); err != nil {
		t.Fatalf("RunInvocation workspace failed: %v", err)
	}
	if launchedApp != `C:\Apps\Codex.exe` || !eng.UI.SkipExitPause {
		t.Fatalf("unexpected workspace dispatch result: launchedApp=%q SkipExitPause=%v", launchedApp, eng.UI.SkipExitPause)
	}
}

func TestCLIVerifyInMemoryFlagsAndSecretRedline(t *testing.T) {
	// 1. Security red-line MUST still forbid --api-key on verify!
	if _, err := Parse([]string{"verify", "--base-url", "https://api.example.com/v1", "--api-key", "sk-leak-12345678"}); err == nil || !strings.Contains(err.Error(), "禁止通过命令行参数传入") {
		t.Fatalf("verify --api-key must be rejected by security red-line, got %v", err)
	}

	// 2. verify --base-url --model --auth-mode --allow-insecure-http parses cleanly into VerifyOptions.
	inv, err := Parse([]string{"verify", "--agent", "claude", "--base-url", "http://127.0.0.1:8080/v1", "--model", "claude-sonnet-4-5", "--auth-mode", "bearer", "--allow-insecure-http"})
	if err != nil {
		t.Fatalf("Parse verify flags failed: %v", err)
	}
	if inv.Command != CommandVerify || inv.Verify.BaseURL != "http://127.0.0.1:8080/v1" || inv.Verify.Model != "claude-sonnet-4-5" || inv.Verify.AuthMode != "bearer" || !inv.Verify.AllowInsecureHTTP {
		t.Fatalf("unexpected verify invocation: %+v", inv)
	}
	if _, err := Parse([]string{"verify", "--agent", "claude", "--auth-mode", "invalid"}); err == nil {
		t.Fatalf("expected invalid --auth-mode on verify to be rejected")
	}

	// 3. End-to-end pure in-memory verify using AGENT_ONBOARD_API_KEY:
	//    - does NOT write local config directory
	//    - returns non-zero error on HTTP 402 after rendering full half-pass diagnostic card.
	secret := "sk-cli-verify-env-secret-9988"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4o"}]}`))
		case "/v1/responses":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasInput := body["input"]; !hasInput {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota: 余额不足"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.HTTPClient = srv.Client()
	})
	t.Setenv("AGENT_ONBOARD_API_KEY", secret)

	app := &App{Engine: eng, Out: &out}
	runErr := app.Run(context.Background(), []string{"verify", "--agent", "codex", "--base-url", srv.URL + "/v1/chat/completions"})
	if runErr == nil {
		t.Fatalf("expected non-zero error when chat probe returns HTTP 402")
	}
	rendered := out.String()
	for _, want := range []string{"连通性诊断结果", "HTTP 402", "余额", "已自动补全接口地址", "gpt-5.4-codex"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected %q in verify diagnostic card:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, secret) || strings.Contains(runErr.Error(), secret) {
		t.Fatalf("verify leaked secret")
	}
	if _, statErr := os.Stat(eng.AgentHomes["codex"]); !os.IsNotExist(statErr) {
		t.Fatalf("pure in-memory verify must not create codex config dir: %v", statErr)
	}
}

func TestCLIUninstallTargetParsingAndEnvIsolation(t *testing.T) {
	inv, err := Parse([]string{"uninstall", "--target", "Git-Bash", "--yes"})
	if err != nil {
		t.Fatalf("Parse uninstall --target failed: %v", err)
	}
	if inv.Command != CommandUninstall || inv.Uninstall.Target != "git-bash" || !inv.Uninstall.Yes {
		t.Fatalf("unexpected parsed invocation: %+v", inv.Uninstall)
	}

	// AGENT_ONBOARD_AGENT set to an invalid or unrelated value must NOT interfere with `--target`.
	t.Setenv("AGENT_ONBOARD_AGENT", "unknown-env-agent")
	var out, errOut bytes.Buffer
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.DetectOpts = &detect.Options{
			AppHome:       e.AppHome,
			OSOverride:    &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			FreeDiskFn:    func(string) (uint64, error) { return 20 << 30, nil },
			LookToolFn:    func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn:    func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		}
	})
	app := &App{Engine: eng, Out: &out}

	// Idempotent not-installed target succeeds cleanly even with AGENT_ONBOARD_AGENT set.
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "node", "--yes"}); err != nil {
		t.Fatalf("uninstall --target node --yes failed: %v", err)
	}

	// Conflicting flags must fail with error.
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "node", "--target", "self", "--yes"}); err == nil {
		t.Fatal("uninstall must not silently choose the last target")
	}
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "node", "--all", "--yes"}); err == nil {
		t.Fatalf("expected error for conflicting --target and --all")
	}
	if err := app.Run(context.Background(), []string{"uninstall", "--target", "node", "--agent", "codex", "--yes"}); err == nil {
		t.Fatalf("expected error for conflicting --target and --agent")
	}
}

func TestCLILoginParsingAndDispatch(t *testing.T) {
	var (
		out, errOut bytes.Buffer
		gotBin      string
		gotArgs     []string
	)
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "claude":
					return `C:\claude\claude.cmd`, "1.0.20", true
				case "codex":
					return `C:\codex\codex.cmd`, "0.174.0", true
				case "node":
					return `C:\node\node.exe`, "v22.14.0", true
				}
				return "", "", false
			},
		}
		e.NetworkProbeFn = func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
			return netutil.EndpointProbeResult{Reachable: true}
		}
		e.LoginExecFn = func(_ context.Context, bin string, args []string, _ []string) error {
			gotBin = bin
			gotArgs = append([]string(nil), args...)
			return nil
		}
	})
	app := &App{Engine: eng, Out: &out}

	// 1. login flags & companion support.
	for _, tc := range []struct {
		args      []string
		wantBin   string
		wantArgs  string
		wantParse func(engine.OfficialLoginOptions) bool
	}{
		{
			args:     []string{"login", "--agent", "claude"},
			wantBin:  `C:\claude\claude.cmd`,
			wantArgs: "auth login",
			wantParse: func(o engine.OfficialLoginOptions) bool {
				return o.AgentID == "claude" && !o.DeviceAuth && !o.PrepareOnly
			},
		},
		{
			args:      []string{"login", "--agent", "codex", "--device-auth"},
			wantBin:   `C:\codex\codex.cmd`,
			wantArgs:  "login --device-auth",
			wantParse: func(o engine.OfficialLoginOptions) bool { return o.AgentID == "codex" && o.DeviceAuth },
		},
		{
			args:      []string{"login", "--agent", "codex-app", "--prepare-only"},
			wantBin:   "",
			wantArgs:  "",
			wantParse: func(o engine.OfficialLoginOptions) bool { return o.AgentID == "codex-app" && o.PrepareOnly },
		},
	} {
		gotBin, gotArgs = "", nil
		inv, err := Parse(tc.args)
		if err != nil {
			t.Fatalf("Parse(%v) failed: %v", tc.args, err)
		}
		if !tc.wantParse(inv.Login) {
			t.Fatalf("unexpected parsed login opts for %v: %+v", tc.args, inv.Login)
		}
		if err := app.RunInvocation(context.Background(), inv); err != nil {
			t.Fatalf("RunInvocation(%v) failed: %v", tc.args, err)
		}
		if gotBin != tc.wantBin || strings.Join(gotArgs, " ") != tc.wantArgs {
			t.Fatalf("login dispatch for %v: got bin=%q args=%q, want bin=%q args=%q", tc.args, gotBin, strings.Join(gotArgs, " "), tc.wantBin, tc.wantArgs)
		}
	}

	// 2. Unsupported agent still rejected on login.
	inv, _ := Parse([]string{"login", "--agent", "not-real"})
	if err := app.RunInvocation(context.Background(), inv); err == nil {
		t.Fatalf("expected invalid agent error for login")
	}

	// 3. Removed network subcommand is rejected as unknown.
	if _, err := Parse([]string{"network"}); err == nil {
		t.Fatalf("expected removed network subcommand to fail parsing")
	}
}

func TestBatch3CLISymmetryHelpVersionLogin(t *testing.T) {
	// 1. `help <subcommand>` routes to subcommand topic; unknown topic fails.
	inv, err := Parse([]string{"help", "doctor"})
	if err != nil || !inv.ShowHelp || inv.HelpTopic != CommandDoctor {
		t.Fatalf("expected help doctor -> CommandDoctor, got inv=%+v err=%v", inv, err)
	}
	if _, err := Parse([]string{"help", "nonexistent"}); err == nil {
		t.Fatal("expected error for unknown help topic")
	}

	// 2. `version` rejects unexpected extra arguments.
	if _, err := Parse([]string{"version", "--bogus"}); err == nil {
		t.Fatal("expected error for `version --bogus`")
	}
	if inv, err := Parse([]string{"version"}); err != nil || !inv.ShowVersion {
		t.Fatalf("expected `version` to succeed, got inv=%+v err=%v", inv, err)
	}

	// 3. `login --yes` ghost flag was removed and must be rejected.
	if _, err := Parse([]string{"login", "--agent", "codex", "--prepare-only", "--yes"}); err == nil {
		t.Fatal("expected `login --yes` to be rejected as unknown option")
	}

	// 4. `login --agent claude --device-auth` must fail fast at parse time.
	if _, err := Parse([]string{"login", "--agent", "claude", "--device-auth"}); err == nil {
		t.Fatal("expected `login --agent claude --device-auth` to fail")
	}

	// 5. `login --relogin` parses cleanly.
	if inv, err := Parse([]string{"login", "--agent", "codex", "--relogin"}); err != nil || !inv.Login.Relogin {
		t.Fatalf("expected `login --relogin` to set Relogin=true, got inv=%+v err=%v", inv, err)
	}

	// 6. Leading `--target node uninstall` and `--target self uninstall` populate Uninstall.Target (not Agent) and pass dispatch validation.
	for _, tgt := range []string{"node", "self"} {
		inv, err := Parse([]string{"--target", tgt, "uninstall", "--yes"})
		if err != nil {
			t.Fatalf("Parse(--target %s uninstall --yes) failed: %v", tgt, err)
		}
		if inv.Command != CommandUninstall || inv.Uninstall.Target != tgt || inv.Uninstall.Agent != "" || !inv.Uninstall.Yes {
			t.Fatalf("unexpected invocation for --target %s uninstall: %+v", tgt, inv.Uninstall)
		}
		var out, errOut bytes.Buffer
		win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.DetectOpts = &detect.Options{
				AppHome:       e.AppHome,
				OSOverride:    &win11,
				ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
				FreeDiskFn:    func(string) (uint64, error) { return 20 << 30, nil },
				LookToolFn:    func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
				EnvAuditFn:    func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			}
			e.DeferredSelfDeleteFn = func(string, string, string) error { return nil }
		})
		app := &App{Engine: eng, Out: &out}
		if err := app.RunInvocation(context.Background(), inv); err != nil {
			t.Fatalf("RunInvocation(--target %s uninstall --yes) failed: %v", tgt, err)
		}
	}
	if _, err := Parse([]string{"--target", "node", "uninstall", "--target", "git"}); err == nil {
		t.Fatal("expected conflicting leading/trailing --target on uninstall to fail")
	}
	if _, err := Parse([]string{"--agent", "codex", "--target", "node", "uninstall"}); err == nil {
		t.Fatal("expected conflicting --agent and --target on uninstall to fail")
	}

	// 7. Consecutive leading `--cli --cli` strips cleanly; non-leading `--cli` is preserved as flag value.
	invCLI, err := Parse([]string{"--cli", "--cli"})
	if err != nil || invCLI.Command != CommandDefault || !invCLI.ForceCLI {
		t.Fatalf("expected `--cli --cli` -> CommandDefault with ForceCLI=true, got inv=%+v err=%v", invCLI, err)
	}
	invDoc, err := Parse([]string{"doctor", "--bundle-out", "--cli"})
	if err != nil || invDoc.Command != CommandDoctor || invDoc.ForceCLI || invDoc.Doctor.BundleOut != "--cli" {
		t.Fatalf("expected `doctor --bundle-out --cli` to preserve --cli as value, got inv=%+v err=%v", invDoc, err)
	}
}
