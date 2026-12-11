package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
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

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
	})
	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault manual skip failed: %v", err)
	}

	// Self-configure skip must NOT create codexHome or write any files.
	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("self-configure skip must not create codexHome: %v", err)
	}
	got := out.String()
	for _, want := range []string{"自行配置（跳过）", "已跳过自动配置", filepath.Join(codexHome, "config.toml")} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in output:\n%s", want, got)
		}
	}
}

func TestParseComponentSelectionMultiSelect(t *testing.T) {
	comps := []InstallComponentInfo{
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

func TestConfigureDirectWritesConfigAndRedactsSecret(t *testing.T) {
	secretKey := "sk-direct-gui-secret-9999888877"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})

	res, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		APIKey:  secretKey,
	})
	if err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if res == nil || len(res.WrittenPaths) == 0 {
		t.Fatalf("expected written paths, got %+v", res)
	}
	if strings.Contains(out.String(), secretKey) || strings.Contains(errOut.String(), secretKey) {
		t.Fatalf("ConfigureDirect leaked plaintext secret in UI output")
	}
}

func TestConfigureDirectReusesSavedKeyOnlyForSameBaseURL(t *testing.T) {
	savedKey := "sk-saved-reuse-secret-77889900"
	var seenAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"},{"id":"gpt-5.1-codex"}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})

	// 1. Initial save with explicit key.
	if _, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		APIKey:  savedKey,
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatalf("initial ConfigureDirect failed: %v", err)
	}

	// 2. Same BaseURL + new Model + empty APIKey => reuses savedKey cleanly.
	if _, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		Model:   "gpt-5.1-codex",
	}); err != nil {
		t.Fatalf("same-BaseURL empty-key ConfigureDirect failed: %v", err)
	}

	// 3. Different BaseURL + empty APIKey => MUST reject without probing new URL with old key.
	beforeCount := len(seenAuth)
	_, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://other.example.com/v1",
		Model:   "gpt-5.1-codex",
	})
	if err == nil || !strings.Contains(err.Error(), "更换接口地址") {
		t.Fatalf("expected BaseURL mismatch error when reusing empty key, got %v", err)
	}
	if len(seenAuth) != beforeCount {
		t.Fatalf("must not probe when BaseURL changed with empty key")
	}
	if strings.Contains(out.String(), savedKey) || strings.Contains(errOut.String(), savedKey) {
		t.Fatalf("reused secret leaked in UI output")
	}
}

func TestLaunchWorkspaceAndModularMenuChoice5(t *testing.T) {
	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var launched []WorkspaceLaunchRequest

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	lookOnlyCodex := func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
		if bin == "codex" {
			return filepath.Join(root, "codex.cmd"), "0.9.0", true
		}
		return "", "", false
	}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("5\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: lookOnlyCodex,
		}
		e.LaunchWorkspaceFn = func(req WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		}
	})

	// 1. Direct LaunchWorkspace with empty agentID auto-picks the sole installed agent (codex).
	dir, err := eng.LaunchWorkspace(context.Background(), "")
	if err != nil {
		t.Fatalf("LaunchWorkspace('') failed: %v", err)
	}
	wantDir := filepath.Join(desktopDir, DefaultWorkspaceFolderName)
	if dir != wantDir {
		t.Fatalf("workspaceDir = %q, want %q", dir, wantDir)
	}
	if _, statErr := os.Stat(wantDir); statErr != nil {
		t.Fatalf("expected workspace directory created: %v", statErr)
	}
	if len(launched) != 1 || launched[0].BinaryName != "codex" {
		t.Fatalf("unexpected launch requests: %+v", launched)
	}

	// 2. Explicit uninstalled agent (claude) returns clear UserError.
	if _, err := eng.LaunchWorkspace(context.Background(), "claude"); err == nil || !strings.Contains(err.Error(), "尚未安装") {
		t.Fatalf("expected uninstalled error for claude, got %v", err)
	}

	// 3. Modular main menu choice [5] launches workspace for installed agent.
	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault menu choice 5 failed: %v", err)
	}
	if len(launched) != 2 {
		t.Fatalf("expected menu choice 5 to launch workspace, got %d launches", len(launched))
	}
	if !strings.Contains(out.String(), "打开终端") {
		t.Fatalf("expected menu output to contain 打开终端:\n%s", out.String())
	}
}

