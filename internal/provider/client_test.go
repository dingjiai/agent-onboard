package provider

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestEmbeddedRegistryEmptyInV1(t *testing.T) {
	var r Registry = EmbeddedRegistry{}
	if list := r.List(); len(list) != 0 {
		t.Fatalf("v1 registry must be empty, got %d entries", len(list))
	}
}

func TestNormalizeBaseURLAndCandidates(t *testing.T) {
	u, err := NormalizeBaseURL("  https://api.example.com/  ")
	if err != nil {
		t.Fatalf("NormalizeBaseURL: %v", err)
	}
	if u != "https://api.example.com" {
		t.Fatalf("got %q", u)
	}
	cands := CandidateBaseURLs(u)
	if len(cands) != 2 || cands[0] != "https://api.example.com/v1" || cands[1] != "https://api.example.com" {
		t.Fatalf("unexpected candidates: %v", cands)
	}

	u2, err := NormalizeBaseURL("https://api.example.com/v1/")
	if err != nil {
		t.Fatalf("NormalizeBaseURL /v1: %v", err)
	}
	cands2 := CandidateBaseURLs(u2)
	if len(cands2) != 1 || cands2[0] != "https://api.example.com/v1" {
		t.Fatalf("unexpected /v1 candidates: %v", cands2)
	}
}

func TestSelectDefaultCodexModel(t *testing.T) {
	models := []string{
		"text-embedding-3-large",
		"gpt-4o",
		"gpt-5.2",
		"gpt-5.3-codex-mini",
		"gpt-5.3-codex",
		"gpt-5.1-codex",
	}
	got := SelectDefaultCodexModel(models)
	if got != "gpt-5.3-codex" {
		t.Fatalf("got %q, want gpt-5.3-codex", got)
	}

	fallback := SelectDefaultCodexModel([]string{"custom-model-alpha", "custom-model-beta"})
	if fallback != "custom-model-alpha" {
		t.Fatalf("fallback got %q, want custom-model-alpha", fallback)
	}
}

