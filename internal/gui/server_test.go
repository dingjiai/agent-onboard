package gui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/launch"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func newTestGUIServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")
	agyHome := filepath.Join(root, "antigravity")
	t.Cleanup(antigravity.SetTestHooks(
		func(string) bool { return false },
		func(string) (string, bool) { return "", false },
	))

	mockMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(mockMirror.Close)

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true

	eng := &engine.Engine{
		Version:  "0.5.0-test",
		UI:       ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry: agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI(), antigravity.NewCLI()),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex":       codexHome,
			"claude":      claudeHome,
			"antigravity": agyHome,
		},
		HTTPClient:    mockMirror.Client(),
		ProxyOverride: &direct,
		LookupEnvFn:   os.Getenv,
		WorkspacePaths: &engine.WorkspacePathHooks{
			DesktopDirFn:  func() (string, error) { return filepath.Join(root, "Desktop"), nil },
			UserHomeDirFn: func() (string, error) { return root, nil },
		},
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: mockMirror.URL,
			HTTPClient:     mockMirror.Client(),
			OSOverride:     &win11,
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	srv, err := NewServer(Options{
		Engine:              eng,
		NoOpen:              true,
		IdleShutdownTimeout: 0,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
	})
	go func() { _ = srv.Serve(ctx) }()
	time.Sleep(30 * time.Millisecond)

	return srv, mockMirror.URL, codexHome
}

func TestGUISecurityAuthAndHostOriginGuards(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Unauthenticated /api/inspect must fail with 401.
	resp, err := client.Get(srv.BaseURL() + "/api/inspect")
	if err != nil {
		t.Fatalf("unauth GET /api/inspect: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp.StatusCode)
	}

	// 2. Host header mismatch (DNS rebinding) must fail with 403.
	reqHost, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqHost.Host = "evil.example.com"
	reqHost.Header.Set(sessionHeaderName, srv.Token())
	respHost, err := client.Do(reqHost)
	if err != nil {
		t.Fatalf("bad host request: %v", err)
	}
	respHost.Body.Close()
	if respHost.StatusCode != http.StatusForbidden {
		t.Fatalf("bad host status = %d, want 403", respHost.StatusCode)
	}

	// 3. Cross-origin POST with valid cookie must fail with 403.
	reqCSRF, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/heartbeat", strings.NewReader(`{}`))
	reqCSRF.Header.Set("Origin", "https://attacker.example")
	reqCSRF.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.Token()})
	respCSRF, err := client.Do(reqCSRF)
	if err != nil {
		t.Fatalf("csrf request: %v", err)
	}
	respCSRF.Body.Close()
	if respCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("csrf status = %d, want 403", respCSRF.StatusCode)
	}

	// 4. One-time nonce bootstrap redirects (303) to / and sets HttpOnly SameSite=Strict cookie; replay & ?token= fail.
	bootURL := srv.URL()
	if !strings.Contains(bootURL, "/?nonce=") || strings.Contains(bootURL, srv.Token()) {
		t.Fatalf("bootstrap URL must carry nonce only, got %q", bootURL)
	}
	respBoot, err := client.Get(bootURL)
	if err != nil {
		t.Fatalf("nonce bootstrap: %v", err)
	}
	respBoot.Body.Close()
	if respBoot.StatusCode != http.StatusSeeOther {
		t.Fatalf("bootstrap status = %d, want 303", respBoot.StatusCode)
	}
	if csp := respBoot.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("missing or weak CSP header: %q", csp)
	}
	if len(respBoot.Cookies()) == 0 || respBoot.Cookies()[0].Name != sessionCookieName || !respBoot.Cookies()[0].HttpOnly || respBoot.Cookies()[0].SameSite != http.SameSiteStrictMode || respBoot.Cookies()[0].Value != srv.Token() {
		t.Fatalf("expected HttpOnly SameSite=Strict session cookie matching token, got %+v", respBoot.Cookies())
	}
	respReplay, err := client.Get(bootURL)
	if err != nil {
		t.Fatalf("nonce replay: %v", err)
	}
	respReplay.Body.Close()
	if respReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed nonce status = %d, want 401", respReplay.StatusCode)
	}
	respLegacyTok, err := client.Get(srv.BaseURL() + "/?token=" + srv.Token())
	if err != nil {
		t.Fatalf("legacy ?token= request: %v", err)
	}
	respLegacyTok.Body.Close()
	if respLegacyTok.StatusCode != http.StatusUnauthorized {
		t.Fatalf("legacy ?token= status = %d, want 401", respLegacyTok.StatusCode)
	}

	// 5. OpenBrowser error text containing session token or nonce must be scrubbed.
	srvErr, err := NewServer(Options{
		Engine: srv.eng,
		OpenBrowser: func(u string) (func(), error) {
			return nil, fmt.Errorf("failed launching %s with token=%s", u, srv.Token())
		},
		IdleShutdownTimeout: 0,
	})
	if err != nil {
		t.Fatalf("NewServer(openErr): %v", err)
	}
	defer func() { _ = srvErr.Close() }()
	openErr := srvErr.Serve(context.Background())
	if openErr == nil {
		t.Fatal("expected Serve error when OpenBrowser fails")
	}
	if strings.Contains(openErr.Error(), srvErr.Token()) || strings.Contains(openErr.Error(), srvErr.nonce) || strings.Contains(openErr.Error(), srv.Token()) {
		t.Fatalf("Serve error leaked session secret: %v", openErr)
	}
}

func TestGUIInspectAndConfigureNoSecretLeak(t *testing.T) {
	srv, mockURL, _ := newTestGUIServer(t)
	client := &http.Client{}
	var mirrorCalls, diskChecks atomic.Int32
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		return engine.ComponentProbeResult{ID: id}, true
	}
	srv.eng.DetectOpts.FreeDiskFn = func(string) (uint64, error) {
		diskChecks.Add(1)
		return 40 << 30, nil
	}
	srv.eng.NpmRegistry = mockURL
	srv.eng.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mirrorCalls.Add(1)
		if !strings.HasPrefix(req.URL.String(), mockURL+"/") && req.URL.String() != mockURL {
			return nil, errors.New("unexpected non-local request")
		}
		return http.DefaultTransport.RoundTrip(req)
	})}
	srv.eng.DetectOpts.HTTPClient = srv.eng.HTTPClient

	secretKey := "sk-gui-test-secret-000111222333"
	inspect := func(query string) *engine.DeviceSummary {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect"+query, nil)
		req.Header.Set(sessionHeaderName, srv.Token())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || bytes.Contains(body, []byte(secretKey)) {
			t.Fatal("inspect response unreadable or contains secret")
		}
		var result struct {
			OK      bool                  `json:"ok"`
			Summary *engine.DeviceSummary `json:"summary"`
		}
		if err := json.Unmarshal(body, &result); err != nil || !result.OK || result.Summary == nil {
			t.Fatalf("invalid inspect response: %v", err)
		}
		return result.Summary
	}
	if summary := inspect(""); len(summary.CoreItems) != 7 || mirrorCalls.Load() != 0 || diskChecks.Load() != 0 {
		t.Fatalf("startup: core=%d mirror=%d disk=%d", len(summary.CoreItems), mirrorCalls.Load(), diskChecks.Load())
	}

	// 2. Authenticated /api/configure writes config and NEVER echoes the secret in HTTP response or SSE logs.
	payload, _ := json.Marshal(map[string]any{
		"target_id": "codex-cli",
		"base_url":  mockURL + "/v1",
		"api_key":   secretKey,
	})
	reqCfg, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/configure", bytes.NewReader(payload))
	reqCfg.Header.Set(sessionHeaderName, srv.Token())
	reqCfg.Header.Set("Origin", srv.BaseURL())
	respCfg, err := client.Do(reqCfg)
	if err != nil {
		t.Fatalf("POST /api/configure: %v", err)
	}
	bodyBytes, _ := io.ReadAll(respCfg.Body)
	respCfg.Body.Close()
	if strings.Contains(string(bodyBytes), secretKey) {
		t.Fatalf("configure response leaked secret!")
	}
	var cfgRes map[string]any
	if err := json.Unmarshal(bodyBytes, &cfgRes); err != nil || cfgRes["ok"] != true {
		t.Fatalf("unexpected configure response: %s", string(bodyBytes))
	}

	refreshed := inspect("")
	var shared int
	for _, target := range refreshed.Targets {
		if target.AuthScope == "codex" && target.KeyConfigured && target.BaseURL == mockURL+"/v1" && target.ConfigExists {
			shared++
		}
	}
	if shared != 2 || mirrorCalls.Load() != 0 || diskChecks.Load() != 0 {
		t.Fatalf("after save: shared=%d mirror=%d disk=%d", shared, mirrorCalls.Load(), diskChecks.Load())
	}
	report := inspect("?diagnostics=1")
	var hasMirror bool
	for _, item := range report.AdvancedItems {
		if item.ID == detect.CheckIDMirror {
			hasMirror = true
		}
	}
	if !hasMirror || mirrorCalls.Load() != 1 || diskChecks.Load() == 0 {
		t.Fatalf("diagnostics: hasMirror=%t mirror=%d disk=%d", hasMirror, mirrorCalls.Load(), diskChecks.Load())
	}

	// 3. Check logHub history contains zero plaintext secret.
	_, history := srv.hub.Subscribe()
	for _, line := range history {
		if strings.Contains(line, secretKey) {
			t.Fatalf("logHub leaked secret in line: %s", line)
		}
	}
}