func TestTestConfigDirectInMemoryPreservesAuthModeAndNeverWritesDisk(t *testing.T) {
	claudeKey := "sk-ant-bearer-relay-99887766"
	var gotMessagesAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages/count_tokens":
			// Simulate Bearer-only third-party relay: reject x-api-key, accept Authorization: Bearer.
			if r.Header.Get("Authorization") == "Bearer "+claudeKey {
				_, _ = w.Write([]byte(`{"input_tokens":5}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/v1/messages":
			gotMessagesAuth = r.Header.Get("Authorization")
			if gotMessagesAuth != "Bearer "+claudeKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"你好"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	claudeHome := filepath.Join(root, "claude")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.5.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})

	res, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:   "claude",
		BaseURL: srv.URL,
		APIKey:  claudeKey,
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("TestConfigDirect failed: %v", err)
	}
	if res.AuthMode != "bearer" || gotMessagesAuth != "Bearer "+claudeKey {
		t.Fatalf("expected Bearer auth_mode propagated to live verify, got mode=%q header=%q", res.AuthMode, gotMessagesAuth)
	}
	if res.ReplyText != "你好" {
		t.Fatalf("expected ReplyText=你好, got %q", res.ReplyText)
	}
	// Must NEVER create claudeHome or write any config/backup files.
	if _, statErr := os.Stat(claudeHome); !os.IsNotExist(statErr) {
		t.Fatalf("TestConfigDirect must not write config directory: %v", statErr)
	}
	// Must NEVER print misleading "即将写入以下 ... 配置" preview or leak plaintext key.
	combined := out.String() + errOut.String()
	if strings.Contains(combined, "即将写入以下") {
		t.Fatalf("TestConfigDirect must suppress write-preview output:\n%s", combined)
	}
	if strings.Contains(combined, claudeKey) {
		t.Fatalf("TestConfigDirect leaked plaintext key")
	}
}

func TestLaunchClientDispatchesDesktopApp(t *testing.T) {
	var launchedLoc string
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.5.0-test"
		e.DetectOpts = &detect.Options{OSOverride: &win11}
		e.LaunchAppFn = func(_ context.Context, loc string) error {
			launchedLoc = loc
			return nil
		}
	})
	if _, err := eng.LaunchClient(context.Background(), "codex", catalog.ComponentCodexApp); err == nil || !strings.Contains(err.Error(), "尚未安装") {
		t.Fatalf("expected uninstalled error for codex-app, got %v", err)
	}
	// Inject installed Codex App location and verify LaunchClient dispatches LaunchAppFn.
	wantLoc := `Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)`
	eng.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
		if id == catalog.ComponentCodexApp {
			return ComponentProbeResult{ID: id, Installed: true, Version: "1.2.3.0", Location: wantLoc}, true
		}
		return ComponentProbeResult{}, false
	}
	gotTarget, err := eng.LaunchClient(context.Background(), "codex", catalog.ComponentCodexApp)
	if err != nil {
		t.Fatalf("LaunchClient(codex, codex-app) failed: %v", err)
	}
	if gotTarget != wantLoc || launchedLoc != wantLoc {
		t.Fatalf("LaunchClient target=%q launched=%q, want %q", gotTarget, launchedLoc, wantLoc)
	}
}

func TestTestConfigDirectTwoPhaseZeroBalanceAndModelScope(t *testing.T) {
	oldKey := "sk-old-relay-secret-11112222"
	newKey := "sk-new-relay-secret-33334444"

	// Relay 1: saved provider whose /models lists 35 models, /responses preflight passes,
	// and live chat returns HTTP 402 insufficient_quota (zero balance).
	relay1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+oldKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			var b strings.Builder
			b.WriteString(`{"data":[{"id":"gpt-4o"},{"id":"gpt-5.4"},{"id":"text-embedding-3-large"}`)
			for i := 1; i <= 32; i++ {
				b.WriteString(`,"dummy"`)
			}
			// Build valid JSON with 35 model objects.
			b.Reset()
			b.WriteString(`{"data":[{"id":"gpt-4o"},{"id":"gpt-5.4"},{"id":"text-embedding-3-large"}`)
			for i := 1; i <= 32; i++ {
				b.WriteString(`,{"id":"custom-model-` + string(rune('a'+(i%26))) + `-` + string(rune('0'+(i%10))) + `"}`)
			}
			b.WriteString(`]}`)
			_, _ = w.Write([]byte(b.String()))
		case "/v1/responses":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasInput := body["input"]; !hasInput {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota: account balance is 0 ` + oldKey + `"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer relay1.Close()

	// Relay 2: brand new provider that ONLY supports "gpt-5.4-codex" (rejects saved "custom-saved-model").
	var relay2TestedModel string
	relay2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+newKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			m, _ := body["model"].(string)
			if m != "gpt-5.4-codex" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"model not found: ` + m + `"}}`))
				return
			}
			if _, hasInput := body["input"]; !hasInput {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			relay2TestedModel = m
			_, _ = w.Write([]byte(`{"id":"resp_ok","output_text":"你好"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer relay2.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: relay1.URL + "/v1",
		APIKey:  oldKey,
		Model:   "custom-saved-model",
	}); err != nil {
		t.Fatalf("seed saved codex config: %v", err)
	}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.5.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = relay1.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})

	// 1. Reusing saved config (empty BaseURL & APIKey): inherits saved cur.Model, returns
	//    two-phase half-pass diagnosis on 402 with ranked models capped at 30 and scrubbed error.
	res1, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{Agent: "codex"})
	if err != nil {
		t.Fatalf("TestConfigDirect (saved 402) returned error instead of half-pass result: %v", err)
	}
	if !res1.GatewayOK || res1.ChatOK || res1.ChatStatusCode != http.StatusPaymentRequired || !res1.QuotaLikely {
		t.Fatalf("unexpected 402 half-pass result: %+v", res1)
	}
	if res1.TestedModel != "custom-saved-model" {
		t.Fatalf("expected saved cur.Model reused when testing saved config, got %q", res1.TestedModel)
	}
	if res1.ModelCount != 35 || len(res1.Models) != 30 || res1.Models[0] != "gpt-5.4" {
		t.Fatalf("expected ranked models capped at 30 with gpt-5.4 first and ModelCount=35, got count=%d len=%d first=%q", res1.ModelCount, len(res1.Models), res1.Models[0])
	}
	if strings.Contains(res1.ChatError, oldKey) || strings.Contains(out.String(), oldKey) {
		t.Fatalf("secret leaked in half-pass ChatError or output")
	}

	// 2. Switching to a brand-new BaseURL (with typo endpoint tail) + new APIKey and empty Model:
	//    MUST NOT inherit old "custom-saved-model", auto-picks "gpt-5.4-codex", and marks URLCorrected=true.
	res2, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: relay2.URL + "/v1/chat/completions",
		APIKey:  newKey,
	})
	if err != nil {
		t.Fatalf("TestConfigDirect (new provider) failed: %v", err)
	}
	if !res2.GatewayOK || !res2.ChatOK || !res2.URLCorrected || res2.BaseURL != relay2.URL+"/v1" {
		t.Fatalf("unexpected new-provider result: %+v", res2)
	}
	if relay2TestedModel != "gpt-5.4-codex" || res2.TestedModel != "gpt-5.4-codex" {
		t.Fatalf("expected new provider to auto-pick gpt-5.4-codex (not inherit old model), got %q", relay2TestedModel)
	}
}

func TestCLISymmetryEmptyKeyReuseAndMenuDesktopLaunch(t *testing.T) {
	savedKey := "sk-cli-reuse-symmetry-1234567890"
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/models":
			if seenAuth != "Bearer "+savedKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"},{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			if seenAuth != "Bearer "+savedKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	appHome := filepath.Join(root, "app")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  savedKey,
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	// 1. CLI `configure --yes --model gpt-5.4-codex` without API key reuses saved key & BaseURL.
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.6.0-test"
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{
		Agent: "codex",
		Model: "gpt-5.4-codex",
		Yes:   true,
	}); err != nil {
		t.Fatalf("RunConfigure empty-key model switch failed: %v", err)
	}
	gotCfg, err := codex.NewCodexWriter(codexHome).ReadCurrent()
	if err != nil || gotCfg.Model != "gpt-5.4-codex" || gotCfg.APIKey != savedKey {
		t.Fatalf("expected updated model with reused key, got cfg=%+v err=%v", gotCfg, err)
	}
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://changed-relay.example.com/v1",
		Yes:     true,
	}); err == nil || !strings.Contains(err.Error(), "已更换接口地址") {
		t.Fatalf("expected BaseURL-change empty-key rejection, got %v", err)
	}

	// 2. Interactive menu workspace option [5] can launch installed desktop app (Codex App).
	var launchedApp string
	var menuOut, menuErr bytes.Buffer
	menuPrinter := ui.NewPrinter(strings.NewReader("5\n0\n"), &menuOut, &menuErr)
	menuPrinter.IsTTYFunc = func() bool { return true }
	codexAppAdapter := &codex.AppAdapter{
		FileCandidatesFn: func() []string { return nil },
		DetectAppxFn: func(context.Context) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{PackageFullName: "OpenAI.Codex_1.0", PackageName: "OpenAI.Codex", ArchVersion: "1.0"}, true
		},
	}
	reg := agent.NewRegistry(codex.NewCLI(), codexAppAdapter)
	engApp := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.6.0-test"
		e.UI = menuPrinter
		e.Registry = reg
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.ProxyOverride = &direct
		e.ProbeComponentFn = func(_ context.Context, id string) (ComponentProbeResult, bool) {
			if id == catalog.ComponentCodexApp {
				return ComponentProbeResult{ID: id, Installed: true, Version: "1.0", Location: `C:\Apps\Codex.exe`}, true
			}
			return ComponentProbeResult{}, false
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
	if err := engApp.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault menu desktop launch failed: %v", err)
	}
	if launchedApp != `C:\Apps\Codex.exe` {
		t.Fatalf("expected Codex App launched via menu [5], got %q (out=%s)", launchedApp, menuOut.String())
	}

	// 3. syncDiscoveredAgentsIntoState does not re-inject uninstalled CLI when sibling target owns backup.
	sharedState := state.New("v0.6.0-test")
	tgApp := sharedState.EnsureTarget(catalog.ComponentCodexApp)
	tgApp.AuthScope = catalog.AuthScopeCodex
	tgApp.ManagedInstall = true
	backupDir := filepath.Join(codexHome, ".agent-onboard-backup")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, config.ManifestFile), []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	engApp.syncDiscoveredAgentsIntoState(sharedState)
	if sharedState.Targets[catalog.ComponentCodexCLI] != nil {
		t.Fatalf("expected uninstalled codex-cli not re-injected when codex-app owns backup, got %+v", sharedState.Targets[catalog.ComponentCodexCLI])
	}
}
