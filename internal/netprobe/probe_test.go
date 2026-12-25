package netprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestCheckOfficialLoginGateBlocksUnreachableAndGeoBlocked(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}

	t.Run("unreachable", func(t *testing.T) {
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
				return netutil.EndpointProbeResult{Reachable: false, ErrorDetail: "timeout"}
			},
		}
		err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeCodex)
		var ue *ui.UserError
		if !errors.As(err, &ue) || ue.Code != "official_login_network_blocked" {
			t.Fatalf("expected official_login_network_blocked, got %v", err)
		}
	})

	t.Run("geo_blocked", func(t *testing.T) {
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
				return netutil.EndpointProbeResult{Reachable: true, GeoBlocked: true, ExitLoc: "HK"}
			},
		}
		err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeClaudeCLI)
		var ue *ui.UserError
		if !errors.As(err, &ue) || ue.Code != "official_login_geo_blocked" {
			t.Fatalf("expected official_login_geo_blocked, got %v", err)
		}
	})

	t.Run("antigravity_skips_cloudflare_geo_check", func(t *testing.T) {
		var gotURL string
		var gotCheckGeo bool
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(_ context.Context, targetURL string, _ netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult {
				gotURL, gotCheckGeo = targetURL, checkGeo
				return netutil.EndpointProbeResult{Reachable: true, StatusCode: 204}
			},
		}
		if err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeAntigravityCLI); err != nil {
			t.Fatalf("expected antigravity gate ok, got %v", err)
		}
		if gotCheckGeo || gotURL != DefaultProbeURLs[catalog.AuthScopeAntigravityCLI] {
			t.Fatalf("expected checkGeo=false and Google probe URL, got checkGeo=%v url=%q", gotCheckGeo, gotURL)
		}
	})

	t.Run("non_trace_http_200_and_404_warn_and_allow", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			pr   netutil.EndpointProbeResult
		}{
			{
				name: "hijacked_http_200",
				pr:   netutil.EndpointProbeResult{Reachable: false, StatusCode: http.StatusOK, ErrorCategory: "hijacked", ErrorDetail: "non-trace 200"},
			},
			{
				name: "http_error_404",
				pr:   netutil.EndpointProbeResult{Reachable: false, StatusCode: http.StatusNotFound, ErrorCategory: "http_error", ErrorDetail: "HTTP 404"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				r := &Runner{
					UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
					ProxyOverride: &direct,
					NetworkProbeFn: func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
						return tc.pr
					},
				}
				if err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeCodex); err != nil {
					t.Fatalf("expected non-trace HTTP response to warn and allow, got %v", err)
				}
				if out.Len() == 0 {
					t.Fatalf("expected warning output when r.UI is set")
				}
				// Also verify nil UI does not panic.
				r.UI = nil
				if err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeCodex); err != nil {
					t.Fatalf("expected nil UI pass-through, got %v", err)
				}
			})
		}
	})
}