func TestConfigureSavesOfflineVerbatimWithoutHTTP(t *testing.T) {
	var outboundCalls atomic.Int32
	blockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			outboundCalls.Add(1)
			return nil, fmt.Errorf("unexpected outbound HTTP during offline save: %s", req.URL)
		}),
	}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	eng := &engine.Engine{
		Version:       "0.2.0-test",
		AppHome:       appHome,
		UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:      agent.NewRegistry(codex.New(), claude.New()),
		HTTPClient:    blockClient,
		ProxyOverride: &direct,
	}
	eng.SetAgentHome("codex", codexHome)
	eng.SetAgentHome("claude", claudeHome)
	srv, err := NewServer(Options{Engine: eng, NoOpen: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	post := func(path, body string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Host = srv.boundAddr
		rec := httptest.NewRecorder()
		srv.httpServer.Handler.ServeHTTP(rec, req)
		return rec.Body.String()
	}

	// 1. Offline save preserves custom paths with and without /v1 verbatim with zero outbound HTTP.
	body1 := post("/api/configure", `{"target_id":"codex-cli","base_url":"http://8.8.8.8/custom","api_key":"sk-1234567890"}`)
	if !strings.Contains(body1, `"ok":true`) || !strings.Contains(body1, `"http://8.8.8.8/custom"`) {
		t.Fatalf("/api/configure codex without /v1 expected verbatim ok, got %s", body1)
	}
	body2 := post("/api/configure", `{"target_id":"claude-cli","base_url":"https://relay.example.com/custom/v1","api_key":"sk-ant-1234567890"}`)
	if !strings.Contains(body2, `"ok":true`) || !strings.Contains(body2, `"https://relay.example.com/custom/v1"`) {
		t.Fatalf("/api/configure claude with /v1 expected verbatim ok, got %s", body2)
	}
	if outboundCalls.Load() != 0 {
		t.Fatalf("offline /api/configure triggered %d outbound HTTP calls", outboundCalls.Load())
	}
	rawClaude, err := os.ReadFile(filepath.Join(claudeHome, "settings.json"))
	if err != nil {
		t.Fatalf("read claude settings.json: %v", err)
	}
	if strings.Contains(string(rawClaude), "CLAUDE_CODE_GIT_BASH_PATH") {
		t.Fatalf("/api/configure must never write CLAUDE_CODE_GIT_BASH_PATH: %s", string(rawClaude))
	}

	// 2. Active probe (/api/test) tries /custom -> /custom/v1 in memory and leaves all disk files untouched on both pass & fail.
	codexBefore, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	vaultBefore, _ := os.ReadFile(filepath.Join(appHome, "profiles", "codex.json"))
	stateBefore, _ := os.ReadFile(filepath.Join(appHome, "state.json"))

	var failProbe atomic.Bool
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failProbe.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid_api_key"}}`))
			return
		}
		switch r.URL.Path {
		case "/custom/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
		case "/custom/v1/responses":
			_, _ = w.Write([]byte(`{"output_text":"你好"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockAPI.Close()
	eng.HTTPClient = mockAPI.Client()

	testOK := post("/api/test", fmt.Sprintf(`{"target_id":"codex-cli","base_url":"%s/custom","api_key":"sk-ephemeral-gui-test","model":"gpt-5.4"}`, mockAPI.URL))
	if !strings.Contains(testOK, `"ok":true`) || !strings.Contains(testOK, `"chat_ok":true`) || !strings.Contains(testOK, `"url_corrected":true`) {
		t.Fatalf("/api/test expected in-memory pass with url_corrected, got %s", testOK)
	}
	failProbe.Store(true)
	testFail := post("/api/test", fmt.Sprintf(`{"target_id":"codex-cli","base_url":"%s/custom","api_key":"sk-ephemeral-gui-bad","model":"gpt-5.4"}`, mockAPI.URL))
	if !strings.Contains(testFail, `"ok":false`) {
		t.Fatalf("/api/test expected ok:false on 401, got %s", testFail)
	}

	codexAfter, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	vaultAfter, _ := os.ReadFile(filepath.Join(appHome, "profiles", "codex.json"))
	stateAfter, _ := os.ReadFile(filepath.Join(appHome, "state.json"))
	if string(codexAfter) != string(codexBefore) || string(vaultAfter) != string(vaultBefore) || string(stateAfter) != string(stateBefore) {
		t.Fatalf("/api/test mutated disk files (codex/vault/state changed)")
	}
}

type testMemPathStore struct{ val string }

func (m *testMemPathStore) Get() (string, error)    { return m.val, nil }
func (m *testMemPathStore) Set(newVal string) error { m.val = newVal; return nil }

func TestGUIUninstallClientDoesNotExit(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	srv.eng.PathStore = &testMemPathStore{val: `C:\Windows\System32`}
	srv.eng.DeferredSelfDeleteFn = func(string, string, string) error { return nil }

	// Seed state with two managed targets (codex-cli + claude-cli).
	managedCodexDir := agent.ManagedInstallDir(srv.eng.AppHome, codex.ManagedSubdir)
	if err := os.MkdirAll(managedCodexDir, 0o755); err != nil {
		t.Fatalf("mkdir managed codex dir: %v", err)
	}
	st := state.New("0.5.0-test")
	codexTG := st.EnsureTarget("codex-cli")
	codexTG.ManagedInstall, codexTG.InstallDir = true, managedCodexDir
	st.EnsureTarget("claude-cli").ManagedInstall = true
	if err := state.Save(srv.eng.AppHome, st); err != nil {
		t.Fatalf("state.Save: %v", err)
	}
	codexLoc := filepath.Join(managedCodexDir, "codex.cmd")
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		_, err := os.Stat(managedCodexDir)
		return engine.ComponentProbeResult{ID: id, Installed: id == catalog.ComponentCodexCLI && err == nil, Managed: true, Version: "0.25.0", Location: codexLoc}, true
	}
	srv.rememberInventory(&engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{
		catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Installed: true, Managed: true, Version: "0.25.0", Location: codexLoc},
	}})

	client := &http.Client{}
	postUninstall := func(body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/uninstall", strings.NewReader(body))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST /api/uninstall (%s): %v", body, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode uninstall response: %v", err)
		}
		return out
	}

	// 1. Uninstalling one of two managed agents must NOT trigger self_exit.
	res1 := postUninstall(fmt.Sprintf(`{"target_id":"codex-cli","inventory_id":%d}`, srv.inventoryID))
	if res1["ok"] != true {
		t.Fatalf("first uninstall failed: %+v", res1)
	}
	if res1["self_exit"] == true {
		t.Fatalf("unexpected self_exit=true when another managed agent remains: %+v", res1)
	}
}

func TestGUIBackgroundAutoUpdateAndHotRestart(t *testing.T) {
	t.Setenv(envNoAutoUpdate, "")
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	exeDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exeName := "agent-onboard"
	if runtime.GOOS == "windows" {
		exeName = "agent-onboard.exe"
	}
	fakeExe := filepath.Join(exeDir, exeName)
	if err := os.WriteFile(fakeExe, []byte("old-exe-v0.1.8"), 0o755); err != nil {
		t.Fatal(err)
	}

	newPayload := []byte("new-exe-v0.2.0")
	sum := sha256.Sum256(newPayload)
	newSHA := hex.EncodeToString(sum[:])

	var downloads atomic.Int32
	var invalidManifest atomic.Bool
	var updateSrvURL string
	updateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			if invalidManifest.Load() {
				_, _ = w.Write([]byte(`{"version":"invalid"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(selfupdate.Manifest{
				Version: "v0.2.0",
				Artifacts: map[string]selfupdate.Artifact{
					runtime.GOOS + "/" + runtime.GOARCH: {
						URL:    updateSrvURL + "/new.bin",
						SHA256: newSHA,
					},
				},
			})
		case "/new.bin":
			downloads.Add(1)
			_, _ = w.Write(newPayload)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer updateSrv.Close()
	updateSrvURL = updateSrv.URL

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true

	eng := &engine.Engine{
		Version:           "0.1.8",
		UI:                ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:          agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI()),
		AppHome:           appHome,
		UpdateManifestURL: updateSrv.URL + "/manifest.json",
		AllowLoopbackHTTP: true,
		HTTPClient:        updateSrv.Client(),
		ProxyOverride:     &direct,
		ExePathFn:         func() (string, error) { return fakeExe, nil },
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     filepath.Join(root, "codex"),
			MirrorCheckURL: updateSrv.URL,
			HTTPClient:     updateSrv.Client(),
			OSOverride:     &win11,
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	enableAuto := true
	type spawnCall struct {
		exe    string
		x, y   int
		hasPos bool
	}
	spawnCh := make(chan spawnCall, 1)

	srv, err := NewServer(Options{
		Engine:              eng,
		NoOpen:              true,
		IdleShutdownTimeout: 0,
		EnableAutoUpdate:    &enableAuto,
		AutoUpdateDelay:     -1,
		RestartSpawner: func(exePath string, x, y int, hasPos bool) error {
			spawnCh <- spawnCall{exe: exePath, x: x, y: y, hasPos: hasPos}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = srv.Close()
	}()
	events, _ := srv.hub.Subscribe()
	defer srv.hub.Unsubscribe(events)
	go func() { _ = srv.Serve(ctx) }()
	select {
	case event := <-events:
		data, ok := event.Data.(map[string]any)
		if !ok || event.Event != "self_update" || data["version"] != "v0.2.0" || data["ready"] != false || downloads.Load() != 0 {
			t.Fatalf("background check: event=%+v downloads=%d", event, downloads.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no background update notification")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	update := func(body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/update", strings.NewReader(body))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	invalidManifest.Store(true)
	if out := update(`{}`); out["ok"] != false || out["error"] == nil {
		t.Fatalf("invalid manifest must not be reported as current: %+v", out)
	}
	invalidManifest.Store(false)
	if out := update(`{}`); out["self_update_available"] != "v0.2.0" || downloads.Load() != 0 {
		t.Fatalf("manual check: %+v downloads=%d", out, downloads.Load())
	}
	for range 2 {
		if out := update(`{"download":true}`); out["self_update_ready"] != "v0.2.0" || downloads.Load() != 1 {
			t.Fatalf("explicit download: %+v downloads=%d", out, downloads.Load())
		}
	}

	// Verify /api/heartbeat returns current version.
	hbReq, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/heartbeat", nil)
	hbReq.Header.Set(sessionHeaderName, srv.Token())
	hbReq.Header.Set("Origin", srv.BaseURL())
	hbResp, err := client.Do(hbReq)
	if err != nil {
		t.Fatalf("POST /api/heartbeat: %v", err)
	}
	var hbOut map[string]any
	_ = json.NewDecoder(hbResp.Body).Decode(&hbOut)
	_ = hbResp.Body.Close()
	if hbOut["version"] != "0.1.8" {
		t.Fatalf("expected heartbeat version=0.1.8, got %+v", hbOut)
	}

	// Trigger POST /api/update/restart and verify binary swap + spawner handoff + profile preserved.
	rstReq, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/update/restart", strings.NewReader(`{}`))
	rstReq.Header.Set(sessionHeaderName, srv.Token())
	rstReq.Header.Set("Origin", srv.BaseURL())
	rstResp, err := client.Do(rstReq)
	if err != nil {
		t.Fatalf("POST /api/update/restart: %v", err)
	}
	var rstOut map[string]any
	_ = json.NewDecoder(rstResp.Body).Decode(&rstOut)
	_ = rstResp.Body.Close()
	if rstOut["ok"] != true || rstOut["reloading"] != true {
		t.Fatalf("expected ok=true reloading=true, got %+v", rstOut)
	}

	select {
	case sc := <-spawnCh:
		if !fsutil.SamePath(sc.exe, fakeExe) || sc.hasPos {
			t.Fatalf("unexpected restart spawn handoff: %+v (want exe=%s hasPos=false)", sc, fakeExe)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RestartSpawner")
	}

	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newPayload) || downloads.Load() != 1 {
		t.Fatalf("expected fakeExe replaced with new payload, got %q", got)
	}
}

func TestGUIWorkspaceTestAndConfigureEndpoints(t *testing.T) {
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		case "/v1/responses":
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"input"`) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_ok","object":"response","output_text":"pong"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mockAPI.Close()

	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	_ = os.MkdirAll(desktopDir, 0o755)
	codexHome := filepath.Join(root, "codex")
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	var launched []engine.WorkspaceLaunchRequest

	eng := &engine.Engine{
		Version:  "0.5.0-test",
		UI:       ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry: agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI()),
		AppHome:  filepath.Join(root, "app"),
		AgentHomes: map[string]string{
			"codex": codexHome,
		},
		HTTPClient:    mockAPI.Client(),
		ProxyOverride: &direct,
		WorkspacePaths: &engine.WorkspacePathHooks{
			DesktopDirFn: func() (string, error) { return desktopDir, nil },
		},
		DetectOpts: &detect.Options{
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
		},
		LaunchWorkspaceFn: func(req engine.WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		},
	}

	srv, err := NewServer(Options{Engine: eng, NoOpen: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); _ = srv.Close() }()
	go func() { _ = srv.Serve(ctx) }()
	time.Sleep(30 * time.Millisecond)

	postJSON := func(path string, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+path, strings.NewReader(body))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// 1. POST /api/workspace launches desktop AI-Workspace terminal.
	wsOut := postJSON("/api/workspace", `{"target_id":"codex-cli"}`)
	if wsOut["ok"] != true || wsOut["workspace_dir"] != filepath.Join(desktopDir, engine.DefaultWorkspaceFolderName) {
		t.Fatalf("unexpected /api/workspace response: %+v", wsOut)
	}
	if len(launched) != 1 || launched[0].BinaryName != "codex" {
		t.Fatalf("unexpected workspace launches: %+v", launched)
	}

	// 1b. POST /api/test runs pure in-memory connectivity + live chat check without writing files.
	testOut := postJSON("/api/test", `{"target_id":"codex-cli","base_url":"`+mockAPI.URL+`/v1","api_key":"sk-mem-only-123456"}`)
	if testOut["ok"] != true || testOut["reply_text"] != "pong" {
		t.Fatalf("unexpected /api/test response: %+v", testOut)
	}
	if _, statErr := os.Stat(codexHome); !os.IsNotExist(statErr) {
		t.Fatalf("POST /api/test must NOT create codexHome on disk: %v", statErr)
	}

	// 2. POST /api/configure saves configuration atomically.
	cfgOK := postJSON("/api/configure", `{"target_id":"codex-cli","base_url":"`+mockAPI.URL+`/v1","api_key":"sk-verify-ok-123456"}`)
	if cfgOK["ok"] != true {
		t.Fatalf("expected /api/configure ok=true, got %+v", cfgOK)
	}

	// 3. GET /assets/basecoat.min.css is served offline without requiring session cookie.
	cssResp, err := http.Get(srv.BaseURL() + "/assets/basecoat.min.css")
	if err != nil {
		t.Fatalf("GET /assets/basecoat.min.css: %v", err)
	}
	cssBody, _ := io.ReadAll(cssResp.Body)
	cssResp.Body.Close()
	if cssResp.StatusCode != http.StatusOK || !strings.Contains(cssResp.Header.Get("Content-Type"), "text/css") || len(cssBody) < 1000 {
		t.Fatalf("unexpected basecoat css response: status=%d ct=%q len=%d", cssResp.StatusCode, cssResp.Header.Get("Content-Type"), len(cssBody))
	}
}

func TestSlowBackgroundAutoUpdateNeverBlocksInspectOrClose(t *testing.T) {
	releaseManifest := make(chan struct{})
	defer close(releaseManifest)

	slowManifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest.json" {
			select {
			case <-releaseManifest:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer slowManifest.Close()

	root := t.TempDir()
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true
	fakeExe := filepath.Join(root, "agent-onboard.exe")
	_ = os.WriteFile(fakeExe, []byte("exe"), 0o755)

	eng := &engine.Engine{
		Version:           "0.1.12",
		UI:                ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry:          agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI()),
		AppHome:           filepath.Join(root, "app"),
		AgentHomes:        map[string]string{"codex": filepath.Join(root, "codex"), "claude": filepath.Join(root, "claude")},
		HTTPClient:        slowManifest.Client(),
		ProxyOverride:     &direct,
		UpdateManifestURL: slowManifest.URL + "/manifest.json",
		AllowLoopbackHTTP: true,
		ExePathFn:         func() (string, error) { return fakeExe, nil },
		DetectOpts: &detect.Options{
			AppHome:        filepath.Join(root, "app"),
			TargetHome:     filepath.Join(root, "codex"),
			MirrorCheckURL: slowManifest.URL,
			HTTPClient:     slowManifest.Client(),
			OSOverride:     &win11,
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	enable := true
	srv, err := NewServer(Options{
		Engine:           eng,
		NoOpen:           true,
		EnableAutoUpdate: &enable,
		AutoUpdateDelay:  10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx) }()

	// Wait until background auto-update is in-flight against the stalled manifest server.
	time.Sleep(120 * time.Millisecond)

	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	req.Header.Set(sessionHeaderName, srv.Token())
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/inspect blocked during background auto-update: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/inspect status = %d, want 200", resp.StatusCode)
	}

	// 2. srv.Close() must cancel in-flight auto-update and return promptly without blocking.
	closeDone := make(chan error, 1)
	go func() { closeDone <- srv.Close() }()
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("srv.Close() deadlocked on in-flight background auto-update")
	}
}

func TestGUITestConfigTwoPhaseHalfPassAndURLCorrected(t *testing.T) {
	secret := "sk-gui-halfpass-secret-778899"
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota: balance 0"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	root := t.TempDir()
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	ok := true
	eng := &engine.Engine{
		Version:  "0.2.0-test",
		UI:       ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
		Registry: agent.NewRegistry(codex.New(), claude.New()),
		AppHome:  filepath.Join(root, "app"),
		AgentHomes: map[string]string{
			"codex":  filepath.Join(root, "codex"),
			"claude": filepath.Join(root, "claude"),
		},
		HTTPClient:    apiSrv.Client(),
		ProxyOverride: &direct,
		DetectOpts: &detect.Options{
			AppHome:        filepath.Join(root, "app"),
			TargetHome:     filepath.Join(root, "codex"),
			MirrorCheckURL: apiSrv.URL,
			HTTPClient:     apiSrv.Client(),
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride:  &direct,
			FreeDiskFn:     func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	disableAuto := false
	srv, err := NewServer(Options{
		Engine:           eng,
		NoOpen:           true,
		EnableAutoUpdate: &disableAuto,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = srv.Close()
	}()
	go func() { _ = srv.Serve(ctx) }()

	payload, _ := json.Marshal(map[string]any{
		"target_id": "codex-cli",
		"base_url":  apiSrv.URL + "/v1/chat/completions",
		"api_key":   secret,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/test", bytes.NewReader(payload))
	req.Header.Set(sessionHeaderName, srv.Token())
	req.Header.Set("Origin", srv.BaseURL())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /api/test: %v", err)
	}
	defer resp.Body.Close()

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /api/test response: %v", err)
	}
	if body["ok"] != true || body["gateway_ok"] != true || body["chat_ok"] != false {
		t.Fatalf("expected half-pass JSON, got %+v", body)
	}
	if body["url_corrected"] != true || body["base_url"] != apiSrv.URL+"/v1" {
		t.Fatalf("expected url_corrected=true & canonical base_url, got %+v", body)
	}
	if body["chat_status_code"] != float64(http.StatusPaymentRequired) || body["quota_likely"] != true {
		t.Fatalf("expected 402 quota_likely=true, got %+v", body)
	}
}

func TestGUISettingsLayoutAndTargetUninstallNoSelfExit(t *testing.T) {
	// 1. Verify HTML layout migration: settings moved out of titlebar, no maintAgentHint, new uninstall dialog present.
	html := string(indexHTML)
	for _, forbidden := range []string{`id="btnToggleMaint"`, `id="maintAgentHint"`, `id="btnUninstallOne"`, `id="btnUninstallAll"`, `id="restoreBtns"`} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("index.html should not contain legacy element %s", forbidden)
		}
	}
	for _, required := range []string{`id="btnOpenSettings"`, `id="btnBackMain"`, `id="uninstallDialog"`, `id="uninstallNotice"`, `id="uninstallBody"`, `id="uninstallConfirmDialog"`} {
		if !strings.Contains(html, required) {
			t.Fatalf("index.html missing expected element %s", required)
		}
	}

	// 2. Verify POST /api/uninstall with target does NOT return self_exit and keeps server alive.
	srv, _, _ := newTestGUIServer(t)
	managedCodexDir := agent.ManagedInstallDir(srv.eng.AppHome, codex.ManagedSubdir)
	if err := os.MkdirAll(managedCodexDir, 0o755); err != nil {
		t.Fatalf("mkdir managed codex dir: %v", err)
	}
	st := state.New(srv.eng.Version)
	tg := st.EnsureTarget("codex-cli")
	tg.ManagedInstall = true
	tg.InstallDir = managedCodexDir
	if err := state.Save(srv.eng.AppHome, st); err != nil {
		t.Fatalf("save state: %v", err)
	}
	codexLoc := filepath.Join(managedCodexDir, "codex.cmd")
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		_, err := os.Stat(managedCodexDir)
		return engine.ComponentProbeResult{ID: id, Installed: id == catalog.ComponentCodexCLI && err == nil, Managed: true, Version: "0.25.0", Location: codexLoc}, true
	}
	srv.rememberInventory(&engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{
		catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Installed: true, Managed: true, Version: "0.25.0", Location: codexLoc},
	}})

	payload, _ := json.Marshal(map[string]any{"target_id": "codex-cli", "inventory_id": srv.inventoryID})
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/uninstall", bytes.NewReader(payload))
	req.Header.Set(sessionHeaderName, srv.Token())
	req.Header.Set("Origin", srv.BaseURL())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /api/uninstall target: %v", err)
	}
	defer resp.Body.Close()

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /api/uninstall response: %v", err)
	}
	if body["ok"] != true {
		t.Fatalf("expected ok=true for target uninstall, got %+v", body)
	}
	if body["self_exit"] == true {
		t.Fatalf("target uninstall must NOT return self_exit=true, got %+v", body)
	}
	if _, err := os.Stat(managedCodexDir); !os.IsNotExist(err) {
		t.Fatalf("expected managed codex dir removed by /api/uninstall target")
	}

	// Server must still respond to /api/inspect after target uninstall.
	reqInspect, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqInspect.Header.Set(sessionHeaderName, srv.Token())
	respInspect, err := (&http.Client{Timeout: 5 * time.Second}).Do(reqInspect)
	if err != nil {
		t.Fatalf("GET /api/inspect after target uninstall: %v", err)
	}
	defer respInspect.Body.Close()
	if respInspect.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/inspect status = %d, want 200", respInspect.StatusCode)
	}
}

func TestGUIIndexAndInspectEnglishLocaleZeroFOUCAndReadOnly(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	srv, _, _ := newTestGUIServer(t)
	appHome := srv.eng.AppHome
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Verify handleIndex injects <html lang="en" data-ao-locale="en"> synchronously.
	reqIdx, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/", nil)
	reqIdx.Header.Set(sessionHeaderName, srv.Token())
	respIdx, err := client.Do(reqIdx)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer respIdx.Body.Close()
	rawHTML, err := io.ReadAll(respIdx.Body)
	if err != nil {
		t.Fatalf("read index html: %v", err)
	}
	if !strings.Contains(string(rawHTML), `<html lang="en" data-ao-locale="en">`) {
		t.Fatalf("expected Zero-FOUC en locale attribute in index HTML")
	}

	// 2. Verify /api/inspect returns summary.locale == "en" with English strings and zero disk writes.
	reqInsp, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqInsp.Header.Set(sessionHeaderName, srv.Token())
	respInsp, err := client.Do(reqInsp)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	defer respInsp.Body.Close()

	var body struct {
		OK      bool                 `json:"ok"`
		Summary engine.DeviceSummary `json:"summary"`
	}
	if err := json.NewDecoder(respInsp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /api/inspect: %v", err)
	}
	if !body.OK || body.Summary.Locale != i18n.LocaleEN {
		t.Fatalf("expected ok=true and summary.locale=en, got ok=%v locale=%q", body.OK, body.Summary.Locale)
	}
	wantENLabels := map[string]string{"codex-cli": "Open Codex CLI", "codex-app": "Open Codex App", "claude-cli": "Open Claude Code CLI", "antigravity-cli": "Open Antigravity CLI"}
	gotLabels := map[string]string{}
	for _, tg := range body.Summary.Targets {
		gotLabels[tg.TargetID] = tg.LaunchLabel
	}
	for id, want := range wantENLabels {
		if gotLabels[id] != want {
			t.Fatalf("EN target %s launch_label = %q, want %q", id, gotLabels[id], want)
		}
	}
	if _, err := os.Stat(appHome); !os.IsNotExist(err) {
		t.Fatalf("expected zero disk writes during /api/inspect in EN mode, found %s", appHome)
	}
	i18n.Set(i18n.LocaleZHCN)
	reqZH, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqZH.Header.Set(sessionHeaderName, srv.Token())
	respZH, err := client.Do(reqZH)
	if err != nil {
		t.Fatalf("GET /api/inspect (zh-CN): %v", err)
	}
	defer respZH.Body.Close()
	var bodyZH struct {
		OK      bool                 `json:"ok"`
		Summary engine.DeviceSummary `json:"summary"`
	}
	if err := json.NewDecoder(respZH.Body).Decode(&bodyZH); err != nil || !bodyZH.OK {
		t.Fatalf("decode zh-CN /api/inspect: err=%v ok=%v", err, bodyZH.OK)
	}
	wantZHLabels := map[string]string{"codex-cli": "打开 Codex CLI", "codex-app": "打开 Codex App", "claude-cli": "打开 Claude Code CLI", "antigravity-cli": "打开 Antigravity CLI"}
	gotZH := map[string]string{}
	for _, tg := range bodyZH.Summary.Targets {
		gotZH[tg.TargetID] = tg.LaunchLabel
	}
	for id, want := range wantZHLabels {
		if gotZH[id] != want {
			t.Fatalf("zh-CN target %s launch_label = %q, want %q", id, gotZH[id], want)
		}
	}
}

func TestGUINetworkLoginAndInspectWorkbenchEndpoints(t *testing.T) {
	srv, _, codexHome := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	// 0. Verify indexHTML exposes workbench DOM IDs and excludes removed network card.
	html := string(indexHTML)
	for _, reqID := range []string{
		`id="agentNav"`, `id="regConflictBar"`, `id="btnCopyRegCmd"`,
		`id="authModeSeg"`, `id="authChoosePane"`, `id="btnChooseOAuth"`, `id="btnChooseAPIKey"`, `id="btnOfficialLogin"`,
		`id="btnLaunchClient"`, `id="wsBar"`, `id="wsDirText"`,
		`id="logDrawer"`, `id="btnCloseLog"`,
		`id="inpBaseURL"`, `id="inpAPIKey"`, `id="btnToggleKeyVis"`, `id="btnSaveCfg"`,
	} {
		if !strings.Contains(html, reqID) {
			t.Fatalf("index.html missing expected element %s", reqID)
		}
	}
	for _, removedID := range []string{
		`id="netCard"`, `id="btnNetProbe"`, `id="btnSaveNet"`,
		`id="btnActivateOfficial"`, `id="btnActivateAPIKey"`, `id="btnRecoverAPIKey"`,
		`id="savedVaultRow"`, `id="oauthRecoverNote"`,
		`id="pillOAuthStatus"`, `id="pillKeyStatus"`,
	} {
		if strings.Contains(html, removedID) {
			t.Fatalf("index.html must not contain removed element %s", removedID)
		}
	}
	i18nStr := string(i18nJS)
	if !strings.Contains(i18nStr, "使用 ChatGPT 官方账号授权登录。") || !strings.Contains(i18nStr, "Sign in with your ChatGPT account.") {
		t.Fatalf("i18n.js Codex official login copy must remain concise and symmetric")
	}
	if strings.Contains(i18nStr, "Claude 官方订阅账号（Free") || strings.Contains(i18nStr, "Claude subscription (Free") {
		t.Fatalf("i18n.js Claude official login copy must NOT claim Free tier support")
	}

	// 1. Unauthorized POST to /api/login must return 401.
	resp, err := client.Post(srv.BaseURL()+"/api/login", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("unauth POST /api/login: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /api/login status = %d, want 401", resp.StatusCode)
	}

	postJSON := func(ep string, payload any) (int, string, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+ep, bytes.NewReader(b))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, string(raw), out
	}

	// 2. /api/inspect surfaces registry_conflicts and credential_state.
	ok := true
	srv.eng.DetectOpts.EnvAuditFn = func(_, _ string) detect.EnvAudit {
		return detect.EnvAudit{
			System32InPath:     true,
			AppHomeWritable:    &ok,
			TargetHomeWritable: &ok,
			RegistryEnvConflicts: []detect.RegistryEnvConflict{
				{Scope: "HKCU", Name: "ANTHROPIC_BASE_URL"},
				{Scope: "HKCU", Name: "OPENAI_API_KEY"},
			},
		}
	}
	reqInsp, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqInsp.Header.Set(sessionHeaderName, srv.Token())
	respInsp, err := client.Do(reqInsp)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	defer respInsp.Body.Close()
	var insp struct {
		OK      bool                 `json:"ok"`
		Summary engine.DeviceSummary `json:"summary"`
	}
	if err := json.NewDecoder(respInsp.Body).Decode(&insp); err != nil || !insp.OK {
		t.Fatalf("decode /api/inspect failed: %v", err)
	}
	var codexTg, claudeTg, agyTg *engine.TargetStatus
	for i := range insp.Summary.Targets {
		switch insp.Summary.Targets[i].TargetID {
		case "codex-cli":
			codexTg = &insp.Summary.Targets[i]
		case "claude-cli":
			claudeTg = &insp.Summary.Targets[i]
		case "antigravity-cli":
			agyTg = &insp.Summary.Targets[i]
		}
	}
	if codexTg == nil || codexTg.DefaultBaseURL != "https://api.openai.com/v1" || codexTg.SupportsAuthMode {
		t.Fatalf("unexpected codex target metadata: %+v", codexTg)
	}
	if claudeTg == nil || claudeTg.DefaultBaseURL != "https://api.anthropic.com" || !claudeTg.SupportsAuthMode || len(claudeTg.RegistryConflicts) != 1 || !strings.Contains(claudeTg.RegistryConflicts[0].DeleteCmd, "ANTHROPIC_BASE_URL") {
		t.Fatalf("unexpected claude inspect status: %+v", claudeTg)
	}
	if agyTg == nil || agyTg.GroupID != "antigravity" || agyTg.DefaultBaseURL != "https://generativelanguage.googleapis.com" || !agyTg.SupportsAuthMode || !agyTg.SharedAuthNote || len(agyTg.RequiredDeps) != 0 {
		t.Fatalf("unexpected antigravity target metadata: %+v", agyTg)
	}

	// 5. /api/login with prepare_only clears conflicting Codex API key config without launching.
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir codexHome: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"https://relay.example.com/v1\"\nexperimental_bearer_token = \"sk-old-conflict\"\nrequires_openai_auth = false\n"), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	_, rawPrep, bodyPrep := postJSON("/api/login", map[string]any{"target_id": "codex-cli", "prepare_only": true})
	if bodyPrep["ok"] != true {
		t.Fatalf("expected /api/login prepare_only ok=true, got %s", rawPrep)
	}
	resMap, _ := bodyPrep["result"].(map[string]any)
	if resMap["cleaned_conflict"] != true {
		t.Fatalf("expected cleaned_conflict=true, got %s", rawPrep)
	}

	// 6. /api/inspect exposes secret-free saved_profile and /api/auth/activate-apikey + activate-official switch in <10ms.
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-gui-acc"}}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}
	reqInsp2, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqInsp2.Header.Set(sessionHeaderName, srv.Token())
	respInsp2, err := client.Do(reqInsp2)
	if err != nil {
		t.Fatalf("GET /api/inspect (2) failed: %v", err)
	}
	rawInsp2, _ := io.ReadAll(respInsp2.Body)
	_ = respInsp2.Body.Close()
	if strings.Contains(string(rawInsp2), "sk-old-conflict") {
		t.Fatalf("/api/inspect leaked saved vault key: %s", string(rawInsp2))
	}
	if !strings.Contains(string(rawInsp2), `"saved_profile"`) || !strings.Contains(string(rawInsp2), `"has_key":true`) {
		t.Fatalf("/api/inspect missing saved_profile summary: %s", string(rawInsp2))
	}

	// 6b. Removed /api/auth/activate-* dead routes must return 404.
	if stDel, _, _ := postJSON("/api/auth/activate-official", map[string]any{"target_id": "codex-cli"}); stDel != http.StatusNotFound {
		t.Fatalf("expected removed /api/auth/activate-official to return 404, got %d", stDel)
	}
	if stDel, _, _ := postJSON("/api/auth/activate-apikey", map[string]any{"target_id": "codex-cli"}); stDel != http.StatusNotFound {
		t.Fatalf("expected removed /api/auth/activate-apikey to return 404, got %d", stDel)
	}

	// 7. /api/auth/activate switches cleanly ("api_key" / "oauth") and rejects invalid modes;
	// /api/workspace is a pure launcher with no launch_mode and zero disk config writes.
	var launchedReq *engine.WorkspaceLaunchRequest
	srv.eng.DetectOpts.LookToolFn = func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
		switch bin {
		case "codex":
			return filepath.Join(srv.eng.AppHome, "codex.cmd"), "0.157.0", true
		case "node":
			return filepath.Join(srv.eng.AppHome, "node.exe"), "22.0.0", true
		}
		return "", "", false
	}
	srv.eng.LaunchWorkspaceFn = func(req engine.WorkspaceLaunchRequest) error {
		cp := req
		launchedReq = &cp
		return nil
	}

	if stBad, _, _ := postJSON("/api/auth/activate", map[string]any{"target_id": "codex-cli", "mode": "invalid"}); stBad != http.StatusBadRequest {
		t.Fatalf("expected invalid mode to return 400, got %d", stBad)
	}
	_, rawActKey, bodyActKey := postJSON("/api/auth/activate", map[string]any{"target_id": "codex-cli", "mode": "api_key"})
	if bodyActKey["ok"] != true {
		t.Fatalf("expected /api/auth/activate(api_key) ok=true, got %s", rawActKey)
	}
	_, rawActOff, bodyActOff := postJSON("/api/auth/activate", map[string]any{"target_id": "codex-cli", "mode": "oauth"})
	if bodyActOff["ok"] != true {
		t.Fatalf("expected /api/auth/activate(oauth) ok=true, got %s", rawActOff)
	}

	cfgBeforeWs, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	_, rawWs, bodyWs := postJSON("/api/workspace", map[string]any{"target_id": "codex-cli"})
	if bodyWs["ok"] != true || launchedReq == nil {
		t.Fatalf("expected pure /api/workspace ok=true with launch, got req=%v body=%s", launchedReq, rawWs)
	}
	cfgAfterWs, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if string(cfgBeforeWs) != string(cfgAfterWs) {
		t.Fatalf("pure /api/workspace must not modify config.toml on disk")
	}

	// 8. /api/login without prepare_only: deterministic network gate checks + spawn window on US exit.
	launchedReq = nil

	// 7a. Unreachable endpoint -> blocked without spawning window.
	srv.eng.NetworkProbeFn = func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
		return netutil.EndpointProbeResult{Reachable: false, ErrorDetail: "i/o timeout"}
	}
	_, rawNetErr, bodyNetErr := postJSON("/api/login", map[string]any{"target_id": "codex-cli", "device_auth": true})
	if bodyNetErr["ok"] != false || bodyNetErr["code"] != "official_login_network_blocked" || launchedReq != nil {
		t.Fatalf("expected official_login_network_blocked without spawn, got req=%v body=%s", launchedReq, rawNetErr)
	}

	// 7b. Geo-blocked exit (HK) -> blocked without spawning window.
	srv.eng.NetworkProbeFn = func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
		return netutil.EndpointProbeResult{Reachable: true, ExitLoc: "HK", GeoBlocked: true}
	}
	_, rawGeoErr, bodyGeoErr := postJSON("/api/login", map[string]any{"target_id": "codex-cli", "device_auth": true})
	if bodyGeoErr["ok"] != false || bodyGeoErr["code"] != "official_login_geo_blocked" || launchedReq != nil {
		t.Fatalf("expected official_login_geo_blocked without spawn, got req=%v body=%s", launchedReq, rawGeoErr)
	}

	// 7c. Reachable US exit -> spawns window with device_auth args.
	srv.eng.NetworkProbeFn = func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
		return netutil.EndpointProbeResult{Reachable: true, ExitLoc: "US", GeoBlocked: false}
	}
	_, rawLogin, bodyLogin := postJSON("/api/login", map[string]any{"target_id": "codex-cli", "device_auth": true})
	if bodyLogin["ok"] != true || launchedReq == nil {
		t.Fatalf("expected /api/login to spawn window on US exit, got req=%v body=%s", launchedReq, rawLogin)
	}
	if len(launchedReq.Args) != 2 || launchedReq.Args[0] != "login" || launchedReq.Args[1] != "--device-auth" {
		t.Fatalf("unexpected login args: %v", launchedReq.Args)
	}
}

func TestBatch3GUIServerHardening(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	defer func() { _ = srv.Close() }()
	client := &http.Client{Timeout: 5 * time.Second}

	postRaw := func(path, raw string) (int, string, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+path, strings.NewReader(raw))
		req.Header.Set(sessionHeaderName, srv.Token())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return resp.StatusCode, string(b), m
	}

	// 1. /api/update rejects malformed JSON and trailing JSON tokens with 400.
	if code, raw, _ := postRaw("/api/update", `{"check_only":"1"}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed /api/update payload, got %d: %s", code, raw)
	}
	if code, raw, _ := postRaw("/api/update", `{}{}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for trailing JSON token, got %d: %s", code, raw)
	}

	// 2. Retired /api/bundle returns 404 and index.html omits btnBundle.
	if codeBundle, rawBundle, _ := postRaw("/api/bundle", `{}`); codeBundle != http.StatusNotFound {
		t.Fatalf("expected retired /api/bundle to return 404, got %d: %s", codeBundle, rawBundle)
	}
	if strings.Contains(string(indexHTML), `id="btnBundle"`) {
		t.Fatalf("index.html must not contain retired btnBundle button")
	}

	// 3. /api/shutdown returns 409 when an exclusive op is busy.
	srv.opMu.Lock()
	srv.opBusy.Store(true)
	srv.opMu.Unlock()
	codeShut, rawShut, _ := postRaw("/api/shutdown", `{}`)
	if codeShut != http.StatusConflict {
		t.Fatalf("expected 409 on /api/shutdown while busy, got %d: %s", codeShut, rawShut)
	}
	srv.opMu.Lock()
	srv.opBusy.Store(false)
	srv.opMu.Unlock()

	// 5. Once closing is set, new exclusive ops are rejected with 409.
	srv.closing.Store(true)
	codeClosing, rawClosing, _ := postRaw("/api/workspace/dir", `{}`)
	if codeClosing != http.StatusConflict {
		t.Fatalf("expected 409 when server is closing, got %d: %s", codeClosing, rawClosing)
	}
	srv.closing.Store(false)

	// 6. Verify live GET /api/inspect flat-target contract (targets & components schema, no legacy summary.agents).
	inspReq, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	inspReq.Header.Set(sessionHeaderName, srv.Token())
	inspResp, err := client.Do(inspReq)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	defer inspResp.Body.Close()
	if inspResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/inspect status = %d, want 200", inspResp.StatusCode)
	}
	var inspPayload struct {
		OK      bool `json:"ok"`
		Summary struct {
			Targets []struct {
				ID               string `json:"target_id"`
				Kind             string `json:"kind"`
				AuthScope        string `json:"auth_scope"`
				SupportsAuthMode bool   `json:"supports_auth_mode"`
				DefaultBaseURL   string `json:"default_base_url"`
			} `json:"targets"`
			Components map[string]struct {
				ID              string `json:"id"`
				ConfirmedLatest bool   `json:"confirmed_latest"`
			} `json:"components"`
			Agents any `json:"agents"`
		} `json:"summary"`
	}
	if err := json.NewDecoder(inspResp.Body).Decode(&inspPayload); err != nil {
		t.Fatalf("decode /api/inspect: %v", err)
	}
	if !inspPayload.OK || inspPayload.Summary.Agents != nil {
		t.Fatalf("/api/inspect unexpected envelope: ok=%v legacy_agents=%v", inspPayload.OK, inspPayload.Summary.Agents)
	}
	seenTargets := map[string]bool{}
	for _, tg := range inspPayload.Summary.Targets {
		seenTargets[tg.ID] = true
		if tg.AuthScope == "" || tg.Kind == "" || tg.DefaultBaseURL == "" {
			t.Fatalf("target %q missing required contract fields: %+v", tg.ID, tg)
		}
		if (tg.ID == catalog.ComponentClaudeCLI || tg.ID == catalog.ComponentAntigravityCLI) && !tg.SupportsAuthMode {
			t.Fatalf("%s must advertise supports_auth_mode=true", tg.ID)
		}
	}
	for _, wantID := range []string{catalog.ComponentCodexCLI, catalog.ComponentCodexApp, catalog.ComponentClaudeCLI, catalog.ComponentAntigravityCLI} {
		if !seenTargets[wantID] {
			t.Fatalf("/api/inspect missing first-class target %q (got %v)", wantID, seenTargets)
		}
	}
	if _, ok := inspPayload.Summary.Components[catalog.ComponentNode]; !ok {
		t.Fatalf("/api/inspect missing required node component entry")
	}

	// 7. Verify embedded JS assets pass syntax verification when Node.js is available.
	if nodeBin, err := exec.LookPath("node"); err == nil {
		for name, src := range map[string][]byte{"i18n.js": i18nJS, "app.js": appJS} {
			p := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(p, src, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(nodeBin, "--check", p).CombinedOutput(); err != nil {
				t.Fatalf("embedded %s failed node --check: %v\n%s", name, err, string(out))
			}
		}
	}
}

func TestGUII18NKeySymmetryAndEnglishPurity(t *testing.T) {
	src := strings.ReplaceAll(string(i18nJS), "\r\n", "\n")
	zhStart := strings.Index(src, "'zh-CN': {")
	enStart := strings.Index(src, "'en': {")
	if zhStart < 0 || enStart < 0 || enStart <= zhStart {
		t.Fatalf("could not locate I18N zh-CN/en blocks in i18n.js")
	}
	enEnd := strings.Index(src[enStart:], "\n  },\n});")
	if enEnd < 0 {
		t.Fatalf("could not locate end of I18N en block in i18n.js")
	}
	zhBlock := src[zhStart:enStart]
	enBlock := src[enStart : enStart+enEnd]

	extractKeys := func(block string) map[string]string {
		out := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "'") {
				continue
			}
			colon := strings.Index(trimmed, "':")
			if colon <= 1 {
				continue
			}
			k := trimmed[1:colon]
			if k == "zh-CN" || k == "en" {
				continue
			}
			out[k] = strings.TrimSpace(trimmed[colon+2:])
		}
		return out
	}

	zhKeys := extractKeys(zhBlock)
	enKeys := extractKeys(enBlock)
	if len(zhKeys) == 0 || len(enKeys) == 0 {
		t.Fatalf("parsed empty I18N dictionaries: zh=%d en=%d", len(zhKeys), len(enKeys))
	}
	for k := range zhKeys {
		if _, ok := enKeys[k]; !ok {
			t.Errorf("I18N key %q present in zh-CN but missing in en", k)
		}
	}
	for k, val := range enKeys {
		if _, ok := zhKeys[k]; !ok {
			t.Errorf("I18N key %q present in en but missing in zh-CN", k)
		}
		for _, r := range val {
			if r >= 0x4E00 && r <= 0x9FFF {
				t.Errorf("I18N.en[%q] contains CJK character %q in %s", k, r, val)
				break
			}
		}
	}
}

func TestEmbeddedIconMatchesWinresAndSelectsFrames(t *testing.T) {
	winresIcon, err := os.ReadFile(filepath.Join("..", "..", "winres", "icon.ico"))
	if err != nil {
		t.Fatalf("read winres/icon.ico: %v", err)
	}
	if !bytes.Equal(appIconICO, winresIcon) {
		t.Fatalf("internal/gui/assets/icon.ico (%d bytes) differs from winres/icon.ico (%d bytes)", len(appIconICO), len(winresIcon))
	}
	for _, sz := range []int{16, 32, 48, 256} {
		frame, ok := selectICOFrame(appIconICO, sz)
		if !ok || len(frame) < 16 {
			t.Fatalf("selectICOFrame(%d) failed: ok=%v len=%d", sz, ok, len(frame))
		}
	}
	if _, ok := selectICOFrame([]byte{0, 0, 1, 0, 1, 0}, 32); ok {
		t.Fatalf("expected truncated ICO header/table to fail")
	}
}

func TestGUIWorkspaceDirCustomFallbackAndReset(t *testing.T) {
	root := t.TempDir()
	desktopDir := filepath.Join(root, "Desktop")
	if err := os.MkdirAll(desktopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(root, "my-project")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defaultWs := filepath.Join(desktopDir, engine.DefaultWorkspaceFolderName)

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	ok := true
	var launched []engine.WorkspaceLaunchRequest

	eng := &engine.Engine{
		Version:  "0.5.0-test",
		UI:       ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry: agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI()),
		AppHome:  filepath.Join(root, "app"),
		AgentHomes: map[string]string{
			"codex":  filepath.Join(root, "codex"),
			"claude": filepath.Join(root, "claude"),
		},
		ProxyOverride: &direct,
		WorkspacePaths: &engine.WorkspacePathHooks{
			DesktopDirFn: func() (string, error) { return desktopDir, nil },
		},
		DetectOpts: &detect.Options{
			OSOverride:    &win11,
			ProxyOverride: &direct,
			FreeDiskFn:    func(string) (uint64, error) { return 40 << 30, nil },
			LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
				switch bin {
				case "codex":
					return filepath.Join(root, "codex.cmd"), "0.9.0", true
				case "node":
					return filepath.Join(root, "node.exe"), "22.0.0", true
				}
				return "", "", false
			},
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
		LaunchWorkspaceFn: func(req engine.WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		},
	}

	pickResult := ""
	pickCancelled := true
	pickCalls := 0
	srv, err := NewServer(Options{
		Engine: eng,
		NoOpen: true,
		PickFolderFn: func(_ uintptr, _, _ string) (string, bool, error) {
			pickCalls++
			return pickResult, pickCancelled, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); _ = srv.Close() }()
	go func() { _ = srv.Serve(ctx) }()
	time.Sleep(30 * time.Millisecond)

	client := &http.Client{Timeout: 5 * time.Second}
	postJSON := func(ep string, payload any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+ep, bytes.NewReader(b))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	getInspect := func() engine.DeviceSummary {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
		req.Header.Set(sessionHeaderName, srv.Token())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /api/inspect: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			OK      bool                 `json:"ok"`
			Summary engine.DeviceSummary `json:"summary"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || !out.OK {
			t.Fatalf("decode inspect: err=%v ok=%v", err, out.OK)
		}
		return out.Summary
	}

	// 1. Unauthenticated /api/workspace/dir must return 401.
	respUnauth, err := client.Post(srv.BaseURL()+"/api/workspace/dir", "application/json", strings.NewReader(`{"reset":true}`))
	if err != nil {
		t.Fatalf("unauth POST /api/workspace/dir: %v", err)
	}
	respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /api/workspace/dir status = %d, want 401", respUnauth.StatusCode)
	}

	// 2. Default inspect returns Desktop/AI-Workspace and custom_workspace=false.
	sum0 := getInspect()
	if !fsutil.SamePath(sum0.WorkspaceDir, defaultWs) || sum0.CustomWorkspace {
		t.Fatalf("default inspect workspace = %q (custom=%v), want %q (false)", sum0.WorkspaceDir, sum0.CustomWorkspace, defaultWs)
	}

	// 3. Pick cancelled returns ok=true, cancelled=true without modifying state.
	_, cancelRes := postJSON("/api/workspace/dir", map[string]any{"pick": true})
	if cancelRes["ok"] != true || cancelRes["cancelled"] != true {
		t.Fatalf("expected cancelled pick response, got %+v", cancelRes)
	}

	// 4. Pick valid folder persists to state.json, updates inspect, and launches CLI in customDir.
	pickResult, pickCancelled = customDir, false
	_, pickRes := postJSON("/api/workspace/dir", map[string]any{"pick": true, "initial_dir": defaultWs})
	if pickRes["ok"] != true || pickRes["custom_workspace"] != true || !fsutil.SamePath(pickRes["workspace_dir"].(string), customDir) {
		t.Fatalf("unexpected pick response: %+v", pickRes)
	}
	sum1 := getInspect()
	if !fsutil.SamePath(sum1.WorkspaceDir, customDir) || !sum1.CustomWorkspace {
		t.Fatalf("inspect after pick = %q (custom=%v), want %q (true)", sum1.WorkspaceDir, sum1.CustomWorkspace, customDir)
	}
	_, wsRes1 := postJSON("/api/workspace", map[string]any{"target_id": "codex-cli"})
	if wsRes1["ok"] != true || !fsutil.SamePath(wsRes1["workspace_dir"].(string), customDir) || len(launched) != 1 || !fsutil.SamePath(launched[0].WorkspaceDir, customDir) {
		t.Fatalf("expected CLI launch in customDir %q, got res=%+v launched=%+v", customDir, wsRes1, launched)
	}

	// 5. Deleting customDir on disk transparently falls back to defaultWs in both inspect and launch.
	if err := os.RemoveAll(customDir); err != nil {
		t.Fatalf("remove customDir: %v", err)
	}
	sum2 := getInspect()
	if !fsutil.SamePath(sum2.WorkspaceDir, defaultWs) || sum2.CustomWorkspace {
		t.Fatalf("inspect after deleting customDir = %q (custom=%v), want fallback %q (false)", sum2.WorkspaceDir, sum2.CustomWorkspace, defaultWs)
	}
	_, wsRes2 := postJSON("/api/workspace", map[string]any{"target_id": "codex-cli"})
	if wsRes2["ok"] != true || !fsutil.SamePath(wsRes2["workspace_dir"].(string), defaultWs) {
		t.Fatalf("launch after deleting customDir = %+v, want fallback %q", wsRes2, defaultWs)
	}

	// 6. Explicit nonexistent directory and UNC/device paths are rejected; explicit existing directory + reset succeeds.
	callsBeforeUNC := pickCalls
	for _, unc := range []string{`\\evil.example\share`, `//evil.example/share`, `\\.\pipe\ao`, `\\?\C:\tmp`, `\??\C:\tmp`} {
		_, uncRes := postJSON("/api/workspace/dir", map[string]any{"workspace_dir": unc})
		if uncRes["ok"] != false {
			t.Fatalf("expected ok=false for UNC workspace_dir %q, got %+v", unc, uncRes)
		}
		_, uncPickRes := postJSON("/api/workspace/dir", map[string]any{"pick": true, "initial_dir": unc})
		if uncPickRes["ok"] != false {
			t.Fatalf("expected ok=false for UNC initial_dir %q, got %+v", unc, uncPickRes)
		}
	}
	if pickCalls != callsBeforeUNC {
		t.Fatalf("PickFolderFn called %d times for UNC initial_dir, want 0", pickCalls-callsBeforeUNC)
	}
	_, badRes := postJSON("/api/workspace/dir", map[string]any{"workspace_dir": filepath.Join(root, "does-not-exist")})
	if badRes["ok"] != false {
		t.Fatalf("expected ok=false for nonexistent workspace_dir, got %+v", badRes)
	}
	customDir2 := filepath.Join(root, "project-2")
	_ = os.MkdirAll(customDir2, 0o755)
	_, setRes := postJSON("/api/workspace/dir", map[string]any{"workspace_dir": customDir2})
	if setRes["ok"] != true || setRes["custom_workspace"] != true {
		t.Fatalf("expected set workspace_dir ok=true, got %+v", setRes)
	}
	_, resetRes := postJSON("/api/workspace/dir", map[string]any{"reset": true})
	if resetRes["ok"] != true || resetRes["custom_workspace"] != false || !fsutil.SamePath(resetRes["workspace_dir"].(string), defaultWs) {
		t.Fatalf("expected reset to %q, got %+v", defaultWs, resetRes)
	}
}

func TestGUIProfileKeyOnDemandRevealAndZeroInspectLeak(t *testing.T) {
	srv, mockURL, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	postRaw := func(ep string, body []byte, token, origin string) (int, http.Header, string, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+ep, bytes.NewReader(body))
		if token != "" {
			req.Header.Set(sessionHeaderName, token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, resp.Header, string(raw), out
	}

	postJSON := func(ep string, payload any) (int, http.Header, string, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		return postRaw(ep, b, srv.Token(), srv.BaseURL())
	}

	// 1. Unauthenticated request must return 401.
	if st, _, raw, _ := postRaw("/api/profile/key", []byte(`{"target_id":"codex-cli"}`), "", srv.BaseURL()); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d: %s", st, raw)
	}

	// 2. Authenticated request with evil Origin must return 403.
	if st, _, raw, _ := postRaw("/api/profile/key", []byte(`{"target_id":"codex-cli"}`), srv.Token(), "http://evil.example.com"); st != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Origin, got %d: %s", st, raw)
	}

	// 3. Missing/empty target_id must return 400.
	if st, _, raw, _ := postJSON("/api/profile/key", map[string]any{"target_id": "  "}); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty target_id, got %d: %s", st, raw)
	}

	// 4. Unknown JSON field must return 400.
	if st, _, raw, _ := postRaw("/api/profile/key", []byte(`{"target_id":"codex-cli","extra":1}`), srv.Token(), srv.BaseURL()); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field, got %d: %s", st, raw)
	}

	// 5. Before configuring, authorized reveal returns 200 with found=false and empty api_key.
	if st, hdr, raw, out := postJSON("/api/profile/key", map[string]any{"target_id": "codex-cli"}); st != http.StatusOK || out["ok"] != true || out["found"] != false || out["api_key"] != "" {
		t.Fatalf("expected 200 found=false before configure, got %d: %s", st, raw)
	} else if !strings.Contains(hdr.Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control: no-store, got %q", hdr.Get("Cache-Control"))
	}

	// 6. Configure a secret key, then verify authorized on-demand reveal returns plaintext,
	//    while GET /api/inspect and logHub contain ZERO plaintext secret.
	secretKey := "sk-reveal-test-998877665544"
	_, _, rawCfg, cfgOut := postJSON("/api/configure", map[string]any{
		"target_id": "codex-cli",
		"base_url":  mockURL + "/v1",
		"api_key":   secretKey,
	})
	if cfgOut["ok"] != true {
		t.Fatalf("configure failed: %s", rawCfg)
	}

	st, hdr, rawKey, keyOut := postJSON("/api/profile/key", map[string]any{"target_id": "codex-cli"})
	if st != http.StatusOK || keyOut["ok"] != true || keyOut["found"] != true || keyOut["api_key"] != secretKey {
		t.Fatalf("expected 200 with plaintext api_key, got %d: %s", st, rawKey)
	}
	if !strings.Contains(hdr.Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control: no-store on reveal response, got %q", hdr.Get("Cache-Control"))
	}

	reqInsp, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	reqInsp.Header.Set(sessionHeaderName, srv.Token())
	respInsp, err := client.Do(reqInsp)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	inspBytes, _ := io.ReadAll(respInsp.Body)
	respInsp.Body.Close()
	if !strings.Contains(string(inspBytes), `"dynamic_remote":true`) {
		t.Fatalf("GET /api/inspect missing dynamic_remote field in JSON")
	}
	if strings.Contains(string(inspBytes), secretKey) {
		t.Fatalf("GET /api/inspect leaked secretKey!")
	}
	_, history := srv.hub.Subscribe()
	for _, line := range history {
		if strings.Contains(line, secretKey) {
			t.Fatalf("logHub leaked secretKey: %s", line)
		}
	}
}

func TestGUIUpdateEndpointSelfUpdateOnly(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	t.Run("dev build skips self-update and never touches external components", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		var appInstallCalled bool

		eng := &engine.Engine{
			Version:       "0.6.0-dev",
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:      agent.NewRegistry(codex.NewApp(), claude.NewCLI()),
			AppHome:       appHome,
			ProxyOverride: &direct,
			DetectOpts: &detect.Options{
				AppHome:    appHome,
				OSOverride: &win11,
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "claude" {
						return filepath.Join(root, "external", "claude.cmd"), "2.1.0", true
					}
					return "", "", false
				},
			},
			DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				if opts.ExactName == catalog.AppxNameCodexApp {
					return detect.AppxPackageInfo{
						PackageFullName: "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
						PackageName:     "OpenAI.Codex",
						ArchVersion:     "26.1201.5006.0",
					}, true
				}
				return detect.AppxPackageInfo{}, false
			},
			StoreAppInstallerFn: func(context.Context, string) (string, string, error) {
				appInstallCalled = true
				return string(msstore.ChannelOpenAICDN), "should not run", nil
			},
		}

		srv, err := NewServer(Options{
			Engine:              eng,
			NoOpen:              true,
			IdleShutdownTimeout: 0,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			cancel()
			_ = srv.Close()
		})
		go func() { _ = srv.Serve(ctx) }()

		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/update", strings.NewReader(`{"download":true}`))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST /api/update: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode /api/update response: %v (raw=%s)", err, string(raw))
		}
		if out["ok"] != true || out["self_update_skipped"] != true {
			t.Fatalf("expected ok=true and self_update_skipped=true, got %+v (raw=%s)", out, string(raw))
		}
		if _, has := out["updated_count"]; has {
			t.Fatalf("unexpected legacy updated_count field in /api/update response: %s", string(raw))
		}
		if _, has := out["skipped_external"]; has {
			t.Fatalf("unexpected legacy skipped_external field in /api/update response: %s", string(raw))
		}
		if appInstallCalled {
			t.Fatal("external Codex App must not be touched by /api/update")
		}
	})

	t.Run("release build stages newer agent-onboard binary and returns self_update_ready", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		fakeExe := filepath.Join(root, "agent-onboard.exe")
		if err := os.WriteFile(fakeExe, []byte("old-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		newBin := []byte("new-binary-0.3.0")
		sum := sha256.Sum256(newBin)
		newHash := hex.EncodeToString(sum[:])

		var updateSrvURL string
		updateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				_ = json.NewEncoder(w).Encode(selfupdate.Manifest{
					Version: "0.3.0",
					Artifacts: map[string]selfupdate.Artifact{
						runtime.GOOS + "/" + runtime.GOARCH: {
							URL:    updateSrvURL + "/agent-onboard-0.3.0.bin",
							SHA256: newHash,
						},
					},
				})
			case "/agent-onboard-0.3.0.bin":
				_, _ = w.Write(newBin)
			default:
				http.NotFound(w, r)
			}
		}))
		updateSrvURL = updateSrv.URL
		defer updateSrv.Close()

		eng := &engine.Engine{
			Version:           "0.2.0",
			UI:                ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:          agent.NewRegistry(codex.NewCLI()),
			AppHome:           appHome,
			UpdateManifestURL: updateSrv.URL + "/manifest.json",
			AllowLoopbackHTTP: true,
			HTTPClient:        updateSrv.Client(),
			ProxyOverride:     &direct,
			ExePathFn:         func() (string, error) { return fakeExe, nil },
			DetectOpts: &detect.Options{
				AppHome: appHome,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
					return "", "", false
				},
			},
		}

		srv, err := NewServer(Options{
			Engine:              eng,
			NoOpen:              true,
			IdleShutdownTimeout: 0,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(func() {
			cancel()
			_ = srv.Close()
		})
		go func() { _ = srv.Serve(ctx) }()

		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/update", strings.NewReader(`{"download":true}`))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST /api/update: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode /api/update response: %v (raw=%s)", err, string(raw))
		}
		if out["ok"] != true || out["self_update_ready"] != "0.3.0" {
			t.Fatalf("expected ok=true and self_update_ready=0.3.0, got %+v (raw=%s)", out, string(raw))
		}
	})

	t.Run("unwritable release exe allows version check and reports actionable download error", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		blocker := filepath.Join(root, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		missingExe := filepath.Join(blocker, "agent-onboard.exe")

		updateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/manifest.json" {
				_ = json.NewEncoder(w).Encode(selfupdate.Manifest{
					Version: "0.3.0",
					Artifacts: map[string]selfupdate.Artifact{
						runtime.GOOS + "/" + runtime.GOARCH: {URL: "https://example.invalid/bin", SHA256: strings.Repeat("a", 64)},
					},
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer updateSrv.Close()

		eng := &engine.Engine{
			Version:           "0.2.0",
			UI:                ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			Registry:          agent.NewRegistry(codex.NewCLI()),
			AppHome:           appHome,
			UpdateManifestURL: updateSrv.URL + "/manifest.json",
			AllowLoopbackHTTP: true,
			HTTPClient:        updateSrv.Client(),
			ProxyOverride:     &direct,
			ExePathFn:         func() (string, error) { return missingExe, nil },
		}
		srv, err := NewServer(Options{Engine: eng, NoOpen: true})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })

		recCheck := httptest.NewRecorder()
		srv.handleUpdate(recCheck, httptest.NewRequest(http.MethodPost, "/api/update", strings.NewReader(`{}`)))
		var checkOut map[string]any
		if err := json.Unmarshal(recCheck.Body.Bytes(), &checkOut); err != nil || checkOut["ok"] != true || checkOut["self_update_manual"] != "0.3.0" || checkOut["self_update_available"] != nil {
			t.Fatalf("expected check-only in unwritable dir to report self_update_manual=0.3.0 without downloadable CTA, got %s", recCheck.Body.String())
		}
		srv.stageMu.Lock()
		avail := srv.availableVersion
		srv.stageMu.Unlock()
		if avail != "" {
			t.Fatalf("unwritable dir check must not cache downloadable availableVersion, got %q", avail)
		}

		recDl := httptest.NewRecorder()
		srv.handleUpdate(recDl, httptest.NewRequest(http.MethodPost, "/api/update", strings.NewReader(`{"download":true}`)))
		var dlOut map[string]any
		if err := json.Unmarshal(recDl.Body.Bytes(), &dlOut); err != nil || dlOut["ok"] != false || !strings.Contains(fmt.Sprint(dlOut["error"]), "写入权限") {
			t.Fatalf("expected download in unwritable dir to fail with writable-dir hint, got %s", recDl.Body.String())
		}
	})

	t.Run("update errors scrub secrets and session token from both UI logs and JSON", func(t *testing.T) {
		const secretKey = "sk-gui-update-secret-9876543210"
		const sessTok = "gui-session-secret-token-abcdef1234567890"
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Alive: true}
		errClient := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("upstream failed token=%s Bearer %s", sessTok, secretKey)
			}),
		}

		for _, tc := range []struct {
			name      string
			unwritten bool
		}{
			{name: "writable_dir", unwritten: false},
			{name: "unwritable_dir", unwritten: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				appHome := t.TempDir()
				exePath := filepath.Join(t.TempDir(), "agent-onboard.exe")
				if tc.unwritten {
					blocker := filepath.Join(t.TempDir(), "blocked")
					if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
						t.Fatal(err)
					}
					exePath = filepath.Join(blocker, "agent-onboard.exe")
				} else if err := os.WriteFile(exePath, []byte("exe"), 0o755); err != nil {
					t.Fatal(err)
				}

				var logOut bytes.Buffer
				printer := ui.NewPrinter(strings.NewReader(""), &logOut, &logOut)
				printer.RegisterSecret(secretKey)
				eng := &engine.Engine{
					Version:           "0.2.0",
					UI:                printer,
					Registry:          agent.NewRegistry(codex.NewCLI()),
					AppHome:           appHome,
					UpdateManifestURL: "https://example.invalid/manifest.json",
					HTTPClient:        errClient,
					ProxyOverride:     &direct,
					ExePathFn:         func() (string, error) { return exePath, nil },
				}
				srv, err := NewServer(Options{Engine: eng, NoOpen: true, Token: sessTok})
				if err != nil {
					t.Fatalf("NewServer: %v", err)
				}
				t.Cleanup(func() { _ = srv.Close() })

				rec := httptest.NewRecorder()
				srv.handleUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update", strings.NewReader(`{}`)))
				body := rec.Body.String()
				logged := logOut.String()
				for _, leak := range []string{secretKey, sessTok} {
					if strings.Contains(body, leak) {
						t.Fatalf("JSON error leaked %q: %s", leak, body)
					}
					if strings.Contains(logged, leak) {
						t.Fatalf("UI log leaked %q: %s", leak, logged)
					}
				}
			})
		}
	})
}

