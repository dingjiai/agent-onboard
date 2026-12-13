package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var reHan = regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)

func assertNoHan(t *testing.T, label, text string) {
	t.Helper()
	if strings.TrimSpace(text) == "" {
		t.Fatalf("%s: expected non-empty output", label)
	}
	if match := reHan.FindString(text); match != "" {
		t.Fatalf("%s: found Chinese character %q in EN output:\n%s", label, match, text)
	}
}

func renderErrToString(err error, secrets ...string) string {
	var buf bytes.Buffer
	ui.RenderError(&buf, err, secrets...)
	return buf.String()
}

func newEnglishTestEngine(t *testing.T, in string, tty bool) (*engine.Engine, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mirrorSrv.Close)

	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(in), &out, &errOut)
	printer.IsTTYFunc = func() bool { return tty }
	rich := false
	printer.ForceRichStyle = &rich

	eng := &engine.Engine{
		Version:     "0.2.0-test",
		AppHome:     filepath.Join(root, "app"),
		NpmRegistry: mirrorSrv.URL,
		UI:          printer,
		Registry:    agent.NewRegistry(codex.New(), claude.New()),
		AgentHomes: map[string]string{
			"codex":  filepath.Join(root, "codex"),
			"claude": filepath.Join(root, "claude"),
		},
		DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		},
		DetectOpts: &detect.Options{
			OSOverride:    &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
			EnvAuditFn:    func(_, _ string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			FreeDiskFn:    func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:    func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		},
	}
	return eng, &out, &errOut
}