func TestRankAndCapModels(t *testing.T) {
	claudeAdapter := claude.NewCLI()
	agyAdapter := antigravity.NewCLI()

	t.Run("claude_mixed_list_retains_all_chat_models_and_excludes_non_coding", func(t *testing.T) {
		raw := []string{
			"gemini-3.1-flash-lite",
			"gemini-3.1-pro-preview",
			"gpt-6-base",
			"gpt-6.1-preview",
			"gpt-6.2-turbo",
			"gpt-6.3-astra",
			"gpt-6.3-mini",
			"gpt-6.2-nano",
			"gpt-6.1-lite",
			"gpt-6-mini",
			"gemini-nano-banana-3",
			"text-embedding-3-large",
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if len(models) != 10 || total != 10 {
			t.Fatalf("rankAndCapModels(claude) = (len=%d, total=%d, models=%v), want (10, 10)", len(models), total, models)
		}
		if models[0] != "gemini-3.1-pro-preview" {
			t.Fatalf("models[0] = %q, want gemini-3.1-pro-preview", models[0])
		}
	})

	t.Run("pure_non_coding_returns_nil_and_zero", func(t *testing.T) {
		raw := []string{
			"text-embedding-3-large",
			"gemini-nano-banana-3",
			"models/veo-2.0",
			"imagen-3.0-generate-002",
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if models != nil || total != 0 {
			t.Fatalf("rankAndCapModels(non-coding) = (%v, %d), want (nil, 0)", models, total)
		}
	})

	t.Run("antigravity_preserves_non_gemini_chat_alias", func(t *testing.T) {
		models, total := rankAndCapModels(agyAdapter, []string{"gemma-3-27b-it"}, maxDiagnosticModels)
		if len(models) != 1 || total != 1 || models[0] != "gemma-3-27b-it" {
			t.Fatalf("rankAndCapModels(antigravity gemma) = (%v, %d), want ([gemma-3-27b-it], 1)", models, total)
		}
	})

	t.Run("caps_at_limit_while_reporting_valid_chat_total", func(t *testing.T) {
		raw := make([]string, 0, 66)
		raw = append(raw, "text-embedding-3-large", "gemini-nano-banana-3")
		for i := 1; i <= 64; i++ {
			raw = append(raw, fmt.Sprintf("custom-chat-%02d", i))
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if len(models) != 60 || total != 64 {
			t.Fatalf("rankAndCapModels(over-cap) = (len=%d, total=%d), want (60, 64)", len(models), total)
		}
	})
}

type spyRoundTripper struct {
	base http.RoundTripper
	mu   sync.Mutex
	reqs []string
	dead []bool
}

func (s *spyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	_, hasDeadline := req.Context().Deadline()
	s.mu.Lock()
	s.reqs = append(s.reqs, req.Method+" "+req.URL.Path)
	s.dead = append(s.dead, hasDeadline)
	s.mu.Unlock()
	return s.base.RoundTrip(req)
}

func TestTestConfigDirectOpenAIStageBFallbackAndURLCorrected(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}

	t.Run("fallback_candidate_succeeds_200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/custom/models", "/custom/v1/models":
				w.WriteHeader(http.StatusNotFound)
			case "/custom/responses":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			case "/custom/v1/responses":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"output_text":"pong"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		r := &Runner{
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
		}
		res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
			Agent:   "codex",
			BaseURL: srv.URL + "/custom",
			APIKey:  "sk-test-fallback-key-1234",
			Model:   "gpt-5.4",
		})
		if err != nil {
			t.Fatalf("expected fallback to succeed, got err=%v", err)
		}
		wantBase := srv.URL + "/custom/v1"
		if !res.GatewayOK || !res.ChatOK || res.BaseURL != wantBase || !res.URLCorrected {
			t.Fatalf("expected ChatOK=true BaseURL=%q URLCorrected=true, got %+v", wantBase, res)
		}
	})

	t.Run("fallback_candidate_returns_402_locks_url", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/custom/models", "/custom/v1/models":
				w.WriteHeader(http.StatusNotFound)
			case "/custom/responses":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			case "/custom/v1/responses":
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"error":{"message":"insufficient quota"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		r := &Runner{
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
		}
		res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
			Agent:   "codex",
			BaseURL: srv.URL + "/custom",
			APIKey:  "sk-test-fallback-402-1234",
			Model:   "gpt-5.4",
		})
		if err != nil {
			t.Fatalf("expected 402 semi-pass, got err=%v", err)
		}
		wantBase := srv.URL + "/custom/v1"
		if !res.GatewayOK || res.ChatOK || res.BaseURL != wantBase || !res.URLCorrected || res.ChatStatusCode != http.StatusPaymentRequired || !res.QuotaLikely {
			t.Fatalf("unexpected 402 fallback result: %+v", res)
		}
	})
}

