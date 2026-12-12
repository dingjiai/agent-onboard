package netprobe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/netutil"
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
		if gotCheckGeo || gotURL != DefaultProbeURLs[catalog.AuthScopeAntigravityCLI][0] {
			t.Fatalf("expected checkGeo=false and Google probe URL, got checkGeo=%v url=%q", gotCheckGeo, gotURL)
		}
	})
}

func TestTestConfigDirectModelsOnlySkipsChatVerify(t *testing.T) {
	var modelsHits, chatHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "deepseek-chat"},
					{"id": "qwen3-coder"},
				},
			})
		case "/v1/responses":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasInput := body["input"]; !hasInput {
				// 0-token schema preflight from ProbeModelsWithOptions.
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			chatHits.Add(1)
			http.Error(w, "live chat verify must not be called in models_only mode", http.StatusInternalServerError)
		default:
			chatHits.Add(1)
			http.Error(w, "unexpected endpoint in models_only mode", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	r := &Runner{
		UI:            ui.NewPrinter(nil, nil, nil),
		AppHome:       t.TempDir(),
		HTTPClient:    srv.Client(),
		ProxyOverride: &direct,
	}
	res, err := r.TestConfigDirect(context.Background(), codex.New(), DirectConfigureOptions{
		Agent:             "codex",
		BaseURL:           srv.URL + "/v1",
		APIKey:            "sk-models-only-test",
		AllowInsecureHTTP: true,
		ModelsOnly:        true,
	})
	if err != nil {
		t.Fatalf("TestConfigDirect(ModelsOnly=true) failed: %v", err)
	}
	if !res.GatewayOK || res.ChatOK {
		t.Fatalf("expected GatewayOK=true ChatOK=false, got %+v", res)
	}
	if len(res.Models) != 2 || res.ModelCount != 2 {
		t.Fatalf("expected 2 models, got %+v", res)
	}
	if modelsHits.Load() == 0 {
		t.Fatal("expected /v1/models to be hit")
	}
	if chatHits.Load() != 0 {
		t.Fatalf("expected 0 chat verify calls in ModelsOnly mode, got %d", chatHits.Load())
	}
}