func TestEnglishModeZeroHanRegression(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	// 1. CLI --help (root and all subcommands)
	helpArgs := [][]string{
		{"--help"},
		{"gui", "--help"},
		{"doctor", "--help"},
		{"install", "--help"},
		{"login", "--help"},
		{"configure", "--help"},
		{"verify", "--help"},
		{"workspace", "--help"},
		{"uninstall", "--help"},
		{"update", "--help"},
	}
	for _, args := range helpArgs {
		eng, out, errOut := newEnglishTestEngine(t, "", false)
		app := &cli.App{Engine: eng, Commit: "abc1234", Date: "2026-12-10"}
		inv, err := cli.Parse(args)
		if err != nil {
			t.Fatalf("cli.Parse(%v) unexpected error: %v", args, err)
		}
		if err := app.RunInvocation(context.Background(), inv); err != nil {
			t.Fatalf("RunInvocation(%v) unexpected error: %v", args, err)
		}
		assertNoHan(t, "help "+strings.Join(args, " "), out.String()+errOut.String())
	}

	// 2. CLI invalid flags, secret flag rejection, and invalid agent dispatch
	badFlagCases := [][]string{
		{"--unknown-flag"},
		{"configure", "--api-key", "sk-secret-12345"},
		{"configure", "--token"},
		{"configure", "--base-url"},
		{"network", "--proxy", "http://127.0.0.1:7897", "--direct"},
		{"network", "--offline-tuning"},
		{"network", "--json", "--inherit"},
		{"unknown-cmd"},
	}
	for _, args := range badFlagCases {
		_, err := cli.Parse(args)
		if err == nil {
			t.Fatalf("expected parse error for %v", args)
		}
		assertNoHan(t, "parse error "+strings.Join(args, " "), renderErrToString(err, "sk-secret-12345"))
	}
	{
		eng, _, _ := newEnglishTestEngine(t, "", false)
		app := &cli.App{Engine: eng, Commit: "abc1234", Date: "2026-12-10"}
		inv, err := cli.Parse([]string{"doctor", "--agent", "invalid-agent"})
		if err != nil {
			t.Fatalf("cli.Parse doctor --agent invalid-agent: %v", err)
		}
		err = app.RunInvocation(context.Background(), inv)
		if err == nil {
			t.Fatal("expected dispatch error for invalid agent")
		}
		assertNoHan(t, "dispatch invalid agent", renderErrToString(err))
	}

	// 3. Doctor & Inspect (collapsed + expanded)
	{
		eng, out, errOut := newEnglishTestEngine(t, "", false)
		if _, err := eng.RunDoctorWithOptions(context.Background(), engine.DoctorOptions{}); err != nil {
			t.Fatalf("RunDoctorWithOptions EN failed: %v", err)
		}
		assertNoHan(t, "doctor output", out.String()+errOut.String())

		out.Reset()
		errOut.Reset()
		summary, err := eng.InspectDevice(context.Background())
		if err != nil {
			t.Fatalf("InspectDevice EN failed: %v", err)
		}
		eng.RenderDeviceSummary(summary, false)
		eng.RenderDeviceSummary(summary, true)
		assertNoHan(t, "inspect summary render", out.String()+errOut.String())
	}

	// 4. Interactive main menu first-screen and submenus ([2] Updates, [4] Account, [5] Diagnostics)
	{
		eng, out, errOut := newEnglishTestEngine(t, "4\n0\n2\n0\n5\n0\n0\n", true)
		if err := cli.RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu EN failed: %v", err)
		}
		assertNoHan(t, "interactive main menu & submenus", out.String()+errOut.String())
	}

	// 5. Install error paths
	{
		eng, _, _ := newEnglishTestEngine(t, "", false)
		if _, err := eng.RunInstallComponents(context.Background(), nil); err == nil {
			t.Fatal("expected error for empty components")
		} else {
			assertNoHan(t, "install empty components", renderErrToString(err))
		}
		if _, err := eng.RunInstallComponents(context.Background(), []string{"nonexistent"}); err == nil {
			t.Fatal("expected error for invalid component")
		} else {
			assertNoHan(t, "install invalid component", renderErrToString(err))
		}
	}

	// 6. Active network probe error paths (public plaintext HTTP rejection)
	{
		eng, _, _ := newEnglishTestEngine(t, "", false)
		_, err := eng.TestConfigDirect(context.Background(), engine.DirectConfigureOptions{
			Agent:   "codex",
			BaseURL: "http://api.example.com/v1",
			APIKey:  "sk-test-1234567890",
		})
		if err == nil {
			t.Fatal("expected public plaintext HTTP rejection during active probe")
		}
		assertNoHan(t, "verify insecure http", renderErrToString(err, "sk-test-1234567890"))
	}

	// 7. Verify error path & RenderTestConfigResult (pass + quota fail)
	{
		eng, out, errOut := newEnglishTestEngine(t, "", false)
		err := eng.RunVerifyWithOptions(context.Background(), engine.VerifyOptions{
			Agent:   "codex",
			BaseURL: "https://api.example.com/v1",
		})
		if err == nil {
			t.Fatal("expected missing API key error for non-TTY verify --base-url")
		}
		assertNoHan(t, "verify missing key", renderErrToString(err))

		out.Reset()
		errOut.Reset()
		eng.RenderTestConfigResult(&engine.TestConfigResult{
			AgentID:      "codex",
			GatewayOK:    true,
			ChatOK:       true,
			BaseURL:      "https://api.example.com/v1",
			URLCorrected: true,
			AuthMode:     "bearer",
			Models:       []string{"gpt-5.4-codex", "gpt-4o"},
			ModelCount:   2,
			TestedModel:  "gpt-5.4-codex",
			ReplyText:    "Hello",
			LatencyMs:    120,
		})
		eng.RenderTestConfigResult(&engine.TestConfigResult{
			AgentID:        "codex",
			GatewayOK:      true,
			ChatOK:         false,
			BaseURL:        "https://api.example.com/v1",
			TestedModel:    "gpt-5.4-codex",
			LatencyMs:      200,
			ChatStatusCode: http.StatusPaymentRequired,
			QuotaLikely:    true,
			ChatError:      "insufficient quota",
		})
		assertNoHan(t, "verify result cards", out.String()+errOut.String())
	}

	// 8. Provider error paths
	{
		if _, err := provider.NormalizeKey(""); err == nil {
			t.Fatal("expected empty key error")
		} else {
			assertNoHan(t, "provider empty key", renderErrToString(err))
		}
		if _, err := provider.NormalizeBaseURL("ftp://bad.example.com"); err == nil {
			t.Fatal("expected invalid base url error")
		} else {
			assertNoHan(t, "provider invalid url", renderErrToString(err))
		}
		httpErr := provider.ClassifyHTTPError(http.StatusUnauthorized, "invalid api key", "https://api.example.com/v1", provider.HTTPErrorOptions{})
		assertNoHan(t, "provider HTTP 401", renderErrToString(httpErr))
		netErr := provider.BuildNetworkUserError("https://api.example.com/v1", "Connection failed", errors.New("dial tcp: i/o timeout"), netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}, nil)
		assertNoHan(t, "provider network error", renderErrToString(netErr))
	}

	// 9. Uninstall error paths
	{
		eng, _, _ := newEnglishTestEngine(t, "", false)
		err := eng.RunUninstall(context.Background(), engine.UninstallOptions{Target: "codex", All: true, Yes: true})
		if err == nil {
			t.Fatal("expected conflicting uninstall flags error")
		}
		assertNoHan(t, "uninstall conflict", renderErrToString(err))

		err = eng.RunUninstall(context.Background(), engine.UninstallOptions{Target: "unknown-target", Yes: true})
		if err == nil {
			t.Fatal("expected unsupported uninstall target error")
		}
		assertNoHan(t, "uninstall unsupported target", renderErrToString(err))
	}

	// 10. State & fsutil sentinel errors (dynamic Error() + errors.Is compatibility)
	{
		assertNoHan(t, "state.ErrCorruptState", state.ErrCorruptState.Error())
		assertNoHan(t, "state.ErrFutureSchemaVersion", state.ErrFutureSchemaVersion.Error())
		fErr := &state.FutureSchemaError{SchemaVersion: 99, ToolVersion: "9.9.9", AppHome: t.TempDir()}
		if !errors.Is(fErr, state.ErrFutureSchemaVersion) {
			t.Fatal("FutureSchemaError must satisfy errors.Is(ErrFutureSchemaVersion)")
		}
		assertNoHan(t, "state.FutureSchemaError", fErr.Error())
		assertNoHan(t, "fsutil.ErrContainmentViolation", fsutil.ErrContainmentViolation.Error())
		assertNoHan(t, "fsutil.ErrAlreadyRunning", fsutil.ErrAlreadyRunning.Error())
	}

	// 11. EN redaction placeholders, Claude Bearer UI prose, and sensitive CLI flag errors must contain zero Han characters
	{
		bearerProse := "Validation uses the free /v1/messages/count_tokens endpoint (auto-detecting x-api-key and Bearer auth) without incurring chat charges."
		if got := redact.ScrubText(bearerProse); got != bearerProse {
			t.Fatalf("EN Bearer prose corrupted by ScrubText: %q", got)
		}
		assertNoHan(t, "EN ScrubText Bearer secret", redact.ScrubText("Authorization: Bearer sk-live-secret-999999"))
		assertNoHan(t, "EN MaskSecret empty", redact.MaskSecret(""))
		if _, err := cli.Parse([]string{"configure", "--sk-live-secret-1234567890"}); err == nil {
			t.Fatal("expected unknown secret-like flag error")
		} else {
			rendered := renderErrToString(err)
			assertNoHan(t, "EN secret-like unknown flag", rendered)
			if strings.Contains(rendered, "sk-live-secret-1234567890") {
				t.Fatalf("EN flag error leaked secret-like flag name:\n%s", rendered)
			}
		}
	}

	// 12. Batch 1-3 EN Zero-Han regression: official login (prepare-only & not-installed UserError),
	// and ExportDiagnosticBundle README.txt + [REDACTED] scrubbing.
	{
		eng, _, _ := newEnglishTestEngine(t, "", false)

		// Official login: not-installed error path (claude has no companion desktop app) & prepare-only conflict cleanup.
		if _, err := eng.RunOfficialLogin(context.Background(), engine.OfficialLoginOptions{
			AgentID:          "claude",
			SkipNetworkProbe: true,
		}); err == nil {
			t.Fatal("expected not-installed UserError for RunOfficialLogin")
		} else {
			assertNoHan(t, "EN login not-installed error", renderErrToString(err))
		}

		if err := os.MkdirAll(eng.AgentHomes["codex"], 0o755); err != nil {
			t.Fatalf("mkdir codex home: %v", err)
		}
		if err := os.WriteFile(filepath.Join(eng.AgentHomes["codex"], "config.toml"), []byte("model_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\nexperimental_bearer_token = \"sk-conflict-en-123456\"\nrequires_openai_auth = false\n"), 0o600); err != nil {
			t.Fatalf("write conflicting config.toml: %v", err)
		}
		loginRes, err := eng.RunOfficialLogin(context.Background(), engine.OfficialLoginOptions{
			AgentID:          "codex",
			PrepareOnly:      true,
			SkipNetworkProbe: true,
		})
		if err != nil {
			t.Fatalf("RunOfficialLogin(--prepare-only) EN failed: %v", err)
		}
		if !loginRes.CleanedConflict {
			t.Fatalf("expected CleanedConflict=true, got %+v", loginRes)
		}
		for i, w := range loginRes.Warnings {
			assertNoHan(t, "EN login warning", w)
			_ = i
		}

		// ExportDiagnosticBundle: verify EN README.txt & [REDACTED] log scrubbing.
		logsDir := filepath.Join(eng.AppHome, "logs")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			t.Fatalf("mkdir logs: %v", err)
		}
		secretVal := "sk-bundle-en-secret-999999"
		if err := os.WriteFile(filepath.Join(logsDir, "run-test.jsonl"), []byte(`{"msg":"Authorization: Bearer `+secretVal+`"}`+"\n"), 0o600); err != nil {
			t.Fatalf("write test log: %v", err)
		}
		bundleOut := filepath.Join(t.TempDir(), "diag-en.zip")
		eng.BundlePaths = &engine.BundlePathHooks{
			DesktopDirFn:  func() (string, error) { return filepath.Dir(bundleOut), nil },
			UserHomeDirFn: func() (string, error) { return filepath.Dir(bundleOut), nil },
			CwdFn:         func() (string, error) { return filepath.Dir(bundleOut), nil },
			TempDirFn:     func() string { return filepath.Dir(bundleOut) },
		}
		gotBundle, err := eng.ExportDiagnosticBundle(context.Background(), engine.DoctorOptions{BundleOut: bundleOut})
		if err != nil {
			t.Fatalf("ExportDiagnosticBundle EN failed: %v", err)
		}
		zr, err := zip.OpenReader(gotBundle)
		if err != nil {
			t.Fatalf("open diagnostic bundle zip: %v", err)
		}
		defer zr.Close()
		var sawReadme, sawLog bool
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open zip entry %s: %v", f.Name, err)
			}
			raw, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read zip entry %s: %v", f.Name, err)
			}
			content := string(raw)
			if strings.Contains(content, secretVal) {
				t.Fatalf("bundle entry %s leaked secret %q", f.Name, secretVal)
			}
			if f.Name == "README.txt" {
				sawReadme = true
				assertNoHan(t, "EN bundle README.txt", content)
			}
			if strings.HasSuffix(f.Name, "run-test.jsonl") {
				sawLog = true
				assertNoHan(t, "EN bundle run-test.jsonl", content)
				if !strings.Contains(content, "[REDACTED]") {
					t.Fatalf("expected [REDACTED] in EN bundle log, got:\n%s", content)
				}
			}
		}
		if !sawReadme || !sawLog {
			t.Fatalf("expected README.txt (%v) and run-test.jsonl (%v) in EN diagnostic bundle", sawReadme, sawLog)
		}
	}

	// 13. Model Link & Protocol Audit (AuditModelDirect): verify zero Han in AuditReport JSON and UI output.
	{
		eng, out, errOut := newEnglishTestEngine(t, "", false)
		auditSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			bodyStr := string(raw)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(bodyStr, "confirm_channel") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "completed",
					"output": []map[string]any{{"type": "function_call", "name": "confirm_channel", "arguments": `{"code":"AO-EN0001"}`}},
					"usage":  map[string]any{"input_tokens": 20, "output_tokens": 10, "total_tokens": 30},
				})
				return
			}
			txt := "OK"
			if strings.Contains(bodyStr, "pelican riding a bicycle") {
				txt = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><circle cx="50" cy="50" r="20"/></svg>`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
				"usage":  map[string]any{"input_tokens": 20, "output_tokens": 10, "total_tokens": 30},
			})
		}))
		defer auditSrv.Close()
		eng.HTTPClient = auditSrv.Client()
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		eng.ProxyOverride = &direct

		rep, err := eng.AuditModelDirect(context.Background(), engine.AuditModelOptions{
			Agent:   "codex",
			BaseURL: auditSrv.URL + "/v1",
			APIKey:  "sk-en-audit-test-12345678",
			Model:   "gpt-5-mini",
		})
		if err != nil {
			t.Fatalf("AuditModelDirect EN failed: %v", err)
		}
		repJSON, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("marshal AuditReport: %v", err)
		}
		assertNoHan(t, "EN AuditModelDirect report JSON", string(repJSON))
		assertNoHan(t, "EN AuditModelDirect UI output", out.String()+errOut.String())
	}
}