func TestTestConfigDirectStageBErrorTriage(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}

	cases := []struct {
		name           string
		modelsStatus   int
		modelsBody     string
		chatStatus     int
		chatBody       string
		wantErr        bool
		wantGatewayOK  bool
		wantQuota      bool
		wantModelCount int
	}{
		{
			name:         "401_hard_fail_even_with_models",
			modelsStatus: http.StatusOK,
			modelsBody:   `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:   http.StatusUnauthorized,
			chatBody:     `{"error":{"message":"invalid_api_key"}}`,
			wantErr:      true,
		},
		{
			name:         "403_non_quota_hard_fail",
			modelsStatus: http.StatusOK,
			modelsBody:   `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:   http.StatusForbidden,
			chatBody:     `{"error":{"message":"access denied"}}`,
			wantErr:      true,
		},
		{
			name:           "403_quota_semi_pass",
			modelsStatus:   http.StatusOK,
			modelsBody:     `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:     http.StatusForbidden,
			chatBody:       `{"error":{"message":"insufficient_quota"}}`,
			wantErr:        false,
			wantGatewayOK:  true,
			wantQuota:      true,
			wantModelCount: 1,
		},
		{
			name:         "404_without_models_hard_fail",
			modelsStatus: http.StatusNotFound,
			modelsBody:   `{"error":{"message":"not found"}}`,
			chatStatus:   http.StatusNotFound,
			chatBody:     `{"error":{"message":"not found"}}`,
			wantErr:      true,
		},
		{
			name:           "404_with_models_semi_pass",
			modelsStatus:   http.StatusOK,
			modelsBody:     `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:     http.StatusNotFound,
			chatBody:       `{"error":{"message":"model not found"}}`,
			wantErr:        false,
			wantGatewayOK:  true,
			wantModelCount: 1,
		},
		{
			name:           "402_semi_pass",
			modelsStatus:   http.StatusNotFound,
			modelsBody:     `{"error":{"message":"not found"}}`,
			chatStatus:     http.StatusPaymentRequired,
			chatBody:       `{"error":{"message":"balance exhausted"}}`,
			wantErr:        false,
			wantGatewayOK:  true,
			wantQuota:      true,
			wantModelCount: 0,
		},
		{
			name:         "200_wrapped_auth_error_hard_fail_even_with_models",
			modelsStatus: http.StatusOK,
			modelsBody:   `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:   http.StatusOK,
			chatBody:     `{"code":401,"msg":"invalid api key"}`,
			wantErr:      true,
		},
		{
			name:         "400_api_key_not_valid_hard_fail_even_with_models",
			modelsStatus: http.StatusOK,
			modelsBody:   `{"data":[{"id":"gpt-5.4"}]}`,
			chatStatus:   http.StatusBadRequest,
			chatBody:     `{"error":{"message":"API key not valid. Please pass a valid API key."}}`,
			wantErr:      true,
		},
		{
			name:         "500_without_models_hard_fail",
			modelsStatus: http.StatusNotFound,
			modelsBody:   `{"error":{"message":"not found"}}`,
			chatStatus:   http.StatusInternalServerError,
			chatBody:     `{"error":{"message":"internal error"}}`,
			wantErr:      true,
		},
		{
			name:           "402_chinese_key_quota_not_misclassified_as_auth",
			modelsStatus:   http.StatusNotFound,
			modelsBody:     `{"error":{"message":"not found"}}`,
			chatStatus:     http.StatusPaymentRequired,
			chatBody:       `{"error":{"message":"密钥余额不足"}}`,
			wantErr:        false,
			wantGatewayOK:  true,
			wantQuota:      true,
			wantModelCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/models"):
					w.WriteHeader(tc.modelsStatus)
					_, _ = w.Write([]byte(tc.modelsBody))
				case strings.HasSuffix(r.URL.Path, "/responses"):
					w.WriteHeader(tc.chatStatus)
					_, _ = w.Write([]byte(tc.chatBody))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			r := &Runner{
				HTTPClient:    srv.Client(),
				ProxyOverride: &direct,
			}
			res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
				Agent:   "codex",
				BaseURL: srv.URL + "/v1",
				APIKey:  "sk-test-triage-key-123456",
				Model:   "gpt-5.4",
			})
			if tc.wantErr {
				if err == nil || res != nil {
					t.Fatalf("expected hard error (res=nil), got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil || res == nil {
				t.Fatalf("expected semi-pass result, got res=%+v err=%v", res, err)
			}
			if res.GatewayOK != tc.wantGatewayOK || res.ChatOK || res.ChatStatusCode != tc.chatStatus || res.QuotaLikely != tc.wantQuota || len(res.Models) != tc.wantModelCount {
				t.Fatalf("unexpected semi-pass result: %+v", res)
			}
		})
	}
}

func TestTestConfigDirectReusesSingleHTTPClientWithDeadlines(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"output_text":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	spy := &spyRoundTripper{base: srv.Client().Transport}
	sharedClient := &http.Client{Transport: spy}
	r := &Runner{
		HTTPClient:    sharedClient,
		ProxyOverride: &direct,
	}
	res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-test-single-client-1234",
		Model:   "gpt-5.4",
	})
	if err != nil || res == nil || !res.ChatOK {
		t.Fatalf("expected TestConfigDirect pass, got res=%+v err=%v", res, err)
	}
	if len(spy.reqs) < 2 {
		t.Fatalf("expected Stage A and Stage B to reuse shared client, got reqs=%v", spy.reqs)
	}
	for i, hasDeadline := range spy.dead {
		if !hasDeadline {
			t.Fatalf("request %d (%s) missing context deadline", i, spy.reqs[i])
		}
	}
}

func TestRenderTestConfigResultWhenGatewayNotOK(t *testing.T) {
	var out bytes.Buffer
	r := &Runner{UI: ui.NewPrinter(strings.NewReader(""), &out, &out)}
	r.RenderTestConfigResult(&TestConfigResult{
		AgentID:        "codex-cli",
		GatewayOK:      false,
		ChatOK:         false,
		BaseURL:        "https://example.com/v1",
		TestedModel:    "gpt-5.4",
		ChatStatusCode: http.StatusUnauthorized,
		ChatError:      "invalid_api_key",
	})
	rendered := out.String()
	if strings.Contains(rendered, "接口与密钥连通正常") || strings.Contains(rendered, "Endpoint & key OK") {
		t.Fatalf("RenderTestConfigResult must not claim gateway OK when GatewayOK=false, got:\n%s", rendered)
	}
}

func TestCheckOfficialNetwork(t *testing.T) {
	secret := "proxySecretPass98765"
	envProxy := netutil.ProxyConfig{
		Mode:       netutil.ProxyModeEnv,
		Source:     "env",
		HTTPSProxy: "http://corpuser:" + secret + "@proxy.corp.local:8443",
		Alive:      true,
	}

	var uiOut bytes.Buffer
	var emitCalled bool
	var mu sync.Mutex
	seenCheckGeo := map[string]bool{}

	r := &Runner{
		UI:            ui.NewPrinter(strings.NewReader(""), &uiOut, &uiOut),
		ProxyOverride: &envProxy,
		EmitProxyOnce: func(netutil.ProxyConfig) { emitCalled = true },
		NetworkProbeFn: func(_ context.Context, targetURL string, _ netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult {
			mu.Lock()
			seenCheckGeo[targetURL] = checkGeo
			mu.Unlock()
			switch targetURL {
			case DefaultProbeURLs[catalog.AuthScopeCodex]:
				return netutil.EndpointProbeResult{Reachable: true, StatusCode: 200, LatencyMs: 120, ExitLoc: "US"}
			case DefaultProbeURLs[catalog.AuthScopeClaudeCLI]:
				return netutil.EndpointProbeResult{Reachable: true, StatusCode: 200, LatencyMs: 95, ExitLoc: "HK", GeoBlocked: true}
			case DefaultProbeURLs[catalog.AuthScopeAntigravityCLI]:
				return netutil.EndpointProbeResult{Reachable: false, StatusCode: 403, LatencyMs: 80, ErrorCategory: "blocked", ErrorDetail: "HTTP 403 via http://corpuser:" + secret + "@proxy.corp.local:8443"}
			default:
				return netutil.EndpointProbeResult{Reachable: false, ErrorCategory: "timeout", ErrorDetail: "timeout"}
			}
		},
	}

	res := r.CheckOfficialNetwork(context.Background())
	if uiOut.Len() != 0 || emitCalled {
		t.Fatalf("CheckOfficialNetwork must not emit UI logs or EmitProxyOnce (uiOut=%q emitCalled=%v)", uiOut.String(), emitCalled)
	}
	if !seenCheckGeo[DefaultProbeURLs[catalog.AuthScopeCodex]] || !seenCheckGeo[DefaultProbeURLs[catalog.AuthScopeClaudeCLI]] || seenCheckGeo[DefaultProbeURLs[catalog.AuthScopeAntigravityCLI]] {
		t.Fatalf("unexpected checkGeo flags: %+v", seenCheckGeo)
	}
	if res.Scopes[catalog.AuthScopeCodex].Status != "ok" || res.Scopes[catalog.AuthScopeCodex].ExitLoc != "US" {
		t.Fatalf("codex scope mismatch: %+v", res.Scopes[catalog.AuthScopeCodex])
	}
	if res.Scopes[catalog.AuthScopeClaudeCLI].Status != "warn" || res.Scopes[catalog.AuthScopeClaudeCLI].ErrorCategory != "geo_blocked" {
		t.Fatalf("claude scope mismatch: %+v", res.Scopes[catalog.AuthScopeClaudeCLI])
	}
	if res.Scopes[catalog.AuthScopeAntigravityCLI].Status != "err" || res.Scopes[catalog.AuthScopeAntigravityCLI].ErrorCategory != "blocked" {
		t.Fatalf("antigravity scope mismatch: %+v", res.Scopes[catalog.AuthScopeAntigravityCLI])
	}

	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if strings.Contains(string(rawJSON), secret) {
		t.Fatalf("CheckOfficialNetwork leaked proxy secret in JSON: %s", string(rawJSON))
	}

	// Verify hijacked/http_error -> warn and timeout -> err, plus EN zero-Han check.
	prevLoc := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prevLoc) })

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	rEN := &Runner{
		ProxyOverride: &direct,
		NetworkProbeFn: func(_ context.Context, targetURL string, _ netutil.ProxyConfig, _ bool) netutil.EndpointProbeResult {
			switch targetURL {
			case DefaultProbeURLs[catalog.AuthScopeCodex]:
				return netutil.EndpointProbeResult{Reachable: false, StatusCode: 200, ErrorCategory: "hijacked", ErrorDetail: "captive portal"}
			case DefaultProbeURLs[catalog.AuthScopeClaudeCLI]:
				return netutil.EndpointProbeResult{Reachable: false, StatusCode: 404, ErrorCategory: "http_error", ErrorDetail: "HTTP 404"}
			default:
				return netutil.EndpointProbeResult{Reachable: false, ErrorCategory: "timeout", ErrorDetail: "i/o timeout"}
			}
		},
	}
	resEN := rEN.CheckOfficialNetwork(context.Background())
	if resEN.Scopes[catalog.AuthScopeCodex].Status != "warn" || resEN.Scopes[catalog.AuthScopeClaudeCLI].Status != "warn" || resEN.Scopes[catalog.AuthScopeAntigravityCLI].Status != "err" {
		t.Fatalf("unexpected EN scope statuses: %+v", resEN.Scopes)
	}
	enJSON, _ := json.Marshal(resEN)
	if reHan := regexp.MustCompile(`[\x{4e00}-\x{9fff}]`); reHan.Match(enJSON) {
		t.Fatalf("EN CheckOfficialNetwork JSON contains Han characters: %s", string(enJSON))
	}
}

func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return rErr
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		out[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDirTree(%s): %v", root, err)
	}
	return out
}

func TestTestConfigDirectLeavesDiskUntouchedOnSuccessAndFailure(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	if err := os.MkdirAll(appHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte(`{"schema_version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"keep-me\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := profile.Save(appHome, profile.SavedProfile{
		AgentID: "codex",
		BaseURL: "https://saved.example.com/custom",
		APIKey:  "sk-saved-vault-key-5a",
		Model:   "gpt-5.4",
	}); err != nil {
		t.Fatal(err)
	}
	before := snapshotDirTree(t, root)

	// 1. Mock server requires /custom/v1 (so probe corrects /custom -> /custom/v1 in memory).
	var fail401 atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail401.Load() {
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
	defer srv.Close()

	r := &Runner{
		AppHome:       appHome,
		AgentHomes:    map[string]string{"codex-cli": codexHome},
		HTTPClient:    srv.Client(),
		ProxyOverride: &direct,
	}

	res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: srv.URL + "/custom",
		APIKey:  "sk-ephemeral-probe-key-5a",
		Model:   "gpt-5.4",
	})
	if err != nil || res == nil || !res.ChatOK || !res.URLCorrected || res.BaseURL != srv.URL+"/custom/v1" {
		t.Fatalf("expected in-memory URL correction pass, got res=%+v err=%v", res, err)
	}
	if after := snapshotDirTree(t, root); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("TestConfigDirect mutated disk on success:\nbefore=%v\nafter=%v", before, after)
	}

	// 2. Failure (401) must also leave config, vault, and state.json untouched.
	fail401.Store(true)
	if resFail, errFail := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
		Agent:   "codex-cli",
		BaseURL: srv.URL + "/custom",
		APIKey:  "sk-bad-probe-key-5a",
		Model:   "gpt-5.4",
	}); errFail == nil || resFail != nil {
		t.Fatalf("expected 401 failure, got res=%+v err=%v", resFail, errFail)
	}
	if after := snapshotDirTree(t, root); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("TestConfigDirect mutated disk on failure:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestRunVerifyHTTP429RateLimitReturnsDedicatedFix(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded, slow down","type":"rate_limit_error"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rate-limit-test-key")
	var out bytes.Buffer
	r := &Runner{
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
		HTTPClient:    srv.Client(),
		ProxyOverride: &direct,
	}
	err := r.RunVerifyWithOptions(context.Background(), codex.NewCLI(), VerifyOptions{
		Agent:             "codex-cli",
		BaseURL:           srv.URL + "/v1",
		Model:             "gpt-5.4",
		AllowInsecureHTTP: true,
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError on HTTP 429, got %T: %v", err, err)
	}
	joinedFix := strings.Join(ue.Fix, "\n")
	if !strings.Contains(joinedFix, "限流") && !strings.Contains(strings.ToLower(joinedFix), "rate") {
		t.Fatalf("expected dedicated 429 rate-limit Fix, got %v", ue.Fix)
	}
	rendered := out.String()
	if !strings.Contains(rendered, "限流") && !strings.Contains(strings.ToLower(rendered), "rate") {
		t.Fatalf("expected rendered verdict subtext to mention rate limit, got:\n%s", rendered)
	}
}

func TestRenderTestConfigResultAuthLabel(t *testing.T) {
	cases := []struct {
		name      string
		agentID   string
		authMode  string
		wantLabel string
		forbidRaw string
	}{
		{"antigravity_x_goog", catalog.ComponentAntigravityCLI, provider.AuthModeXAPIKey, "x-goog-api-key", "x_api_key"},
		{"claude_x_api_key", catalog.ComponentClaudeCLI, provider.AuthModeXAPIKey, "x-api-key", "x_api_key"},
		{"bearer", catalog.ComponentAntigravityCLI, provider.AuthModeBearer, "Bearer", "x_api_key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			r := &Runner{UI: ui.NewPrinter(strings.NewReader(""), &out, &out)}
			r.RenderTestConfigResult(&TestConfigResult{
				AgentID:   tc.agentID,
				BaseURL:   "https://relay.example.com",
				AuthMode:  tc.authMode,
				GatewayOK: true,
				ChatOK:    true,
				LatencyMs: 42,
			})
			got := out.String()
			if !strings.Contains(got, tc.wantLabel) {
				t.Fatalf("expected auth label %q in rendered output, got:\n%s", tc.wantLabel, got)
			}
			if tc.forbidRaw != "" && strings.Contains(got, tc.forbidRaw) {
				t.Fatalf("rendered output must not leak raw %q:\n%s", tc.forbidRaw, got)
			}
		})
	}
}