func TestGUIUpdatesOnlyDoesNotMutateUpdateBaseTargets(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var failRemote atomic.Bool
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failRemote.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/@openai/codex/latest":
			_, _ = io.WriteString(w, `{"version":"0.999.0"}`)
		case "/index.json":
			_, _ = io.WriteString(w, `[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip","win-arm64-zip","osx-x64-tar","osx-arm64-tar","linux-x64","linux-arm64"]}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer npmSrv.Close()
	srv.eng.HTTPClient = npmSrv.Client()
	srv.eng.NpmRegistry = npmSrv.URL
	srv.eng.NodeMirrorBase = npmSrv.URL
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		switch id {
		case catalog.ComponentCodexCLI:
			return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.100.0", Location: filepath.Join(srv.eng.AppHome, "agents", "codex-cli", "npm", "codex.cmd")}, true
		case catalog.ComponentNode:
			return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "22.14.0", Location: filepath.Join(srv.eng.AppHome, "runtimes", "node", "node.exe")}, true
		default:
			return engine.ComponentProbeResult{ID: id}, true
		}
	}

	rec1 := httptest.NewRecorder()
	srv.handleInspect(rec1, httptest.NewRequest(http.MethodGet, "/api/inspect", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("initial inspect failed: %d %s", rec1.Code, rec1.Body.String())
	}

	rec2 := httptest.NewRecorder()
	srv.handleInspect(rec2, httptest.NewRequest(http.MethodGet, "/api/inspect?updates_only=1", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"codex-cli":"outdated"`) {
		t.Fatalf("first updates_only expected codex-cli=outdated, got %d %s", rec2.Code, rec2.Body.String())
	}

	srv.updateCacheMu.Lock()
	for _, tg := range srv.updateBase.Targets {
		if tg.TargetID == catalog.ComponentCodexCLI {
			if tg.UpdateAvailable || tg.LatestVersion != "" || tg.EnvState == inspect.EnvStateOutdated {
				srv.updateCacheMu.Unlock()
				t.Fatalf("updates_only mutated s.updateBase.Targets in place: %+v", tg)
			}
			for _, dep := range tg.RequiredDeps {
				if dep.UpdateAvailable || dep.LatestVersion != "" || dep.ConfirmedLatest {
					srv.updateCacheMu.Unlock()
					t.Fatalf("updates_only mutated s.updateBase.Targets.RequiredDeps in place: %+v", dep)
				}
			}
		}
	}
	srv.updateCacheMu.Unlock()

	failRemote.Store(true)
	rec3 := httptest.NewRecorder()
	srv.handleInspect(rec3, httptest.NewRequest(http.MethodGet, "/api/inspect?updates_only=1", nil))
	if strings.Contains(rec3.Body.String(), `"codex-cli":"outdated"`) {
		t.Fatalf("failed second updates_only leaked stale outdated env_state: %s", rec3.Body.String())
	}
}

