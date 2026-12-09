package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func newTestGUIServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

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
		Registry: agent.NewRegistry(&codex.Adapter{DetectAppFn: func(context.Context) (bool, string) { return false, "" }}, claude.New()),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex":  codexHome,
			"claude": claudeHome,
		},
		HTTPClient:    mockMirror.Client(),
		ProxyOverride: &direct,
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

	// 4. Token bootstrap redirects to / and sets HttpOnly cookie.
	respBoot, err := client.Get(srv.URL())
	if err != nil {
		t.Fatalf("token bootstrap: %v", err)
	}
	respBoot.Body.Close()
	if respBoot.StatusCode != http.StatusFound {
		t.Fatalf("bootstrap status = %d, want 302", respBoot.StatusCode)
	}
	if len(respBoot.Cookies()) == 0 || respBoot.Cookies()[0].Name != sessionCookieName || !respBoot.Cookies()[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", respBoot.Cookies())
	}
}

func TestGUIInspectAndConfigureNoSecretLeak(t *testing.T) {
	srv, mockURL, _ := newTestGUIServer(t)
	client := &http.Client{}

	// 1. Authenticated /api/inspect returns 6 core items.
	req, _ := http.NewRequest(http.MethodGet, srv.BaseURL()+"/api/inspect", nil)
	req.Header.Set(sessionHeaderName, srv.Token())
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/inspect: %v", err)
	}
	defer resp.Body.Close()
	var inspectOut struct {
		OK      bool                  `json:"ok"`
		Summary *engine.DeviceSummary `json:"summary"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&inspectOut); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	if !inspectOut.OK || inspectOut.Summary == nil || len(inspectOut.Summary.CoreItems) != 6 {
		t.Fatalf("unexpected inspect response: %+v", inspectOut)
	}

	// 2. Authenticated /api/configure writes config and NEVER echoes the secret in HTTP response or SSE logs.
	secretKey := "sk-gui-test-secret-000111222333"
	payload, _ := json.Marshal(map[string]any{
		"agent":    "codex",
		"base_url": mockURL + "/v1",
		"api_key":  secretKey,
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

	// 3. Check logHub history contains zero plaintext secret.
	_, history := srv.hub.Subscribe()
	for _, line := range history {
		if strings.Contains(line, secretKey) {
			t.Fatalf("logHub leaked secret in line: %s", line)
		}
	}
}

func TestOnboardRejectsEmptyAgentAndValidatesKeyBeforeInstall(t *testing.T) {
	eng := &engine.Engine{
		Version:  "0.2.0-test",
		AppHome:  t.TempDir(),
		UI:       ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		Registry: agent.NewRegistry(codex.New(), claude.New()),
	}
	srv, err := NewServer(Options{Engine: eng, NoOpen: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	// 1. Empty agent with base_url + api_key must return 400 (never silently default to codex).
	req := httptest.NewRequest(http.MethodPost, "/api/onboard", strings.NewReader(`{"base_url":"https://api.example.com/v1","api_key":"sk-1234567890"}`))
	req.Header.Set(sessionHeaderName, srv.Token())
	req.Host = srv.boundAddr
	rec := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty agent status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// 2. Public plaintext HTTP returns structured code="insecure_http_required" before installing.
	req2 := httptest.NewRequest(http.MethodPost, "/api/onboard", strings.NewReader(`{"agent":"codex","base_url":"http://8.8.8.8/v1","api_key":"sk-1234567890"}`))
	req2.Header.Set(sessionHeaderName, srv.Token())
	req2.Host = srv.boundAddr
	rec2 := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"insecure_http_required"`) {
		t.Fatalf("expected insecure_http_required code, got %s", rec2.Body.String())
	}
}

type testMemPathStore struct{ val string }

func (m *testMemPathStore) Get() (string, error)    { return m.val, nil }
func (m *testMemPathStore) Set(newVal string) error { m.val = newVal; return nil }

func TestGUIUninstallSelfExitOnlyOnFullTeardown(t *testing.T) {
	srv, _, _ := newTestGUIServer(t)
	srv.eng.PathStore = &testMemPathStore{val: `C:\Windows\System32`}
	srv.eng.DeferredSelfDeleteFn = func(string, string, string) error { return nil }

	// Seed state with two managed agents (codex + claude).
	st := state.New("0.5.0-test")
	st.EnsureAgent("codex").ManagedInstall = true
	st.EnsureAgent("claude").ManagedInstall = true
	if err := state.Save(srv.eng.AppHome, st); err != nil {
		t.Fatalf("state.Save: %v", err)
	}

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
	res1 := postUninstall(`{"agent":"codex"}`)
	if res1["ok"] != true {
		t.Fatalf("first uninstall failed: %+v", res1)
	}
	if res1["self_exit"] == true {
		t.Fatalf("unexpected self_exit=true when another managed agent remains: %+v", res1)
	}

	// 2. Uninstalling the last remaining managed agent (with all=false) triggers fullTeardown and MUST return self_exit=true.
	res2 := postUninstall(`{"agent":"claude"}`)
	if res2["ok"] != true {
		t.Fatalf("second uninstall failed: %+v", res2)
	}
	if res2["self_exit"] != true {
		t.Fatalf("expected self_exit=true when removing the last managed agent, got %+v", res2)
	}
}