func TestSavedPublicHTTPProfileDoesNotBypassInsecureHTTPBlock(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	var hits atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hits.Add(1)
			return nil, errors.New("unexpected outbound request")
		}),
	}

	// 1. Live config.toml carrying public http:// must trigger insecure_http_required.
	appHomeLive := t.TempDir()
	codexHomeLive := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(codexHomeLive, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgTOML := "model_provider = \"custom\"\n[model_providers.custom]\nbase_url = \"http://public-relay.example.com/v1\"\nexperimental_bearer_token = \"sk-public-live\"\nrequires_openai_auth = false\n"
	if err := os.WriteFile(filepath.Join(codexHomeLive, "config.toml"), []byte(cfgTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	rLive := &Runner{
		UI:            ui.NewPrinter(nil, nil, nil),
		AppHome:       appHomeLive,
		AgentHomes:    map[string]string{"codex": codexHomeLive},
		TargetOS:      "windows",
		HTTPClient:    client,
		ProxyOverride: &direct,
	}
	_, err := rLive.TestConfigDirect(context.Background(), codex.New(), DirectConfigureOptions{Agent: "codex"})
	var ue *ui.UserError
	if !errors.As(err, &ue) || ue.Code != "insecure_http_required" {
		t.Fatalf("live public http:// profile must fail with insecure_http_required, got %v", err)
	}

	// 2. Vault-only profile with explicit "allow_insecure_http": false must also fail with insecure_http_required.
	appHomeVault := t.TempDir()
	if err := profile.Save(appHomeVault, profile.SavedProfile{
		AgentID:           "codex",
		BaseURL:           "http://public-relay.example.com/v1",
		APIKey:            "sk-public-vault",
		AllowInsecureHTTP: false,
	}); err != nil {
		t.Fatal(err)
	}
	rVault := &Runner{
		UI:            ui.NewPrinter(nil, nil, nil),
		AppHome:       appHomeVault,
		AgentHomes:    map[string]string{"codex": filepath.Join(t.TempDir(), "codex")},
		TargetOS:      "windows",
		HTTPClient:    client,
		ProxyOverride: &direct,
	}
	_, err = rVault.TestConfigDirect(context.Background(), codex.New(), DirectConfigureOptions{Agent: "codex"})
	if !errors.As(err, &ue) || ue.Code != "insecure_http_required" {
		t.Fatalf("vault public http:// profile must fail with insecure_http_required, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected zero outbound HTTP requests, got %d", hits.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestTestConfigDirectDoesNotMisclassify429TokenRateLimitAsAuthFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"该令牌请求频率超限，请稍后重试"}}`))
	}))
	defer srv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	r := &Runner{
		UI:            ui.NewPrinter(nil, nil, nil),
		AppHome:       t.TempDir(),
		AgentHomes:    map[string]string{"codex": t.TempDir()},
		TargetOS:      "windows",
		HTTPClient:    srv.Client(),
		ProxyOverride: &direct,
	}
	res, err := r.TestConfigDirect(context.Background(), codex.NewCLI(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-rate-limit-test-key",
		Model:   "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("HTTP 429 rate-limit message containing 令牌 must not be misclassified as hard auth failure, got err=%v", err)
	}
	if res == nil || !res.GatewayOK || res.ChatOK || res.ChatStatusCode != http.StatusTooManyRequests || len(res.Models) != 1 {
		t.Fatalf("unexpected TestConfigDirect result: %+v", res)
	}
}