func TestGUIAuthStaticAssetsNoStore(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}
	assets := []struct {
		path string
		ct   string
		want []byte
	}{
		{"/assets/app.css", "text/css; charset=utf-8", appCSS},
		{"/assets/i18n.js", "application/javascript; charset=utf-8", i18nJS},
		{"/assets/app.js", "application/javascript; charset=utf-8", appJS},
	}
	for _, a := range assets {
		// Unauthenticated request -> 401.
		resp401, err := client.Get(srv.BaseURL() + a.path)
		if err != nil {
			t.Fatalf("unauth GET %s: %v", a.path, err)
		}
		resp401.Body.Close()
		if resp401.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauth GET %s status = %d, want 401", a.path, resp401.StatusCode)
		}
		// Authenticated HEAD -> 200, Cache-Control: no-store, empty body.
		reqHead, _ := http.NewRequest(http.MethodHead, srv.BaseURL()+a.path, nil)
		reqHead.Header.Set(sessionHeaderName, srv.Token())
		respHead, err := client.Do(reqHead)
		if err != nil {
			t.Fatalf("auth HEAD %s: %v", a.path, err)
		}
		headBody, _ := io.ReadAll(respHead.Body)
		respHead.Body.Close()
		if respHead.StatusCode != http.StatusOK || respHead.Header.Get("Cache-Control") != "no-store" || respHead.Header.Get("Content-Type") != a.ct || len(headBody) != 0 {
			t.Fatalf("auth HEAD %s got status=%d cc=%q ct=%q bodyLen=%d", a.path, respHead.StatusCode, respHead.Header.Get("Cache-Control"), respHead.Header.Get("Content-Type"), len(headBody))
		}
		// Authenticated GET -> 200, Cache-Control: no-store, exact bytes.
		reqGet, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+a.path, nil)
		reqGet.Header.Set(sessionHeaderName, srv.Token())
		respGet, err := client.Do(reqGet)
		if err != nil {
			t.Fatalf("auth GET %s: %v", a.path, err)
		}
		gotBody, _ := io.ReadAll(respGet.Body)
		respGet.Body.Close()
		if respGet.StatusCode != http.StatusOK || respGet.Header.Get("Cache-Control") != "no-store" || respGet.Header.Get("Content-Type") != a.ct || !bytes.Equal(gotBody, a.want) {
			t.Fatalf("auth GET %s mismatch: status=%d cc=%q ct=%q len=%d wantLen=%d", a.path, respGet.StatusCode, respGet.Header.Get("Cache-Control"), respGet.Header.Get("Content-Type"), len(gotBody), len(a.want))
		}
	}
}

func TestGUIExplicitInstallSelection(t *testing.T) {
	srv, mirror, _ := newTestGUIServer(t)
	srv.eng.PathStore, srv.eng.MachinePathStore = &testMemPathStore{}, &testMemPathStore{}
	srv.eng.NpmRegistry, srv.eng.NodeMirrorBase = mirror+"/npm/", mirror+"/node"
	srv.eng.ProbeComponentFn = func(context.Context, string) (engine.ComponentProbeResult, bool) {
		return engine.ComponentProbeResult{}, true
	}
	srv.eng.Runner = func(context.Context, string, []string, []string) (string, error) {
		t.Error("unexpected command")
		return "", context.Canceled
	}
	var nodeHits, npmHits atomic.Int32
	srv.eng.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{}`
		switch req.URL.Path {
		case "/node/index.json":
			nodeHits.Add(1)
			body = `[]`
		case "/npm/@openai/codex/latest":
			npmHits.Add(1)
			body = `{"version":"0.200.0"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	srv.eng.DetectOpts.HTTPClient = srv.eng.HTTPClient
	post := func(body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		srv.handleInstall(response, httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(body)))
		return response
	}
	for _, test := range []struct {
		ids  string
		want string
	}{
		{`["codex-cli"]`, "codex-cli"},
		{`["node"]`, "node"},
		{`["codex-cli","node"]`, "node,codex-cli"},
	} {
		inspection := httptest.NewRecorder()
		srv.handleInspect(inspection, httptest.NewRequest(http.MethodGet, "/api/inspect?components_only=1", nil))
		var snapshot struct {
			InventoryID uint64 `json:"inventory_id"`
		}
		if err := json.Unmarshal(inspection.Body.Bytes(), &snapshot); err != nil || snapshot.InventoryID == 0 {
			t.Fatalf("inspect: %v, %s", err, inspection.Body)
		}
		prefix := fmt.Sprintf(`{"target_id":"codex-cli","inventory_id":%d,`, snapshot.InventoryID)
		for _, invalid := range []string{
			`{"target_id":"codex-cli"}`, `{"component_ids":["node"]}`,
			`{"target_id":"codex-cli","component_ids":["node"],"inventory_id":999}`,
			prefix + `"component_ids":[]}`, prefix + `"component_ids":null}`,
			prefix + `"component_ids":["node","node"]}`, prefix + `"component_ids":["codex-cli","git"]}`,
			prefix + `"component_ids":["node","claude-cli"]}`, prefix + `"component_ids":["agent-onboard"]}`,
			prefix + `"component_id":"node","component_ids":["node"]}`,
			prefix + `"component_ids":["node"],"allow_takeover":true}`,
		} {
			if response := post(invalid); response.Code != http.StatusBadRequest {
				t.Fatalf("did not reject %s: %d %s", invalid, response.Code, response.Body)
			}
		}
		if nodeHits.Load() != 0 || npmHits.Load() != 0 {
			t.Fatal("invalid selection started an install")
		}
		response := post(prefix + `"component_ids":` + test.ids + `}`)
		var result engine.InstallComponentsResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
			t.Fatalf("install: %v, %s", err, response.Body)
		}
		var got []string
		for _, item := range result.Results {
			if item.Success {
				t.Fatalf("unexpected success with unavailable Node: %+v", item)
			}
			got = append(got, item.ID)
		}
		if strings.Join(got, ",") != test.want || (nodeHits.Load() > 0) != strings.Contains(test.want, "node") ||
			(npmHits.Load() > 0) != strings.Contains(test.want, "codex-cli") {
			t.Fatalf("selection %s: node=%d npm=%d, %s", test.ids, nodeHits.Load(), npmHits.Load(), response.Body)
		}
		nodeHits.Store(0)
		npmHits.Store(0)
	}
}

func TestGUIInstallSelectionRequiresConfirmedUpdateAndSameCopy(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	item := inspect.ComponentStatus{ID: "node", Installed: true, Managed: true, Location: "original", Version: "20.0.0"}
	srv.rememberInventory(&engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{"codex-cli": {}, "node": item}})
	srv.eng.ProbeComponentFn = func(context.Context, string) (engine.ComponentProbeResult, bool) {
		return engine.ComponentProbeResult{Installed: true, Managed: item.Managed, Location: item.Location, Version: item.Version}, true
	}
	check := func(want bool) {
		t.Helper()
		got := srv.installSelection(context.Background(), "codex-cli", []string{"node"}, srv.inventoryID)
		if (len(got) == 1) != want {
			t.Fatalf("selection=%v, want accepted=%v", got, want)
		}
	}
	check(false)
	srv.updateCache = map[string]engine.ComponentUpdateInfo{"node": {UpdateFailed: true}}
	check(false)
	srv.updateCache["node"] = engine.ComponentUpdateInfo{LatestVersion: "20.0.0", UpdateAvailable: true}
	check(false)
	srv.updateCache["node"] = engine.ComponentUpdateInfo{LatestVersion: "24.0.0", UpdateAvailable: true}
	check(true)
	item.Location = "different"
	check(false)
	item.Managed = false
	srv.updateBase.Components["node"] = item
	check(false)
}

func TestHandleInstallSingleComponentInventoryAndDriftGuard(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var installs atomic.Int32
	extPath := `C:\ext-a\codex.cmd`
	extManaged := false
	extInstalled := true

	srv.eng.Runner = func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
		installs.Add(1)
		return "", errors.New("unexpected install execution")
	}
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		if id == catalog.ComponentCodexCLI {
			return engine.ComponentProbeResult{
				Installed: extInstalled,
				Managed:   extManaged,
				Version:   "0.166.0",
				Location:  extPath,
			}, true
		}
		return engine.ComponentProbeResult{}, true
	}

	inspectRec := httptest.NewRecorder()
	srv.handleInspect(inspectRec, httptest.NewRequest(http.MethodGet, "/api/inspect", nil))
	var snap struct {
		InventoryID uint64 `json:"inventory_id"`
	}
	if err := json.Unmarshal(inspectRec.Body.Bytes(), &snap); err != nil || snap.InventoryID == 0 {
		t.Fatalf("inspect failed: %v, %s", err, inspectRec.Body)
	}

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.handleInstall(rec, httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(body)))
		return rec
	}

	// Missing or stale inventory_id must be rejected with 400.
	for _, body := range []string{
		`{"component_id":"codex-cli","allow_takeover":true}`,
		fmt.Sprintf(`{"component_id":"codex-cli","allow_takeover":true,"inventory_id":%d}`, snap.InventoryID+99),
	} {
		if rec := post(body); rec.Code != http.StatusBadRequest || installs.Load() != 0 {
			t.Fatalf("expected 400 for %s, got %d (installs=%d): %s", body, rec.Code, installs.Load(), rec.Body)
		}
	}

	// Non-npm external component must be rejected for allow_takeover even with valid inventory_id.
	srv.rememberInventory(&engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{
		catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Driver: string(catalog.DriverNpm), Installed: true, Managed: false, Version: "0.166.0", Location: extPath},
		catalog.ComponentGit:      {ID: catalog.ComponentGit, Driver: string(catalog.DriverPortableGit), Installed: true, Managed: false, Version: "2.30.0", Location: `C:\Git\git.exe`},
	}})
	invID := srv.inventoryID
	if rec := post(fmt.Sprintf(`{"component_id":"git","allow_takeover":true,"inventory_id":%d}`, invID)); rec.Code != http.StatusBadRequest || installs.Load() != 0 {
		t.Fatalf("expected 400 for non-npm takeover, got %d (installs=%d): %s", rec.Code, installs.Load(), rec.Body)
	}

	// Same-version path swap (A -> B) before confirmation must be rejected with 400.
	extPath = `C:\ext-b\codex.cmd`
	validBody := fmt.Sprintf(`{"component_id":"codex-cli","allow_takeover":true,"inventory_id":%d}`, invID)
	if rec := post(validBody); rec.Code != http.StatusBadRequest || installs.Load() != 0 {
		t.Fatalf("expected 400 after path swap, got %d (installs=%d): %s", rec.Code, installs.Load(), rec.Body)
	}

	// Turning managed or disappearing before confirmation must also be rejected with 400.
	extPath = `C:\ext-a\codex.cmd`
	extManaged = true
	if rec := post(validBody); rec.Code != http.StatusBadRequest || installs.Load() != 0 {
		t.Fatalf("expected 400 after becoming managed, got %d (installs=%d): %s", rec.Code, installs.Load(), rec.Body)
	}
	extManaged = false
	extInstalled = false
	if rec := post(validBody); rec.Code != http.StatusBadRequest || installs.Load() != 0 {
		t.Fatalf("expected 400 after disappearing, got %d (installs=%d): %s", rec.Code, installs.Load(), rec.Body)
	}
}

func TestHandleUninstallSingleComponentInventoryAndDriftGuard(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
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

	var runnerCalls atomic.Int32
	srv.eng.Runner = func(context.Context, string, []string, []string) (string, error) {
		runnerCalls.Add(1)
		return "", nil
	}

	codexProbe := engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyA}
	wtProbe := engine.ComponentProbeResult{
		ID: catalog.ComponentWT, Installed: true, Version: "1.22.10731.0",
		Location:        "Microsoft Store (Microsoft.WindowsTerminal_1.22.10731.0_x64__8wekyb3d8bbwe)",
		PackageFullName: "Microsoft.WindowsTerminal_1.22.10731.0_x64__8wekyb3d8bbwe",
		BundleVersion:   "2026.100.1.0",
	}
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		switch id {
		case catalog.ComponentCodexCLI:
			return codexProbe, true
		case catalog.ComponentWT:
			return wtProbe, true
		default:
			return engine.ComponentProbeResult{ID: id}, true
		}
	}

	inspect := func() uint64 {
		rec := httptest.NewRecorder()
		srv.handleInspect(rec, httptest.NewRequest(http.MethodGet, "/api/inspect", nil))
		var snap struct {
			InventoryID uint64 `json:"inventory_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil || snap.InventoryID == 0 {
			t.Fatalf("inspect failed: %v, %s", err, rec.Body)
		}
		return snap.InventoryID
	}
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.handleUninstall(rec, httptest.NewRequest(http.MethodPost, "/api/uninstall", strings.NewReader(body)))
		return rec
	}

	invID := inspect()
	for _, body := range []string{
		`{}`,
		`{"all":true}`,
		`{"target_id":"self","all":true}`,
		`{"target_id":"self","all":false}`,
		`{"target_id":"codex-cli"}`,
		fmt.Sprintf(`{"target_id":"codex-cli","all":true,"inventory_id":%d}`, invID),
		fmt.Sprintf(`{"target_id":"codex-cli","inventory_id":%d}`, invID+99),
		fmt.Sprintf(`{"target_id":"claude-cli","inventory_id":%d}`, invID),
	} {
		if rec := post(body); rec.Code != http.StatusBadRequest || runnerCalls.Load() != 0 {
			t.Fatalf("expected 400 for %s, got %d: %s", body, rec.Code, rec.Body)
		}
	}

	validCodex := fmt.Sprintf(`{"target_id":"codex-cli","inventory_id":%d}`, invID)
	for _, drift := range []engine.ComponentProbeResult{
		{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyB},
		{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.26.0", Location: copyA},
		{ID: catalog.ComponentCodexCLI, Installed: true, Managed: true, Version: "0.25.0", Location: copyA},
		{ID: catalog.ComponentCodexCLI, Installed: false},
	} {
		codexProbe = drift
		if rec := post(validCodex); rec.Code != http.StatusBadRequest || runnerCalls.Load() != 0 {
			t.Fatalf("expected 400 on codex drift %+v, got %d: %s", drift, rec.Code, rec.Body)
		}
	}

	validWT := fmt.Sprintf(`{"target_id":"wt","inventory_id":%d}`, invID)
	wtBase := wtProbe
	for _, mutate := range []func(*engine.ComponentProbeResult){
		func(p *engine.ComponentProbeResult) {
			p.PackageFullName = "Microsoft.WindowsTerminal_1.24.11911.0_x64__8wekyb3d8bbwe"
			p.Location = "Microsoft Store (" + p.PackageFullName + ")"
		},
		func(p *engine.ComponentProbeResult) { p.BundleVersion = "2026.215.100.0" },
	} {
		wtProbe = wtBase
		mutate(&wtProbe)
		if rec := post(validWT); rec.Code != http.StatusBadRequest || runnerCalls.Load() != 0 {
			t.Fatalf("expected 400 on Store drift %+v, got %d: %s", wtProbe, rec.Code, rec.Body)
		}
	}
	for _, p := range []string{copyA, copyB} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s untouched after rejected drifts: %v", p, err)
		}
	}

	// Re-inspecting copy B and confirming new inventory_id deletes ONLY copy B.
	codexProbe = engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyB}
	recOK := post(fmt.Sprintf(`{"target_id":"codex-cli","inventory_id":%d}`, inspect()))
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), `"ok":true`) {
		t.Fatalf("expected 200 ok=true after fresh inspect of copy B, got %d: %s", recOK.Code, recOK.Body)
	}
	if _, err := os.Stat(copyB); !os.IsNotExist(err) {
		t.Fatalf("expected confirmed copy B removed, stat err=%v", err)
	}
	if _, err := os.Stat(copyA); err != nil {
		t.Fatalf("expected unconfirmed copy A preserved: %v", err)
	}
}

func TestGUIUpdateCachePopulateMergeAndInvalidateOnError(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	var probes, requests atomic.Int32
	srv.eng.NpmRegistry = "https://registry.invalid"
	srv.eng.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		if req.URL.Path != "/@openai/codex/latest" {
			return nil, errors.New("unexpected package")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"version":"0.118.0"}`)), Request: req}, nil
	})}
	var installed, includeClaude atomic.Bool
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		probes.Add(1)
		if id == catalog.ComponentCodexCLI && installed.Load() {
			return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.118.0"}, true
		}
		if id == catalog.ComponentClaudeCLI && includeClaude.Load() {
			return engine.ComponentProbeResult{ID: id, Installed: true, Version: "1.0.0"}, true
		}
		return engine.ComponentProbeResult{ID: id, Installed: false}, true
	}

	getInspect := func(query string) (engine.DeviceSummary, map[string]engine.ComponentUpdateInfo) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect"+query, nil)
		req.Header.Set(sessionHeaderName, srv.Token())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /api/inspect%s: %v", query, err)
		}
		defer resp.Body.Close()
		var body struct {
			OK      bool                                  `json:"ok"`
			Summary *engine.DeviceSummary                 `json:"summary"`
			Updates map[string]engine.ComponentUpdateInfo `json:"updates"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || !body.OK {
			t.Fatalf("GET /api/inspect%s decode failed: ok=%v summary=%v err=%v", query, body.OK, body.Summary != nil, err)
		}
		if strings.Contains(query, "updates_only") {
			if body.Summary != nil {
				t.Fatal("background response must not replace the local summary")
			}
			return engine.DeviceSummary{}, body.Updates
		}
		if body.Summary == nil {
			t.Fatal("missing local summary")
		}
		return *body.Summary, body.Updates
	}

	local, _ := getInspect("")
	_, empty := getInspect("?updates_only=1")
	if len(empty) != 0 || requests.Load() != 0 || int(probes.Load()) != len(local.Components) {
		t.Fatalf("empty device: probes=%d requests=%d updates=%v", probes.Load(), requests.Load(), empty)
	}
	t.Logf("empty: probes=%d outbound=%d", probes.Load(), requests.Load())
	_, detail := getInspect("?updates_only=1&component_id=codex-cli")
	if len(detail) != 1 || detail[catalog.ComponentCodexCLI].LatestVersion != "0.118.0" || requests.Load() != 1 {
		t.Fatalf("expected one explicit detail lookup, got %v", detail)
	}
	probes.Store(0)
	requests.Store(0)
	installed.Store(true)
	local, _ = getInspect("")
	_, upds := getInspect("?updates_only=1")
	if len(upds) != 1 || int(probes.Load()) != len(local.Components) || requests.Load() != 1 {
		t.Fatalf("startup: probes=%d requests=%d updates=%v", probes.Load(), requests.Load(), upds)
	}
	t.Logf("one installed: probes=%d outbound=%d", probes.Load(), requests.Load())
	if update := upds[catalog.ComponentCodexCLI]; update.LatestVersion != "0.118.0" || !update.ConfirmedLatest || update.UpdateFailed {
		t.Fatalf("updates_only codex-cli = %+v, want 0.118.0", upds[catalog.ComponentCodexCLI])
	}

	// 2. Subsequent plain /api/inspect merges cached remote version automatically.
	sum2, _ := getInspect("")
	if c := sum2.Components[catalog.ComponentCodexCLI]; c.LatestVersion != "0.118.0" || !c.ConfirmedLatest {
		t.Fatalf("cached plain /api/inspect codex-cli = %+v, want latest=0.118.0 confirmed_latest=true", c)
	}
	includeClaude.Store(true)
	getInspect("")
	_, partial := getInspect("?updates_only=1")
	failed := partial[catalog.ComponentClaudeCLI]
	if !failed.UpdateFailed || failed.ConfirmedLatest || failed.UpdateAvailable || !partial[catalog.ComponentCodexCLI].ConfirmedLatest {
		t.Fatalf("partial failure must not affect the other result: %+v", partial)
	}

	// 3. Failing /api/install must still clear server update cache via defer.
	srv.updateCacheMu.Lock()
	curInvID := srv.inventoryID
	srv.updateCacheMu.Unlock()
	reqInst, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/install", strings.NewReader(fmt.Sprintf(`{"component_id":"claude-cli","inventory_id":%d}`, curInvID)))
	reqInst.Header.Set(sessionHeaderName, srv.Token())
	reqInst.Header.Set("Origin", srv.BaseURL())
	reqInst.Header.Set("Content-Type", "application/json")
	respInst, err := client.Do(reqInst)
	if err != nil {
		t.Fatalf("POST /api/install: %v", err)
	}
	respInst.Body.Close()

	probes.Store(0)
	before := requests.Load()
	srv.eng.DetectOpts.EnvAuditFn = func(string, string) detect.EnvAudit {
		t.Error("component refresh should not audit credentials or registry")
		return detect.EnvAudit{}
	}
	sum3, _ := getInspect("?components_only=1")
	if len(sum3.InstalledEnv) != 2 || sum3.Targets[0].ConfigDir != "" || len(sum3.Targets[0].RequiredDeps) == 0 ||
		sum3.WorkspaceDir != "" || requests.Load() != before || int(probes.Load()) != len(sum3.Components) {
		t.Fatalf("component refresh: installed=%d, requests=%d, probes=%d", len(sum3.InstalledEnv), requests.Load()-before, probes.Load())
	}
	if c := sum3.Components[catalog.ComponentCodexCLI]; c.LatestVersion != "" || c.ConfirmedLatest {
		t.Fatalf("post-install-error /api/inspect codex-cli = %+v, want cache cleared", c)
	}
}

func TestGUIUpdateOrderAndComponentIdentity(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var moved atomic.Bool
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		location := "first"
		if moved.Load() {
			location = "second"
		}
		return engine.ComponentProbeResult{ID: id, Installed: id == catalog.ComponentCodexCLI, Version: "1.0.0", Location: location}, true
	}
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	srv.eng.NpmRegistry = "https://registry.invalid"
	srv.eng.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/@openai/codex/latest" {
			return nil, errors.New("unexpected package")
		}
		version := "2.0.0"
		if calls.Add(1) == 1 {
			close(started)
			<-release
			version = "1.0.0"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"version":"` + version + `"}`)), Request: req}, nil
	})}
	request := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/inspect"+query, nil)
		rec := httptest.NewRecorder()
		srv.handleInspect(rec, req)
		return rec
	}
	request("")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request("?updates_only=1") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("first update did not start")
	}
	newer := request("?updates_only=1")
	close(release)
	older := <-done
	if !strings.Contains(newer.Body.String(), `"latest_version":"2.0.0"`) || strings.Contains(older.Body.String(), `"latest_version":"1.0.0"`) {
		t.Fatal("older update was not superseded")
	}
	var result struct {
		Summary engine.DeviceSummary `json:"summary"`
	}
	if err := json.Unmarshal(request("").Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if component := result.Summary.Components[catalog.ComponentCodexCLI]; !component.UpdateAvailable || component.LatestVersion != "2.0.0" {
		t.Fatalf("late response replaced newer result: %+v", component)
	}
	moved.Store(true)
	if err := json.Unmarshal(request("").Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if component := result.Summary.Components[catalog.ComponentCodexCLI]; component.UpdateAvailable || component.LatestVersion != "" {
		t.Fatalf("new installation inherited stale result: %+v", component)
	}
}

func TestGUIStoreUpdatesSkipNpmAndRespectPackageIdentity(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows Store")
	}
	srv, _, _ := newTestGUIServer(t)
	var requests atomic.Int32
	srv.eng.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		if req.URL.Path != "/v7.0/products" {
			return nil, errors.New("unexpected non-Store request")
		}
		body := `{"PackageFullName":"Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	store := engine.ComponentProbeResult{Installed: true, Version: "1.20.0", BundleVersion: "2025.1.1.0", PackageFullName: "first"}
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		if id == catalog.ComponentWT {
			return store, true
		}
		return engine.ComponentProbeResult{}, true
	}
	load := func(query string) bool {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.handleInspect(rec, httptest.NewRequest(http.MethodGet, "/api/inspect"+query, nil))
		var result struct {
			OK      bool                 `json:"ok"`
			Summary engine.DeviceSummary `json:"summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || !result.OK {
			t.Fatalf("invalid response: %v", err)
		}
		return result.Summary.Components[catalog.ComponentWT].UpdateAvailable
	}
	if !load("?check_updates=1") || !load("") || requests.Load() != 1 {
		t.Fatalf("expected one Store lookup and cached update; requests=%d", requests.Load())
	}
	store.PackageFullName = "second"
	if load("") || !load("?check_updates=1") {
		t.Fatal("package replacement must invalidate the cache until rechecked")
	}
	store.BundleVersion = "2026.215.100.0"
	if load("") {
		t.Fatal("bundle version change must invalidate the cache")
	}
}