func TestProbeModelsSuccessAutoAppendsV1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-valid-key-12345678" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-5.4-codex"}]}`))
	}))
	defer srv.Close()

	res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, "sk-valid-key-12345678")
	if err != nil {
		t.Fatalf("ProbeModels: %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/v1" {
		t.Fatalf("ResolvedBaseURL = %q", res.ResolvedBaseURL)
	}
	if res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("SelectedModel = %q", res.SelectedModel)
	}
	if !res.ModelsEndpointAvailable {
		t.Fatalf("expected ModelsEndpointAvailable=true")
	}
}

func TestProbeModelsUnauthorizedRedactsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	secret := "sk-bad-secret-1234567890"
	_, err := ProbeModels(context.Background(), srv.Client(), srv.URL+"/v1", secret)
	if err == nil {
		t.Fatalf("expected error on 401")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestProbeModels404FallsBackGracefully(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, "sk-valid-key-12345678")
	if err != nil {
		t.Fatalf("expected 404 fallback, got err: %v", err)
	}
	if res.ModelsEndpointAvailable {
		t.Fatalf("expected ModelsEndpointAvailable=false")
	}
	if res.SelectedModel != FallbackCodexModel {
		t.Fatalf("SelectedModel = %q, want %q", res.SelectedModel, FallbackCodexModel)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProbeModelsEnrichesTransportErrorHints(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "api.example.invalid"}
		}),
	}
	_, err := ProbeModels(context.Background(), client, "https://api.example.invalid/v1", "sk-valid-key-12345678")
	if err == nil {
		t.Fatalf("expected transport error")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if ue.Title != "无法连接到接口地址" {
		t.Fatalf("Title = %q, want existing title preserved", ue.Title)
	}
	if len(ue.Fix) == 0 || !strings.Contains(ue.Fix[0], "DNS") {
		t.Fatalf("expected DNS diagnostic hint in Fix, got %v", ue.Fix)
	}
}

func TestNormalizeAnthropicBaseURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://gw.example.com", "https://gw.example.com"},
		{"https://gw.example.com/v1", "https://gw.example.com"},
		{"https://gw.example.com/v1/", "https://gw.example.com"},
		{"https://gw.example.com/proxy/v1/", "https://gw.example.com/proxy"},
		{"api.anthropic.com/v1", "https://api.anthropic.com"},
	}
	for _, tc := range cases {
		got, err := NormalizeAnthropicBaseURL(tc.in)
		if err != nil {
			t.Fatalf("NormalizeAnthropicBaseURL(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeAnthropicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestProbeModelsAnthropicBearerFirstAndXAPIKeyFallback(t *testing.T) {
	const key = "sk-ant-test-key-12345678"

	// 1. Third-party gateway accepting Bearer on /v1/models (with /v1/messages returning 404):
	// strips trailing /v1, sends anthropic-version, falls back smoothly to AuthScheme="bearer".
	srvBearer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %q, want /v1/models", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("anthropic-version") != AnthropicVersion {
			t.Errorf("missing anthropic-version header: %q", r.Header.Get("anthropic-version"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
	}))
	defer srvBearer.Close()

	res1, err := ProbeModelsWithOptions(context.Background(), srvBearer.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srvBearer.URL + "/v1/",
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	})
	if err != nil {
		t.Fatalf("Anthropic Bearer probe: %v", err)
	}
	if res1.ResolvedBaseURL != srvBearer.URL {
		t.Fatalf("ResolvedBaseURL = %q, want stripped %q", res1.ResolvedBaseURL, srvBearer.URL)
	}
	if res1.AuthScheme != AuthSchemeBearer || res1.SelectedModel != "claude-sonnet-4-5" || !res1.ModelsEndpointAvailable {
		t.Fatalf("unexpected Bearer result: %+v", res1)
	}

	// 2. Official-style gateway rejecting Bearer with 401 and accepting x-api-key: falls back cleanly and returns AuthScheme="x-api-key".
	var attempts []string
	srvXAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("anthropic-version") != AnthropicVersion {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/v1/messages" {
			if r.Header.Get("x-api-key") == key && r.Header.Get("Authorization") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "" {
			attempts = append(attempts, "bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("x-api-key") == key {
			attempts = append(attempts, "x-api-key")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-4-1"}]}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srvXAPI.Close()

	res2, err := ProbeModelsWithOptions(context.Background(), srvXAPI.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srvXAPI.URL + "/v1",
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	})
	if err != nil {
		t.Fatalf("Anthropic x-api-key fallback probe: %v", err)
	}
	if strings.Join(attempts, ",") != "bearer,x-api-key" {
		t.Fatalf("attempts = %v, want [bearer x-api-key]", attempts)
	}
	if res2.AuthScheme != AuthSchemeXAPIKey || res2.ResolvedBaseURL != srvXAPI.URL || res2.SelectedModel != "claude-opus-4-1" {
		t.Fatalf("unexpected x-api-key result: %+v", res2)
	}

	// 3. 404 on /v1/models (and /v1/messages) degrades gracefully to FallbackModel.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv404.Close()

	res3, err := ProbeModelsWithOptions(context.Background(), srv404.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srv404.URL + "/v1",
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	})
	if err != nil {
		t.Fatalf("Anthropic 404 fallback: %v", err)
	}
	if res3.ModelsEndpointAvailable || res3.SelectedModel != FallbackClaudeModel || res3.ResolvedBaseURL != srv404.URL || res3.AuthScheme != AuthSchemeBearer {
		t.Fatalf("unexpected 404 fallback result: %+v", res3)
	}
}

func TestProbeModelsAnthropicDualProtocolMessagesAuthDetection(t *testing.T) {
	const key = "sk-ant-dual-proto-12345678"

	// 1. Heterogeneous dual-protocol relay:
	//    GET /v1/models accepts ONLY Bearer (rejects x-api-key with 401),
	//    POST /v1/messages accepts ONLY x-api-key (rejects Bearer with 401, returns 400 on empty "{}").
	//    Must detect AuthSchemeXAPIKey so Claude Code writes ANTHROPIC_API_KEY instead of ANTHROPIC_AUTH_TOKEN.
	t.Run("heterogeneous relay models=bearer messages=x-api-key", func(t *testing.T) {
		var msgBodies []string
		var msgAuthOrder []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("anthropic-version") != AnthropicVersion {
				t.Errorf("missing anthropic-version on %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch r.URL.Path {
			case "/v1/models":
				if r.Header.Get("Authorization") == "Bearer "+key {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			case "/v1/messages":
				if r.Method != http.MethodPost {
					t.Errorf("expected POST /v1/messages, got %s", r.Method)
				}
				if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
					t.Errorf("expected application/json Content-Type, got %q", ct)
				}
				raw, _ := io.ReadAll(r.Body)
				msgBodies = append(msgBodies, strings.TrimSpace(string(raw)))
				if r.Header.Get("x-api-key") == key && r.Header.Get("Authorization") == "" {
					msgAuthOrder = append(msgAuthOrder, "x-api-key")
					// 400 validation error proves auth passed without triggering inference billing.
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"model: Field required"}}`))
					return
				}
				msgAuthOrder = append(msgAuthOrder, "bearer")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"missing API key"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol:      ProtocolAnthropicMessages,
			BaseURL:       srv.URL + "/v1",
			APIKey:        key,
			FallbackModel: FallbackClaudeModel,
		})
		if err != nil {
			t.Fatalf("ProbeModelsWithOptions: %v", err)
		}
		if res.AuthScheme != AuthSchemeXAPIKey {
			t.Fatalf("AuthScheme = %q, want %q", res.AuthScheme, AuthSchemeXAPIKey)
		}
		if res.SelectedModel != "claude-sonnet-4-5" || !res.ModelsEndpointAvailable {
			t.Fatalf("unexpected ModelsResult: %+v", res)
		}
		if strings.Join(msgAuthOrder, ",") != "x-api-key" {
			t.Fatalf("expected single zero-cost x-api-key probe, got order %v", msgAuthOrder)
		}
		if len(msgBodies) != 1 || msgBodies[0] != "{}" {
			t.Fatalf("expected empty JSON body {} to avoid billing, got %v", msgBodies)
		}
	})

	// 2. Gateway where POST /v1/messages accepts ONLY Bearer (rejects x-api-key with 401, returns 422 on Bearer + {}).
	t.Run("messages bearer-only returns AuthSchemeBearer", func(t *testing.T) {
		var msgAuthOrder []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				if r.Header.Get("Authorization") == "Bearer "+key {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			case "/v1/messages":
				if r.Header.Get("x-api-key") != "" {
					msgAuthOrder = append(msgAuthOrder, "x-api-key")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Header.Get("Authorization") == "Bearer "+key {
					msgAuthOrder = append(msgAuthOrder, "bearer")
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
				w.WriteHeader(http.StatusForbidden)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol:      ProtocolAnthropicMessages,
			BaseURL:       srv.URL,
			APIKey:        key,
			FallbackModel: FallbackClaudeModel,
		})
		if err != nil {
			t.Fatalf("ProbeModelsWithOptions: %v", err)
		}
		if res.AuthScheme != AuthSchemeBearer {
			t.Fatalf("AuthScheme = %q, want %q", res.AuthScheme, AuthSchemeBearer)
		}
		if strings.Join(msgAuthOrder, ",") != "x-api-key,bearer" {
			t.Fatalf("messages probe order = %v, want [x-api-key bearer]", msgAuthOrder)
		}
	})

	// 3. POST /v1/messages returns 404 or 405 -> falls back cleanly to GET /v1/models detected scheme.
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run("messages unavailable falls back to models scheme", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/models" && r.Header.Get("Authorization") == "Bearer "+key {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
					return
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()

			res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
				Protocol:      ProtocolAnthropicMessages,
				BaseURL:       srv.URL,
				APIKey:        key,
				FallbackModel: FallbackClaudeModel,
			})
			if err != nil {
				t.Fatalf("ProbeModelsWithOptions (messages=%d): %v", status, err)
			}
			if res.AuthScheme != AuthSchemeBearer {
				t.Fatalf("AuthScheme = %q, want fallback %q", res.AuthScheme, AuthSchemeBearer)
			}
		})
	}

	// 4. GET /v1/models returns 404, but POST /v1/messages is live and accepts x-api-key (400 on {}).
	t.Run("models 404 still detects messages x-api-key", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/messages" && r.Header.Get("x-api-key") == key {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol:      ProtocolAnthropicMessages,
			BaseURL:       srv.URL,
			APIKey:        key,
			FallbackModel: FallbackClaudeModel,
		})
		if err != nil {
			t.Fatalf("ProbeModelsWithOptions: %v", err)
		}
		if res.ModelsEndpointAvailable || res.SelectedModel != FallbackClaudeModel {
			t.Fatalf("unexpected fallback model result: %+v", res)
		}
		if res.AuthScheme != AuthSchemeXAPIKey {
			t.Fatalf("AuthScheme = %q, want %q", res.AuthScheme, AuthSchemeXAPIKey)
		}
	})

	// 5. Network error on POST /v1/messages falls back smoothly to GET /v1/models detected scheme.
	t.Run("messages transport error falls back to models scheme", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/models" && req.Header.Get("Authorization") == "Bearer "+key {
					rec := httptest.NewRecorder()
					rec.Header().Set("Content-Type", "application/json")
					_, _ = rec.WriteString(`{"data":[{"id":"claude-sonnet-4-5"}]}`)
					return rec.Result(), nil
				}
				return nil, errors.New("simulated messages network reset")
			}),
		}

		res, err := ProbeModelsWithOptions(context.Background(), client, ProbeModelsOptions{
			Protocol:      ProtocolAnthropicMessages,
			BaseURL:       "https://relay.example.invalid/v1",
			APIKey:        key,
			FallbackModel: FallbackClaudeModel,
		})
		if err != nil {
			t.Fatalf("ProbeModelsWithOptions: %v", err)
		}
		if res.AuthScheme != AuthSchemeBearer {
			t.Fatalf("AuthScheme = %q, want fallback %q", res.AuthScheme, AuthSchemeBearer)
		}
	})
}
