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

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type memPathStore struct{ val string }

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }

func TestCLIRejectsPlaintextAPIKeyFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	app := &App{Engine: &engine.Engine{UI: ui.NewPrinter(strings.NewReader(""), &out, &errOut)}}
	err := app.Run(context.Background(), []string{"configure", "--api-key", "sk-never-allowed"})
	if err == nil {
		t.Fatalf("expected error rejecting --api-key")
	}
	if !strings.Contains(err.Error(), "禁止通过命令行参数传入 API Key") {
		t.Fatalf("unexpected error: %v", err)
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
			responsesHitCount++
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_e2e","object":"response","output_text":"你好"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Protect process PATH.
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	appHome := t.TempDir()
	codexHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")
	pathStore := &memPathStore{val: existingPath}

	// Interactive input: BaseURL + confirm y (API key comes via ReadSecretFn).
	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(srv.URL+"\ny\n"), &out, &errOut)
	printer.IsTTYFunc = func() bool { return true }
	printer.ReadSecretFn = func(_ string) (string, error) { return secret, nil }

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11 (mock)", Supported: true}
	eng := &engine.Engine{
		Version:        "0.1.0-test",
		UI:             printer,
		AppHome:        appHome,
		CodexHome:      codexHome,
		HTTPClient:     srv.Client(),
		NodeMirrorBase: srv.URL + "/node",
		NpmRegistry:    srv.URL + "/npm/",
		PathStore:      pathStore,
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
		},
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			if strings.Contains(joined, "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		},
	}

	app := &App{Engine: eng}

	// 1. Default zero-arg onboarding must NOT call /responses (zero billing by default!).
	if err := app.Run(context.Background(), nil); err != nil {
		t.Fatalf("onboarding failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if responsesHitCount != 0 {
		t.Fatalf("default onboarding must not invoke /responses, hit count = %d", responsesHitCount)
	}
	if strings.Contains(out.String(), secret) || strings.Contains(errOut.String(), secret) {
		t.Fatalf("terminal output leaked plaintext secret!")
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("expected config.toml written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); err != nil {
		t.Fatalf("expected auth.json written: %v", err)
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

	// 3. `uninstall --yes` must cleanly restore configs and remove managed dirs & PATH.
	if err := app.Run(context.Background(), []string{"uninstall", "--yes"}); err != nil {
		t.Fatalf("uninstall failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected config.toml removed after uninstall")
	}
	if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("expected auth.json removed after uninstall")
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
			Engine: &engine.Engine{
				Version:           "0.1.0-test",
				UI:                ui.NewPrinter(strings.NewReader(""), &out, &errOut),
				AppHome:           t.TempDir(),
				CodexHome:         t.TempDir(),
				HTTPClient:        srv.Client(),
				UpdateManifestURL: srv.URL + "/manifest.json",
				NpmRegistry:       srv.URL,
			},
		}
		if err := app.Run(context.Background(), args); err != nil {
			t.Fatalf("args %v returned error: %v", args, err)
		}
		if strings.TrimSpace(out.String()) == "" {
			t.Fatalf("args %v produced empty output", args)
		}
		if len(args) == 1 && args[0] == "--help" {
			// Root help must stay concise and jargon-free for novices.
			if strings.Contains(out.String(), "--auth-mode") || strings.Contains(out.String(), "--force") {
				t.Fatalf("root --help should not expose removed or advanced flags:\n%s", out.String())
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
			Engine: &engine.Engine{
				UI:        ui.NewPrinter(strings.NewReader(""), &out, &errOut),
				AppHome:   t.TempDir(),
				CodexHome: t.TempDir(),
			},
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
		Engine: &engine.Engine{
			Version:    "0.1.0",
			UI:         ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:    t.TempDir(),
			CodexHome:  t.TempDir(),
			HTTPClient: srv.Client(),
		},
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
		Engine: &engine.Engine{
			Version:       "0.2.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:       t.TempDir(),
			CodexHome:     t.TempDir(),
			HTTPClient:    srv.Client(),
			NpmRegistry:   srv.URL,
			ProxyOverride: &direct,
			EnvAuditFn:    func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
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
				DetectAppFn: func(context.Context) (bool, string) { return false, "" },
			},
		},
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
	if payload.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", payload.SchemaVersion)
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

	// Verify `doctor --help` documents --json.
	var helpOut, helpErr bytes.Buffer
	app.Engine.UI = ui.NewPrinter(strings.NewReader(""), &helpOut, &helpErr)
	if err := app.Run(context.Background(), []string{"doctor", "--help"}); err != nil {
		t.Fatalf("doctor --help failed: %v", err)
	}
	if !strings.Contains(helpOut.String(), "--json") {
		t.Fatalf("doctor --help must document --json:\n%s", helpOut.String())
	}
}