func TestGUIUninstallSelfOnlyPreservesComponentsConfigsAndProfiles(t *testing.T) {
	srv, _, codexHome := newTestGUIServer(t)
	binDir := filepath.Join(srv.eng.AppHome, "bin")
	binExe, siblingExe := filepath.Join(binDir, "agent-onboard.exe"), filepath.Join(binDir, "other-tool.exe")
	dlDir := filepath.Join(t.TempDir(), "Downloads")
	standaloneExe, dlSibling := filepath.Join(dlDir, "agent-onboard.exe"), filepath.Join(dlDir, "notes.txt")
	managedCodexDir := agent.ManagedInstallDir(srv.eng.AppHome, codex.ManagedSubdir)
	managedNodeDir := filepath.Join(srv.eng.AppHome, "runtimes", "node")

	for _, f := range []string{binExe, siblingExe, standaloneExe, dlSibling, filepath.Join(managedCodexDir, "codex.cmd"), filepath.Join(managedNodeDir, "node.exe")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("payload-"+filepath.Base(f)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(codexHome, "config.toml")
	_ = os.MkdirAll(codexHome, 0o755)
	if err := os.WriteFile(cfgPath, []byte("model = \"original-before-onboard\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.eng.ConfigureDirect(context.Background(), engine.DirectConfigureOptions{
		Agent: "codex-cli", BaseURL: "https://api.example.com/v1", APIKey: "sk-keep-me-123456", Model: "gpt-5-codex",
	}); err != nil {
		t.Fatalf("ConfigureDirect: %v", err)
	}
	cfgBefore, _ := os.ReadFile(cfgPath)

	st, err := state.Load(srv.eng.AppHome, srv.eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	st.SelfBinDir = binDir
	st.AddSelfPathEntry(binDir)
	tg := st.EnsureTarget(catalog.ComponentCodexCLI)
	tg.ManagedInstall, tg.InstallDir = true, managedCodexDir
	st.AddTargetPathEntry(catalog.ComponentCodexCLI, managedCodexDir)
	rt := st.EnsureRuntime(catalog.ComponentNode)
	rt.InstallDir = managedNodeDir
	st.AddRuntimePathEntry(catalog.ComponentNode, managedNodeDir)
	if err := state.Save(srv.eng.AppHome, st); err != nil {
		t.Fatal(err)
	}

	ps := &testMemPathStore{val: strings.Join([]string{binDir, managedCodexDir, managedNodeDir, `C:\Windows\System32`}, string(os.PathListSeparator))}
	srv.eng.PathStore, srv.eng.MachinePathStore = ps, &testMemPathStore{}
	srv.eng.ExePathFn = func() (string, error) { return standaloneExe, nil }

	rec := httptest.NewRecorder()
	srv.handleUninstall(rec, httptest.NewRequest(http.MethodPost, "/api/uninstall", strings.NewReader(`{"target_id":"self"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), `"self_exit":true`) {
		t.Fatalf("expected 200 ok=true self_exit=true with managed components installed, got %d: %s", rec.Code, rec.Body.String())
	}

	for _, removed := range []string{binExe, standaloneExe} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected self binary %s removed, err=%v", removed, err)
		}
	}
	for _, kept := range []string{
		siblingExe, dlSibling,
		filepath.Join(managedCodexDir, "codex.cmd"),
		filepath.Join(managedNodeDir, "node.exe"),
		filepath.Join(srv.eng.AppHome, "profiles", "codex.json"),
		filepath.Join(srv.eng.AppHome, "state.json"),
	} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected %s preserved: %v", kept, err)
		}
	}
	if cfgAfter, err := os.ReadFile(cfgPath); err != nil || !bytes.Equal(cfgAfter, cfgBefore) {
		t.Fatalf("config.toml was mutated or restored during self uninstall")
	}
	if strings.Contains(strings.ToLower(ps.val), strings.ToLower(binDir)) ||
		!strings.Contains(strings.ToLower(ps.val), strings.ToLower(managedCodexDir)) ||
		!strings.Contains(strings.ToLower(ps.val), strings.ToLower(managedNodeDir)) {
		t.Fatalf("unexpected PATH after self uninstall: %q", ps.val)
	}
	if key, found, kErr := srv.eng.ReadSavedAPIKey("codex-cli"); kErr != nil || !found || key != "sk-keep-me-123456" {
		t.Fatalf("expected profile vault intact on reopen, found=%v err=%v", found, kErr)
	}
}

func TestGUIPresetsEndpointAndInspectMetadata(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)

	// 1. GET /api/inspect must include presets metadata for all targets.
	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	req.Header.Set(sessionHeaderName, srv.Token())
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	var insp struct {
		OK      bool `json:"ok"`
		Summary struct {
			Targets []struct {
				TargetID        string `json:"target_id"`
				ConfigFileLabel string `json:"config_file_label"`
				Presets         []struct {
					Key          string `json:"key"`
					Control      string `json:"control"`
					DefaultValue string `json:"default_value"`
					Value        string `json:"value"`
					Enabled      bool   `json:"enabled"`
				} `json:"presets"`
			} `json:"targets"`
		} `json:"summary"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&insp); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	resp.Body.Close()
	if !insp.OK || len(insp.Summary.Targets) == 0 {
		t.Fatalf("unexpected inspect response: %+v", insp)
	}
	presetsByTarget := map[string]int{}
	for _, tg := range insp.Summary.Targets {
		if len(tg.Presets) == 0 {
			t.Fatalf("expected non-empty presets for target %s", tg.TargetID)
		}
		if tg.ConfigFileLabel == "" {
			t.Fatalf("expected non-empty config_file_label for target %s", tg.TargetID)
		}
		presetsByTarget[tg.TargetID] = len(tg.Presets)
		for _, p := range tg.Presets {
			if p.Control == "" {
				t.Fatalf("expected non-empty control for preset %s on %s", p.Key, tg.TargetID)
			}
		}
	}
	if appCnt, ok := presetsByTarget[catalog.ComponentCodexApp]; ok && appCnt >= presetsByTarget[catalog.ComponentCodexCLI] {
		t.Fatalf("expected codex-app presets (%d) to exclude CLI-only presets from codex-cli (%d)", appCnt, presetsByTarget[catalog.ComponentCodexCLI])
	}

	// 2. POST /api/presets persists toggle & value overrides offline without touching credentials.
	pReq, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/presets", strings.NewReader(`{"target_id":"codex-cli","presets":{"project_doc_fallback_filenames":false},"preset_values":{"project_doc_fallback_filenames":""}}`))
	pReq.Header.Set(sessionHeaderName, srv.Token())
	pReq.Header.Set("Origin", srv.BaseURL())
	pReq.Header.Set("Content-Type", "application/json")
	pResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(pReq)
	if err != nil {
		t.Fatalf("POST /api/presets: %v", err)
	}
	var pOut map[string]any
	if err := json.NewDecoder(pResp.Body).Decode(&pOut); err != nil {
		t.Fatalf("decode /api/presets: %v", err)
	}
	pResp.Body.Close()
	if pOut["ok"] != true {
		t.Fatalf("expected /api/presets ok=true, got %+v", pOut)
	}
	st, err := state.LoadReadOnly(srv.eng.AppHome, srv.eng.Version)
	if err != nil {
		t.Fatalf("LoadReadOnly state: %v", err)
	}
	prefs := st.ScopePresetPrefs(catalog.AuthScopeCodex)
	if v, ok := prefs["project_doc_fallback_filenames"]; !ok || v {
		t.Fatalf("expected persisted preset override project_doc_fallback_filenames=false, got %+v", prefs)
	}

	// 3. POST /api/presets with explicit custom text value writes and reflects back in /api/inspect.
	vReq, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/presets", strings.NewReader(`{"target_id":"codex-cli","presets":{"project_doc_fallback_filenames":true},"preset_values":{"project_doc_fallback_filenames":"CLAUDE.md, CURSOR.md"}}`))
	vReq.Header.Set(sessionHeaderName, srv.Token())
	vReq.Header.Set("Origin", srv.BaseURL())
	vReq.Header.Set("Content-Type", "application/json")
	vResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(vReq)
	if err != nil {
		t.Fatalf("POST /api/presets custom value: %v", err)
	}
	vResp.Body.Close()

	insp2Req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	insp2Req.Header.Set(sessionHeaderName, srv.Token())
	insp2Resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(insp2Req)
	if err != nil {
		t.Fatalf("GET /api/inspect after custom value: %v", err)
	}
	var insp2 struct {
		Summary struct {
			Targets []struct {
				TargetID string `json:"target_id"`
				Presets  []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"presets"`
			} `json:"targets"`
		} `json:"summary"`
	}
	if err := json.NewDecoder(insp2Resp.Body).Decode(&insp2); err != nil {
		t.Fatalf("decode inspect2: %v", err)
	}
	insp2Resp.Body.Close()
	foundCustom := false
	for _, tg := range insp2.Summary.Targets {
		if tg.TargetID != catalog.ComponentCodexCLI {
			continue
		}
		for _, p := range tg.Presets {
			if p.Key == "project_doc_fallback_filenames" && p.Value == "CLAUDE.md, CURSOR.md" {
				foundCustom = true
			}
		}
	}
	if !foundCustom {
		t.Fatalf("expected reflected custom preset value in /api/inspect: %+v", insp2)
	}
}

func TestGUIClaudeModelSlotsRoundTrip(t *testing.T) {
	srv, mockURL, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	postJSON := func(path string, body map[string]any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+path, bytes.NewReader(raw))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	inspectClaude := func() engine.TargetStatus {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
		req.Header.Set(sessionHeaderName, srv.Token())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /api/inspect: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			OK      bool                 `json:"ok"`
			Summary engine.DeviceSummary `json:"summary"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || !out.OK {
			t.Fatalf("decode inspect: ok=%v err=%v", out.OK, err)
		}
		for _, tg := range out.Summary.Targets {
			if tg.TargetID == catalog.ComponentClaudeCLI {
				return tg
			}
		}
		t.Fatal("claude-cli target missing from /api/inspect")
		return engine.TargetStatus{}
	}

	// 1. Configure Claude with non-Claude primary model + explicit haiku.
	cfgOut := postJSON("/api/configure", map[string]any{
		"target_id":   "claude-cli",
		"base_url":    mockURL + "/anthropic",
		"api_key":     "sk-ant-gui-slots-1234",
		"model":       "gpt-6-luna",
		"haiku_model": "glm-4-flash",
	})
	if cfgOut["ok"] != true {
		t.Fatalf("POST /api/configure claude failed: %+v", cfgOut)
	}

	claudeHome := srv.eng.AgentHomes["claude"]
	rawSettings, err := os.ReadFile(filepath.Join(claudeHome, "settings.json"))
	if err != nil {
		t.Fatalf("read claude settings.json: %v", err)
	}
	var setMap map[string]any
	if err := json.Unmarshal(rawSettings, &setMap); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	envMap, _ := setMap["env"].(map[string]any)
	if setMap["model"] != "gpt-6-luna" || envMap["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "gpt-6-luna" ||
		envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "gpt-6-luna" || envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4-flash" ||
		envMap["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"] != "1" {
		t.Fatalf("unexpected claude settings.json: %s", string(rawSettings))
	}

	// 2. GET /api/inspect preserves all 4 slots verbatim and exposes 6 converged Claude presets.
	tg := inspectClaude()
	if tg.Model != "gpt-6-luna" || tg.OpusModel != "gpt-6-luna" || tg.SonnetModel != "gpt-6-luna" || tg.HaikuModel != "glm-4-flash" {
		t.Fatalf("inspect claude slots mismatch: model=%q opus=%q sonnet=%q haiku=%q", tg.Model, tg.OpusModel, tg.SonnetModel, tg.HaikuModel)
	}
	if tg.SavedProfile == nil || tg.SavedProfile.HaikuModel != "glm-4-flash" {
		t.Fatalf("inspect claude saved_profile mismatch: %+v", tg.SavedProfile)
	}
	if len(tg.Presets) != 11 {
		t.Fatalf("expected 11 Claude presets in /api/inspect, got %d", len(tg.Presets))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGUITestConfigBlocksPublicPlaintextHTTP(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)

	var logBuf bytes.Buffer
	srv.eng.UI = ui.NewPrinter(strings.NewReader(""), &logBuf, &logBuf)

	var networkHits atomic.Int32
	srv.eng.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			networkHits.Add(1)
			return nil, errors.New("unexpected outbound HTTP request")
		}),
	}

	secret := "sk-public-plaintext-must-not-leak-987654"
	payload, _ := json.Marshal(map[string]any{
		"target_id": "codex-cli",
		"base_url":  "http://relay.example.com/v1",
		"api_key":   secret,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/test", bytes.NewReader(payload))
	req.Header.Set(sessionHeaderName, srv.Token())
	req.Header.Set("Origin", srv.BaseURL())
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /api/test: %v", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /api/test body: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(rawBody, &out); err != nil {
		t.Fatalf("decode /api/test response: %v (raw=%s)", err, string(rawBody))
	}
	if out["ok"] != false || out["code"] != "insecure_http_required" {
		t.Fatalf("expected ok=false and code=insecure_http_required, got %+v", out)
	}
	if networkHits.Load() != 0 {
		t.Fatalf("expected 0 outbound network requests for blocked public HTTP, got %d", networkHits.Load())
	}
	if strings.Contains(string(rawBody), secret) || strings.Contains(logBuf.String(), secret) {
		t.Fatalf("plaintext secret leaked in response or logs")
	}
}

func TestGUIAuditModelEndpoint(t *testing.T) {
	srv, _, codexHome := newTestGUIServer(t)
	client := &http.Client{Timeout: 10 * time.Second}
	secret := "sk-gui-audit-secret-7788990011"

	// 1. Unauthenticated POST /api/audit -> 401
	resp401, err := client.Post(srv.BaseURL()+"/api/audit", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("unauth POST /api/audit: %v", err)
	}
	resp401.Body.Close()
	if resp401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp401.StatusCode)
	}

	// 2. Bad Origin -> 403
	req403, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", strings.NewReader(`{}`))
	req403.Header.Set("Origin", "https://evil.example")
	req403.AddCookie(&http.Cookie{Name: sessionCookieName, Value: srv.Token()})
	resp403, err := client.Do(req403)
	if err != nil {
		t.Fatalf("bad origin POST /api/audit: %v", err)
	}
	resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin status = %d, want 403", resp403.StatusCode)
	}

	// 3. Malformed JSON -> 400
	req400, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", strings.NewReader(`{bad-json`))
	req400.Header.Set(sessionHeaderName, srv.Token())
	req400.Header.Set("Origin", srv.BaseURL())
	resp400, err := client.Do(req400)
	if err != nil {
		t.Fatalf("malformed JSON POST /api/audit: %v", err)
	}
	resp400.Body.Close()
	if resp400.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want 400", resp400.StatusCode)
	}

	// 4a. Unknown field (allow_insecure_http) is rejected with 400 and zero outbound requests.
	var outboundHits atomic.Int32
	srv.eng.HTTPClient = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			outboundHits.Add(1)
			return nil, errors.New("unexpected outbound network call")
		}),
	}
	unknownPayload, _ := json.Marshal(map[string]any{
		"target_id":           "codex-cli",
		"base_url":            "http://relay.example.com/v1",
		"api_key":             secret,
		"model":               "gpt-5-codex",
		"allow_insecure_http": true,
	})
	reqUnknown, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", bytes.NewReader(unknownPayload))
	reqUnknown.Header.Set(sessionHeaderName, srv.Token())
	reqUnknown.Header.Set("Origin", srv.BaseURL())
	respUnknown, err := client.Do(reqUnknown)
	if err != nil {
		t.Fatalf("unknown field POST /api/audit: %v", err)
	}
	respUnknown.Body.Close()
	if respUnknown.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", respUnknown.StatusCode)
	}

	// 4b. Public plaintext http:// blocked with zero outbound requests.
	badPayload, _ := json.Marshal(map[string]any{
		"target_id": "codex-cli",
		"base_url":  "http://relay.example.com/v1",
		"api_key":   secret,
		"model":     "gpt-5-codex",
	})
	reqBlock, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", bytes.NewReader(badPayload))
	reqBlock.Header.Set(sessionHeaderName, srv.Token())
	reqBlock.Header.Set("Origin", srv.BaseURL())
	respBlock, err := client.Do(reqBlock)
	if err != nil {
		t.Fatalf("public HTTP POST /api/audit: %v", err)
	}
	blockRaw, _ := io.ReadAll(respBlock.Body)
	respBlock.Body.Close()
	var blockOut map[string]any
	if err := json.Unmarshal(blockRaw, &blockOut); err != nil || blockOut["ok"] != false || blockOut["code"] != "insecure_http_required" {
		t.Fatalf("expected ok=false code=insecure_http_required, got %s", string(blockRaw))
	}
	if outboundHits.Load() != 0 {
		t.Fatalf("expected 0 outbound hits for blocked public HTTP, got %d", outboundHits.Load())
	}

	// 5. Exclusive op 409 + happy-path audit + zero disk writes + zero secret leak across JSON/curl/SSE logHub
	gateStarted := make(chan struct{}, 1)
	releaseGate := make(chan struct{})
	var gatedOnce atomic.Bool
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gatedOnce.CompareAndSwap(false, true) {
			gateStarted <- struct{}{}
			<-releaseGate
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		if strings.Contains(bodyStr, "pelican riding a bicycle") {
			w.Header().Set("Content-Type", "text/event-stream")
			svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g><animateTransform attributeName="transform" type="rotate" from="0 50 50" to="360 50 50" dur="1s" repeatCount="indefinite"/><circle cx="50" cy="50" r="20"/></g></svg>`
			for _, ch := range []string{svg[:60], svg[60:120], svg[120:]} {
				b, _ := json.Marshal(ch)
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":%s}\n\n", string(b))
			}
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":30,\"output_tokens\":80,\"total_tokens\":110}}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(bodyStr, "confirm_channel") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":  "gpt-5-mini",
				"status": "completed",
				"output": []map[string]any{{"type": "function_call", "name": "confirm_channel", "arguments": `{"code":"AO-TEST01"}`}},
				"usage":  map[string]any{"input_tokens": 30, "output_tokens": 15, "total_tokens": 45},
			})
			return
		}
		txt := "OK"
		if strings.Contains(bodyStr, "糖果") || strings.Contains(bodyStr, "candies") {
			txt = "答案是 21。"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":  "gpt-5-mini",
			"status": "completed",
			"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
			"usage":  map[string]any{"input_tokens": 30, "output_tokens": 15, "total_tokens": 45},
		})
	}))
	defer mockUpstream.Close()
	srv.eng.HTTPClient = mockUpstream.Client()

	const testRunID = "audit-gui-sse-test-1"
	goodPayload, _ := json.Marshal(map[string]any{
		"target_id":        "codex-cli",
		"base_url":         mockUpstream.URL + "/v1",
		"api_key":          secret,
		"model":            "gpt-5-mini",
		"reasoning_effort": "high",
		"run_id":           testRunID,
	})
	sseCh, _ := srv.hub.Subscribe()
	defer srv.hub.Unsubscribe(sseCh)
	type auditCallResult struct {
		status int
		body   string
		err    error
	}
	firstDone := make(chan auditCallResult, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", bytes.NewReader(goodPayload))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		resp, err := client.Do(req)
		if err != nil {
			firstDone <- auditCallResult{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		firstDone <- auditCallResult{status: resp.StatusCode, body: string(b)}
	}()

	select {
	case <-gateStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first /api/audit request to enter exclusive op")
	}

	// Concurrent second request must return 409 Conflict.
	req409, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/audit", bytes.NewReader(goodPayload))
	req409.Header.Set(sessionHeaderName, srv.Token())
	req409.Header.Set("Origin", srv.BaseURL())
	resp409, err := client.Do(req409)
	if err != nil {
		close(releaseGate)
		t.Fatalf("concurrent POST /api/audit: %v", err)
	}
	resp409.Body.Close()
	close(releaseGate)
	if resp409.StatusCode != http.StatusConflict {
		t.Fatalf("concurrent /api/audit status = %d, want 409", resp409.StatusCode)
	}

	res1 := <-firstDone
	if res1.err != nil {
		t.Fatalf("first POST /api/audit error: %v", res1.err)
	}
	if res1.status != http.StatusOK {
		t.Fatalf("first /api/audit status = %d, body = %s", res1.status, res1.body)
	}
	if strings.Contains(res1.body, secret) {
		t.Fatalf("/api/audit JSON response leaked plaintext secret")
	}
	var parsed struct {
		OK     bool                `json:"ok"`
		Report *engine.AuditReport `json:"report"`
	}
	if err := json.Unmarshal([]byte(res1.body), &parsed); err != nil || !parsed.OK || parsed.Report == nil {
		t.Fatalf("unexpected /api/audit payload: %s", res1.body)
	}
	if !parsed.Report.PelicanValid || !parsed.Report.PelicanAnimated || !parsed.Report.Candy.Passed || parsed.Report.Concurrency.Succeeded != 5 {
		t.Fatalf("expected valid animated pelican SVG, passed candy, and 5/5 concurrency, got %+v", parsed.Report)
	}
	if parsed.Report.ReasoningEffort != "high" || parsed.Report.EffectiveEffort != "high" || parsed.Report.ReturnedModel != "gpt-5-mini" {
		t.Fatalf("expected reasoning_effort=high and returned_model=gpt-5-mini, got %+v", parsed.Report)
	}
	if !strings.Contains(parsed.Report.AISummaryText, "$API_KEY") || strings.Contains(parsed.Report.AISummaryText, secret) {
		t.Fatalf("ai_summary_text missing $API_KEY or leaked secret: %s", parsed.Report.AISummaryText)
	}

	// Verify SSE logHub history has zero plaintext secret and audit_progress events streamed 10 checks cleanly.
	_, history := srv.hub.Subscribe()
	for _, line := range history {
		if strings.Contains(line, secret) {
			t.Fatalf("SSE logHub leaked plaintext secret in line: %s", line)
		}
	}
	var auditProgressCount int
	var lastDoneChecks int
	for {
		select {
		case evt := <-sseCh:
			if evt.Event != "audit_progress" {
				continue
			}
			rawEvt, _ := json.Marshal(evt.Data)
			if strings.Contains(string(rawEvt), secret) {
				t.Fatalf("audit_progress SSE leaked plaintext secret: %s", string(rawEvt))
			}
			upd, ok := evt.Data.(engine.AuditProgressUpdate)
			if !ok {
				t.Fatalf("unexpected audit_progress payload type %T", evt.Data)
			}
			if upd.RunID != testRunID {
				t.Fatalf("unexpected audit_progress run_id=%q, want %q", upd.RunID, testRunID)
			}
			done := len(upd.CompletedChecks)
			if done < lastDoneChecks {
				t.Fatalf("audit_progress went backwards: %d -> %d", lastDoneChecks, done)
			}
			lastDoneChecks = done
			auditProgressCount++
		default:
			goto doneDrainSSE
		}
	}
doneDrainSSE:
	if auditProgressCount != 5 || lastDoneChecks != 10 {
		t.Fatalf("expected 5 monotonic audit_progress events reaching 10/10, got count=%d lastDone=%d", auditProgressCount, lastDoneChecks)
	}

	// Verify zero config files written in any agent home directory.
	for name, dir := range map[string]string{
		"codex":       codexHome,
		"claude":      srv.eng.AgentHomes["claude"],
		"antigravity": srv.eng.AgentHomes["antigravity"],
	} {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
			t.Fatalf("audit must be strictly read-only on disk; found files in %s home: %v", name, entries)
		}
	}
}

func TestGUIDisallowUnknownFieldsRejects400(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		_ = srv.Close()
	}()
	go func() { _ = srv.Serve(ctx) }()

	client := &http.Client{Timeout: 5 * time.Second}
	cases := []struct {
		name string
		path string
		body string
	}{
		{"install_components", "/api/install", `{"components":["codex-cli"]}`},
		{"install_empty", "/api/install", `{}`},
		{"uninstall_force", "/api/uninstall", `{"target_id":"codex-cli","force":true}`},
		{"update_check_only", "/api/update", `{"check_only":true}`},
		{"test_presets", "/api/test", `{"target_id":"codex-cli","base_url":"https://api.example.com/v1","api_key":"sk-123","presets":{"a":true}}`},
		{"test_opus_model", "/api/test", `{"target_id":"claude-cli","base_url":"https://api.example.com","api_key":"sk-123","opus_model":"claude-opus"}`},
		{"audit_unknown", "/api/audit", `{"target_id":"codex-cli","unknown_field":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+tc.path, strings.NewReader(tc.body))
			req.Header.Set(sessionHeaderName, srv.Token())
			req.Header.Set("Origin", srv.BaseURL())
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("POST %s: %v", tc.path, err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("POST %s with %s: status=%d want 400 (body=%s)", tc.path, tc.body, resp.StatusCode, string(raw))
			}
		})
	}
}

func TestLogHubControlEventNeverDroppedWhenBufferFull(t *testing.T) {
	hub := newLogHub(200)
	ch, _ := hub.Subscribe()
	defer hub.Unsubscribe(ch)

	// Fill all 64 slots of the subscriber channel with log events.
	for i := 0; i < 64; i++ {
		hub.EmitInfo(fmt.Sprintf("log-line-%d", i))
	}
	if len(ch) != 64 {
		t.Fatalf("expected full 64-slot buffer, got len=%d", len(ch))
	}

	hub.BroadcastStatus(false)
	hub.BroadcastSelfUpdate("1.2.3", true)

	var gotStatusFalse, gotUpdateReady bool
	for len(ch) > 0 {
		evt := <-ch
		if evt.Event == "status" {
			if m, ok := evt.Data.(map[string]any); ok && m["busy"] == false {
				gotStatusFalse = true
			}
		}
		if evt.Event == "self_update" {
			if data, ok := evt.Data.(map[string]any); ok && data["version"] == "1.2.3" && data["ready"] == true {
				gotUpdateReady = true
			}
		}
	}
	if !gotStatusFalse {
		t.Fatalf("status(busy:false) control event was dropped when 64-slot buffer was full")
	}
	if !gotUpdateReady {
		t.Fatalf("self_update control event was dropped when 64-slot buffer was full")
	}
}

func TestGUIURLFileWrittenCleanedAndValidated(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	srv.writeGUIURLFile()

	got, ok := readExistingGUIURL(srv.eng.AppHome)
	if !ok || got != srv.BaseURL() {
		t.Fatalf("readExistingGUIURL = (%q, %v), want (%q, true)", got, ok, srv.BaseURL())
	}

	// Close() must remove gui.url cleanly.
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close(): %v", err)
	}
	if _, ok := readExistingGUIURL(srv.eng.AppHome); ok {
		t.Fatalf("expected gui.url to be deleted after Close()")
	}

	// Regex validation must reject non-loopback, query strings, and malformed URLs.
	badDir := t.TempDir()
	for _, bad := range []string{
		"https://127.0.0.1:8080",
		"http://127.0.0.1:8080/?token=secret",
		"http://localhost:8080",
		"http://192.168.1.10:8080",
		"http://127.0.0.1:8080/evil",
		"javascript:alert(1)",
	} {
		_ = os.WriteFile(filepath.Join(badDir, "gui.url"), []byte(bad), 0o600)
		if u, ok := readExistingGUIURL(badDir); ok {
			t.Fatalf("readExistingGUIURL accepted invalid URL %q -> %q", bad, u)
		}
	}
}

type fakeCloseCheckWindow struct {
	onClose func()
}

func (f *fakeCloseCheckWindow) Close() {
	if f.onClose != nil {
		f.onClose()
	}
}
func (f *fakeCloseCheckWindow) Pos() (int, int, bool) { return 0, 0, false }
func (f *fakeCloseCheckWindow) HWND() uintptr         { return 0 }

func TestServerCloseSetsClosingBeforeWinClose(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	srv.opBusy.Store(true)

	canClose := func() bool { return srv.closing.Load() || !srv.isBusy() }
	if canClose() {
		t.Fatalf("expected canClose() == false while opBusy is true and not closing")
	}

	var allowedInWinClose bool
	srv.nativeMu.Lock()
	srv.nativeWin = &fakeCloseCheckWindow{
		onClose: func() {
			allowedInWinClose = canClose()
		},
	}
	srv.nativeMu.Unlock()

	_ = srv.Close()
	if !allowedInWinClose {
		t.Fatalf("Close() must set s.closing before calling win.Close() to avoid busy close deadlock")
	}
}

func TestGUINetCheckEndpointAndShutdownCancel(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Unauthenticated GET /api/netcheck must return 401.
	resp401, err := client.Get(srv.BaseURL() + "/api/netcheck")
	if err != nil {
		t.Fatalf("unauth GET /api/netcheck: %v", err)
	}
	resp401.Body.Close()
	if resp401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /api/netcheck status = %d, want 401", resp401.StatusCode)
	}

	// 2. Normal response with credentialed proxy redaction + works even while opBusy=true.
	secret := "guiProxyPassSecret777"
	srv.eng.ProxyOverride = &netutil.ProxyConfig{
		Mode:       netutil.ProxyModeEnv,
		Source:     "env",
		HTTPSProxy: "http://alice:" + secret + "@proxy.internal:8080",
		Alive:      true,
	}
	srv.eng.NetworkProbeFn = func(_ context.Context, targetURL string, _ netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult {
		if !checkGeo {
			return netutil.EndpointProbeResult{Reachable: true, StatusCode: http.StatusNoContent, LatencyMs: 42}
		}
		if strings.Contains(targetURL, "claude") {
			return netutil.EndpointProbeResult{Reachable: true, StatusCode: http.StatusOK, LatencyMs: 88, ExitLoc: "HK", GeoBlocked: true}
		}
		return netutil.EndpointProbeResult{Reachable: true, StatusCode: http.StatusOK, LatencyMs: 55, ExitLoc: "US"}
	}
	srv.opBusy.Store(true)
	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/netcheck", nil)
	req.Header.Set(sessionHeaderName, srv.Token())
	resp, err := client.Do(req)
	srv.opBusy.Store(false)
	if err != nil {
		t.Fatalf("GET /api/netcheck while opBusy=true: %v", err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/netcheck status = %d, want 200 (body=%s)", resp.StatusCode, string(rawBody))
	}
	if strings.Contains(string(rawBody), secret) {
		t.Fatalf("/api/netcheck leaked proxy credential: %s", string(rawBody))
	}
	var out struct {
		OK       bool                         `json:"ok"`
		NetCheck engine.OfficialNetworkStatus `json:"netcheck"`
	}
	if err := json.Unmarshal(rawBody, &out); err != nil || !out.OK {
		t.Fatalf("decode /api/netcheck failed: err=%v body=%s", err, string(rawBody))
	}
	if out.NetCheck.Scopes[catalog.AuthScopeCodex].Status != "ok" ||
		out.NetCheck.Scopes[catalog.AuthScopeClaudeCLI].Status != "warn" ||
		out.NetCheck.Scopes[catalog.AuthScopeAntigravityCLI].Status != "ok" {
		t.Fatalf("unexpected /api/netcheck scopes: %+v", out.NetCheck.Scopes)
	}

	// 3. Server.Close() must immediately cancel an in-flight slow /api/netcheck probe (< 1s, not 3s Shutdown).
	started := make(chan struct{}, 3)
	srv.eng.NetworkProbeFn = func(ctx context.Context, _ string, _ netutil.ProxyConfig, _ bool) netutil.EndpointProbeResult {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return netutil.EndpointProbeResult{Reachable: false, ErrorCategory: "network", ErrorDetail: ctx.Err().Error()}
	}
	doneReq := make(chan struct{})
	go func() {
		defer close(doneReq)
		rSlow, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/netcheck", nil)
		rSlow.Header.Set(sessionHeaderName, srv.Token())
		if respSlow, err := client.Do(rSlow); err == nil {
			respSlow.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("slow /api/netcheck probe did not start in time")
	}
	closeStart := time.Now()
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close() during slow /api/netcheck returned error: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= time.Second {
		t.Fatalf("srv.Close() took %v (>= 1s); expected immediate cancellation of /api/netcheck", elapsed)
	}
	select {
	case <-doneReq:
	case <-time.After(2 * time.Second):
		t.Fatalf("in-flight /api/netcheck request did not return after srv.Close()")
	}
}

func TestGUIShutdownClosesSpeculativeNewConn(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	conn, err := net.DialTimeout("tcp", srv.boundAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial speculative TCP conn: %v", err)
	}
	defer conn.Close()
	// Give Serve() a moment to Accept() and register the connection in StateNew.
	time.Sleep(30 * time.Millisecond)

	closeStart := time.Now()
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close() with idle StateNew conn returned error: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed >= time.Second {
		t.Fatalf("srv.Close() took %v (>= 1s); StateNew conn should be closed immediately on shutdown", elapsed)
	}
}

func TestGUIDesktopAppFocusAndLoginGuard(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	client := &http.Client{Timeout: 5 * time.Second}

	storeLoc := `Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)`
	srv.eng.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
		if id == catalog.ComponentCodexApp {
			return engine.ComponentProbeResult{ID: id, Installed: true, Version: "1.2.3.0", Location: storeLoc}, true
		}
		return engine.ComponentProbeResult{}, false
	}
	var launchFocusedCalled bool
	restore := launch.SetDesktopAppHooksForTest(
		func(loc string) bool { return loc == storeLoc },
		func(_ context.Context, loc string, _ []string) (bool, error) {
			launchFocusedCalled = loc == storeLoc
			return loc == storeLoc, nil
		},
	)
	t.Cleanup(restore)

	postJSON := func(ep string, payload any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+ep, bytes.NewReader(b))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", ep, err)
		}
		return out
	}

	// 1. /api/workspace launches or focuses the running desktop app cleanly.
	wsOut := postJSON("/api/workspace", map[string]any{"target_id": catalog.ComponentCodexApp})
	if wsOut["ok"] != true || wsOut["target"] != storeLoc || !launchFocusedCalled {
		t.Fatalf("/api/workspace expected ok=true target=%q called=%v, got %+v", storeLoc, launchFocusedCalled, wsOut)
	}

	// 2. /api/login on running Windows codex-app returns clear UserError block.
	loginOut := postJSON("/api/login", map[string]any{
		"target_id": catalog.ComponentCodexApp,
	})
	if loginOut["ok"] != false || strings.TrimSpace(fmt.Sprint(loginOut["title"])) == "" {
		t.Fatalf("/api/login(codex-app) expected blocked UserError, got %+v", loginOut)
	}
}

func TestGUIAntigravitySurfaceAssetsAndWarningScrubbing(t *testing.T) {
	// 1. Embedded GUI assets support per-target auth mode labels without static data-i18n clobber
	//    and visible warning banner rendering (with redundant #sharedAuthNote removed from GUI).
	htmlStr := string(indexHTML)
	if !strings.Contains(htmlStr, `id="opWarnBar"`) {
		t.Fatalf("index.html missing opWarnBar")
	}
	if strings.Contains(htmlStr, `id="sharedAuthNote"`) {
		t.Fatalf("index.html must not contain removed sharedAuthNote")
	}
	if strings.Contains(htmlStr, `data-i18n="cfg.authModeLabel"`) ||
		strings.Contains(htmlStr, `data-i18n="cfg.authModeXAPIKey"`) ||
		strings.Contains(htmlStr, `data-i18n="cfg.authModeBearer"`) {
		t.Fatalf("index.html must not bind static data-i18n to #selAuthMode label/options")
	}
	appStr := string(appJS)
	for _, want := range []string{"defaultAuthMode", "updateAuthModeCopy", "applyActionSuccess"} {
		if !strings.Contains(appStr, want) {
			t.Fatalf("app.js missing %q", want)
		}
	}
	if strings.Contains(appStr, "defaultClaudeAuthMode") || strings.Contains(appStr, "sharedAuthNote") {
		t.Fatalf("app.js still contains legacy defaultClaudeAuthMode or removed sharedAuthNote")
	}
	i18nStr := string(i18nJS)
	for _, key := range []string{
		"cfg.authModeLabel.antigravity",
		"cfg.authModeXAPIKey.antigravity",
		"cfg.authModeBearer.antigravity",
	} {
		if !strings.Contains(i18nStr, key) {
			t.Fatalf("i18n.js missing key %q", key)
		}
	}
	for _, removed := range []string{"auth.sharedNote.codex", "auth.sharedNote.antigravity"} {
		if strings.Contains(i18nStr, removed) {
			t.Fatalf("i18n.js must not contain removed key %q", removed)
		}
	}

	// 2. /api/configure scrubs secrets in returned warnings and /api/auth/activate emits scrubbed warnings to SSE log.
	srv, _, _ := newTestGUIServer(t)
	secretTag := "sk-warn-scrub-9876543210"
	secretAgyHome := filepath.Join(t.TempDir(), secretTag)
	srv.eng.AgentHomes["antigravity"] = secretAgyHome
	var logBuf bytes.Buffer
	srv.eng.UI = ui.NewPrinter(strings.NewReader(""), &logBuf, &logBuf)
	srv.eng.UI.RegisterSecret(secretTag)

	gwCfgPath := filepath.Join(secretAgyHome, "config", "config.json")
	if err := os.MkdirAll(filepath.Dir(gwCfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gwCfgPath, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	postJSON := func(ep string, payload any) (string, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+ep, bytes.NewReader(b))
		req.Header.Set(sessionHeaderName, srv.Token())
		req.Header.Set("Origin", srv.BaseURL())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		defer resp.Body.Close()
		rawBytes, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(rawBytes, &out); err != nil {
			t.Fatalf("decode %s: %v\n%s", ep, err, string(rawBytes))
		}
		return string(rawBytes), out
	}

	rawCfg, cfgOut := postJSON("/api/configure", map[string]any{
		"target_id": catalog.ComponentAntigravityCLI,
		"base_url":  "https://generativelanguage.googleapis.com",
		"api_key":   "AIzaSyTestGuiWarnKey123456",
		"auth_mode": "x_api_key",
	})
	if cfgOut["ok"] != true {
		t.Fatalf("/api/configure expected ok=true, got %s", rawCfg)
	}
	cfgWarns, _ := cfgOut["warnings"].([]any)
	if len(cfgWarns) == 0 {
		t.Fatalf("/api/configure expected corrupt-backup warning, got %s", rawCfg)
	}
	cfgWarnJoined := fmt.Sprint(cfgWarns)
	if !strings.Contains(cfgWarnJoined, ".corrupt") || strings.Contains(cfgWarnJoined, secretTag) {
		t.Fatalf("/api/configure expected scrubbed corrupt warning, got %v", cfgWarns)
	}

	// Corrupt config.json again before /api/auth/activate(api_key) to verify warning scrubbing + UI.Warn emission.
	if err := os.WriteFile(gwCfgPath, []byte("{corrupt-again"), 0o600); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()
	rawAct, actOut := postJSON("/api/auth/activate", map[string]any{
		"target_id": catalog.ComponentAntigravityCLI,
		"mode":      "api_key",
	})
	if actOut["ok"] != true {
		t.Fatalf("/api/auth/activate expected ok=true, got %s", rawAct)
	}
	resMap, _ := actOut["result"].(map[string]any)
	actWarns, _ := resMap["warnings"].([]any)
	if len(actWarns) == 0 {
		t.Fatalf("/api/auth/activate expected corrupt-backup warning, got %s", rawAct)
	}
	actWarnJoined := fmt.Sprint(actWarns)
	if !strings.Contains(actWarnJoined, ".corrupt") || strings.Contains(actWarnJoined, secretTag) {
		t.Fatalf("/api/auth/activate expected scrubbed corrupt warning, got %v", actWarns)
	}
	if !strings.Contains(logBuf.String(), ".corrupt") || strings.Contains(logBuf.String(), secretTag) {
		t.Fatalf("expected scrubbed corrupt warning in UI log output, got:\n%s", logBuf.String())
	}
}

func TestGUIPolishAssetContracts(t *testing.T) {
	htmlStr := string(indexHTML)
	cssStr := string(appCSS)
	baseStr := string(basecoatCSS)
	jsStr := string(appJS)
	i18nStr := string(i18nJS)

	// 1. Log drawer uses smooth opacity/transform + inert instead of abrupt hidden attribute.
	if !strings.Contains(htmlStr, `<div class="log-drawer" id="logDrawer" inert`) {
		t.Fatalf("index.html #logDrawer must initialize with inert for smooth transitions")
	}
	if !strings.Contains(cssStr, ".log-drawer.is-open") || !strings.Contains(jsStr, "drawer.classList.toggle('is-open'") || !strings.Contains(jsStr, "drawer.inert = !state.logOpen") {
		t.Fatalf("log drawer smooth .is-open / inert wiring missing in app.css or app.js")
	}

	// 2. Ultra-thin 2px pure-CSS indeterminate busy progress line & reduced-motion guard.
	if !strings.Contains(htmlStr, `class="busy-bar"`) || !strings.Contains(cssStr, `body[data-busy="true"] .busy-bar`) || !strings.Contains(jsStr, `document.body.dataset.busy`) {
		t.Fatalf("busy-bar progress line wiring missing across index.html / app.css / app.js")
	}
	if !strings.Contains(cssStr, "@media (prefers-reduced-motion: reduce)") {
		t.Fatalf("app.css missing global prefers-reduced-motion rule")
	}

	// 3. Material Design 3 surface & semantic tokens, elevated pill controls, tabular-nums, min-height auth pane.
	for _, wantBase := range []string{
		"--canvas: #f5f8fc;",
		"--ok: #146c2e;",
		"--warn: #b06000;",
		"--info: #0b57d0;",
		"--err: #b3261e;",
		"--font-sans:",
		"--font-mono:",
		`.input[type="button"],`,
		"select.input {",
	} {
		if !strings.Contains(baseStr, wantBase) {
			t.Fatalf("basecoat.min.css missing expected token/rule %q", wantBase)
		}
	}
	for _, wantCSS := range []string{
		"::-webkit-scrollbar {",
		".win-btn:focus-visible,",
		".sub-pill.is-active { background: #ffffff;",
		".env-item {",
		".env-chip.is-update {",
		"font-variant-numeric: tabular-nums;",
		".target-mode-bar {",
		".target-mode-btn.is-active {",
		".target-kind-tag {",
		".auth-pane { min-height: 146px;",
		".dialog[open] > * { animation: aoDialogIn",
		".dialog > .dialog-std { width: min(460px, 90vw); height: min(470px, calc(100vh - 2rem)); overflow: hidden; }",
		".btn.is-saved",
		"backdrop-filter:",
		".log-drawer > .log-box { background: transparent; }",
		"#btnRestartUpdate {",
		"#btnRestartUpdate.is-ready {",
		"@keyframes aoUpdateBreathe {",
		"@keyframes aoUpdateReadyPulse {",
	} {
		if !strings.Contains(cssStr, wantCSS) {
			t.Fatalf("app.css missing expected polish rule %q", wantCSS)
		}
	}
	for _, rawLine := range strings.Split(strings.ReplaceAll(cssStr, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, ".workspace {") && (!strings.Contains(trimmed, "linear-gradient(") || !strings.Contains(trimmed, "var(--canvas)")) {
			t.Fatalf(".workspace rule must use linear-gradient referencing var(--canvas): %s", trimmed)
		}
		if strings.HasPrefix(trimmed, "#btnRestartUpdate") && strings.Contains(trimmed, "infinite") {
			t.Fatalf("#btnRestartUpdate must use finite pulse iterations to avoid continuous idle repaints: %s", trimmed)
		}
	}

	// 4. Style-hygiene locks: zero inline style="..." in index.html, no redundant !important in app.css, no dead makeBadge.
	if strings.Contains(htmlStr, `style="`) {
		t.Fatalf("index.html must not contain hand-rolled inline style attributes")
	}
	for i, rawLine := range strings.Split(strings.ReplaceAll(cssStr, "\r\n", "\n"), "\n") {
		if !strings.Contains(rawLine, "!important") {
			continue
		}
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, ".view[hidden]") || strings.HasPrefix(trimmed, "*, *::before") || strings.HasPrefix(trimmed, ".ao-spinner") || strings.HasPrefix(trimmed, `body[data-busy="true"]`) {
			continue
		}
		t.Fatalf("app.css:%d contains redundant !important outside [hidden]/prefers-reduced-motion: %s", i+1, trimmed)
	}
	if strings.Contains(jsStr, "makeBadge") || strings.Contains(jsStr, `iframe.setAttribute('style'`) {
		t.Fatalf("app.js must not reintroduce dead makeBadge helper or redundant iframe inline style")
	}

	// 5. Official Antigravity SVG, promoted #targetRow + #targetKindTag, launch button icons, and concise Card 2 copy.
	if !strings.Contains(htmlStr, `<div class="target-mode-bar" id="targetRow"`) || !strings.Contains(htmlStr, `id="targetKindTag"`) {
		t.Fatalf("index.html missing promoted #targetRow mode bar or #targetKindTag")
	}
	for _, wantJS := range []string{
		"wrap.className = 'env-item'",
		"chip.classList.add('is-update')",
		"flashSaveFeedback",
		"cfg.savedBtn",
		`clipPath id="ao-agy-clip"`,
		"M19.94 20.59",
		"#3186FF",
		"#00B95C",
		"#FFE432",
		"#FC413D",
		"kindIconSVG",
		"btn.classList.toggle('is-ready', state.updateReady)",
	} {
		if !strings.Contains(jsStr, wantJS) {
			t.Fatalf("app.js missing expected polish logic %q", wantJS)
		}
	}
	for _, wantI18n := range []string{"'cfg.savedBtn'", "'env.targetRec'", "'auth.choosePrompt': '选择登录方式'", "'auth.choosePrompt': 'Choose a sign-in method'", "使用 Google 账号授权登录。", "Sign in with your Google account."} {
		if !strings.Contains(i18nStr, wantI18n) {
			t.Fatalf("i18n.js missing expected key/copy %q", wantI18n)
		}
	}
	if strings.Contains(i18nStr, "agy ≥ 1.2.15") || strings.Contains(i18nStr, "Free / AI Pro / AI Ultra") || strings.Contains(cssStr, ".shared-auth-note") {
		t.Fatalf("GUI assets must stay concise without verbose tier/version trivia or removed shared-auth-note styles")
	}

	// 6. Monochrome SVG icons replace raw Unicode window controls and colored status/action emojis.
	for _, forbidden := range []string{"⚡", "🟢", "🔴", "🟡"} {
		if strings.Contains(htmlStr, forbidden) || strings.Contains(i18nStr, forbidden) {
			t.Fatalf("GUI HTML/i18n must not contain colored emoji %q", forbidden)
		}
	}
	if strings.Contains(htmlStr, `id="btnMinimize"`) && !strings.Contains(htmlStr, `id="btnMinimize" title="最小化" aria-label="最小化" data-i18n-title="win.minimize" data-i18n-aria="win.minimize" hidden><svg`) {
		t.Fatalf("#btnMinimize must use an inline monochrome SVG")
	}
	if strings.Contains(htmlStr, `id="btnClose"`) && !strings.Contains(htmlStr, `id="btnClose" title="关闭" aria-label="关闭" data-i18n-title="win.close" data-i18n-aria="win.close"><svg`) {
		t.Fatalf("#btnClose must use an inline monochrome SVG")
	}

	// 7. handleTestConfig preserves legitimate xai-* model IDs while stripping ANSI and exact secrets.
	const secretKey = "sk-test-gui-model-exact-987654"
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"xai-grok-3-beta"},{"id":"bad-\u001b[31m`+secretKey+`"}]}`)
		case "/v1/responses":
			_, _ = io.WriteString(w, `{"id":"resp_1","output":[{"type":"message","content":[{"type":"output_text","text":"你好"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()
	srv, _, _ := newTestGUIServer(t)
	srv.eng.HTTPClient = apiSrv.Client()
	body := `{"target_id":"codex-cli","base_url":"` + apiSrv.URL + `/v1","api_key":"` + secretKey + `","model":"xai-grok-3-beta"}`
	req := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleTestConfig(rec, req)
	respStr := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(respStr, `"tested_model":"xai-grok-3-beta"`) || !strings.Contains(respStr, `"xai-grok-3-beta"`) {
		t.Fatalf("handleTestConfig failed or mangled xai-grok-3-beta: %d %s", rec.Code, respStr)
	}
	if strings.Contains(respStr, secretKey) || strings.Contains(respStr, `\u001b[`) {
		t.Fatalf("handleTestConfig leaked secret or ANSI in models: %s", respStr)
	}
}

func TestGUIVersionsEndpointAndVersionInstallValidation(t *testing.T) {
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/@openai/codex" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"dist-tags":{"latest":"0.180.0"},"versions":{"0.172.0":{"version":"0.172.0","engines":{"node":">=20.0.0"}},"0.180.0":{"version":"0.180.0"}}}`)
	}))
	defer npmSrv.Close()

	srv, _, _ := newTestGUIServer(t)
	srv.eng.NpmRegistry = npmSrv.URL
	srv.eng.HTTPClient = npmSrv.Client()

	// 1. Supported npm CLI returns sorted version list.
	req := httptest.NewRequest(http.MethodGet, "/api/versions?component_id=codex", nil)
	rec := httptest.NewRecorder()
	srv.handleVersions(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"0.180.0"`) || !strings.Contains(rec.Body.String(), `"0.172.0"`) {
		t.Fatalf("GET /api/versions?component_id=codex unexpected response: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Unsupported component returns ok=false with clear error.
	reqApp := httptest.NewRequest(http.MethodGet, "/api/versions?component_id=codex-app", nil)
	recApp := httptest.NewRecorder()
	srv.handleVersions(recApp, reqApp)
	if recApp.Code != http.StatusOK || !strings.Contains(recApp.Body.String(), `"ok":false`) {
		t.Fatalf("expected unsupported component to return ok=false: %d %s", recApp.Code, recApp.Body.String())
	}

	// 3. Batch /api/install with version must be rejected with 400.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(`{"target_id":"codex-cli","component_ids":["codex-cli"],"inventory_id":1,"version":"0.172.0"}`))
	reqBad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	srv.handleInstall(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for batch install with version, got %d %s", recBad.Code, recBad.Body.String())
	}

	// 4. Embedded HTML includes inline version selector and bottom-left history button (zero extra dialogs).
	htmlStr := string(indexHTML)
	for _, want := range []string{`id="btnCompDetailVersions"`, `id="selCompHistoryVer"`} {
		if !strings.Contains(htmlStr, want) {
			t.Fatalf("index.html missing %s", want)
		}
	}
}

func readExistingGUIURL(appHome string) (string, bool) {
	if strings.TrimSpace(appHome) == "" {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(appHome, "gui.url"))
	if err != nil {
		return "", false
	}
	u := strings.TrimSpace(string(raw))
	if !loopbackGUIURLPattern.MatchString(u) {
		return "", false
	}
	return u, true
}

func TestServeCleansOnlyStaleOldBinaryUnderInstanceLock(t *testing.T) {
	newUnserved := func(t *testing.T) (*Server, string) {
		t.Helper()
		appHome := filepath.Join(t.TempDir(), "app")
		eng := &engine.Engine{
			Version: "0.2.33-test",
			AppHome: appHome,
			UI:      ui.NewPrinter(nil, io.Discard, io.Discard),
		}
		srv, err := NewServer(Options{
			Engine:              eng,
			NoOpen:              true,
			IdleShutdownTimeout: -1,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		return srv, appHome
	}

	runServeOnce := func(t *testing.T, srv *Server) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- srv.Serve(ctx) }()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if resp, err := http.Get(srv.BaseURL() + "/api/health"); err == nil {
				_ = resp.Body.Close()
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	}

	// Setup isolated executable + .old + unrelated runtime staging & npm-cache directories.
	seed := func(t *testing.T, appHome string) (exePath, oldPath, npmCacheFile, rtStageFile string) {
		t.Helper()
		binDir := filepath.Join(appHome, "bin")
		npmCacheDir := filepath.Join(appHome, "cache", "npm-cache")
		rtStageDir := filepath.Join(appHome, "runtimes", "node.staging")
		for _, d := range []string{binDir, npmCacheDir, rtStageDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		exePath = filepath.Join(binDir, "agent-onboard.exe")
		oldPath = exePath + ".old"
		npmCacheFile = filepath.Join(npmCacheDir, "keep.tgz")
		rtStageFile = filepath.Join(rtStageDir, "keep.bin")
		for _, p := range []string{exePath, oldPath, npmCacheFile, rtStageFile} {
			if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return
	}

	t.Run("skips_cleanup_when_instance_lock_held", func(t *testing.T) {
		srv, appHome := newUnserved(t)
		exePath, oldPath, npmCacheFile, rtStageFile := seed(t, appHome)
		srv.currentExeFn = func() (string, error) { return exePath, nil }

		lk, err := fsutil.AcquireInstanceLock(appHome)
		if err != nil {
			t.Fatalf("AcquireInstanceLock: %v", err)
		}
		defer func() { _ = lk.Release() }()

		runServeOnce(t, srv)

		for _, p := range []string{oldPath, npmCacheFile, rtStageFile} {
			if _, sErr := os.Stat(p); sErr != nil {
				t.Fatalf("expected %s preserved while instance lock is held, stat err=%v", p, sErr)
			}
		}
	})

	t.Run("removes_only_current_exe_old_when_lock_free_and_preserves_caches", func(t *testing.T) {
		srv, appHome := newUnserved(t)
		exePath, oldPath, npmCacheFile, rtStageFile := seed(t, appHome)
		srv.currentExeFn = func() (string, error) { return exePath, nil }

		runServeOnce(t, srv)

		if _, sErr := os.Stat(oldPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected %s removed on Serve when lock is free, stat err=%v", oldPath, sErr)
		}
		for _, p := range []string{exePath, npmCacheFile, rtStageFile} {
			if _, sErr := os.Stat(p); sErr != nil {
				t.Fatalf("GUI Serve must not sweep unrelated artifact %s, stat err=%v", p, sErr)
			}
		}
	})

	t.Run("resolves_symlink_exe_before_removing_stale_old", func(t *testing.T) {
		srv, appHome := newUnserved(t)
		exePath, oldPath, _, _ := seed(t, appHome)
		linkPath := filepath.Join(appHome, "agent-onboard-link.exe")
		if err := os.Symlink(exePath, linkPath); err != nil {
			t.Skipf("os.Symlink unavailable in current environment: %v", err)
		}
		srv.currentExeFn = func() (string, error) { return linkPath, nil }

		runServeOnce(t, srv)

		if _, sErr := os.Stat(oldPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected resolved %s removed when launched via symlink %s, stat err=%v", oldPath, linkPath, sErr)
		}
		if _, sErr := os.Stat(exePath); sErr != nil {
			t.Fatalf("expected target %s preserved, stat err=%v", exePath, sErr)
		}
	})
}

func TestServerCloseClosesListenerWithoutServe(t *testing.T) {
	eng := &engine.Engine{
		Version: "0.2.33-test",
		AppHome: filepath.Join(t.TempDir(), "app"),
		UI:      ui.NewPrinter(nil, io.Discard, io.Discard),
	}
	srv, err := NewServer(Options{
		Engine:              eng,
		NoOpen:              true,
		IdleShutdownTimeout: -1,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	addr := srv.listener.Addr().String()
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("expected listener at %s to be closed after Server.Close() without Serve()", addr)
	}
}

func newNoRedirectClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestBrowserReopenProtectsUnconsumedInitialNonce(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	srv.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	var opened []string
	srv.launchBrowserFn = func(u string) (func(), error) {
		opened = append(opened, u)
		return func() {}, nil
	}
	client := newNoRedirectClient()

	// Mark launch window for initial browser cold start; initial nonce has not yet been consumed.
	srv.markNonceLaunchWindow(srv.now())
	initialURL := srv.URL()

	// Duplicate launch 2s later while first browser is still starting must NOT rotate nonce or open a second window.
	advance(2 * time.Second)
	if srv.handleBrowserReopen() {
		t.Fatalf("handleBrowserReopen() = true while initial nonce is still unconsumed within startup window")
	}
	if len(opened) != 0 {
		t.Fatalf("expected 0 extra browser launches, got %d", len(opened))
	}
	if got := srv.URL(); got != initialURL {
		t.Fatalf("initial nonce URL was mutated: got %q want %q", got, initialURL)
	}

	// First browser now hits initialURL and must receive 303 + session cookie (never 401).
	resp, err := client.Get(initialURL)
	if err != nil {
		t.Fatalf("GET initialURL: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("initial browser GET status = %d, want 303", resp.StatusCode)
	}
	var gotCookie bool
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName && c.Value == srv.Token() {
			gotCookie = true
		}
	}
	if !gotCookie {
		t.Fatalf("expected %s session cookie from initial nonce login", sessionCookieName)
	}

	// Replaying initialURL must still be rejected as one-time nonce.
	replay, err := client.Get(initialURL)
	if err != nil {
		t.Fatalf("replay GET initialURL: %v", err)
	}
	_ = replay.Body.Close()
	if replay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replay status = %d, want 401", replay.StatusCode)
	}

	// Sub-case: if an initial browser crashed without ever consuming its nonce, recovery is allowed after reopenNonceTTL.
	srv2, _, _ := newTestGUIServer(t)
	now2 := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)
	srv2.nowFn = func() time.Time { return now2 }
	var recovered []string
	srv2.launchBrowserFn = func(u string) (func(), error) {
		recovered = append(recovered, u)
		return func() {}, nil
	}
	srv2.markNonceLaunchWindow(now2)
	now2 = now2.Add(reopenNonceTTL + time.Second)
	if !srv2.handleBrowserReopen() {
		t.Fatalf("expected reopen recovery after unconsumed initial nonce exceeded TTL")
	}
	if len(recovered) != 1 {
		t.Fatalf("expected 1 recovery browser launch, got %d", len(recovered))
	}
	_ = srv2.Close()
}

func TestBrowserReopenRotatesShortLivedNonceAndInvalidatesOld(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 25, 18, 10, 0, 0, time.UTC)
	srv.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	var opened []string
	srv.launchBrowserFn = func(u string) (func(), error) {
		opened = append(opened, u)
		return func() {}, nil
	}
	client := newNoRedirectClient()

	// Consume initial nonce (simulating first browser opened and authenticated).
	initialURL := srv.URL()
	resp, err := client.Get(initialURL)
	if err != nil {
		t.Fatalf("initial GET: %v", err)
	}
	cookies := resp.Cookies()
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("initial GET status = %d, want 303", resp.StatusCode)
	}

	// Simulate browser closed, then user reopens 1s later.
	advance(1 * time.Second)
	if !srv.handleBrowserReopen() {
		t.Fatalf("expected reopen after consumed nonce to succeed")
	}
	if len(opened) != 1 || opened[0] == initialURL {
		t.Fatalf("expected fresh rotated URL, got %v (initial %q)", opened, initialURL)
	}
	firstReopenURL := opened[0]

	// Old initial nonce remains rejected, while previously issued session cookie remains valid.
	rOld, err := client.Get(initialURL)
	if err != nil {
		t.Fatalf("GET old nonce: %v", err)
	}
	_ = rOld.Body.Close()
	if rOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old nonce status = %d, want 401", rOld.StatusCode)
	}
	reqWithCookie, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/", nil)
	for _, c := range cookies {
		reqWithCookie.AddCookie(c)
	}
	rCookie, err := client.Do(reqWithCookie)
	if err != nil {
		t.Fatalf("GET with existing cookie: %v", err)
	}
	_ = rCookie.Body.Close()
	if rCookie.StatusCode != http.StatusOK {
		t.Fatalf("existing session cookie status = %d, want 200", rCookie.StatusCode)
	}

	// Let firstReopenURL expire after reopenNonceTTL (15s) without consuming it.
	advance(reopenNonceTTL)
	rExp, err := client.Get(firstReopenURL)
	if err != nil {
		t.Fatalf("GET expired reopen nonce: %v", err)
	}
	_ = rExp.Body.Close()
	if rExp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired reopen nonce status = %d, want 401", rExp.StatusCode)
	}

	// Reopen again after expiry: new nonce works once and fails on replay.
	advance(1 * time.Second)
	if !srv.handleBrowserReopen() {
		t.Fatalf("expected second reopen after expired nonce to succeed")
	}
	if len(opened) != 2 || opened[1] == firstReopenURL {
		t.Fatalf("expected second distinct rotated URL, got %v", opened)
	}
	secondReopenURL := opened[1]

	r2, err := client.Get(secondReopenURL)
	if err != nil {
		t.Fatalf("GET secondReopenURL: %v", err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusSeeOther {
		t.Fatalf("secondReopenURL status = %d, want 303", r2.StatusCode)
	}
	r2Replay, err := client.Get(secondReopenURL)
	if err != nil {
		t.Fatalf("replay GET secondReopenURL: %v", err)
	}
	_ = r2Replay.Body.Close()
	if r2Replay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("secondReopenURL replay status = %d, want 401", r2Replay.StatusCode)
	}
}

func TestBrowserReopenDebounceAndIdleSemantics(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 25, 18, 20, 0, 0, time.UTC)
	srv.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	var shouldFail bool
	var launchedURLs []string
	srv.launchBrowserFn = func(u string) (func(), error) {
		launchedURLs = append(launchedURLs, u)
		if shouldFail {
			return nil, errors.New("browser spawn failed")
		}
		return func() {}, nil
	}
	client := newNoRedirectClient()

	// 1. Before any client ever connected (everConnected == false), a failed reopen after TTL
	//    must NOT flip everConnected or set lastHeartbeat, and must invalidate its unused nonce.
	srv.markNonceLaunchWindow(srv.now())
	advance(reopenNonceTTL + time.Second)
	shouldFail = true
	if srv.handleBrowserReopen() {
		t.Fatalf("expected failed browser launch to return false")
	}
	if len(launchedURLs) != 1 {
		t.Fatalf("expected 1 failed launch attempt, got %d", len(launchedURLs))
	}
	failedURL := launchedURLs[0]
	srv.clientMu.Lock()
	ever, lastHB := srv.everConnected, srv.lastHeartbeat
	srv.clientMu.Unlock()
	if ever || !lastHB.IsZero() {
		t.Fatalf("failed reopen mutated idle state: everConnected=%v lastHeartbeat=%v", ever, lastHB)
	}
	// The nonce generated for the failed launch must already be invalidated (401).
	rFail, err := client.Get(failedURL)
	if err != nil {
		t.Fatalf("GET failedURL: %v", err)
	}
	_ = rFail.Body.Close()
	if rFail.StatusCode != http.StatusUnauthorized {
		t.Fatalf("failed launch nonce must be invalidated, got %d want 401", rFail.StatusCode)
	}

	// 2. Within 500ms debounce window, rapid reopen signals must NOT launch another browser.
	shouldFail = false
	advance(100 * time.Millisecond)
	if srv.handleBrowserReopen() {
		t.Fatalf("reopen inside 500ms debounce window should be suppressed")
	}
	if len(launchedURLs) != 1 {
		t.Fatalf("debounced reopen should not spawn browser, got %d", len(launchedURLs))
	}

	// 3. Past 500ms debounce (even though <15s!), retry succeeds because failed nonce was invalidated.
	//    Since everConnected is still false, successful launch must NOT forge everConnected=true.
	advance(500 * time.Millisecond)
	if !srv.handleBrowserReopen() {
		t.Fatalf("expected retry after 500ms debounce to succeed")
	}
	if len(launchedURLs) != 2 {
		t.Fatalf("expected 2 total launches, got %d", len(launchedURLs))
	}
	srv.clientMu.Lock()
	everAfterRetry, lastHBAfterRetry := srv.everConnected, srv.lastHeartbeat
	srv.clientMu.Unlock()
	if everAfterRetry || !lastHBAfterRetry.IsZero() {
		t.Fatalf("reopen before first connection must not forge everConnected: ever=%v lastHB=%v", everAfterRetry, lastHBAfterRetry)
	}

	// 4. Consume nonce + visit / so everConnected becomes true with a known heartbeat timestamp.
	rLogin, err := client.Get(launchedURLs[1])
	if err != nil {
		t.Fatalf("GET retry URL: %v", err)
	}
	cookies := rLogin.Cookies()
	_ = rLogin.Body.Close()
	if rLogin.StatusCode != http.StatusSeeOther {
		t.Fatalf("retry login status = %d, want 303", rLogin.StatusCode)
	}
	reqHome, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/", nil)
	for _, c := range cookies {
		reqHome.AddCookie(c)
	}
	rHome, err := client.Do(reqHome)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = rHome.Body.Close()

	oldHB := time.Date(2026, 12, 25, 18, 20, 10, 0, time.UTC)
	srv.clientMu.Lock()
	srv.lastHeartbeat = oldHB
	srv.clientMu.Unlock()

	// Failed reopen while everConnected==true must NOT refresh lastHeartbeat.
	advance(1 * time.Second)
	shouldFail = true
	if srv.handleBrowserReopen() {
		t.Fatalf("expected failed reopen to return false")
	}
	srv.clientMu.Lock()
	hbAfterFail := srv.lastHeartbeat
	srv.clientMu.Unlock()
	if !hbAfterFail.Equal(oldHB) {
		t.Fatalf("failed reopen changed lastHeartbeat: got %v want %v", hbAfterFail, oldHB)
	}

	// Successful reopen while everConnected==true refreshes lastHeartbeat to curNow.
	advance(1 * time.Second)
	shouldFail = false
	if !srv.handleBrowserReopen() {
		t.Fatalf("expected successful reopen to return true")
	}
	srv.clientMu.Lock()
	hbAfterOK := srv.lastHeartbeat
	srv.clientMu.Unlock()
	if !hbAfterOK.Equal(srv.now()) {
		t.Fatalf("successful reopen did not refresh lastHeartbeat: got %v want %v", hbAfterOK, srv.now())
	}
}

func TestServeSecondInstanceBrowserFallbackSignalsIPCWithoutLaunchingBrowser(t *testing.T) {
	runSecondInstance := func(t *testing.T, signalOK bool) int {
		t.Helper()
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		_ = os.MkdirAll(appHome, 0o700)
		// Seed a valid gui.url to prove the second instance never launches it directly.
		_ = os.WriteFile(filepath.Join(appHome, "gui.url"), []byte("http://127.0.0.1:43210"), 0o600)

		eng := &engine.Engine{
			AppHome: appHome,
			UI:      ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		}
		auto := false
		srv, err := NewServer(Options{
			Engine:              eng,
			ListenAddr:          "127.0.0.1:0",
			IdleShutdownTimeout: -1,
			NoOpen:              false,
			EnableAutoUpdate:    &auto,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer func() { _ = srv.Close() }()

		var signalCalls int
		srv.acquireLockFn = func(string) (func(), bool, error) { return nil, true, nil }
		srv.activateNativeFn = func() bool { return false }
		srv.signalReopenFn = func(gotHome string) bool {
			if gotHome != appHome {
				t.Errorf("signalReopenFn appHome = %q, want %q", gotHome, appHome)
			}
			signalCalls++
			return signalOK
		}
		srv.launchBrowserFn = func(u string) (func(), error) {
			t.Fatalf("second instance must never launch browser directly (got %q)", u)
			return nil, nil
		}

		if err := srv.Serve(context.Background()); err != nil {
			t.Fatalf("Serve: %v", err)
		}
		return signalCalls
	}

	if n := runSecondInstance(t, true); n != 1 {
		t.Fatalf("signalReopenFn calls (ok=true) = %d, want 1", n)
	}
	if n := runSecondInstance(t, false); n != 1 {
		t.Fatalf("signalReopenFn calls (ok=false) = %d, want 1", n)
	}
}

func TestServerBrowserCleanAccumulatesAndRunsAllOnClose(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	var counts [3]atomic.Int32
	for i := range counts {
		idx := i
		srv.setBrowserClean(func() { counts[idx].Add(1) })
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for i := range counts {
		if got := counts[i].Load(); got != 1 {
			t.Fatalf("cleanup[%d] called %d times, want 1", i, got)
		}
	}
	// Cleanup registered after Close() must execute immediately.
	var late atomic.Int32
	srv.setBrowserClean(func() { late.Add(1) })
	if got := late.Load(); got != 1 {
		t.Fatalf("post-Close cleanup called %d times, want 1", got)
	}
}

func TestBrowserReopenConcurrentCloseNoDeadlockAndCleansInFlightProfile(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	now := time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC)
	srv.nowFn = func() time.Time { return now }
	srv.nonceMu.Lock()
	srv.nonceUsed = true
	srv.nonceMu.Unlock()

	launchEntered := make(chan struct{})
	releaseLaunch := make(chan struct{})
	var inFlightCleaned atomic.Int32

	srv.launchBrowserFn = func(string) (func(), error) {
		close(launchEntered)
		<-releaseLaunch
		return func() { inFlightCleaned.Add(1) }, nil
	}

	watcherDone := make(chan struct{})
	reopenTrigger := make(chan struct{}, 1)
	stopCh := make(chan struct{})
	stopEntered := make(chan struct{})
	var stopCalls atomic.Int32
	srv.startReopenWatchFn = func(_ string, onReopen func()) (func(), error) {
		go func() {
			defer close(watcherDone)
			for {
				select {
				case <-stopCh:
					return
				case <-reopenTrigger:
					onReopen()
				}
			}
		}()
		return sync.OnceFunc(func() {
			stopCalls.Add(1)
			close(stopCh)
			close(stopEntered)
			<-watcherDone
		}), nil
	}

	srv.startBrowserReopenWatcher()
	reopenTrigger <- struct{}{}
	<-launchEntered

	// Start Close() while reopen callback is blocked inside launchBrowserFn,
	// and wait until Close() has actually entered stopReopen() before releasing.
	closeDone := make(chan error, 1)
	go func() { closeDone <- srv.Close() }()
	select {
	case <-stopEntered:
	case <-time.After(3 * time.Second):
		close(releaseLaunch)
		t.Fatalf("Close did not enter stopReopen() while reopen launch was in flight")
	}

	// Release the in-flight launch; Close() must finish promptly with zero deadlock
	// and must still run the cleanup returned by the in-flight launch.
	close(releaseLaunch)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Close deadlocked waiting for reopen watcher")
	}

	if got := inFlightCleaned.Load(); got != 1 {
		t.Fatalf("in-flight cleanup called %d times, want 1", got)
	}
	if got := stopCalls.Load(); got != 1 {
		t.Fatalf("stopReopen called %d times, want 1", got)
	}
	if srv.handleBrowserReopen() {
		t.Fatalf("handleBrowserReopen must return false after Close")
	}
}

func TestServeResolvesDefaultAppHomeWhenEngineAppHomeEmpty(t *testing.T) {
	isoBase := t.TempDir()
	t.Setenv("LOCALAPPDATA", isoBase)
	t.Setenv("XDG_DATA_HOME", isoBase)
	t.Setenv("HOME", isoBase)
	t.Setenv("AGENT_ONBOARD_HOME", "")

	wantHome, err := state.AppHome()
	if err != nil || strings.TrimSpace(wantHome) == "" {
		t.Fatalf("state.AppHome() = (%q, %v)", wantHome, err)
	}
	binDir := filepath.Join(wantHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(binDir, "agent-onboard.exe")
	oldPath := exePath + ".old"
	_ = os.WriteFile(exePath, []byte("cur"), 0o600)
	_ = os.WriteFile(oldPath, []byte("old"), 0o600)

	// Production GUI startup constructs Engine with empty AppHome.
	eng := &engine.Engine{
		Version: "0.2.33-test",
		UI:      ui.NewPrinter(nil, io.Discard, io.Discard),
	}
	disableAuto := false
	srv, err := NewServer(Options{
		Engine:              eng,
		IdleShutdownTimeout: -1,
		EnableAutoUpdate:    &disableAuto,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if srv.appHome != wantHome {
		t.Fatalf("srv.appHome = %q, want %q", srv.appHome, wantHome)
	}

	var lockHome, watchHome string
	watcherStarted := make(chan struct{}, 1)
	srv.currentExeFn = func() (string, error) { return exePath, nil }
	srv.canRunNativeFn = func() bool { return false }
	srv.acquireLockFn = func(home string) (func(), bool, error) {
		lockHome = home
		return func() {}, false, nil
	}
	srv.launchBrowserFn = func(string) (func(), error) { return func() {}, nil }
	srv.startReopenWatchFn = func(home string, _ func()) (func(), error) {
		watchHome = home
		select {
		case watcherStarted <- struct{}{}:
		default:
		}
		return func() {}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	select {
	case <-watcherStarted:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatalf("startReopenWatchFn was not invoked when eng.AppHome was empty")
	}

	if lockHome != wantHome {
		t.Fatalf("acquireLockFn received %q, want %q", lockHome, wantHome)
	}
	if watchHome != wantHome {
		t.Fatalf("startReopenWatchFn received %q, want %q", watchHome, wantHome)
	}
	if _, ok := readExistingGUIURL(wantHome); !ok {
		t.Fatalf("expected gui.url written under resolved default AppHome %q", wantHome)
	}
	if _, sErr := os.Stat(oldPath); !os.IsNotExist(sErr) {
		t.Fatalf("expected %s cleaned on Serve even when eng.AppHome was empty, stat err=%v", oldPath, sErr)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
}

func TestWatchIdleShutdownWaitsForActiveReopenNonce(t *testing.T) {
	eng := &engine.Engine{
		Version: "0.2.33-test",
		AppHome: filepath.Join(t.TempDir(), "app"),
		UI:      ui.NewPrinter(nil, io.Discard, io.Discard),
	}
	srv, err := NewServer(Options{
		Engine:              eng,
		NoOpen:              true,
		IdleShutdownTimeout: 8 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	t0 := time.Date(2026, 12, 25, 22, 0, 0, 0, time.UTC)
	if !srv.consumeNonce(srv.nonce) {
		t.Fatal("initial nonce must consume")
	}
	if _, _, ok := srv.rotateReopenNonce(t0); !ok {
		t.Fatal("rotateReopenNonce failed")
	}
	// At t0 + 10s (> 8s idleTimeout, < 15s reopenNonceTTL), reopen nonce is still active.
	if !srv.hasActiveReopenNonce(t0.Add(10 * time.Second)) {
		t.Fatal("expected active reopen nonce at +10s to suppress premature idle shutdown")
	}
	// Once TTL elapses (+15s), reopen nonce is no longer active so idle shutdown may proceed.
	if srv.hasActiveReopenNonce(t0.Add(reopenNonceTTL)) {
		t.Fatal("expected expired reopen nonce at +15s to allow idle shutdown")
	}
}

func findHeadlessBrowserForTest() string {
	if override := strings.TrimSpace(os.Getenv("E2E_BROWSER")); override != "" {
		return override
	}
	var paths []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			if base := os.Getenv(env); base != "" {
				paths = append(paths,
					filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				)
			}
		}
	case "darwin":
		paths = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	default:
		for _, bin := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "microsoft-edge-stable"} {
			if p, err := exec.LookPath(bin); err == nil {
				return p
			}
		}
	}
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func TestGUIBrowserE2ESmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping browser E2E in -short mode")
	}
	requireE2E := os.Getenv("AGENT_ONBOARD_REQUIRE_BROWSER_E2E") == "1"
	envFailOrSkip := func(format string, args ...any) {
		t.Helper()
		if requireE2E {
			t.Fatalf("required browser E2E prerequisite failed: "+format, args...)
		}
		t.Skipf("browser E2E unavailable: "+format, args...)
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		envFailOrSkip("node not found: %v", err)
	}
	browserBin := findHeadlessBrowserForTest()
	if browserBin == "" {
		envFailOrSkip("no Edge/Chrome binary found")
	}

	prevLang := i18n.Current()
	i18n.Set(i18n.LocaleZHCN)
	t.Cleanup(func() { i18n.Set(prevLang) })

	srv, _, codexHome := newTestGUIServer(t)
	const secret = "sk-browser-e2e-secret-998877665544"
	var upstreamHits atomic.Int32
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_hits":
			_, _ = fmt.Fprintf(w, "%d", upstreamHits.Load())
			return
		case "/_set_en":
			i18n.Set(i18n.LocaleEN)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		upstreamHits.Add(1)
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"},{"id":"gpt-5-mini"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, "pelican riding a bicycle") {
			w.Header().Set("Content-Type", "text/event-stream")
			svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 120"><g><animateTransform attributeName="transform" type="rotate" from="0 60 60" to="360 60 60" dur="1s" repeatCount="indefinite"/><circle cx="60" cy="60" r="24"/></g></svg>`
			for _, ch := range []string{svg[:80], svg[80:160], svg[160:]} {
				b, _ := json.Marshal(ch)
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":%s}\n\n", b)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				time.Sleep(15 * time.Millisecond)
			}
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.4\",\"status\":\"completed\",\"usage\":{\"input_tokens\":30,\"output_tokens\":80,\"total_tokens\":110}}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body, "confirm_channel") {
			code := "AO-TEST01"
			if idx := strings.Index(body, "AO-"); idx >= 0 {
				end := idx + 3
				for end < len(body) && ((body[end] >= 'A' && body[end] <= 'Z') || (body[end] >= '0' && body[end] <= '9')) {
					end++
				}
				if end > idx+3 {
					code = body[idx:end]
				}
			}
			argsJSON, _ := json.Marshal(map[string]string{"code": code})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "gpt-5.4", "status": "completed",
				"output": []map[string]any{{"type": "function_call", "name": "confirm_channel", "arguments": string(argsJSON)}},
				"usage":  map[string]any{"input_tokens": 30, "output_tokens": 15, "total_tokens": 45},
			})
			return
		}
		txt := "OK"
		if strings.Contains(body, "糖果") || strings.Contains(body, "candies") {
			txt = "答案是 21。"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-5.4", "status": "completed",
			"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
			"usage":  map[string]any{"input_tokens": 30, "output_tokens": 15, "total_tokens": 45},
		})
	}))
	defer mockUpstream.Close()
	srv.eng.HTTPClient = mockUpstream.Client()

	const script = `
const { spawn } = require('child_process'), fs = require('fs'), path = require('path');
const envErr = (m) => { console.log('ENV_UNAVAILABLE:' + m); process.exit(0); };
if (typeof WebSocket !== 'function') envErr('Node < 22 lacks native WebSocket');
const env = process.env;
const args = ['--headless=new','--disable-gpu','--no-first-run','--no-default-browser-check','--disable-extensions','--remote-debugging-port=0','--window-size=960,640','--user-data-dir='+env.E2E_PROFILE,'about:blank'];
if (process.platform === 'linux') args.push('--no-sandbox','--disable-dev-shm-usage');
let proc;
try { proc = spawn(env.E2E_BROWSER, args, { stdio: ['ignore','ignore','pipe'], detached: process.platform !== 'win32' }); }
catch (e) { envErr('spawn sync failed: ' + (e.code || e.message)); }
if (proc.pid) fs.writeFileSync(env.E2E_PID_FILE, String(proc.pid));
const kill = () => { try { process.platform !== 'win32' && proc.pid ? process.kill(-proc.pid, 'SIGKILL') : proc.kill('SIGKILL'); } catch {} };
process.on('exit', kill);
const snapDir = (dir) => {
  const out = {};
  const walk = (d) => { if (!fs.existsSync(d)) return; for (const e of fs.readdirSync(d, { withFileTypes: true })) { const p = path.join(d, e.name); e.isDirectory() ? walk(p) : (out[path.relative(dir, p)] = fs.readFileSync(p, 'base64')); } };
  walk(dir); return JSON.stringify(out);
};
(async () => {
  const wsBrowser = await new Promise((res) => {
    let buf = ''; const t = setTimeout(() => res(''), 8000);
    proc.on('error', (e) => { clearTimeout(t); res('ERR:' + (e.code || e.message)); });
    proc.stderr.on('data', (d) => { buf += d; const m = buf.match(/DevTools listening on (ws:\/\/127\.0\.0\.1:\d+\/\S+)/); if (m) { clearTimeout(t); res(m[1]); } });
  });
  if (!wsBrowser || wsBrowser.startsWith('ERR:')) envErr('browser CDP unavailable (' + (wsBrowser || 'timeout') + ')');
  const host = new URL(wsBrowser).host;
  let pageWS = '';
  for (let i = 0; i < 30 && !pageWS; i++) {
    const list = await fetch('http://' + host + '/json/list').then(r => r.json()).catch(() => []);
    pageWS = (list.find(x => x.type === 'page' && x.webSocketDebuggerUrl) || {}).webSocketDebuggerUrl || '';
    if (!pageWS) await new Promise(r => setTimeout(r, 100));
  }
  if (!pageWS) throw new Error('no CDP page target');
  const ws = new WebSocket(pageWS);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
  let seq = 0; const pend = new Map(), errs = [];
  ws.onmessage = (ev) => {
    const m = JSON.parse(String(ev.data));
    if (m.id && pend.has(m.id)) { const p = pend.get(m.id); pend.delete(m.id); m.error ? p.rej(new Error(m.error.message)) : p.res(m.result); }
    else if (m.method === 'Runtime.exceptionThrown') errs.push('exception:' + JSON.stringify(m.params));
    else if (m.method === 'Runtime.consoleAPICalled' && m.params?.type === 'error') errs.push('console:' + m.params.args.map(a => a.description || a.value).join(' '));
  };
  const cdp = (method, params = {}, ms = 15000) => new Promise((res, rej) => {
    const id = ++seq, t = setTimeout(() => { pend.delete(id); rej(new Error('timeout:' + method)); }, ms);
    pend.set(id, { res: v => { clearTimeout(t); res(v); }, rej: e => { clearTimeout(t); rej(e); } });
    ws.send(JSON.stringify({ id, method, params }));
  });
  const ev = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true });
    if (r.exceptionDetails) throw new Error('eval:' + r.exceptionDetails.text);
    return r.result.value;
  };
  const wait = async (expr, label) => {
    for (let i = 0; i < 150; i++) { if (await ev('Boolean(' + expr + ')')) return; await new Promise(r => setTimeout(r, 100)); }
    throw new Error('wait timeout: ' + label);
  };
  try { await cdp('Page.enable', {}, 5000); } catch { envErr('renderer unresponsive to Page.enable'); }
  await cdp('Runtime.enable');
  await cdp('Page.navigate', { url: env.E2E_BOOT_URL });
  await wait("document.getElementById('mainView') && !document.getElementById('mainView').hidden && document.querySelectorAll('#groupTabs button').length === 3", 'workbench');
  const fetches = await ev("(async()=>{let n=0,f=window.fetch;window.fetch=(...a)=>{n++;return f(...a);};try{const b=[...document.querySelectorAll('#groupTabs button')];b[1].click();b[2].click();b[0].click();await new Promise(r=>setTimeout(r,80));return n;}finally{window.fetch=f;}})()");
  if (fetches !== 0) throw new Error('brand tab switch fired fetches=' + fetches);
  const ov = await ev("(()=>{const c=document.getElementById('btnChooseAPIKey');if(c&&!c.closest('#authChoosePane').hidden)c.click();const u=document.getElementById('inpBaseURL'),k=document.getElementById('inpAPIKey');u.value=" + JSON.stringify(env.E2E_UPSTREAM + '/v1') + ";u.dispatchEvent(new Event('input',{bubbles:true}));k.value=" + JSON.stringify(env.E2E_SECRET) + ";k.dispatchEvent(new Event('input',{bubbles:true}));const f=document.querySelector('#authAPIKeyPane .auth-footer');return {footer:f.scrollWidth-f.clientWidth,page:document.documentElement.scrollWidth-document.documentElement.clientWidth};})()");
  if (ov.footer > 1 || ov.page > 1) throw new Error('layout overflow=' + JSON.stringify(ov));
  await ev("document.getElementById('btnSaveCfg').click()");
  await wait("!document.body.classList.contains('is-busy') && !document.getElementById('btnSaveCfg').disabled", 'save');
  let cfg = ''; for (let i = 0; i < 20 && !cfg; i++) { try { cfg = fs.readFileSync(env.E2E_CFG, 'utf8'); } catch {} if (!cfg) await new Promise(r => setTimeout(r, 50)); }
  if (!cfg.includes(env.E2E_UPSTREAM + '/v1')) throw new Error('config.toml missing verbatim URL');
  const hitsAfterSave = Number(await fetch(env.E2E_UPSTREAM + '/_hits').then(r => r.text()));
  if (hitsAfterSave !== 0) throw new Error('Save must be offline, hits=' + hitsAfterSave);
  const homeBeforeTest = snapDir(env.E2E_HOME);
  await ev("document.getElementById('btnTestConn').click()");
  await wait("document.getElementById('diagDialog').open && !document.getElementById('diagAuditWrap').hidden && !document.body.classList.contains('is-busy')", 'diag');
  if (snapDir(env.E2E_HOME) !== homeBeforeTest) throw new Error('Test mutated files in codexHome');
  await ev("document.getElementById('btnOpenAudit').click()");
  await wait("document.getElementById('auditDialog').open", 'auditDialog');
  await ev("(()=>{window.__m=0;window.__o=new MutationObserver(()=>window.__m++);window.__o.observe(document.getElementById('auditChecksList'),{childList:true,subtree:true,attributes:true});document.getElementById('btnRunAudit').click();})()");
  await wait("!document.getElementById('btnRunAudit').disabled && !document.getElementById('btnAuditCopyAI').hidden && document.getElementById('auditChecksList').children.length===10 && Boolean(document.querySelector('#auditPelicanCanvas iframe'))", 'audit10');
  const a = await ev("(()=>{window.__o?.disconnect();const fr=document.querySelector('#auditPelicanCanvas iframe'),sd=fr?.getAttribute('srcdoc')||'',it=[...document.querySelectorAll('#auditChecksList > *')];return {cls:document.getElementById('auditDiagArea').className,n:it.length,pass:it.filter(e=>/\\bis-pass\\b/.test(e.className)).length,fail:it.filter(e=>/\\bis-fail\\b/.test(e.className)).length,mut:window.__m,sb:fr?.getAttribute('sandbox'),svg:/<svg[\\s>]/i.test(sd),scr:/<script[\\s>]/i.test(sd),leak:document.body.innerText.includes(" + JSON.stringify(env.E2E_SECRET) + ")};})()");
  if (!/is-(pass|warn)/.test(a.cls) || a.n !== 10 || a.pass < 9 || a.fail !== 0 || a.mut < 2 || a.sb !== '' || !a.svg || a.scr || a.leak) throw new Error('audit DOM check failed: ' + JSON.stringify(a));
  if (snapDir(env.E2E_HOME) !== homeBeforeTest) throw new Error('Audit mutated files in codexHome');
  await fetch(env.E2E_UPSTREAM + '/_set_en');
  await cdp('Page.reload', { ignoreCache: true });
  await wait("document.documentElement.getAttribute('data-ao-locale')==='en' && !document.getElementById('mainView').hidden", 'enReload');
  const han = await ev("(document.body.innerText.match(/[\\u4e00-\\u9fff]+/)||[''])[0]");
  if (han) throw new Error('EN GUI leaked Han: ' + han);
  if (errs.length) throw new Error('browser errors: ' + errs.join('; '));
  ws.close(); kill(); process.exit(0);
})().catch((e) => { console.error(e.stack || e.message); kill(); process.exit(1); });
`
	pidFile := filepath.Join(t.TempDir(), "browser.pid")
	profileDir := t.TempDir()
	defer func() {
		// Guaranteed process-tree teardown before t.TempDir() cleanup runs (handles Go context timeout / crashpad children).
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid := strings.TrimSpace(string(raw)); pid != "" {
				if runtime.GOOS == "windows" {
					_ = exec.Command("taskkill.exe", "/F", "/T", "/PID", pid).Run()
				} else {
					_ = exec.Command("kill", "-9", "-"+pid).Run()
				}
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodeBin, "-e", script)
	cmd.Env = append(os.Environ(),
		"E2E_BROWSER="+browserBin,
		"E2E_PROFILE="+profileDir,
		"E2E_PID_FILE="+pidFile,
		"E2E_BOOT_URL="+srv.URL(),
		"E2E_UPSTREAM="+mockUpstream.URL,
		"E2E_HOME="+codexHome,
		"E2E_CFG="+filepath.Join(codexHome, "config.toml"),
		"E2E_SECRET="+secret,
	)
	out, runErr := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	if runErr != nil {
		t.Fatalf("browser E2E failed: %v\n%s", runErr, outStr)
	}
	if strings.HasPrefix(outStr, "ENV_UNAVAILABLE:") {
		envFailOrSkip("%s", strings.TrimPrefix(outStr, "ENV_UNAVAILABLE:"))
	}
}
